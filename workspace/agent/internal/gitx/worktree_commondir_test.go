package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// linkedCommonDir is the file-only half of the repo list's rule: a worktree of a bare repository or
// of a --separate-git-dir copy is linked whatever its common directory is called, and a main copy,
// a bare repository itself and a plain folder are not. The delete uses it to refuse a worktree the
// git-dir substring rule of IsLinkedWorktree misses.
func TestLinkedCommonDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, ".gitconfig"))
	phys := func(p string) string {
		r, err := filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	app := filepath.Join(root, "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, app, "init", "-q", "-b", "main")
	gitT(t, app, "commit", "-q", "--allow-empty", "-m", "i")
	plainWT := filepath.Join(root, "app@plain")
	gitT(t, app, "worktree", "add", "-q", "-b", "temp/plain", plainWT, "main")
	bare := filepath.Join(root, "store", "app.git")
	gitT(t, root, "clone", "-q", "--bare", app, bare)
	bareWT := filepath.Join(root, "app@bare")
	gitT(t, bare, "worktree", "add", "-q", "-b", "temp/bare", bareWT, "main")
	sep := filepath.Join(root, "sep")
	sepGit := filepath.Join(root, "gitdirs", "sep.git")
	if err := os.MkdirAll(sep, 0o755); err != nil || os.MkdirAll(filepath.Dir(sepGit), 0o755) != nil {
		t.Fatal("mkdir")
	}
	gitT(t, sep, "init", "-q", "-b", "main", "--separate-git-dir", sepGit)
	gitT(t, sep, "commit", "-q", "--allow-empty", "-m", "i")
	sepWT := filepath.Join(root, "sep@wt")
	gitT(t, sep, "worktree", "add", "-q", "-b", "temp/sep", sepWT, "main")

	for _, tc := range []struct {
		name, dir, common string
	}{
		{"main copy's worktree", plainWT, phys(filepath.Join(app, ".git"))},
		{"bare repository's worktree", bareWT, phys(bare)},
		{"separate git dir's worktree", sepWT, phys(sepGit)},
		{"main copy", app, ""},
		{"separate git dir's main copy", sep, ""},
		{"bare repository", bare, ""},
		{"plain folder", root, ""},
	} {
		got, linked := linkedCommonDir(tc.dir)
		if linked != (tc.common != "") || got != tc.common {
			t.Errorf("%s: linkedCommonDir = %q, %v, want %q", tc.name, got, linked, tc.common)
		}
	}
	// What the substring rule misses is exactly what the delete refuses.
	if IsLinkedWorktree(bareWT) || IsLinkedWorktree(sepWT) || !IsLinkedWorktree(plainWT) {
		t.Error("IsLinkedWorktree changed: it must stay the git-dir substring rule")
	}
}
