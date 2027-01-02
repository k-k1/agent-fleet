package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// Internal-only endpoint; the Control Plane is the sole client and enforces
// origin/auth upstream. Accept any origin here (VPC/docker-network bound).
var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
	// Negotiate permessage-deflate with the CP's dialer: on ECS the CP<->Agent hop is over the
	// network too, so PTY output travels compressed.
	EnableCompression: true,
}

// ctrlMsg is the client->server text protocol. Server->client is raw binary
// (PTY bytes) to avoid UTF-8 framing issues on terminal output — except these text
// frames: pongMsg, in reply to a "ping" heartbeat, the replay marker sent ahead
// of the recorded history (writeReplay), and controlMsg / a size report on a
// control-mode attach (attachControl).
type ctrlMsg struct {
	Type string `json:"type"`           // "input" | "resize" | "ping"; control mode adds "paste" | "ack" | "colors"
	Data string `json:"data,omitempty"` // for input and paste
	B64  string `json:"b64,omitempty"`  // input bytes that are not text (old-style mouse reports)
	Cols uint16 `json:"cols,omitempty"` // for resize
	Rows uint16 `json:"rows,omitempty"`
	N    int    `json:"n,omitempty"`  // for ack: output bytes parsed since the last one
	FG   string `json:"fg,omitempty"` // for colors: rgb:RRRR/GGGG/BBBB
	BG   string `json:"bg,omitempty"`
	Pane int    `json:"pane,omitempty"` // control mode: for input and paste, the last pane frame's n
}

// controlMsg opens a control-mode attach. It tells the Console that tmux answers the terminal
// queries, that it must send ack frames, and that pastes go in paste frames. WIRE CONTRACT with
// console/src/terminal/term.ts. A Console asks for this attach with ?tty=control; an Agent that
// does not know the parameter attaches the ordinary way and never sends the frame.
var controlMsg = []byte(`{"type":"control"}`)

// controlFirstSizeWait bounds the wait for the Console's first resize. The first screen is
// captured at that size, so it is not reflowed right after it was drawn.
const controlFirstSizeWait = 2 * time.Second

// pongMsg is the heartbeat reply. A text frame so the client's onmessage can tell it
// apart from binary PTY output and consume it without writing to the terminal grid.
var pongMsg = []byte(`{"type":"pong"}`)

// writeReplay sends the recorded history, announced by a {"type":"replay","bytes":N}
// text frame. The history is raw pane output and still holds the terminal queries
// (DA, DSR, color queries, …) the pane program once sent. Their askers are gone, but
// xterm.js answers them anyway, and the answer would reach the live PTY as typed input:
// tmux keeps only the reply it asked for itself and hands any other to the pane, where
// a shell prints "0;276;0c" (#3337). The marker tells the Console which bytes are
// replay, so it can parse them without answering. WIRE CONTRACT with
// console/src/terminal/term.ts; a Console that does not know the marker ignores it.
func writeReplay(write func(mt int, data []byte) error, history []byte) error {
	marker, _ := json.Marshal(struct {
		Type  string `json:"type"`
		Bytes int    `json:"bytes"`
	}{"replay", len(history)})
	if err := write(websocket.TextMessage, marker); err != nil {
		return err
	}
	return write(websocket.BinaryMessage, history)
}

// ptyCloseSessionStopped is the close-frame reason for "this session is not running"
// — the one thing that distinguishes an ended session from a dropped connection on
// the client, which cannot see the HTTP status of an upgrade. WIRE CONTRACT with the
// Console (console/src/terminal/term.ts) and relayed verbatim by the Control Plane
// proxy (control-plane/proxy.go relay); changing the string here changes it there.
const ptyCloseSessionStopped = "session stopped"

// ptyClosePTYClosed is the close-frame reason when the attached PTY ended while the session
// (if any) is still running: a plain shell that exited, or a tmux client that detached.
// WIRE CONTRACT with term.ts, like ptyCloseSessionStopped; an old Console ignores it.
const ptyClosePTYClosed = "pty closed"

// ptyEndReason names why a live attachment's PTY reached EOF. A named session whose tmux
// session is gone was halted (the pane must say so and offer Resume); anything else merely
// ended. Checked after EOF, so a halt that killed the tmux server is already visible here.
func ptyEndReason(name string) string {
	if name != "" && !tmuxx.HasSession(session.TmuxName(name)) {
		return ptyCloseSessionStopped
	}
	return ptyClosePTYClosed
}

// handlePTY bridges a browser terminal to a PTY. With ?session=<name> it
// attaches the matching tmux session; otherwise it opens a login shell
// (used for `claude /login` and ad-hoc commands).
func handlePTY(w http.ResponseWriter, r *http.Request) {
	// Named `name` because `session` would shadow the internal/session package.
	name := r.URL.Query().Get("session")

	var cmd *exec.Cmd
	if name != "" {
		if !session.ValidName(name) {
			http.Error(w, "invalid session name", http.StatusBadRequest)
			return
		}
		// Connect-only: attach to a RUNNING session, never start a stopped one. Merely
		// opening a session's chat/terminal (or a stale "alive" right after a Workspace
		// Start) used to auto-relaunch it via ensureSessionTmux; resuming is now explicit
		// (POST /sessions/{name}/start, driven by 再開して続ける / the terminal toggle).
		if !tmuxx.HasSession(session.TmuxName(name)) {
			// A finished session remains viewable without resuming it. This is a
			// finite, read-only replay; no PTY process is created.
			//
			// A stopped session is a STATE, not a transport failure, so we ACCEPT the
			// upgrade and close cleanly — even with nothing to replay. Refusing the
			// handshake (the old 409) told the browser nothing: a WebSocket exposes
			// neither the status nor the body of a failed upgrade, so an ordinary
			// stopped session was indistinguishable from a broken connection and the
			// pane rendered "[disconnected]". That is how a container restart — which
			// empties the /tmp history ring — turned every stopped session into a
			// black, seemingly broken terminal whose only way back was a chip in the
			// corner. The close REASON below is readable (CloseEvent.reason) and is
			// what the Console keys on, so keep it in sync with term.ts.
			history, hasHistory := readTerminalHistory(name)
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			if hasHistory {
				_ = writeReplay(conn.WriteMessage, history)
			}
			_ = conn.WriteMessage(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseNormalClosure, ptyCloseSessionStopped))
			return
		}
		if r.URL.Query().Get("tty") == "control" {
			attachControl(w, r, name, controlWriteWait)
			return
		}
		// If the last pane exits after HasSession, -N keeps attach-session from
		// starting a tmux server and running its startup config.
		cmd = tmuxx.Cmd("-N", "attach-session", "-t", session.ExactTarget(session.TmuxName(name)))
	} else {
		cmd = exec.Command(envOr("AGENT_SHELL", "bash"), "-l")
	}
	// Overlay the current toolchain selection so a no-session shell also reflects a
	// Console change without a Stop→Start (sessions get it via toolchainShellPrefix).
	cmd.Env = applyToolchainEnv(append(os.Environ(), "TERM=xterm-256color"))

	ptmx, err := pty.Start(cmd)
	if err != nil {
		http.Error(w, "pty start failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = ptmx.Close() }()

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		// upgrader already wrote the error. Reap the freshly started child here —
		// closing the pty alone doesn't wait on it, so it would linger as a zombie.
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return
	}
	defer conn.Close()

	// Repaint the bounded scrollback before live PTY bytes. tmux attach redraws
	// only its current screen; without this prelude a browser reload would erase
	// everything above that screen even though the session kept running.
	if name != "" {
		if history, ok := readTerminalHistory(name); ok {
			if err := writeReplay(conn.WriteMessage, history); err != nil {
				return
			}
		}
	}

	// The PTY-output goroutine and the ping responder below both write to conn, so
	// guard every write — gorilla forbids concurrent WriteMessage on one connection.
	var writeMu sync.Mutex
	writeMsg := func(mt int, data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteMessage(mt, data)
	}

	// ptyDone is set when the attach client's PTY has ended (its session was stopped, or switched
	// to another route). Input read from the socket after that belongs to a dead attachment and is
	// dropped, never replayed to the session that replaced it.
	var ptyDone atomic.Bool
	writeInput := func(b []byte) bool {
		return gatedInput(name, &ptyDone, func() { _, _ = ptmx.Write(b) }, b)
	}

	// A tmux attach client's own device queries are dropped before the Console can answer
	// them too late (tmuxx.AttachQueryFilter). A plain shell keeps them: its programs ask xterm.js.
	var queries *tmuxx.AttachQueryFilter
	if name != "" {
		queries = tmuxx.NewAttachQueryFilter()
	}
	relay := func(b []byte) error {
		if len(b) == 0 {
			return nil
		}
		return writeMsg(websocket.BinaryMessage, b)
	}

	// PTY -> WS (binary). Closing ptmx on command exit ends this goroutine.
	go func() {
		defer ptyDone.Store(true)
		buf := make([]byte, 32*1024)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				out := buf[:n]
				if queries != nil {
					out = queries.Filter(out)
				}
				if werr := relay(out); werr != nil {
					return
				}
			}
			if err != nil {
				if queries != nil && relay(queries.Flush()) != nil {
					return
				}
				if err != io.EOF {
					log.Printf("pty read: %v", err)
				}
				writeMsg(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, ptyEndReason(name)))
				return
			}
		}
	}()

	// WS -> PTY (text control frames).
loop:
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		switch mt {
		case websocket.TextMessage:
			var m ctrlMsg
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			switch m.Type {
			case "input":
				if !writeInput([]byte(m.Data)) {
					break loop
				}
			case "resize":
				_ = pty.Setsize(ptmx, &pty.Winsize{Rows: m.Rows, Cols: m.Cols})
			case "ping":
				// App-level heartbeat: echo a pong so the client can tell this socket is
				// alive end-to-end (the CP proxy relays data frames but swallows protocol
				// ping/pong). A missed pong is how the client detects a dead connection.
				_ = writeMsg(websocket.TextMessage, pongMsg)
			}
		case websocket.BinaryMessage:
			if !writeInput(data) { // tolerate raw-byte clients too
				break loop
			}
		}
	}

	// Client gone: stop the PTY-backed process (tmux attach detaches; shell exits).
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
}

// gatedInput runs write, which types b into the terminal, under the session's lifecycle gate, like
// every other input path (ADR 0115 decision 11.1, ADR 0128 decision 10): while a switch or a move
// holds the gate the bytes wait here, and a closed session takes none. A plain shell (name "") has
// no gate. false means the socket should be closed.
func gatedInput(name string, done *atomic.Bool, write func(), b []byte) bool {
	if name == "" {
		write()
		return true
	}
	// A key press into a session is a person's act. Recorded before the lifecycle gate is
	// taken, so the wait for a retire's gate never holds a lease; a no-op while the mark has
	// not moved since this session's last recorded act.
	if !sessionx.NotePersonActInput(name, b) {
		return true // could not be ordered against a retire in time: the bytes are dropped, the socket stays
	}
	defer sessionx.HoldTyping(name)() // a reset's command is alone in the box until its Enter
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	lease, err := lifegate.Enter(ctx, name)
	if err != nil {
		return ctx.Err() == nil // refused (moved, held): drop the bytes, keep the socket
	}
	defer lease.Release()
	if done.Load() {
		return false
	}
	sessionx.NoteTerminalInput(name, b)
	sessionx.NotePersonKeys(name, b)
	write()
	sessionx.NotePersonKeys(name, b)
	sessionx.NoteMemberTyped(name, b)
	return true
}

// controlConn is the browser side of a control-mode attach.
type controlConn struct {
	mu        sync.Mutex // gorilla forbids concurrent writes on one connection
	conn      *websocket.Conn
	writeWait time.Duration // bounds one write
}

// controlWriteWait bounds one write to the browser. Without it a peer that reads nothing holds the
// relay, and the heartbeat's answer behind it, until the kernel gives the connection up.
// A test passes attachControl a shorter bound instead of changing this: the goroutines of an
// attach can outlive the test that started them, so a variable would be a data race.
const controlWriteWait = 15 * time.Second

func (c *controlConn) write(mt int, b []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(c.writeWait))
	return c.conn.WriteMessage(mt, b)
}

func (c *controlConn) Output(b []byte) error { return c.write(websocket.BinaryMessage, b) }

func (c *controlConn) Size(cols, rows uint16) error {
	b, _ := json.Marshal(struct {
		Type string `json:"type"`
		Cols uint16 `json:"cols"`
		Rows uint16 `json:"rows"`
	}{"size", cols, rows})
	return c.write(websocket.TextMessage, b)
}

func (c *controlConn) Pane(gen int) error {
	b, _ := json.Marshal(struct {
		Type string `json:"type"`
		N    int    `json:"n"`
	}{"pane", gen})
	return c.write(websocket.TextMessage, b)
}

// attachControl bridges the browser to a running session through a tmux control-mode client
// (tmuxx.ControlClient), so the browser's terminal holds the scrollback and the selection.
func attachControl(w http.ResponseWriter, r *http.Request, name string, writeWait time.Duration) {
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	conn := &controlConn{conn: ws, writeWait: writeWait}
	closeWith := func(reason string) {
		_ = conn.write(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, reason))
	}

	tn := session.TmuxName(name)
	pane := tmuxx.SessionPaneID(tn)
	if pane == "" { // ended since the caller looked
		closeWith(ptyEndReason(name))
		return
	}
	client, err := tmuxx.StartControl(session.ExactTarget(tn), pane,
		applyToolchainEnv(append(os.Environ(), "TERM=xterm-256color")), conn)
	if err != nil {
		log.Printf("terminal %s: tmux control client: %v", name, err)
		_ = conn.write(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "tmux control client failed"))
		return
	}
	client.SetHistory(func(pane string) []byte { return paneHistory(name, pane) },
		func() []byte { return finalHistory(name) })
	if conn.write(websocket.TextMessage, controlMsg) != nil {
		client.Close()
		_ = client.Run()
		return
	}

	// done is set when the tmux client has ended: input read after that belongs to a dead
	// attachment and is dropped, never replayed to the session that replaced it.
	var done atomic.Bool
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		err := client.Run()
		done.Store(true)
		if err != nil {
			// The Console reconnects after an abnormal end, and only then.
			log.Printf("terminal %s: control relay: %v", name, err)
			_ = ws.Close()
			return
		}
		closeWith(ptyEndReason(name))
	}()

	var begun sync.Once
	begin := func(cols, rows uint16) (first bool) {
		begun.Do(func() {
			first = true
			_ = client.Begin(cols, rows)
		})
		return first
	}
	noSize := time.AfterFunc(controlFirstSizeWait, func() { begin(0, 0) })
	defer noSize.Stop()

	for open := true; open; {
		mt, data, err := ws.ReadMessage()
		if err != nil {
			break
		}
		if mt != websocket.TextMessage {
			continue
		}
		var m ctrlMsg
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		b := []byte(m.Data)
		if m.B64 != "" {
			if b, err = base64.StdEncoding.DecodeString(m.B64); err != nil {
				continue
			}
		}
		switch m.Type {
		case "input":
			open = gatedInput(name, &done, func() { _ = client.Input(m.Pane, b) }, b)
		case "paste":
			open = gatedInput(name, &done, func() { _ = client.Paste(m.Pane, b) }, b)
		case "resize":
			if m.Cols > 0 && m.Rows > 0 && !begin(m.Cols, m.Rows) {
				_ = client.Resize(m.Cols, m.Rows)
			}
		case "ack":
			client.Ack(m.N)
		case "colors":
			_ = client.Colors(m.FG, m.BG)
		case "ping":
			_ = conn.write(websocket.TextMessage, pongMsg)
		}
	}
	_ = ws.Close() // first: it frees a write that Run waits for
	client.Close()
	<-ended
}

// paneHistory returns the session's recorded output if it is that of pane: only the pane the session
// started with is recorded, and another client may have split the window.
func paneHistory(name, pane string) []byte {
	if !tmuxx.PaneRecorded(pane) {
		return nil
	}
	if history, ok := readTerminalHistory(name); ok {
		return history
	}
	return []byte{} // recorded, nothing written yet
}

// finalHistoryWait bounds the wait for the recorder after the session has ended.
const finalHistoryWait = time.Second

// finalHistory returns the recorded output of a session that has just ended. The recorder is a
// process of its own and holds a lock on its file until it has written everything.
func finalHistory(name string) []byte {
	path := terminalHistoryPath(name)
	for end := time.Now().Add(finalHistoryWait); time.Now().Before(end) && !terminalHistoryReleased(path); {
		time.Sleep(10 * time.Millisecond)
	}
	history, _ := readTerminalHistory(name)
	return history
}
