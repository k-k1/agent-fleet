package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/oscnotify"
)

func TestRecordTerminalPersistsOutput(t *testing.T) {
	t.Setenv("AF_TERMINAL_HISTORY_DIR", t.TempDir())
	want := []byte("\x1b[32mhello\x1b[0m\r\n")
	if err := recordTerminal("demo", bytes.NewReader(want), nil); err != nil {
		t.Fatal(err)
	}
	got, ok := readTerminalHistory("demo")
	if !ok || !bytes.Equal(got, want) {
		t.Fatalf("history = %q, %v; want %q, true", got, ok, want)
	}
	st, err := os.Stat(terminalHistoryPath("demo"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("history mode = %v; want 0600", st.Mode().Perm())
	}
}

func TestRecordTerminalKeepsBoundedTail(t *testing.T) {
	t.Setenv("AF_TERMINAL_HISTORY_DIR", t.TempDir())
	src := bytes.Repeat([]byte("0123456789abcdef"), int(terminalHistoryMaxBytes/(16))+32768)
	if err := recordTerminal("demo", bytes.NewReader(src), nil); err != nil {
		t.Fatal(err)
	}
	got, ok := readTerminalHistory("demo")
	if !ok {
		t.Fatal("history missing")
	}
	if int64(len(got)) != terminalHistoryMaxBytes {
		t.Fatalf("history size = %d; want %d", len(got), terminalHistoryMaxBytes)
	}
	if !bytes.Equal(got, src[len(src)-len(got):]) {
		t.Fatal("history is not the newest tail")
	}
}

func TestReadTerminalHistoryRejectsInvalidName(t *testing.T) {
	t.Setenv("AF_TERMINAL_HISTORY_DIR", t.TempDir())
	if _, ok := readTerminalHistory("../escape"); ok {
		t.Fatal("invalid session name was accepted")
	}
}

func TestCleanupTerminalHistoryHonorsRetention(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_TERMINAL_HISTORY_DIR", "")
	t.Setenv("AF_TERMINAL_HISTORY_RETENTION_DAYS", "7")
	dir := persistentTerminalHistoryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(dir, "old.ansi")
	newPath := filepath.Join(dir, "new.ansi")
	if err := os.WriteFile(oldPath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(oldPath, old, old); err != nil {
		t.Fatal(err)
	}
	cleanupTerminalHistory()
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("expired history still exists: %v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("fresh history was removed: %v", err)
	}
}

func TestCleanupTerminalHistoryDisabledDeletesPersistentStore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_TERMINAL_HISTORY_DIR", "")
	t.Setenv("AF_TERMINAL_HISTORY_RETENTION_DAYS", "0")
	dir := persistentTerminalHistoryDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "demo.ansi"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanupTerminalHistory()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("disabled persistent store still exists: %v", err)
	}
}

// The recorder is the only reader of the CLI's own bytes, so it is where OSC desktop
// notifications are found — a sequence split across reads included — while the history
// file keeps the stream byte for byte.
func TestRecordTerminalFindsNotifications(t *testing.T) {
	t.Setenv("AF_TERMINAL_HISTORY_DIR", t.TempDir())
	src := "out\x1b]9;4;1;30\x07\x1b]777;notify;Build;done\x07\x1bPtmux;\x1b\x1b]9;wrapped\x07\x1b\\"
	var got []oscnotify.Notification
	err := recordTerminal("demo", iotest.OneByteReader(strings.NewReader(src)),
		func(n oscnotify.Notification) { got = append(got, n) })
	if err != nil {
		t.Fatal(err)
	}
	want := []oscnotify.Notification{{Proto: "osc777", Title: "Build", Body: "done"}, {Proto: "osc9", Body: "wrapped"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notifications = %#v, want %#v", got, want)
	}
	if h, _ := readTerminalHistory("demo"); string(h) != src {
		t.Fatalf("history = %q, want the stream unchanged", h)
	}
}

// A notify stuck on file I/O must not hold up the read loop: the history is written in
// full and the recorder returns once its drain timeout passes.
func TestRecordTerminalDoesNotWaitForAStuckNotify(t *testing.T) {
	t.Setenv("AF_TERMINAL_HISTORY_DIR", t.TempDir())
	old := terminalNotifyDrainTimeout
	terminalNotifyDrainTimeout = 50 * time.Millisecond
	t.Cleanup(func() { terminalNotifyDrainTimeout = old })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	var src strings.Builder
	for i := 0; i < 3*terminalNotifyQueue; i++ {
		src.WriteString("\x1b]9;n" + strconv.Itoa(i) + "\x07line\r\n")
	}
	done := make(chan error, 1)
	go func() {
		done <- recordTerminal("demo", strings.NewReader(src.String()), func(oscnotify.Notification) { <-release })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("recordTerminal blocked on a stuck notify")
	}
	if h, _ := readTerminalHistory("demo"); string(h) != src.String() {
		t.Fatalf("history has %d bytes, want %d", len(h), src.Len())
	}
}

// stubHistorySync replaces the flush of a shortened history, the last step before it is published.
func stubHistorySync(t *testing.T, f func(*os.File) error) {
	t.Helper()
	old := syncTerminalHistory
	syncTerminalHistory = f
	t.Cleanup(func() { syncTerminalHistory = old })
}

func openHistoryForTest(t *testing.T, name, content string) (*os.File, string) {
	t.Helper()
	t.Setenv("AF_TERMINAL_HISTORY_DIR", t.TempDir())
	path := terminalHistoryPath(name)
	f, err := openTerminalHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	return f, path
}

// Until the shortened history is complete on disk, the old one is there in full; when it cannot be
// completed, the old one stays and keeps being recorded to.
func TestCompactTerminalHistoryFailureKeepsTheOldHistory(t *testing.T) {
	old := strings.Repeat("0123456789", 30)
	f, path := openHistoryForTest(t, "demo", old)
	defer func() { f.Close() }()
	var during string
	stubHistorySync(t, func(*os.File) error {
		b, _ := os.ReadFile(path)
		during = string(b)
		return syscall.ENOSPC
	})
	f, err := compactTerminalHistory(f, path, 100)
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("err = %v, want ENOSPC", err)
	}
	if during != old {
		t.Fatalf("history while it is being shortened = %q", during)
	}
	if _, err := f.WriteString("more"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, path); got != old+"more" {
		t.Fatalf("history after the failure = %q", got)
	}
	if _, err := os.Stat(terminalHistoryTrimPath(path)); !os.IsNotExist(err) {
		t.Fatalf("the staged file is still there: %v", err)
	}
	// What a crash leaves at the staged path must not end up in the next shortened history.
	if err := os.WriteFile(terminalHistoryTrimPath(path), bytes.Repeat([]byte("?"), 500), 0o600); err != nil {
		t.Fatal(err)
	}
	syncTerminalHistory = (*os.File).Sync
	if f, err = compactTerminalHistory(f, path, 100); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, path); got != (old + "more")[len(old)+4-100:] {
		t.Fatalf("shortened history = %q", got)
	}
}

// A trim that fails for a while must not end the recording; one that never succeeds must, or the
// history would grow without a bound.
func TestRecordTerminalSurvivesAFailedTrimButStaysBounded(t *testing.T) {
	t.Setenv("AF_TERMINAL_HISTORY_DIR", t.TempDir())
	trims := 0
	stubHistorySync(t, func(*os.File) error {
		if trims++; trims == 1 {
			return syscall.ENOSPC
		}
		return nil
	})
	src := bytes.Repeat([]byte("0123456789abcdef"), int((terminalHistoryMaxBytes+3*terminalHistorySlack)/16))
	if err := recordTerminal("demo", bytes.NewReader(src), nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := readTerminalHistory("demo"); trims < 2 || !bytes.Equal(got, src[len(src)-int(terminalHistoryMaxBytes):]) {
		t.Fatalf("after %d trims the history has %d bytes, want the newest %d", trims, len(got), terminalHistoryMaxBytes)
	}

	stubHistorySync(t, func(*os.File) error { return syscall.ENOSPC })
	src = bytes.Repeat([]byte("0123456789abcdef"), 10<<20/16)
	if err := recordTerminal("full", bytes.NewReader(src), nil); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("err = %v, want ENOSPC", err)
	}
	got, _ := readTerminalHistory("full")
	if n := int64(len(got)); n <= terminalHistoryStopBytes || n >= 8<<20 || !bytes.Equal(got, src[:n]) {
		t.Fatalf("history has %d bytes, want the start of the output, just over %d", n, terminalHistoryStopBytes)
	}
}

// Whoever waits for the recorder must not take a lock on the file a trim has just replaced for the
// recorder's end.
func TestTerminalHistoryStaysLockedAcrossTrims(t *testing.T) {
	stubHistorySync(t, func(*os.File) error { return nil })
	f, path := openHistoryForTest(t, "demo", "")
	stop, waiter := make(chan struct{}), make(chan bool, 1)
	go func() {
		for {
			select {
			case <-stop:
				waiter <- false
				return
			default:
				if terminalHistoryReleased(path) {
					waiter <- true
					return
				}
			}
		}
	}()
	for range 3000 {
		if _, err := f.WriteString(strings.Repeat("x", 150)); err != nil {
			t.Fatal(err)
		}
		var err error
		if f, err = compactTerminalHistory(f, path, 100); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if <-waiter {
		t.Fatal("the history counted as released while its recorder was running")
	}
	f.Close()
	if !terminalHistoryReleased(path) {
		t.Fatal("the history is still locked after its recorder ended")
	}
}

// A session resumed at once has a second recorder while the first one still trims: neither its
// output from before the replacement nor that from after it may go to the file that is gone.
func TestTrimKeepsTheOutputOfAnotherRecorder(t *testing.T) {
	first, path := openHistoryForTest(t, "demo", strings.Repeat("x", 300))
	second, err := openTerminalHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	stubHistorySync(t, func(*os.File) error {
		_, err := followTerminalHistory(second, path).WriteString("during ")
		return err
	})
	if first, err = compactTerminalHistory(first, path, 100); err != nil {
		t.Fatal(err)
	}
	first.Close()
	second = followTerminalHistory(second, path)
	defer second.Close()
	if _, err := second.WriteString("after"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, path); got != strings.Repeat("x", 100)+"during after" {
		t.Fatalf("history = %q", got)
	}
}

// A history deleted while it is being shortened stays deleted, and so does what a trim staged.
func TestTrimDoesNotBringADeletedHistoryBack(t *testing.T) {
	for name, remove := range map[string]func(path string){
		"with the session": func(string) { removeTerminalHistory("demo") },
		"by the janitor":   func(path string) { _ = os.Remove(path) },
	} {
		t.Run(name, func(t *testing.T) {
			f, path := openHistoryForTest(t, "demo", strings.Repeat("x", 300))
			stubHistorySync(t, func(*os.File) error { remove(path); return nil })
			f, err := compactTerminalHistory(f, path, 100)
			if err == nil {
				t.Fatal("the trim of a deleted history succeeded")
			}
			f = followTerminalHistory(f, path)
			defer f.Close()
			if ents, _ := os.ReadDir(filepath.Dir(path)); len(ents) != 0 {
				t.Fatalf("left behind: %v", ents)
			}
		})
	}
	_, path := openHistoryForTest(t, "demo", "x")
	if err := os.WriteFile(terminalHistoryTrimPath(path), []byte("left by a crash"), 0o600); err != nil {
		t.Fatal(err)
	}
	removeTerminalHistory("demo")
	if ents, _ := os.ReadDir(filepath.Dir(path)); len(ents) != 0 {
		t.Fatalf("left behind: %v", ents)
	}
}
