package gitx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// heldWorktree adds a worktree of a fresh repository the way a create does, and holds its owner.
func heldWorktree(t *testing.T) (repo string, w NewWorktree) {
	t.Helper()
	root := t.TempDir()
	repo = filepath.Join(root, "app")
	initUndoRepo(t, repo, "first")
	w = NewWorktree{Parent: repo, Dir: filepath.Join(root, "app@x"), Branch: "x"}
	mustGit(t, repo, "worktree", "add", "--quiet", "-b", "x", w.Dir)
	w.owner = holdWorktreeOwner(w.Dir)
	if w.owner == nil {
		t.Fatal("the owner of a new worktree is not held")
	}
	t.Cleanup(w.Close)
	at, err := w.Head()
	if err != nil {
		t.Fatal(err)
	}
	w.MadeAt = at
	return repo, w
}

func initUndoRepo(t *testing.T, repo, subject string) {
	t.Helper()
	mustGit(t, filepath.Dir(repo), "init", "--quiet", "-b", "main", repo)
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("build\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repo, "add", ".gitignore")
	mustGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "-m", subject)
}

func moveUndo(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func readUndoLink(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A worktree whose repository was moved since it was added is taken back through the repository
// that owns it, wherever that is now, and only while it holds nobody's work.
func TestUndoNewWorktreeOfAMovedRepository(t *testing.T) {
	for _, c := range []struct {
		name      string
		meanwhile func(t *testing.T, repo, moved string, w NewWorktree)
		copy      bool // the working copy is left
	}{
		{"moved", func(*testing.T, string, string, NewWorktree) {}, false},
		{"another repository in its place", func(t *testing.T, repo, _ string, _ NewWorktree) {
			initUndoRepo(t, repo, "another")
		}, false},
		{"a link in its place", func(t *testing.T, repo, _ string, _ NewWorktree) {
			other := filepath.Join(t.TempDir(), "other")
			initUndoRepo(t, other, "another")
			if err := os.Symlink(other, repo); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"repaired by hand", func(t *testing.T, _, moved string, _ NewWorktree) {
			mustGit(t, moved, "worktree", "repair")
		}, false},
		{"an untracked file", func(t *testing.T, _, _ string, w NewWorktree) { writeUndo(t, w.Dir, "notes") }, true},
		{"an ignored file", func(t *testing.T, _, _ string, w NewWorktree) { writeUndo(t, w.Dir, "build") }, true},
		{"a commit on its branch", func(t *testing.T, _, moved string, w NewWorktree) {
			tree, err := Run(moved, "rev-parse", "HEAD^{tree}")
			if err != nil {
				t.Fatal(err)
			}
			next, err := Run(moved, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit-tree", "-p", w.MadeAt, "-m", "mine", tree)
			if err != nil {
				t.Fatal(err)
			}
			mustGit(t, moved, "update-ref", "refs/heads/x", next)
		}, true},
		// git itself turns this one down, after the link was pointed at the moved entry.
		{"locked", func(t *testing.T, _, moved string, w NewWorktree) {
			mustGit(t, moved, "worktree", "lock", w.Dir)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, w := heldWorktree(t)
			moved := repo + ".moved"
			sibling := w.Dir + "2"
			mustGit(t, repo, "worktree", "add", "--quiet", "-b", "y", sibling)
			moveUndo(t, repo, moved)
			c.meanwhile(t, repo, moved, w)
			if at, err := w.Head(); !c.copy && (err != nil || at != w.MadeAt) {
				t.Errorf("Head = %q, %v, want %q", at, err, w.MadeAt)
			}
			link, siblingLink := readUndoLink(t, w.Dir), readUndoLink(t, sibling)

			err := w.Undo()
			if (err != nil) != c.copy {
				t.Errorf("Undo: %v", err)
			}
			if _, err := os.Stat(w.Dir); (err == nil) != c.copy {
				t.Errorf("the working copy is there: %v, want %v", err == nil, c.copy)
			}
			if _, err := os.Stat(filepath.Join(moved, ".git", "worktrees", "app@x")); (err == nil) != c.copy {
				t.Errorf("the repository's entry is there: %v, want %v", err == nil, c.copy)
			}
			if c.copy && readUndoLink(t, w.Dir) != link {
				t.Errorf("a copy that stays was linked elsewhere: %q, was %q", readUndoLink(t, w.Dir), link)
			}
			if got := readUndoLink(t, sibling); got != siblingLink {
				t.Errorf("another worktree of the repository was relinked: %q, was %q", got, siblingLink)
			}
			if !GitBranchExists(moved, "x") {
				t.Error("the branch is gone")
			}
		})
	}
}

// What is at the repository's path or looks like it is not it: only the entry that was held counts.
func TestUndoNewWorktreeKeepsOneWhoseRepositoryIsGone(t *testing.T) {
	for _, c := range []struct {
		name string
		away func(t *testing.T, repo string)
	}{
		{"deleted", func(*testing.T, string) {}},
		{"copied away and deleted", func(t *testing.T, repo string) {
			if err := os.CopyFS(repo+".copy", os.DirFS(repo)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, w := heldWorktree(t)
			c.away(t, repo)
			if err := os.RemoveAll(repo); err != nil {
				t.Fatal(err)
			}
			link := readUndoLink(t, w.Dir)
			if err := w.Undo(); !errors.Is(err, errOwnerGone) {
				t.Errorf("Undo = %v, want errOwnerGone", err)
			}
			if got := readUndoLink(t, w.Dir); got != link {
				t.Errorf("the link is %q, was %q", got, link)
			}
		})
	}
}

// Another worktree put at the same path since is not the one that was made, even with its own
// repository moved away too.
func TestUndoNewWorktreeKeepsAnotherWorktreeAtItsPath(t *testing.T) {
	repo, w := heldWorktree(t)
	w.MadeAt = "" // only whose worktree it is may decide
	// Not `git worktree remove`: the entry stays, as it does when a folder is deleted by hand.
	if err := os.RemoveAll(w.Dir); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(repo), "other")
	initUndoRepo(t, other, "another")
	mustGit(t, other, "worktree", "add", "--quiet", "-b", "x", w.Dir)
	if err := w.Undo(); err == nil {
		t.Error("another repository's worktree was taken back")
	}
	moveUndo(t, other, other+".moved")
	if err := w.Undo(); err == nil {
		t.Error("another repository's worktree was taken back once that repository was moved")
	}
	if _, err := os.Stat(filepath.Join(w.Dir, ".gitignore")); err != nil {
		t.Errorf("the other worktree lost its files: %v", err)
	}
}

// The parent can be a worktree itself: with it moved, the repository that owns the new one is where
// it was, and its path is no way to it.
func TestUndoNewWorktreeMadeFromAMovedWorktree(t *testing.T) {
	repo, w := heldWorktree(t)
	parent := filepath.Join(filepath.Dir(repo), "app@parent")
	mustGit(t, repo, "worktree", "add", "--quiet", "-b", "p", parent)
	w.Parent = parent
	moveUndo(t, parent, parent+".moved")
	if err := w.Undo(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.Dir); !os.IsNotExist(err) {
		t.Errorf("the working copy is still there (err %v)", err)
	}
}

// git writes the link relative to the worktree under worktree.useRelativePaths.
func TestReadWorktreeLinkResolvesARelativeOne(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app@x")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: ../app/.git/worktrees/app@x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, entry, err := readWorktreeLink(dir)
	if want := filepath.Join(filepath.Dir(dir), "app/.git/worktrees/app@x"); err != nil || entry != want {
		t.Errorf("entry = %q, %v, want %q", entry, err, want)
	}
}
