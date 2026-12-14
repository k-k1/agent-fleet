package gitx

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/rmtree"
)

// deleteTimer records how long each step of one working-copy delete took, and logs one line
// when the delete ends. It exists because the delete used to hold a process-wide gate for all of
// it, and which step was slow decides what is worth moving out of the gate (#4833). One line per
// delete is cheap enough to leave on.
type deleteTimer struct {
	dir   string
	start time.Time
	steps []string
}

func newDeleteTimer(dir string) *deleteTimer { return &deleteTimer{dir: dir, start: time.Now()} }

// deleteStepHook, when set, is called as each step of a delete starts (and at "pre-gate" and
// "git-remove", see fireDeleteHook). Tests use it to hold a delete at a chosen point and to see
// two deletes there at once; production never sets it.
var deleteStepHook atomic.Pointer[func(step, dir string)]

// SetDeleteStepHook installs fn (nil removes it) and returns a function that puts back the hook
// that was installed before, so nested or overlapping tests do not clear one another's.
func SetDeleteStepHook(fn func(step, dir string)) (restore func()) {
	var p *func(step, dir string)
	if fn != nil {
		p = &fn
	}
	prev := deleteStepHook.Swap(p)
	return func() { deleteStepHook.CompareAndSwap(p, prev) }
}

func fireDeleteHook(step, dir string) {
	if h := deleteStepHook.Load(); h != nil {
		(*h)(step, dir)
	}
}

func (t *deleteTimer) step(name string, fn func()) {
	fireDeleteHook(name, t.dir)
	s := time.Now()
	fn()
	t.steps = append(t.steps, fmt.Sprintf("%s=%s", name, time.Since(s).Round(time.Millisecond)))
}

func (t *deleteTimer) stepOK(name string, fn func() bool) (ok bool) {
	t.step(name, func() { ok = fn() })
	return ok
}

func (t *deleteTimer) stepErr(name string, fn func() error) (err error) {
	t.step(name, func() { err = fn() })
	return err
}

func (t *deleteTimer) log() {
	log.Printf("delete working copy %s: total=%s %s", t.dir, time.Since(t.start).Round(time.Millisecond), strings.Join(t.steps, " "))
}

// parentRegistry orders `git worktree remove` against `git worktree prune` on one base clone.
// Removes of different worktrees run side by side (measured: three removes on one base clone took
// about as long as one, and git left no entry behind); prune takes the write side because it
// deletes the registry entry of any worktree whose folder is gone, and a remove still in flight
// has deleted its folder but not yet its entry.
var parentRegistry sync.Map // base clone path -> *sync.RWMutex

func parentLock(parent string) *sync.RWMutex {
	l, _ := parentRegistry.LoadOrStore(markKey(parent), &sync.RWMutex{})
	return l.(*sync.RWMutex)
}

// removeAttempts bounds the runs of `git worktree remove` for one delete; see diedOnASibling.
const removeAttempts = 4

// removeWorktree drops a linked worktree from disk and from its base clone's registry.
func removeWorktree(parent, dir string) (out string, err error) {
	l := parentLock(parent)
	l.RLock()
	fireDeleteHook("git-remove", dir)
	before := readRemoveTarget(parent, dir)
	sibling := false
	for attempt := 1; ; attempt++ {
		// C locale: diedOnASibling matches git's diagnostic whole, which a translation would change.
		cmd := Cmd(parent, "worktree", "remove", "--force", dir)
		cmd.Env = append(cmd.Env, "LC_ALL=C")
		var b []byte
		b, err = cmd.CombinedOutput()
		out = strings.TrimSpace(string(b))
		sibling = err != nil && diedOnASibling(before, out)
		if !sibling || attempt == removeAttempts {
			break
		}
		log.Printf("delete working copy %s: git died reading another worktree being removed, running it again: %s", dir, out)
		fireDeleteHook("git-remove-retry", dir)
		time.Sleep(time.Duration(attempt) * 20 * time.Millisecond)
		// The pause leaves room for dir to be replaced by hand: the rerun is only for the
		// worktree this delete decided on, and otherwise the first failure is answered. Nothing
		// slow runs between this check and git.
		if !before.sameAs(readRemoveTarget(parent, dir)) {
			break
		}
	}
	l.RUnlock()
	// A failure that is git's listing dying removed nothing, so it never goes to the fallback below,
	// whose match on the text could hit a path, and dir may have been replaced meanwhile.
	if err != nil && !sibling && strings.Contains(out, "ermission denied") && !worktreeLocked(parent, dir) {
		// git cannot unlink inside a directory the owner cannot write to (Go's module cache),
		// and its refusal leaves the folder behind. The dirty check was settled before this
		// call. A locked worktree is excluded by asking git, not by the message: the lock
		// reason is free text and can contain anything, and a lock must keep standing.
		if rerr := rmtree.RemoveAll(dir); rerr == nil {
			err = nil
		}
	}
	if err != nil {
		return out, err
	}
	pruneWorktrees(parent)
	return "", nil
}

// removeTarget is what a remove of a linked worktree reads before git runs: the base clone's
// registry as git spells it (the parent's .git/worktrees, or worktrees in a repository with no
// working copy of its own), the worktree's own entry there, the other entries' ids, and the
// identity of the gitfile and of the entry, so a rerun never meets a different worktree at dir.
// The own entry is the one that resolves to the git directory the gitfile names, as git's own
// validation compares them: an entry may be a link, and the gitfile may name the link or its
// target. own is "" when no entry does; git then refuses the remove, and nothing is rerun.
type removeTarget struct {
	registry, own  string
	siblings       map[string]bool
	gitfile, entry os.FileInfo
}

func readRemoveTarget(parent, dir string) removeTarget {
	t := removeTarget{registry: filepath.Join(parent, "worktrees"), siblings: map[string]bool{}}
	if fi, err := os.Stat(filepath.Join(parent, ".git")); err == nil && fi.IsDir() {
		t.registry = filepath.Join(parent, ".git", "worktrees")
	}
	gitDir, ok := gitfileDir(dir)
	if !ok {
		return t
	}
	entries, _ := os.ReadDir(t.registry)
	for _, e := range entries {
		if real, err := filepath.EvalSymlinks(filepath.Join(t.registry, e.Name())); err == nil && real == gitDir && t.own == "" {
			t.own = e.Name()
			continue
		}
		t.siblings[e.Name()] = true
	}
	if t.own == "" {
		return t
	}
	t.gitfile, _ = os.Lstat(filepath.Join(dir, ".git"))
	t.entry, _ = os.Stat(filepath.Join(t.registry, t.own))
	return t
}

// sameAs reports whether now finds the very gitfile and registry entry t found. The modification
// time is compared too because a file deleted and created again can get its inode back (measured
// on tmpfs).
func (t removeTarget) sameAs(now removeTarget) bool {
	same := func(a, b os.FileInfo) bool {
		return a != nil && b != nil && os.SameFile(a, b) && a.ModTime().Equal(b.ModTime())
	}
	return t.own != "" && t.own == now.own && same(t.gitfile, now.gitfile) && same(t.entry, now.entry)
}

// The ways git dies when a registry entry it is listing is deleted under it, in the C locale: its
// commondir gone before the read, the entry gone while its path resolves, or the entry, a link,
// unlinked between git's lstat and readlink of it. (?s): a registry path may hold a line break,
// which git prints as it is.
var siblingVanishedRe = regexp.MustCompile(`(?s)^fatal: (?:failed to read (.+)/commondir|Invalid path '(.+)'|Invalid symlink '(.+)'): No such file or directory$`)

// diedOnASibling reports whether a failed `git worktree remove` died while it listed the base
// clone's worktrees because another worktree's registry entry was being deleted under it. git
// reads every entry before it removes anything, and a concurrent remove deleting an entry
// between git's existence check and its read of the entry's commondir, or between that read and
// resolving it, makes git die with one of siblingVanishedRe's diagnostics (measured on git 2.47:
// two removes in 360 when six run side by side). They come from that listing alone, so nothing is
// removed yet and a rerun is safe. The whole output must be one such diagnostic, naming an entry
// that was a sibling before git ran (its last path component, which also holds when the registry
// or the entry is a link) and whose commondir is gone now: a refusal, a free-text lock reason or
// an unreadable entry (EACCES) is answered at once, as before.
func diedOnASibling(t removeTarget, out string) bool {
	m := siblingVanishedRe.FindStringSubmatch(out)
	if m == nil || t.own == "" {
		return false
	}
	id := filepath.Base(m[1] + m[2] + m[3])
	if !t.siblings[id] {
		return false
	}
	_, err := os.Lstat(filepath.Join(t.registry, id, "commondir"))
	return errors.Is(err, fs.ErrNotExist)
}

// pruneWorktrees runs `git worktree prune` once no remove is in flight on parent.
func pruneWorktrees(parent string) {
	l := parentLock(parent)
	l.Lock()
	defer l.Unlock()
	fireDeleteHook("prune", parent)
	_ = Cmd(parent, "worktree", "prune").Run()
}

// worktreeLocked reports whether git lists the worktree at dir as locked. When it cannot be
// read, the answer is true: the caller then leaves the removal to git's own refusal. The list is
// read with -z, so a path with a non-ASCII or special character arrives raw instead of in git's
// quoted form, which would never match dir.
func worktreeLocked(parent, dir string) bool {
	out, err := Cmd(parent, "worktree", "list", "--porcelain", "-z").Output()
	if err != nil {
		return true
	}
	want := markKey(dir)
	inEntry := false
	for _, field := range strings.Split(string(out), "\x00") {
		switch {
		case strings.HasPrefix(field, "worktree "):
			p := strings.TrimPrefix(field, "worktree ")
			inEntry = p == dir || markKey(p) == want
		case inEntry && (field == "locked" || strings.HasPrefix(field, "locked ")):
			return true
		}
	}
	return false
}
