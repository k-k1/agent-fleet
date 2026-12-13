//go:build unix

package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A marker replaced by a named pipe with no writer must read as unreadable, not block the
// caller (the trash delete reads it under the deletion gate).
func TestWorktreeCreatorSpecialFileDoesNotBlock(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	parent := filepath.Join(home, "repos", "app")
	gitInit(t, parent)
	wt, _, err := EnsureWorktreeNew(parent, "main", "feat-a", "")
	if err != nil {
		t.Fatal(err)
	}
	p := worktreeCreatorPath(wt)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		_, st := ReadWorktreeCreatorState(wt)
		done <- st
	}()
	select {
	case st := <-done:
		if st != CreatorStateUnreadable {
			t.Fatalf("state = %q, want unreadable", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a pipe marker blocked")
	}
	tomb, ok, err := PrepareTombstone(wt, parent)
	if err != nil || !ok || tomb.Creator != "-" {
		t.Fatalf("tombstone ok=%v err=%v creator=%q", ok, err, tomb.Creator)
	}
}

func TestReadWorkingCopyIDSpecialFileDoesNotBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-fleet-working-copy-id")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() { done <- ReadWorkingCopyID(path) }()
	select {
	case id := <-done:
		if id != "" {
			t.Fatalf("working copy ID = %q, want empty", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a pipe ID blocked")
	}
}

// A marker longer than the limit is damaged: its first 4 KiB, even when they spell a real
// session name, must not be taken as the creator.
func TestWorktreeCreatorOversizedMarkerIsUnreadable(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	parent := filepath.Join(home, "repos", "app")
	gitInit(t, parent)
	wt, _, err := EnsureWorktreeNew(parent, "main", "feat-a", "")
	if err != nil {
		t.Fatal(err)
	}
	body := "sess-a" + strings.Repeat(" ", smallFileMax) + "tail\n"
	if err := os.WriteFile(worktreeCreatorPath(wt), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, st := ReadWorktreeCreatorState(wt); s != "" || st != CreatorStateUnreadable {
		t.Fatalf("oversized marker = %q,%q, want unreadable", s, st)
	}
}
