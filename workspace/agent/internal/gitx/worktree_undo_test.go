package gitx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A worktree a create takes back goes with its branch, unless somebody used either meanwhile.
func TestUndoNewWorktreeKeepsWhatSomebodyMade(t *testing.T) {
	for _, c := range []struct {
		name       string
		meanwhile  func(t *testing.T, w NewWorktree)
		copy, kept bool // what is left: the working copy, the branch
	}{
		{"untouched", func(*testing.T, NewWorktree) {}, false, false},
		{"a link to the scratch disk", func(t *testing.T, w NewWorktree) {
			if err := os.Symlink(t.TempDir(), filepath.Join(w.Dir, "build")); err != nil {
				t.Fatal(err)
			}
		}, false, false},
		{"a commit in it", func(t *testing.T, w NewWorktree) {
			mustGit(t, w.Dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "mine")
		}, true, true},
		{"another branch", func(t *testing.T, w NewWorktree) { mustGit(t, w.Dir, "switch", "--quiet", "-c", "other") }, true, true},
		{"an untracked file", func(t *testing.T, w NewWorktree) { writeUndo(t, w.Dir, "notes") }, true, true},
		{"an ignored file", func(t *testing.T, w NewWorktree) { writeUndo(t, w.Dir, "build") }, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			repo := filepath.Join(root, "app")
			mustGit(t, root, "init", "--quiet", "-b", "main", repo)
			if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("build\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			mustGit(t, repo, "add", ".gitignore")
			mustGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "-m", "first")
			at, err := Run(repo, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			w := NewWorktree{Parent: repo, Dir: filepath.Join(root, "app@x"), Branch: "x", MadeAt: at}
			mustGit(t, repo, "worktree", "add", "--quiet", "-b", "x", w.Dir)
			c.meanwhile(t, w)
			err = w.Undo()
			if (err != nil) != c.copy {
				t.Errorf("Undo: %v", err)
			}
			if _, err := os.Stat(w.Dir); (err == nil) != c.copy {
				t.Errorf("the working copy is there: %v, want %v", err == nil, c.copy)
			}
			if got := GitBranchExists(repo, "x"); got != c.kept {
				t.Errorf("the branch is there: %v, want %v", got, c.kept)
			}
		})
	}
}

// The branch moves between the look at the worktree and its removal: only the branch is left.
func TestUndoNewWorktreeSaysWhichBranchStays(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "app")
	mustGit(t, root, "init", "--quiet", "-b", "main", repo)
	mustGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "first")
	at, _ := Run(repo, "rev-parse", "HEAD")
	w := NewWorktree{Parent: repo, Dir: filepath.Join(root, "app@x"), Branch: "x", MadeAt: at}
	mustGit(t, repo, "worktree", "add", "--quiet", "-b", "x", w.Dir)
	hook := filepath.Join(repo, ".git", "hooks", "reference-transaction")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n[ \"$1\" != prepared ]\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := w.Undo(); !errors.Is(err, ErrBranchStays) {
		t.Fatalf("Undo: %v, want ErrBranchStays", err)
	}
	if !GitBranchExists(repo, "x") {
		t.Fatal("the branch is gone")
	}
}

func writeUndo(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}
