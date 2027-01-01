package userinstr

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func change(was, now string, enabled bool) Changes {
	return Changes{
		Text:    &TextChange{Was: &was, Now: &now},
		Enabled: &SwitchChange{Was: ptr(true), Now: &enabled},
	}
}

func ptr(b bool) *bool { return &b }

// A failure before the commit leaves the old state; one after it leaves the new state, which the
// next Recover copies into the two files. Never the text of one and the switch of the other.
func TestEditFailingPartWayLeavesOneWholeState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Edit(change("", "old\n", true)); err != nil {
		t.Fatal(err)
	}

	blocked := func(path string) func() {
		t.Helper()
		_ = os.Remove(path)
		if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		return func() { _ = os.RemoveAll(path) }
	}

	// Before the commit: the journal cannot be written.
	unblock := blocked(pendingPath() + ".af-tmp")
	if err := Edit(change("old\n", "new\n", false)); err == nil {
		t.Fatal("want an error when nothing can be committed")
	}
	unblock()
	if s := Load(); s.Text != "old\n" || !s.Enabled() {
		t.Fatalf("before the commit: %+v", s)
	}

	// After the commit: the prefs file cannot be written, the text already was.
	unblock = blocked(prefsPath() + ".af-tmp")
	if err := Edit(change("old\n", "new\n", false)); err != nil {
		t.Fatalf("a committed save is a save: %v", err)
	}
	if s := Load(); s.Text != "new\n" || s.Enabled() {
		t.Fatalf("after the commit: %+v", s)
	}
	unblock()
	if err := Recover(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pendingPath()); !os.IsNotExist(err) {
		t.Fatalf("the journal should be gone: %v", err)
	}
	if s := Load(); s.Text != "new\n" || s.Enabled() {
		t.Fatalf("after recovery: %+v", s)
	}
}

func TestEditComparesWithWhatTheSenderWasShown(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := writeFile(notesPath(), []byte("a\xff\xfeb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// JSON shows each invalid byte as U+FFFD, and the sender sends that back.
	was, now := "a\uFFFD\uFFFDb\n", "clean\n"
	if err := Edit(Changes{Text: &TextChange{Was: &was, Now: &now}}); err != nil {
		t.Fatal(err)
	}
	other := "not this\n"
	if err := Edit(Changes{Text: &TextChange{Was: &other, Now: &was}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
}

// A switch is saved without rewriting the text, which may be over the limit (a session wrote it).
func TestEditOfASwitchLeavesTheTextFileAlone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	big := strings.Repeat("x", MaxBytes+1) + "\n"
	if err := writeFile(notesPath(), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Edit(Changes{Enabled: &SwitchChange{Was: ptr(true), Now: ptr(false)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pendingPath()); !os.IsNotExist(err) {
		t.Fatalf("the save should have reached the files: %v", err)
	}
	if s := Load(); s.Text != big || s.Enabled() {
		t.Fatalf("state: %d bytes, enabled %v", len(s.Text), s.Enabled())
	}
}

// A file that cannot be read is not an empty one.
func TestEditRefusesAFileItCannotRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Join(notesPath(), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	was, now := "", "new\n"
	if err := Edit(Changes{Text: &TextChange{Was: &was, Now: &now}}); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(pendingPath()); !os.IsNotExist(err) {
		t.Fatalf("nothing may be committed: %v", err)
	}
}
