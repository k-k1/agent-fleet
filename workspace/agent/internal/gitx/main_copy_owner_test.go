package gitx

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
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
	realGit(t)
	count := gitShim(t)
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
		before := count()
		owns, answered := ownsCommonDir(c.dir, c.common)
		if owns != c.owns || !answered {
			t.Errorf("%s: owns=%v answered=%v, want owns=%v answered=true", c.name, owns, answered, c.owns)
		}
		if n := count() - before; n != 1 {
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
	real := realGit(t)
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
	// Before the git run that reads the common dir, commondir goes away (a shim of the real git).
	// The paths travel through the environment so no path is ever parsed as shell text.
	t.Setenv("AF_TEST_REAL_GIT", real)
	t.Setenv("AF_TEST_COMMONDIR", commondir)
	shimGit(t, "for a in \"$@\"; do [ \"$a\" = --git-common-dir ] && rm -f \"$AF_TEST_COMMONDIR\"; done\nexec \"$AF_TEST_REAL_GIT\" \"$@\"\n")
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

// shimGit puts a `git` with the given sh body first on PATH.
func shimGit(t *testing.T, body string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// "true" on stdout is an answer only when git itself ended the run the way it ends it for a bare
// repository (exit 128). A run killed right after printing it, or cut off by the timeout, is no
// answer: the caller must not remember "no parent" for a git that was merely interrupted.
func TestOwnsCommonDirBareAnswerNeedsGitsOwnExit(t *testing.T) {
	real := realGit(t)
	root := t.TempDir()
	app := filepath.Join(root, "app")
	mustInit(t, app, "init", "-b", "main")
	common := filepath.Join(app, ".git")
	t.Setenv("AF_TEST_REAL_GIT", real)
	// Print what a bare repository's run prints before it dies, then die the given way.
	body := func(tail string) string {
		return "tok=\nwhile [ $# -gt 0 ]; do [ \"$1\" = --is-bare-repository ] && tok=$2; shift; done\nprintf 'true\\n%s\\n' \"$tok\"\n" + tail + "\n"
	}
	for _, c := range []struct {
		name, tail string
		answered   bool
	}{
		{"exit 128, as git dies for a bare repository", "exit 128", true},
		{"killed by a signal", "kill -KILL $$", false},
		{"another exit code", "exit 1", false},
		{"clean exit", "exit 0", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			shimGit(t, body(c.tail))
			owns, answered := ownsCommonDir(app, common)
			if owns || answered != c.answered {
				t.Errorf("owns=%v answered=%v, want owns=false answered=%v", owns, answered, c.answered)
			}
		})
	}
}

// The bare branch takes git's own short shape only: "true" plus one token line. A wrapper that
// printed all three records and then exited 128 is not a bare repository's run.
func TestOwnsCommonDirBareAnswerNeedsTheShortShape(t *testing.T) {
	real := realGit(t)
	root := t.TempDir()
	app := filepath.Join(root, "app")
	mustInit(t, app, "init", "-b", "main")
	common := filepath.Join(app, ".git")
	t.Setenv("AF_TEST_REAL_GIT", real)
	shimGit(t, "tok=\nwhile [ $# -gt 0 ]; do [ \"$1\" = --is-bare-repository ] && tok=$2; shift; done\n"+
		"printf 'true\\n%s\\n/x\\n%s\\n/y\\n%s\\n' \"$tok\" \"$tok\" \"$tok\"\nexit 128\n")
	owns, answered := ownsCommonDir(app, common)
	if owns || answered {
		t.Errorf("owns=%v answered=%v, want owns=false answered=false", owns, answered)
	}
}

// Git reads commondir twice inside its one process: once to check the repository format (and
// then reads the named repository's config), again once the working tree is decided. A FIFO as
// that other repository's config holds git between the two reads while one edit is made, so the
// run reports app's top level from the first state and app's own common dir from the second.
// Neither state alone makes app the owner; the check must see the edit and give no
// answer. Without the before/after comparison both cases answer owns=true.
func TestOwnsCommonDirRefusesCommondirChangedBetweenGitsOwnReads(t *testing.T) {
	realGit(t)
	t.Run("commondir removed", func(t *testing.T) {
		_, app, other, elsewhere := commondirRaceRepos(t)
		mustGit(t, app, "config", "core.worktree", elsewhere)
		commondir := filepath.Join(app, ".git", "commondir")
		writeFile(t, commondir, filepath.Join(other, ".git")+"\n")
		raceCommondir(t, app, other, func() error { return os.Remove(commondir) })
	})
	// commondir's text never changes; the symlink it names moves from the other repository to
	// app's own git directory, whose config.worktree puts the top level elsewhere.
	t.Run("link named by commondir swapped", func(t *testing.T) {
		root, app, other, elsewhere := commondirRaceRepos(t)
		link := filepath.Join(root, "link")
		if err := os.Symlink(filepath.Join(other, ".git"), link); err != nil {
			t.Fatal(err)
		}
		mustGit(t, app, "config", "extensions.worktreeConfig", "true")
		mustGit(t, app, "config", "--worktree", "core.worktree", elsewhere)
		writeFile(t, filepath.Join(app, ".git", "commondir"), link+"\n")
		raceCommondir(t, app, other, func() error {
			next := link + ".next"
			if err := os.Symlink(filepath.Join(app, ".git"), next); err != nil {
				return err
			}
			return os.Rename(next, link)
		})
	})
}

// commondirRaceRepos makes two repositories, app and other, and an empty folder, isolated from
// the user's git config.
func commondirRaceRepos(t *testing.T) (root, app, other, elsewhere string) {
	t.Helper()
	// Physical, so ownsCommonDir's final comparison of real paths cannot be what refuses.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, ".gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	app = filepath.Join(root, "app")
	other = filepath.Join(root, "other")
	elsewhere = filepath.Join(root, "elsewhere")
	for _, d := range []string{app, other} {
		mustInit(t, d, "init", "-b", "main")
	}
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, app, other, elsewhere
}

// raceCommondir replaces other's config with a FIFO, runs ownsCommonDir(app, app/.git), and
// makes edit once git has opened that config, then hands git the config text. It fails the
// test unless the edit landed inside the run, git read the whole config, and git finished on
// its own rather than by the timeout, and expects no answer.
func raceCommondir(t *testing.T, app, other string, edit func() error) {
	t.Helper()
	otherConfig := filepath.Join(other, ".git", "config")
	text, err := os.ReadFile(otherConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(otherConfig); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(otherConfig, 0o644); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	synced := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(mainCopyTimeout)
		for time.Now().Before(deadline) {
			fd, err := syscall.Open(otherConfig, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				time.Sleep(time.Millisecond) // ENXIO: no reader yet
				continue
			}
			editErr := edit()
			n, werr := syscall.Write(fd, text)
			_ = syscall.Close(fd)
			switch {
			case editErr != nil:
				synced <- fmt.Errorf("edit: %w", editErr)
			case werr != nil || n != len(text):
				synced <- fmt.Errorf("wrote %d of %d config bytes: %v", n, len(text), werr)
			default:
				synced <- nil
			}
			return
		}
		synced <- errors.New("git never opened the other repository's config")
	}()
	var gitOut []byte
	var gitErr error
	runs := 0
	revParseSeen = func(out []byte, err error) { gitOut, gitErr, runs = out, err, runs+1 }
	t.Cleanup(func() { revParseSeen = nil })
	start := time.Now()
	owns, answered := ownsCommonDir(app, filepath.Join(app, ".git"))
	elapsed := time.Since(start)
	if err := <-synced; err != nil {
		t.Fatalf("the race did not happen (%v): the test proved nothing", err)
	}
	if elapsed >= mainCopyTimeout {
		t.Fatalf("git ran into the timeout (%v): the test proved nothing", elapsed)
	}
	// git itself must have answered cleanly with the mix, so the refusal is the snapshot's.
	var lines []string
	for _, l := range strings.Split(strings.TrimSuffix(string(gitOut), "\n"), "\n") {
		if !strings.HasPrefix(l, "--af-split-") {
			lines = append(lines, l)
		}
	}
	want := []string{"false", app, filepath.Join(app, ".git")}
	if runs != 1 || gitErr != nil || !slices.Equal(lines, want) {
		t.Fatalf("git run %d time(s), err=%v, answered %q; want one clean run answering %q: the test proved nothing",
			runs, gitErr, lines, want)
	}
	if owns || answered {
		t.Errorf("owns=%v answered=%v, want owns=false answered=false", owns, answered)
	}
}

// A commondir this side cannot follow, though git can, would hide a swap of the path it names
// from the before/after comparison: such a copy gets no answer, and git is not run. git reads
// commondir whole, dropping only trailing line ends (so a path padded past the read limit still
// names a repository), and resolves it as a C string (so a NUL byte ends the path).
func TestOwnsCommonDirRefusesCommondirItCannotFollow(t *testing.T) {
	realGit(t)
	for _, c := range []struct {
		name, tail string
	}{
		{"longer than the read limit", strings.Repeat("\n", smallFileMax)},
		{"NUL byte after the path", "\x00\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, app, other, _ := commondirRaceRepos(t)
			link := filepath.Join(root, "link")
			if err := os.Symlink(filepath.Join(other, ".git"), link); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(app, ".git", "commondir"), link+c.tail)
			got, err := exec.Command("git", "-C", app, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
			if err != nil || strings.TrimSpace(string(got)) != filepath.Join(other, ".git") {
				t.Fatalf("control: git reads commondir as %q (%v), want other's git dir", got, err)
			}
			runs := 0
			revParseSeen = func([]byte, error) { runs++ }
			t.Cleanup(func() { revParseSeen = nil })
			owns, answered := ownsCommonDir(app, filepath.Join(app, ".git"))
			if owns || answered || runs != 0 {
				t.Errorf("owns=%v answered=%v git runs=%d, want owns=false answered=false and no git run", owns, answered, runs)
			}
		})
	}
}
