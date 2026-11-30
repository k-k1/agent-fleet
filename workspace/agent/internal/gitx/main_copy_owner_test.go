package gitx

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSplitRevParse(t *testing.T) {
	const tok = "--af-split-0123"
	cases := []struct {
		name, out     string
		bare, top, cd string
		ok            bool
	}{
		{"plain", "false\n" + tok + "\n/a\n" + tok + "\n/a/.git\n" + tok + "\n", "false", "/a", "/a/.git", true},
		{"newlines in paths", "false\n" + tok + "\n/a\nb\n\n" + tok + "\n/a\nb\n/.git\n" + tok + "\n", "false", "/a\nb\n", "/a\nb\n/.git", true},
		{"bare run that died on --show-toplevel", "true\n" + tok + "\n", "true", "", "", false},
		{"empty", "", "", "", "", false},
		{"token missing", "false\n/a\n" + tok + "\n/a/.git\n" + tok + "\n", "", "", "", false},
		{"token repeated", "false\n" + tok + "\n/a\n" + tok + "\n/a/.git\n" + tok + "\n/b\n" + tok + "\n", "", "", "", false},
		{"trailing line", "false\n" + tok + "\n/a\n" + tok + "\n/a/.git\n" + tok + "\nx\n", "", "", "", false},
		{"no final line end", "false\n" + tok + "\n/a\n" + tok + "\n/a/.git\n" + tok, "", "", "", false},
		{"partial answer with a path", "false\n" + tok + "\n/a\n", "", "", "", false},
	}
	for _, c := range cases {
		bare, top, cd, ok := splitRevParse(c.out, tok)
		if bare != c.bare || top != c.top || cd != c.cd || ok != c.ok {
			t.Errorf("%s: got (%q, %q, %q, %v), want (%q, %q, %q, %v)", c.name, bare, top, cd, ok, c.bare, c.top, c.cd, c.ok)
		}
	}
}

// Confirming a parent starts one git process, whatever the answer, so its three facts come from
// one reading of the repository.
func TestOwnsCommonDirRunsGitOnce(t *testing.T) {
	gitShim(t)
	root := t.TempDir()
	app := filepath.Join(root, "app")
	mustInit(t, app, "init", "-b", "main")
	bare := filepath.Join(root, "bare.git")
	mustInit(t, bare, "init", "--bare", "-b", "main")
	for _, c := range []struct {
		name, dir, common string
		owns              bool
	}{
		{"working copy", app, filepath.Join(app, ".git"), true},
		{"bare repository", bare, bare, false},
	} {
		before := SpawnCount()
		owns, answered := ownsCommonDir(c.dir, c.common)
		if owns != c.owns || !answered {
			t.Errorf("%s: owns=%v answered=%v, want owns=%v answered=true", c.name, owns, answered, c.owns)
		}
		if n := SpawnCount() - before; n != 1 {
			t.Errorf("%s: %d git processes, want 1", c.name, n)
		}
	}
}

func mustInit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, args...)
}

// The main copy's metadata changes while the parent is being confirmed: app's common dir is
// first another repository's (so git reads its top level as app), and its own after commondir
// is removed (so git reads core.worktree and the top level is elsewhere). No single state of the
// repository makes app the owner, and answers mixed from the two would.
func TestLinkedWorktreeMainIgnoresMetadataChangingDuringTheCheck(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, ".gitconfig"))
	app := filepath.Join(root, "repos", "app")
	other := filepath.Join(root, "repos", "other")
	elsewhere := filepath.Join(root, "elsewhere")
	for _, d := range []string{app, other} {
		mustInit(t, d, "init", "-b", "main")
		mustGit(t, d, "commit", "--allow-empty", "-m", "first")
	}
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(root, "repos", "app@wt")
	mustGit(t, app, "worktree", "add", "-b", "temp/wt", wt)
	if got, linked := LinkedWorktreeMain(wt, nil); !linked || got != app {
		t.Fatalf("control: LinkedWorktreeMain = %q, %v, want %q", got, linked, app)
	}

	commondir := filepath.Join(app, ".git", "commondir")
	mustGit(t, app, "config", "core.worktree", elsewhere)
	if err := os.WriteFile(commondir, []byte(filepath.Join(other, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Before the run that reads the common dir, commondir goes away (a shim of the real git).
	real := realGit(t)
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *--git-common-dir*) rm -f %q;; esac\nexec %q \"$@\"\n", commondir, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got, linked := LinkedWorktreeMain(wt, nil); !linked || got != "" {
		t.Errorf("LinkedWorktreeMain = %q, %v, want a worktree with no parent", got, linked)
	}
	if _, err := os.Stat(commondir); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("the shim did not remove commondir (%v): the test proved nothing", err)
	}
}

func realGit(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	return p
}
