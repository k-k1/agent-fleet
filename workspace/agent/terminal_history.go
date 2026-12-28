package main

// Terminal history is a deliberately short-lived, workspace-local ring buffer.
// tmux feeds it independently of browser attachments, so a reload or a session
// exit does not erase the screen the operator was looking at. It is not an audit
// log: the default directory is under /tmp and disappears with the container.

import (
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// terminalHistorySlack is how far the history grows past its cap before it is trimmed, and before
// a trim that failed is tried again.
const terminalHistorySlack int64 = 256 << 10

// terminalHistoryStopBytes ends the recording when trimming keeps failing, so that the history
// stays bounded. With the slack it must stay below REPLAY_MAX_BYTES.
const terminalHistoryStopBytes int64 = 7 << 20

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

// terminalHistoryTrimPath is where a shortened history is staged. The name is fixed, so what a crash
// leaves there is reused by the next trim and deleted with the history. It ends in .ansi, so the
// janitor ages it out of the persistent directory; in the ephemeral one it goes with the container,
// as the history does. A session name has no dot: it is never another session's history.
func terminalHistoryTrimPath(path string) string {
	return strings.TrimSuffix(path, ".ansi") + ".trim.ansi"
}

func removeTerminalHistory(name string) {
	path := terminalHistoryPath(name)
	// The staged file goes first: a trim under way then fails instead of bringing the history back.
	_ = os.Remove(terminalHistoryTrimPath(path))
	_ = os.Remove(path)
}

// openTerminalHistory opens the history to append to it and takes the lock that tells finalHistory a
// recorder is still writing. The lock belongs to this descriptor. Another recorder of the session may
// still hold it, so failing to get it is no error.
func openTerminalHistory(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	return f, err
}

// followTerminalHistory returns the handle to append to: f, or a new one when another recorder of the
// session (one that is ending while the session is resumed) has replaced the file. A deleted history
// is not created again.
func followTerminalHistory(f *os.File, path string) *os.File {
	if named, err := isFileAt(f, path); err != nil || named {
		return f
	}
	next, err := openTerminalHistory(path)
	if err != nil {
		return f
	}
	_ = f.Close()
	return next
}

// isFileAt reports whether path names the file that f has open.
func isFileAt(f *os.File, path string) (bool, error) {
	open, err := f.Stat()
	if err != nil {
		return false, err
	}
	named, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	return os.SameFile(open, named), nil
}

// terminalHistoryReleased reports whether no recorder holds the history. A trim replaces the file: it
// locks the new one before the rename and lets go of the old one after it, so a lock on a file that
// path no longer names says nothing.
func terminalHistoryReleased(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true // nothing recorded
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		return false
	}
	named, err := isFileAt(f, path)
	return named || errors.Is(err, os.ErrNotExist)
}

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
	f, err := openTerminalHistory(path)
	if err != nil {
		return err
	}
	// f is swapped when the file is replaced, so close via the variable, not the original handle.
	defer func() { _ = f.Close() }()

	var osc oscnotify.Scanner
	emit := startTerminalNotifyWorker(notify)
	defer emit.close()
	buf := make([]byte, 32*1024)
	trimAt := terminalHistoryMaxBytes + terminalHistorySlack
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			f = followTerminalHistory(f, path)
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			if notify != nil {
				osc.Feed(buf[:n], emit.send)
			}
			if st, err := f.Stat(); err == nil && st.Size() > trimAt {
				trimmed, err := compactTerminalHistory(f, path, terminalHistoryMaxBytes)
				f, trimAt = trimmed, terminalHistoryMaxBytes+terminalHistorySlack
				if err != nil {
					// The history is whole, only too long: a disk that is full now may not stay so.
					if st.Size() > terminalHistoryStopBytes {
						return err
					}
					trimAt = st.Size() + terminalHistorySlack
				}
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				var err error
				f, err = compactTerminalHistory(followTerminalHistory(f, path), path, terminalHistoryMaxBytes)
				return err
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

// errTerminalHistoryBusy is a trim given up because another recorder of the session is trimming, or
// has just replaced the file.
var errTerminalHistoryBusy = errors.New("terminal history is being replaced")

// syncTerminalHistory flushes a shortened history to disk; a var only so a test can make it fail.
var syncTerminalHistory = (*os.File).Sync

// compactTerminalHistory trims the history f has open at path to its last `limit` bytes. The
// shortened copy is staged next to it and renamed over it, so a failure at any point leaves the old
// history or the new one. It returns the handle to keep appending to, never nil: f itself when
// nothing was replaced, an error included, else the new file (f is closed).
func compactTerminalHistory(f *os.File, path string, limit int64) (_ *os.File, err error) {
	st, err := f.Stat()
	if err != nil || st.Size() <= limit {
		return f, err
	}
	all, err := io.ReadAll(io.NewSectionReader(f, 0, math.MaxInt64))
	if err != nil {
		return f, err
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

	stage := terminalHistoryTrimPath(path)
	next, err := os.OpenFile(stage, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return f, err
	}
	// The lock keeps a second recorder off the staged file, and after the rename it is the one
	// finalHistory waits for.
	if syscall.Flock(int(next.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		_ = next.Close()
		return f, errTerminalHistoryBusy
	}
	if ours, err := isFileAt(next, stage); err != nil || !ours { // renamed or removed before the lock
		_ = next.Close()
		return f, errTerminalHistoryBusy
	}
	defer func() {
		if err != nil {
			_ = os.Remove(stage)
			_ = next.Close()
		}
	}()
	if err := next.Truncate(0); err != nil { // what a crash left
		return f, err
	}
	if _, err := next.Write(tail); err != nil {
		return f, err
	}
	if err := syncTerminalHistory(next); err != nil {
		return f, err
	}
	// What another recorder appended in the meantime.
	if _, err := io.Copy(next, io.NewSectionReader(f, int64(len(all)), math.MaxInt64-int64(len(all)))); err != nil {
		return f, err
	}
	if named, err := isFileAt(f, path); err != nil {
		return f, err // deleted: renaming would bring the history back
	} else if !named {
		return f, errTerminalHistoryBusy
	}
	if err := os.Rename(stage, path); err != nil {
		return f, err
	}
	_ = f.Close()
	return next, nil
}
