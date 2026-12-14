package gitx

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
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
	own, siblings := worktreeAdminDirs(dir)
	for attempt := 1; ; attempt++ {
		out, err = Combined(parent, "worktree", "remove", "--force", dir)
		if err == nil || attempt == removeAttempts || !diedOnASibling(dir, own, siblings, out) {
			break
		}
		log.Printf("delete working copy %s: git died reading another worktree being removed, running it again: %s", dir, out)
		fireDeleteHook("git-remove-retry", dir)
		time.Sleep(time.Duration(attempt) * 20 * time.Millisecond)
	}
	l.RUnlock()
	if err != nil && strings.Contains(out, "ermission denied") && !worktreeLocked(parent, dir) {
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

// worktreeAdminDirs is the git directory dir's gitfile names (its entry in the base clone's
// registry) and the ids of the other entries in that registry, read before git runs. own is ""
// when dir has no gitfile.
func worktreeAdminDirs(dir string) (own string, siblings []string) {
	own, ok := gitfileDir(dir)
	if !ok {
		return "", nil
	}
	entries, _ := os.ReadDir(filepath.Dir(own))
	for _, e := range entries {
		if e.Name() != filepath.Base(own) {
			siblings = append(siblings, e.Name())
		}
	}
	return own, siblings
}

// diedOnASibling reports whether a failed `git worktree remove` of dir died while it listed the
// base clone's worktrees, because another worktree's registry entry was being deleted under it,
// and left dir as it was. git reads every entry before it removes anything, and a concurrent
// remove deleting an entry between git's existence check and its read of the entry's commondir
// (or between that read and resolving it) makes git die: "failed to read
// .git/worktrees/<id>/commondir" or "Invalid path '.../worktrees/<id>'". Measured on git 2.47:
// two removes in 360 when six run side by side. Running it again is safe because nothing of dir
// is gone yet, which is checked here too. The entry is matched by its id, not by the message,
// which git translates, and only while its commondir is gone or unreadable: a lock reason is free
// text that can name a sibling, and a refusal must not be run four times.
func diedOnASibling(dir, own string, siblings []string, out string) bool {
	if own == "" {
		return false
	}
	if _, err := os.Lstat(own); err != nil {
		return false
	}
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
		return false
	}
	for _, id := range siblings {
		for rest := out; ; {
			i := strings.Index(rest, "worktrees/"+id)
			if i < 0 {
				break
			}
			rest = rest[i+len("worktrees/"+id):]
			if rest == "" || strings.ContainsRune("/'\":\n\r\t ", rune(rest[0])) {
				if c, ok := readSmallRegular(filepath.Join(filepath.Dir(own), id, "commondir"), smallFileMax); !ok || len(c) == 0 {
					return true
				}
				break
			}
		}
	}
	return false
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
