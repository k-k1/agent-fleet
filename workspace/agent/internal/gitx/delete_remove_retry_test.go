package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// twoLinkedWorktrees is a base clone with the linked worktrees app@one and app@two.
func twoLinkedWorktrees(t *testing.T) (root, parent, one, two string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root = t.TempDir()
	parent = filepath.Join(root, "app")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, parent, "init", "-q", "-b", "main")
	gitT(t, parent, "commit", "-q", "--allow-empty", "-m", "i")
	one, two = filepath.Join(root, "app@one"), filepath.Join(root, "app@two")
	gitT(t, parent, "worktree", "add", "-q", "-b", "one", one, "main")
	gitT(t, parent, "worktree", "add", "-q", "-b", "two", two, "main")
	return root, parent, one, two
}

// raceGit puts a git first on PATH whose `worktree remove` runs, the first dies times of them,
// do what a sibling's concurrent remove makes the real one do: the sibling's registry entry is
// deleted, and git dies with msg on its listing, having removed nothing. Every other run is the
// real git. It returns a counter of the `worktree remove` runs.
func raceGit(t *testing.T, siblingEntry, msg string, dies int) func() int {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	bin := t.TempDir()
	runs := filepath.Join(bin, "runs")
	script := `#!/bin/sh
if [ "$3" = worktree ] && [ "$4" = remove ]; then
	n=$(cat "$RACEGIT_RUNS" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$RACEGIT_RUNS"
	if [ $n -le $RACEGIT_DIES ]; then
		rm -rf "$RACEGIT_ENTRY"
		echo "$RACEGIT_MSG" >&2
		exit 128
	fi
fi
exec "$RACEGIT_REAL" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RACEGIT_RUNS", runs)
	t.Setenv("RACEGIT_DIES", strconv.Itoa(dies))
	t.Setenv("RACEGIT_ENTRY", siblingEntry)
	t.Setenv("RACEGIT_MSG", msg)
	t.Setenv("RACEGIT_REAL", real)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		b, _ := os.ReadFile(runs)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}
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

func assertRemoved(t *testing.T, parent, wt string) {
	t.Helper()
	if _, err := os.Lstat(wt); !os.IsNotExist(err) {
		t.Fatalf("%s is still there: %v", wt, err)
	}
	if n := LinkedWorktreeCount(parent); n != 0 {
		t.Fatalf("%d worktrees still registered", n)
	}
}

// git dies listing the base clone's worktrees when a concurrent remove deletes a sibling's registry
// entry under it; the remove of app@one is run again and succeeds instead of answering 502. All
// three of git's diagnostics are covered, and the layouts the delete accepts: a registry that is a
// link (git names the entry by its resolved path, here one with a line break in it), an own entry
// that is a link whose target the gitfile names directly, and a sibling entry that is a link.
func TestRemoveWorktreeRunsGitAgainWhenASiblingVanishedUnderIt(t *testing.T) {
	const records = "records\nbackup"
	for _, c := range []struct {
		name   string
		layout func(t *testing.T, parent, one string)
		msg    func(parent string) string
	}{
		{"commondir read", nil, func(string) string {
			return "fatal: failed to read .git/worktrees/app@two/commondir: No such file or directory"
		}},
		{"realpath through a linked registry", func(t *testing.T, parent, _ string) {
			// Under .git, so the entries' relative commondir ("../..") still reaches it.
			reg := filepath.Join(parent, ".git", "worktrees")
			if err := os.Rename(reg, filepath.Join(parent, ".git", records)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(records, reg); err != nil {
				t.Fatal(err)
			}
		}, func(parent string) string {
			return "fatal: Invalid path '" + filepath.Join(parent, ".git", records, "app@two") + "': No such file or directory"
		}},
		{"own entry a link the gitfile names the target of", func(t *testing.T, parent, one string) {
			// Two levels under .git, so its relative commondir ("../..") still reaches it.
			target := filepath.Join(parent, ".git", "records", "admin-one")
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(parent, ".git", "worktrees", "app@one"), target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../records/admin-one", filepath.Join(parent, ".git", "worktrees", "app@one")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(one, ".git"), []byte("gitdir: "+target+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, func(string) string {
			return "fatal: failed to read .git/worktrees/app@two/commondir: No such file or directory"
		}},
		{"sibling entry a link, unlinked under git's readlink", func(t *testing.T, parent, _ string) {
			target := filepath.Join(parent, ".git", "records", "admin-two")
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(parent, ".git", "worktrees", "app@two"), target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../records/admin-two", filepath.Join(parent, ".git", "worktrees", "app@two")); err != nil {
				t.Fatal(err)
			}
		}, func(parent string) string {
			return "fatal: Invalid symlink '" + filepath.Join(parent, ".git", "worktrees", "app@two") + "': No such file or directory"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, parent, one, _ := twoLinkedWorktrees(t)
			if c.layout != nil {
				c.layout(t, parent, one)
			}
			gitT(t, parent, "worktree", "list") // git still reads the layout
			runs := raceGit(t, filepath.Join(parent, ".git", "worktrees", "app@two"), c.msg(parent), 1)
			retries := countRetries(t, nil)
			if out, err := removeWorktree(parent, one); err != nil {
				t.Fatalf("remove = %v: %s", err, out)
			}
			if n, r := runs(), retries.Load(); n != 2 || r != 1 {
				t.Fatalf("git ran %d times with %d reruns, want 2 and 1", n, r)
			}
			assertRemoved(t, parent, one)
		})
	}
}

// A race that keeps recurring is not waited for without end: git runs removeAttempts times in all,
// the failure is answered, and app@one is left as it was.
func TestRemoveWorktreeGivesUpAfterRemoveAttempts(t *testing.T) {
	_, parent, one, _ := twoLinkedWorktrees(t)
	runs := raceGit(t, filepath.Join(parent, ".git", "worktrees", "app@two"),
		"fatal: failed to read .git/worktrees/app@two/commondir: No such file or directory", 100)
	if _, err := removeWorktree(parent, one); err == nil {
		t.Fatal("remove succeeded while git kept dying")
	}
	if n := runs(); n != removeAttempts {
		t.Fatalf("git ran %d times, want %d", n, removeAttempts)
	}
	if _, err := os.Lstat(filepath.Join(one, ".git")); err != nil {
		t.Fatalf("app@one was touched: %v", err)
	}
}

// dir replaced by another worktree during the pause: the rerun is not made, and the first failure
// is answered with the new worktree left as it is, also when the path in git's line reads like a
// permission failure, which would otherwise send dir to the removal fallback.
func TestRemoveWorktreeDoesNotRerunOnAReplacedWorktree(t *testing.T) {
	_, parent, one, _ := twoLinkedWorktrees(t)
	runs := raceGit(t, filepath.Join(parent, ".git", "worktrees", "app@two"),
		"fatal: Invalid path '/r/records Permission denied/app@two': No such file or directory", 1)
	countRetries(t, func() {
		gitfile := filepath.Join(one, ".git")
		body, err := os.ReadFile(gitfile)
		if err == nil {
			err = os.Remove(gitfile)
		}
		if err == nil {
			err = os.WriteFile(gitfile, body, 0o644)
		}
		if err != nil {
			t.Error(err)
		}
	})
	if _, err := removeWorktree(parent, one); err == nil {
		t.Fatal("remove succeeded on a replaced worktree")
	}
	if n := runs(); n != 1 {
		t.Fatalf("git ran %d times on a replaced worktree, want 1", n)
	}
	if _, err := os.Lstat(filepath.Join(one, ".git")); err != nil {
		t.Fatalf("the replaced worktree was touched: %v", err)
	}
}

// Refusals of real git that are not the race are answered at once, even with the sibling gone: a
// lock whose free-text reason names the sibling, and a sibling commondir git may not read.
func TestRemoveWorktreeDoesNotRerunARefusal(t *testing.T) {
	t.Run("locked, reason naming a vanished sibling", func(t *testing.T) {
		_, parent, one, _ := twoLinkedWorktrees(t)
		gitT(t, parent, "worktree", "lock", "--reason", "see worktrees/app@two/commondir: No such file or directory", one)
		if err := os.RemoveAll(filepath.Join(parent, ".git", "worktrees", "app@two")); err != nil {
			t.Fatal(err)
		}
		retries := countRetries(t, nil)
		if _, err := removeWorktree(parent, one); err == nil {
			t.Fatal("a locked worktree was removed")
		}
		if n := retries.Load(); n != 0 {
			t.Fatalf("git ran again %d times for a locked worktree", n)
		}
	})
	t.Run("unreadable sibling commondir", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a mode-000 file")
		}
		_, parent, one, _ := twoLinkedWorktrees(t)
		cd := filepath.Join(parent, ".git", "worktrees", "app@two", "commondir")
		if err := os.Chmod(cd, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(cd, 0o644) })
		retries := countRetries(t, nil)
		out, err := removeWorktree(parent, one)
		if err == nil || !strings.Contains(out, "Permission denied") {
			t.Fatalf("remove = %v %q, want git's permission failure", err, out)
		}
		if n := retries.Load(); n != 0 {
			t.Fatalf("git ran again %d times for an unreadable sibling", n)
		}
	})
}

// The worktree's own entry is the one resolving to the git directory its gitfile names, whether
// the gitfile names the entry (a link) or the link's target; it is never a sibling.
func TestReadRemoveTargetFindsItsOwnEntry(t *testing.T) {
	for _, direct := range []bool{false, true} {
		t.Run(map[bool]string{false: "gitfile names the link", true: "gitfile names the target"}[direct], func(t *testing.T) {
			root, parent, one, _ := twoLinkedWorktrees(t)
			reg := filepath.Join(parent, ".git", "worktrees")
			moved := filepath.Join(root, "admin-one")
			if err := os.Rename(filepath.Join(reg, "app@one"), moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, filepath.Join(reg, "app@one")); err != nil {
				t.Fatal(err)
			}
			if direct {
				if err := os.WriteFile(filepath.Join(one, ".git"), []byte("gitdir: "+moved+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			tg := readRemoveTarget(parent, one)
			if tg.own != "app@one" || tg.siblings["app@one"] || !tg.siblings["app@two"] || len(tg.siblings) != 1 {
				t.Fatalf("own %q siblings %v, want app@one and {app@two}", tg.own, tg.siblings)
			}
			if !tg.sameAs(readRemoveTarget(parent, one)) {
				t.Fatal("an unchanged worktree does not read as the same")
			}
		})
	}
}

func TestDiedOnASibling(t *testing.T) {
	root := t.TempDir()
	reg := filepath.Join(root, "app", ".git", "worktrees")
	// "ok" is a sibling git can still read; "gone" one whose entry was deleted.
	if err := os.MkdirAll(filepath.Join(reg, "ok"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reg, "ok", "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tg := removeTarget{registry: reg, own: "app@one", siblings: map[string]bool{"ok": true, "gone": true}}
	for _, c := range []struct {
		name, out string
		want      bool
	}{
		{"commondir read", "fatal: failed to read .git/worktrees/gone/commondir: No such file or directory", true},
		{"realpath", "fatal: Invalid path '/elsewhere/registry/gone': No such file or directory", true},
		{"readlink", "fatal: Invalid symlink '/r/.git/worktrees/gone': No such file or directory", true},
		{"realpath with a line break", "fatal: Invalid path '/elsewhere/reg\nistry/gone': No such file or directory", true},
		{"permission", "fatal: failed to read .git/worktrees/gone/commondir: Permission denied", false},
		{"readable sibling", "fatal: failed to read .git/worktrees/ok/commondir: No such file or directory", false},
		{"own entry", "fatal: Invalid path '" + reg + "/app@one': No such file or directory", false},
		{"not a sibling before git ran", "fatal: Invalid path '" + reg + "/new': No such file or directory", false},
		{"longer id", "fatal: failed to read .git/worktrees/gone2/commondir: No such file or directory", false},
		{"lock reason", "fatal: cannot remove a locked working tree, lock reason: fatal: Invalid path '/r/gone': No such file or directory\nuse 'remove -f -f' to override or unlock first", false},
		{"a second line", "fatal: failed to read .git/worktrees/gone/commondir: No such file or directory\nerror: more", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := diedOnASibling(tg, c.out); got != c.want {
				t.Fatalf("diedOnASibling(%q) = %v, want %v", c.out, got, c.want)
			}
		})
	}
	if diedOnASibling(removeTarget{registry: reg, siblings: tg.siblings}, "fatal: Invalid path '/r/gone': No such file or directory") {
		t.Fatal("rerun allowed for a copy with no gitfile")
	}
}
