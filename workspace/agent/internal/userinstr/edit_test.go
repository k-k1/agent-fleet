package userinstr

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// A broken or empty journal, or broken switches, are kept and refuse the save.
func TestEditKeepsWhatItCannotUnderstand(t *testing.T) {
	for name, path := range map[string]func() string{"switches": prefsPath, "journal": pendingPath} {
		for _, content := range []string{"", `{"text":"cut off`, "null", `{"x":`} {
			t.Run(name+" "+content, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				if err := writeFile(path(), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				was, now := "", "new\n"
				if err := Edit(Changes{Text: &TextChange{Was: &was, Now: &now}}); !errors.Is(err, ErrUnreadable) {
					t.Fatalf("want ErrUnreadable, got %v", err)
				}
				b, err := os.ReadFile(path())
				if err != nil || string(b) != content {
					t.Fatalf("the file was not kept: %q %v", b, err)
				}
			})
		}
	}
	t.Run("journal {}", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		if err := writeFile(pendingPath(), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Recover(); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("want ErrUnreadable, got %v", err)
		}
		if _, err := os.Stat(pendingPath()); err != nil {
			t.Fatal(err)
		}
	})
}

// A save that stopped between its two files, and a value written since: the later one stands and
// the unfinished save is kept aside.
func TestRecoverDoesNotUndoALaterWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Edit(change("", "old\n", true)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(prefsPath()+".af-tmp", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Edit(change("old\n", "unfinished\n", false)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(prefsPath() + ".af-tmp"); err != nil {
		t.Fatal(err)
	}
	// An older Agent, or a session, writes the text without knowing of the journal.
	if err := os.WriteFile(notesPath(), []byte("later\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := Load(); s.Text != "later\n" || !s.Enabled() {
		t.Fatalf("before recovery: %+v", s)
	}
	if err := Recover(); err != nil {
		t.Fatal(err)
	}
	if s := Load(); s.Text != "later\n" || !s.Enabled() {
		t.Fatalf("after recovery: %+v", s)
	}
	kept := KeptSave()
	if b, err := os.ReadFile(kept); err != nil || !strings.Contains(string(b), "unfinished") {
		t.Fatalf("the unfinished save is gone: %q %q %v", kept, b, err)
	}
}

// A save that lands while a read is under way is not mixed into it.
func TestLoadIsOneState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Edit(change("", "old\n", true)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	betweenReads = func() {
		betweenReads = nil
		go func() { done <- Edit(change("old\n", "new\n", false)) }()
		select {
		case err := <-done:
			done <- err
		case <-time.After(200 * time.Millisecond):
		}
	}
	s := Load()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if (s.Text == "old\n") != s.Enabled() {
		t.Fatalf("a mixed state: %q enabled=%v", s.Text, s.Enabled())
	}
}

// A file written between the comparison and the copy: the save is refused, not reported as done.
func TestEditThatFindsTheFileWrittenIsAConflict(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Edit(change("", "old\n", true)); err != nil {
		t.Fatal(err)
	}
	afterCommit = func() {
		afterCommit = nil
		if err := os.WriteFile(notesPath(), []byte("from a session\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Edit(change("old\n", "mine\n", false)); !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if s := Load(); s.Text != "from a session\n" || !s.Enabled() {
		t.Fatalf("state: %+v", s)
	}
	if _, err := os.Stat(pendingPath()); !os.IsNotExist(err) {
		t.Fatalf("the refused save is still pending: %v", err)
	}
}

func TestKeptSaveNamesTheNewestOne(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setOneAside := func(text string) string {
		t.Helper()
		journal, err := json.Marshal(pendingState{Text: &text, TextWas: "not what is there"})
		if err != nil {
			t.Fatal(err)
		}
		if err := writeFile(pendingPath(), journal, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := SaveText("current\n"); err != nil {
			t.Fatal(err)
		}
		if err := Recover(); err != nil {
			t.Fatal(err)
		}
		return KeptSave()
	}
	first, second := setOneAside("first\n"), setOneAside("second\n")
	if first == second {
		t.Fatalf("both answer %q", first)
	}
	if b, err := os.ReadFile(second); err != nil || !strings.Contains(string(b), "second") {
		t.Fatalf("%q: %q %v", second, b, err)
	}
	if b, err := os.ReadFile(first); err != nil || !strings.Contains(string(b), "first") {
		t.Fatalf("the earlier one is gone: %q %v", b, err)
	}
}

// Blanks over the limit are too large, as they were, and leave the body.
func TestEditRefusesBlanksOverTheLimit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Edit(change("", "old\n", true)); err != nil {
		t.Fatal(err)
	}
	was, now := "old\n", strings.Repeat(" ", MaxBytes+1)
	if err := Edit(Changes{Text: &TextChange{Was: &was, Now: &now}}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	if got := Load().Text; got != "old\n" {
		t.Fatalf("text = %q", got)
	}
}
