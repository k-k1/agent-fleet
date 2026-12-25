package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

func startControlSession(t *testing.T, name, script string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	t.Setenv("AF_TMUX_SOCKET", "af-test-control-"+strconv.Itoa(os.Getpid()))
	t.Setenv("AF_TERMINAL_HISTORY_DIR", t.TempDir())
	if out, err := tmuxx.Cmd("new-session", "-d", "-s", session.TmuxName(name), script).CombinedOutput(); err != nil {
		t.Skipf("tmux new-session: %v %s", err, out)
	}
	t.Cleanup(func() { _ = tmuxx.Cmd("kill-server").Run() })
}

// dialControl starts a session running script and attaches to it as the Console does.
func dialControl(t *testing.T, name, script string) *websocket.Conn {
	t.Helper()
	startControlSession(t, name, script)
	srv := httptest.NewServer(http.HandlerFunc(handlePTY))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"?tty=control&session="+name, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	return conn
}

func TestHandlePTY_ControlAttach(t *testing.T) {
	const name = "af-test-control"
	conn := dialControl(t, name, `sh -c 'echo hello; read x; echo "got:$x"; read y; echo "pasted:$y"; read z'`)
	send := func(v any) {
		t.Helper()
		if err := conn.WriteJSON(v); err != nil {
			t.Fatal(err)
		}
	}
	mt, data, err := conn.ReadMessage()
	if err != nil || mt != websocket.TextMessage || string(data) != string(controlMsg) {
		t.Fatalf("first frame = %d %q %v, want the control marker", mt, data, err)
	}
	send(map[string]any{"type": "resize", "cols": 70, "rows": 20})
	send(map[string]any{"type": "ping"})

	var out string
	pong, sized := false, false
	readUntil := func(what string, ok func() bool) {
		t.Helper()
		for !ok() {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("waiting for %s: %v (output %q)", what, err, out)
			}
			if mt == websocket.BinaryMessage {
				out += string(data)
				continue
			}
			var m struct {
				Type       string
				Cols, Rows int
			}
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatalf("frame %q: %v", data, err)
			}
			pong = pong || m.Type == "pong"
			sized = sized || m.Type == "size" && m.Cols == 70 && m.Rows == 20
		}
	}
	readUntil("the first screen", func() bool { return pong && sized && strings.Contains(out, "hello") })
	send(map[string]any{"type": "input", "data": "abc\r"})
	readUntil("the typed line", func() bool { return strings.Contains(out, "got:abc") })
	send(map[string]any{"type": "paste", "b64": "eHl6DQ=="})
	readUntil("the pasted line", func() bool { return strings.Contains(out, "pasted:xyz") })

	if err := tmuxx.Cmd("kill-session", "-t", session.ExactTarget(session.TmuxName(name))).Run(); err != nil {
		t.Fatal(err)
	}
	if ce := readCloseReason(t, conn); ce.Code != websocket.CloseNormalClosure || ce.Text != ptyCloseSessionStopped {
		t.Fatalf("close = %d %q, want %d %q", ce.Code, ce.Text, websocket.CloseNormalClosure, ptyCloseSessionStopped)
	}
}

// A Console that never reports a size must still get the screen.
func TestHandlePTY_ControlAttachWithoutASize(t *testing.T) {
	conn := dialControl(t, "af-test-control-nosize", "sh -c 'echo hello; sleep 60'")
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if mt == websocket.BinaryMessage && strings.Contains(string(data), "hello") {
			return
		}
	}
}

// pipeListener hands out one unbuffered connection, so a peer that does not read blocks the writer
// at once.
type pipeListener struct{ conns chan net.Conn }

func (l pipeListener) Accept() (net.Conn, error) {
	c, ok := <-l.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (l pipeListener) Close() error   { return nil }
func (l pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

// A browser that stops reading without closing must not keep the tmux client for ever.
func TestHandlePTY_ControlAttachToAPeerThatStopsReading(t *testing.T) {
	const name = "af-test-control-stuck"
	startControlSession(t, name, "sh -c 'yes'")
	defer func(d time.Duration) { controlWriteWait = d }(controlWriteWait)
	controlWriteWait = 300 * time.Millisecond
	client, server := net.Pipe()
	defer client.Close()
	l := pipeListener{make(chan net.Conn, 1)}
	l.conns <- server
	defer close(l.conns)
	returned := make(chan struct{})
	go func() {
		_ = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { defer close(returned); handlePTY(w, r) }))
	}()
	u := &url.URL{Scheme: "ws", Host: "agent", Path: "/", RawQuery: "tty=control&session=" + name}
	conn, _, err := websocket.NewClient(client, u, nil, 1024, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.ReadMessage(); err != nil { // the control marker, then nothing more
		t.Fatal(err)
	}
	if err := conn.WriteJSON(map[string]any{"type": "resize", "cols": 80, "rows": 24}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-returned:
	case <-time.After(10 * time.Second):
		t.Fatal("the attach is still running")
	}
}

// tmux drops what it has not sent to a control client when the session ends, so the end of the
// output comes from the record: for a browser that keeps up, and for one that acknowledges nothing.
func TestHandlePTY_ControlAttachShowsTheEnd(t *testing.T) {
	for _, tc := range []struct {
		bytes, runs int
		ack         bool
	}{{0, 6, true}, {100_000, 6, true}, {3_000_000, 1, true}, {9_000_000, 1, false}} {
		for run := range tc.runs {
			t.Run(fmt.Sprintf("%d bytes, ack %v, %d", tc.bytes, tc.ack, run), func(t *testing.T) {
				const name = "af-test-control-end"
				conn := dialControl(t, name, fmt.Sprintf("sh -c 'read x; yes 0123456789012345678 | head -c %d; echo LAST-ERROR'", tc.bytes))
				if err := tmuxx.Cmd("pipe-pane", "-t", tmuxx.SessionPaneID(session.TmuxName(name)), "cat >>"+terminalHistoryPath(name)).Run(); err != nil {
					t.Fatal(err)
				}
				_ = conn.SetReadDeadline(time.Now().Add(40 * time.Second))
				_ = conn.WriteJSON(map[string]any{"type": "resize", "cols": 80, "rows": 24})
				typed := false
				var out []byte
				for {
					mt, data, err := conn.ReadMessage()
					if err != nil {
						if !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
							t.Fatal(err)
						}
						break
					}
					if mt != websocket.BinaryMessage {
						continue
					}
					out = append(out, data...)
					if tc.ack {
						_ = conn.WriteJSON(map[string]any{"type": "ack", "n": len(data)})
					}
					if !typed {
						typed = conn.WriteJSON(map[string]any{"type": "input", "data": "\r"}) == nil
					}
				}
				if end := strings.TrimSpace(string(out[max(0, len(out)-200):])); !strings.HasSuffix(end, "LAST-ERROR") {
					t.Fatalf("%d bytes end with %q", len(out), end)
				}
				if n := strings.Count(string(out), "LAST-ERROR"); n != 1 {
					t.Fatalf("the last line came %d times", n)
				}
			})
		}
	}
}

// Only the pane that is recorded may take its modes from the record.
func TestPaneHistoryIsOfTheRecordedPane(t *testing.T) {
	const name = "af-test-control-history"
	startControlSession(t, name, "sleep 60")
	tn := session.TmuxName(name)
	first := tmuxx.SessionPaneID(tn)
	if err := os.WriteFile(terminalHistoryPath(name), []byte("recorded"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := paneHistory(name, first); got != nil {
		t.Fatalf("unrecorded pane: %q", got)
	}
	if err := tmuxx.Cmd("pipe-pane", "-t", first, "cat >/dev/null").Run(); err != nil {
		t.Fatal(err)
	}
	if err := tmuxx.Cmd("split-window", "-t", first, "sleep 60").Run(); err != nil {
		t.Fatal(err)
	}
	if got := paneHistory(name, first); string(got) != "recorded" {
		t.Fatalf("recorded pane: %q", got)
	}
	if got := paneHistory(name, tmuxx.SessionPaneID(tn)); got != nil {
		t.Fatalf("other pane: %q", got)
	}
}

// Trimming must not lose that the program turned bracketed paste on, however often it happens.
func TestCompactTerminalHistoryKeepsBracketedPaste(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.ansi")
	for _, tc := range []struct {
		start string
		want  bool
	}{{"\x1b[?2004h", true}, {"\x1b[?2004h\x1b[?2004l", false}} {
		if err := os.WriteFile(path, []byte(tc.start), 0o600); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.WriteString(strings.Repeat("x", 150))
			if f, err = compactTerminalHistory(f, path, 100); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
			b, _ := os.ReadFile(path)
			if len(b) != 100 || tmuxx.BracketedPaste(b) != tc.want {
				t.Fatalf("%q: %d bytes, on %v", tc.start, len(b), !tc.want)
			}
		}
	}
}
