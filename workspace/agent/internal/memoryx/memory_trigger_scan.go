package memoryx

// The trigger's change detection for the claude root (#5752).
//
// The trigger asks "what is the newest memory mtime?" once a minute. On the claude root every
// answer used to cost a directory listing per project directory, and a long-lived home holds
// hundreds of them (704 of 791 untouched for 30+ days) of which a handful have a memory/
// directory at all. On the shared mount each listing is a round trip, so the poll was a
// ~1,100-1,400 GETATTR burst per minute. The poll now lists projects/ only when that
// directory's own mtime moves (a project directory appeared or went away) and otherwise walks
// just the memory/ directories it already knows.
//
// What this gives up: a memory/ directory created inside an already-listed project directory
// does not move projects/'s mtime, so the trigger notices it at the first poll after
// memoryTriggerRescanEvery has passed since the listing, instead of within a minute. Snapshots themselves always use
// memoryCollect and see everything; only the "something changed" poll is lazy.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	// memoryTriggerRescanEvery is how old a listing may get before it is redone, which bounds
	// (together with one poll interval) how long a memory/ directory that appeared inside a
	// known project directory can go unnoticed.
	memoryTriggerRescanEvery = 10 * time.Minute
	// memoryTriggerTrustAge is how old projects/'s mtime must be, at listing time, for the
	// listing to be trusted until the mtime moves. A change within the same timestamp tick as
	// the listing would leave the mtime unchanged (git's "racy" timestamp); a younger mtime, or
	// one in the future from clock skew, just means listing again next time.
	memoryTriggerTrustAge = 2 * time.Second
)

// memoryScopedListing is the memory/ directories found under one root, and what they were
// derived from.
type memoryScopedListing struct {
	rootMTime time.Time
	listedAt  time.Time
	trusted   bool
	memDirs   []string
}

var memoryTriggerListings = struct {
	sync.Mutex
	byDir map[string]*memoryScopedListing
}{byDir: map[string]*memoryScopedListing{}}

// memoryScopedLayout reports whether r is the projects/<slug>/memory/** layout the cached
// listing understands.
func memoryScopedLayout(r memoryRoot) bool {
	return r.Scopes && len(r.Include) == 1 && r.Include[0] == memoryClaudeInclude
}

// memoryRootNewest returns the newest allowlisted mtime under r (zero = none), evaluated at
// now. It is what memoryCollect would say, except that for the claude layout it avoids
// re-listing project directories on every call (see the file comment).
func memoryRootNewest(r memoryRoot, now time.Time) time.Time {
	var files []memoryFile
	if !memoryScopedLayout(r) {
		files = memoryCollect(r)
	} else {
		for _, d := range memoryScopedDirs(r, now) {
			files = append(files, memoryCollectFrom(r, d)...)
		}
	}
	var newest time.Time
	for _, f := range files {
		if t := time.Unix(f.MTime, 0); t.After(newest) {
			newest = t
		}
	}
	return newest
}

// memoryScopedDirs returns the memory/ directories under the claude-layout root r, from the
// cache while it is still valid.
func memoryScopedDirs(r memoryRoot, now time.Time) []string {
	memoryTriggerListings.Lock()
	defer memoryTriggerListings.Unlock()
	st, err := os.Lstat(r.Dir)
	if err != nil || !st.IsDir() { // missing, or a symlink: memoryCollect does not walk it either
		delete(memoryTriggerListings.byDir, r.Dir)
		return nil
	}
	l := memoryTriggerListings.byDir[r.Dir]
	if l == nil || !l.valid(st.ModTime(), now) {
		l = memoryListScopedDirs(r, st.ModTime(), now)
		memoryTriggerListings.byDir[r.Dir] = l
	}
	return l.memDirs
}

// valid reports whether the listing may still stand for a root whose mtime is mtime, at now.
func (l *memoryScopedListing) valid(mtime, now time.Time) bool {
	age := now.Sub(l.listedAt)
	return l.trusted && l.rootMTime.Equal(mtime) && age >= 0 && age < memoryTriggerRescanEvery
}

// memoryListScopedDirs lists r.Dir once and Lstats <slug>/memory for each real directory. A
// symlinked project or memory entry is skipped, as memoryCollect skips it.
func memoryListScopedDirs(r memoryRoot, rootMTime, now time.Time) *memoryScopedListing {
	entries, err := os.ReadDir(r.Dir)
	l := &memoryScopedListing{
		rootMTime: rootMTime,
		listedAt:  now,
		trusted:   err == nil && now.Sub(rootMTime) >= memoryTriggerTrustAge,
	}
	for _, e := range entries {
		if !e.IsDir() { // IsDir is false for a symlink, which is exactly what is wanted
			continue
		}
		dir := filepath.Join(r.Dir, e.Name(), "memory")
		st, err := os.Lstat(dir)
		switch {
		case err == nil:
			// A plain file named memory also matches `*/memory/**` (the `**` takes zero segments),
			// so it is a start like a directory is. Only a symlink is not.
			if st.Mode()&os.ModeSymlink == 0 {
				l.memDirs = append(l.memDirs, dir)
			}
		case !errors.Is(err, fs.ErrNotExist):
			// A transient failure must not be remembered as "no memory/ here".
			l.trusted = false
		}
	}
	return l
}
