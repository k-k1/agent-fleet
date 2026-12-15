package gitx

import (
	"os"
	"path/filepath"
	"testing"
)

// A worktree a create takes back goes, unless somebody used it meanwhile. The branch always stays.
func TestUndoNewWorktreeKeepsWhatSomebodyMade(t *testing.T) {
	for _, c := range []struct {
		name      string
		meanwhile func(t *testing.T, w NewWorktree)
		copy      bool // the working copy is left
	}{
		{"untouched", func(*testing.T, NewWorktree) {}, false},
		{"a link to the scratch disk", func(t *testing.T, w NewWorktree) {
			if err := os.Symlink(t.TempDir(), filepath.Join(w.Dir, "build")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a commit in it", func(t *testing.T, w NewWorktree) {
			mustGit(t, w.Dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "mine")
		}, true},
		{"another branch", func(t *testing.T, w NewWorktree) { mustGit(t, w.Dir, "switch", "--quiet", "-c", "other") }, true},
		{"an untracked file", func(t *testing.T, w NewWorktree) { writeUndo(t, w.Dir, "notes") }, true},
		{"an ignored file", func(t *testing.T, w NewWorktree) { writeUndo(t, w.Dir, "build") }, true},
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
			if !GitBranchExists(repo, "x") {
				t.Error("the branch is gone")
			}
		})
	}
}

func writeUndo(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}
