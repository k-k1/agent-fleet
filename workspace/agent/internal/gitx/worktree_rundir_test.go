package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The linked-worktree rule is the repo list's (gitfile + commondir), and the place git runs in for
// a worktree is its main copy only when there is one: a bare repository or a --separate-git-dir
// copy has none, and the folder above its common directory is not a repository.
func TestWorktreeRunDirNamesTheCommonDirWhenThereIsNoMainCopy(t *testing.T) {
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

	for _, tc := range []struct{ name, dir, parent, runDir string }{
		{"main copy's worktree", plainWT, phys(app), phys(app)},
		{"bare repository", bareWT, "", phys(bare)},
		{"separate git dir", sepWT, "", phys(sepGit)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !IsLinkedWorktree(tc.dir) {
				t.Fatal("not read as a linked worktree")
			}
			if got := WorktreeParent(tc.dir); got != tc.parent {
				t.Errorf("WorktreeParent = %q, want %q", got, tc.parent)
			}
			got, ok := WorktreeRunDir(tc.dir)
			if !ok || got != tc.runDir {
				t.Errorf("WorktreeRunDir = %q, %v, want %q", got, ok, tc.runDir)
			}
		})
	}
	for _, dir := range []string{app, bare, root} {
		if IsLinkedWorktree(dir) {
			t.Errorf("%s read as a linked worktree", dir)
		}
		if got, ok := WorktreeRunDir(dir); ok {
			t.Errorf("WorktreeRunDir(%s) = %q, true, want false", dir, got)
		}
	}
}
