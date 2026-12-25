package main

// Terminal history is a deliberately short-lived, workspace-local ring buffer.
// tmux feeds it independently of browser attachments, so a reload or a session
// exit does not erase the screen the operator was looking at. It is not an audit
// log: the default directory is under /tmp and disappears with the container.

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/oscnotify"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// terminalHistoryMaxBytes caps the history. The Console ignores a replay marker above
// REPLAY_MAX_BYTES (console/src/terminal/staleReplies.ts), so raising this past it, plus
// the compaction slack in recordTerminal, means raising that too.
const terminalHistoryMaxBytes int64 = 4 << 20

func terminalHistoryDir() string {
	if v := os.Getenv("AF_TERMINAL_HISTORY_DIR"); v != "" {
		return v
	}
	if terminalHistoryRetention() > 0 {
		return filepath.Join(paths.HomeDir(), ".local", "share", "agent-fleet", "terminal-history")
	}
	return ephemeralTerminalHistoryDir()
}

func ephemeralTerminalHistoryDir() string {
	return filepath.Join(os.TempDir(), "agent-fleet-terminal-history-"+strconv.Itoa(os.Getuid()))
}

func persistentTerminalHistoryDir() string {
	return filepath.Join(paths.HomeDir(), ".local", "share", "agent-fleet", "terminal-history")
}

func terminalHistoryRetention() time.Duration {
	days, _ := strconv.Atoi(os.Getenv("AF_TERMINAL_HISTORY_RETENTION_DAYS"))
	if days <= 0 {
		return 0
	}
	return time.Duration(days) * 24 * time.Hour
}

func startTerminalHistoryJanitor() {
	cleanupTerminalHistory()
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for range t.C {
			cleanupTerminalHistory()
		}
	}()
}

func cleanupTerminalHistory() {
	retention := terminalHistoryRetention()
	dir := persistentTerminalHistoryDir()
	if retention == 0 {
		// Turning tenant persistence off is also a deletion policy. The standard
		// /tmp history is separate and remains available for this container.
		_ = os.RemoveAll(dir)
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-retention)
	for _, ent := range ents {
		if ent.IsDir() || filepath.Ext(ent.Name()) != ".ansi" {
			continue
		}
		if st, err := ent.Info(); err == nil && st.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, ent.Name()))
		}
	}
}

func terminalHistoryPath(name string) string {
	return filepath.Join(terminalHistoryDir(), name+".ansi")
}

func readTerminalHistory(name string) ([]byte, bool) {
	if !session.ValidName(name) {
		return nil, false
	}
	b, err := os.ReadFile(terminalHistoryPath(name))
	return b, err == nil && len(b) > 0
}

func removeTerminalHistory(name string) { _ = os.Remove(terminalHistoryPath(name)) }

// runRecordTerminal is the stdin sink used by tmux pipe-pane. Keeping the cap in
// this helper means tmux never owns an unbounded shell redirection.
func runRecordTerminal(args []string) {
	if len(args) != 1 || !session.ValidName(args[0]) {
		return
	}
	notifier := &sessionx.TerminalNotifier{Name: args[0]}
	_ = recordTerminal(args[0], os.Stdin, notifier.Notify)
}

// recordTerminal appends src to the session's history file and, when notify is not
// nil, hands it every OSC desktop notification found in the stream. This is the one
// place that sees the CLI's own bytes: the attach WebSocket carries tmux's redraw,
// in which tmux has already swallowed those sequences.
func recordTerminal(name string, src io.Reader, notify func(oscnotify.Notification)) error {
	dir := terminalHistoryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := terminalHistoryPath(name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	// f is swapped by compaction (which closes the old descriptor), so close via the
	// variable, not the original handle.
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()

	// finalHistory waits for this lock, so it goes on a descriptor of its own: compaction swaps f, and
	// rewrites the same file. The end of the process releases it at the latest.
	if lock, err := os.Open(path); err == nil {
		defer lock.Close()
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}

	var osc oscnotify.Scanner
	emit := startTerminalNotifyWorker(notify)
	defer emit.close()
	buf := make([]byte, 32*1024)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			if notify != nil {
				osc.Feed(buf[:n], emit.send)
			}
			if st, err := f.Stat(); err == nil && st.Size() > terminalHistoryMaxBytes+(256<<10) {
				var cerr error
				if f, cerr = compactTerminalHistory(f, path, terminalHistoryMaxBytes); cerr != nil {
					return cerr
				}
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				var cerr error
				f, cerr = compactTerminalHistory(f, path, terminalHistoryMaxBytes)
				return cerr
			}
			return rerr
		}
	}
}

// terminalNotifyQueue bounds the notifications waiting for the worker; more than this
// in flight means the worker is stuck, and further ones are dropped.
const terminalNotifyQueue = 16

// terminalNotifyWorker runs notify off the read loop. notify reads the session meta and
// writes the outbox; if that file I/O stalls, tmux's pipe to this process must keep
// draining and the history must keep being written, so the loop only ever hands off
// without waiting.
type terminalNotifyWorker struct {
	ch   chan oscnotify.Notification
	done chan struct{}
}

func startTerminalNotifyWorker(notify func(oscnotify.Notification)) *terminalNotifyWorker {
	w := &terminalNotifyWorker{ch: make(chan oscnotify.Notification, terminalNotifyQueue), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for n := range w.ch {
			if notify != nil {
				notify(n)
			}
		}
	}()
	return w
}

func (w *terminalNotifyWorker) send(n oscnotify.Notification) {
	select {
	case w.ch <- n:
	default:
	}
}

// terminalNotifyDrainTimeout bounds how long a finished stream waits for queued
// notifications: a stuck notify must not keep the process alive after its pane is gone.
var terminalNotifyDrainTimeout = 5 * time.Second

// close lets what was queued finish before returning, so the process does not exit
// with a notification it already accepted — up to terminalNotifyDrainTimeout.
func (w *terminalNotifyWorker) close() {
	close(w.ch)
	select {
	case <-w.done:
	case <-time.After(terminalNotifyDrainTimeout):
	}
}

// compactTerminalHistory trims the file to its last `limit` bytes and returns the
// handle to keep appending to: f itself when no compaction was needed, else a fresh
// descriptor (f is closed). On error the returned handle may be nil.
func compactTerminalHistory(f *os.File, path string, limit int64) (*os.File, error) {
	st, err := f.Stat()
	if err != nil || st.Size() <= limit {
		return f, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	in, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	all, err := io.ReadAll(in)
	in.Close()
	if err != nil {
		return nil, err
	}
	// A CLI turns bracketed paste on once, at its start. A record that lost that would make the next
	// attach take the mode for off.
	const pasteOn = "\x1b[?2004h"
	at := max(0, len(all)-int(limit))
	start, on := tmuxx.TrimOutput(all, at)
	if on { // room for the mark; the program may turn the mode off in those bytes
		start, on = tmuxx.TrimOutput(all, min(len(all), at+len(pasteOn)))
	}
	tail := all[start:]
	if on {
		tail = append([]byte(pasteOn), tail...)
	}
	if err := os.WriteFile(path, tail, 0o600); err != nil {
		return nil, err
	}
	// Re-open for subsequent pipe input (returned instead of overwriting *f, which
	// depended on os.File's private layout).
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
}
