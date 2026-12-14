package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// twoLinkedWorktrees is a base clone with the linked worktrees app@one and app@two.
func twoLinkedWorktrees(t *testing.T) (parent, one, two string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	parent = filepath.Join(root, "app")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, parent, "init", "-q", "-b", "main")
	gitT(t, parent, "commit", "-q", "--allow-empty", "-m", "i")
	one, two = filepath.Join(root, "app@one"), filepath.Join(root, "app@two")
	gitT(t, parent, "worktree", "add", "-q", "-b", "one", one, "main")
	gitT(t, parent, "worktree", "add", "-q", "-b", "two", two, "main")
	return parent, one, two
}

// countRetries counts the reruns of `git worktree remove` and calls onRetry before each.
func countRetries(t *testing.T, onRetry func()) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	t.Cleanup(SetDeleteStepHook(func(step, _ string) {
		if step == "git-remove-retry" {
			n.Add(1)
			if onRetry != nil {
				onRetry()
			}
		}
	}))
	return &n
}

// #6260: `git worktree remove` lists every worktree of the base clone before it removes anything,
// and dies when another worktree's registry entry is deleted under it by a concurrent remove. The
// entry of app@two is left without a readable commondir, which is the state git meets mid-delete
// (it dies with "failed to read .../worktrees/app@two/commondir"); the entry is gone by the rerun,
// as it is once the other remove ends. The delete of app@one must succeed, not answer 502.
func TestRemoveWorktreeRunsGitAgainWhenASiblingVanishedUnderIt(t *testing.T) {
	parent, one, two := twoLinkedWorktrees(t)
	entry := filepath.Join(parent, ".git", "worktrees", filepath.Base(two))
	if err := os.WriteFile(filepath.Join(entry, "commondir"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	retries := countRetries(t, func() { _ = os.RemoveAll(entry) })
	if out, err := removeWorktree(parent, one); err != nil {
		t.Fatalf("remove = %v: %s", err, out)
	}
	if n := retries.Load(); n != 1 {
		t.Fatalf("git ran again %d times, want 1", n)
	}
	if _, err := os.Lstat(one); !os.IsNotExist(err) {
		t.Fatalf("app@one is still there: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(parent, ".git", "worktrees", filepath.Base(one))); !os.IsNotExist(err) {
		t.Fatalf("app@one is still registered: %v", err)
	}
}

// A sibling entry that stays broken is not waited for without end: git runs removeAttempts times
// in all, the failure is answered, and app@one is left as it was.
func TestRemoveWorktreeGivesUpOnASiblingThatStaysBroken(t *testing.T) {
	parent, one, two := twoLinkedWorktrees(t)
	if err := os.WriteFile(filepath.Join(parent, ".git", "worktrees", filepath.Base(two), "commondir"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	retries := countRetries(t, nil)
	if _, err := removeWorktree(parent, one); err == nil {
		t.Fatal("remove succeeded with a sibling git cannot read")
	}
	if n := retries.Load(); n != removeAttempts-1 {
		t.Fatalf("git ran again %d times, want %d", n, removeAttempts-1)
	}
	if _, err := os.Lstat(filepath.Join(one, ".git")); err != nil {
		t.Fatalf("app@one was touched: %v", err)
	}
}

// A refusal that has nothing to do with another worktree (git's own lock) is answered at once.
func TestRemoveWorktreeDoesNotRerunGitForItsOwnRefusal(t *testing.T) {
	parent, one, _ := twoLinkedWorktrees(t)
	gitT(t, parent, "worktree", "lock", "--reason", "see worktrees/app@two/", one)
	retries := countRetries(t, nil)
	if _, err := removeWorktree(parent, one); err == nil {
		t.Fatal("a locked worktree was removed")
	}
	if n := retries.Load(); n != 0 {
		t.Fatalf("git ran again %d times for a locked worktree", n)
	}
}

func TestDiedOnASibling(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "app@one")
	own := filepath.Join(root, "app", ".git", "worktrees", "app@one")
	for _, d := range []string{dir, own} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+own+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// "ok" is a sibling whose entry git can read: a message naming it is not this race.
	okEntry := filepath.Join(filepath.Dir(own), "ok")
	if err := os.MkdirAll(okEntry, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(okEntry, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	siblings := []string{"w1", "app@two", "ok"}
	for _, c := range []struct {
		name, out string
		want      bool
	}{
		{"commondir read", "fatal: failed to read .git/worktrees/w1/commondir: No such file or directory", true},
		{"realpath", "fatal: Invalid path '" + root + "/app/.git/worktrees/app@two': No such file or directory", true},
		{"translated", "致命的エラー: .git/worktrees/w1/commondir の読み込みに失敗しました", true},
		{"id at the end", "fatal: Invalid path .git/worktrees/w1", true},
		{"longer id", "fatal: failed to read .git/worktrees/w10/commondir: No such file or directory", false},
		{"own entry", "fatal: failed to read .git/worktrees/app@one/commondir: No such file or directory", false},
		{"no entry named", "fatal: cannot remove a locked working tree", false},
		{"readable sibling named", "fatal: cannot remove a locked working tree, lock reason: see worktrees/ok/", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := diedOnASibling(dir, own, siblings, c.out); got != c.want {
				t.Fatalf("diedOnASibling(%q) = %v, want %v", c.out, got, c.want)
			}
		})
	}
	// Something of dir already gone: git got past its listing, and a rerun is not safe.
	out := "fatal: failed to read .git/worktrees/w1/commondir: No such file or directory"
	if err := os.Remove(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	if diedOnASibling(dir, own, siblings, out) {
		t.Fatal("rerun allowed after dir's gitfile is gone")
	}
	if diedOnASibling(dir, "", siblings, out) {
		t.Fatal("rerun allowed for a copy with no gitfile")
	}
}
