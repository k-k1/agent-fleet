package gitx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// Unfinished deletes (ADR 0101, amended for #6388). A delete takes the folder away first and
// settles its sessions after, so a meta write that fails in between, or an Agent that dies there,
// leaves a session that is stopped, not shelved, and whose folder is gone. Started again it would
// run in its fallback: home, for a session at home whose Subdir lay in the folder (Meta.CWD).
//
// Each delete therefore writes down the sessions it decided to settle before the folder goes, and
// strikes each one off once it is settled. While a session is written down and its folder is
// missing, no launch of it goes through (LaunchHeldByDelete). RetryUnfinishedDeletes settles what
// a previous process left; a person can also shelve the session by hand.
//
// Memory is what is asked; the files are what the next process starts from.

// unfinishedDelete is one deleted folder with sessions still to settle.
type unfinishedDelete struct {
	Dir string `json:"dir"`
	// Sessions maps a session still to settle to the inode of the folder when its delete was
	// decided. A folder with that inode still at Dir means the delete never took it. 0 once the
	// folder is known to be gone, because a new folder there can be given the same inode.
	Sessions map[string]uint64 `json:"sessions"`
	// stale is a file that does not say what this record does, because its last write failed.
	stale bool
}

// unfinished is keyed by the record's file, so a test's temporary state directory never answers
// for another's.
var unfinished = struct {
	mu sync.Mutex
	m  map[string]*unfinishedDelete
}{m: map[string]*unfinishedDelete{}}

func unfinishedDir() string { return filepath.Join(paths.AgentStateDir(), "unfinished-deletes") }

func unfinishedPath(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return filepath.Join(unfinishedDir(), hex.EncodeToString(sum[:16])+".json")
}

// errDeleteNotRecorded is a delete that could not write down its sessions, and removed nothing.
var errDeleteNotRecorded = errors.New("could not record the sessions of this folder, so it was left as it is")

// saveUnfinishedLocked makes path say what its record does: written durably, or removed with the
// record once no session is left. A record whose file could not follow is kept as stale, so the
// next change tries again.
func saveUnfinishedLocked(path string) error {
	r := unfinished.m[path]
	if len(r.Sessions) == 0 {
		// ENOTDIR: something else sits where the records go, so there is no file of this one either.
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			r.stale = true
			return err
		}
		delete(unfinished.m, path)
		return nil
	}
	b, err := json.Marshal(r)
	if err == nil {
		err = fstore.WriteFileAtomicChecked(path, b, 0o600, nil)
	}
	if err == nil {
		err = syncDir(filepath.Dir(path))
	}
	r.stale = err != nil
	return err
}

// saveUnfinishedOrLogLocked is saveUnfinishedLocked where nothing waits for the answer.
func saveUnfinishedOrLogLocked(path string) {
	dir := unfinished.m[path].Dir
	if err := saveUnfinishedLocked(path); err != nil {
		log.Printf("delete %s: could not update the record of its unsettled sessions: %v", dir, err)
	}
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// folderInode is the inode of what sits at dir itself (a link's own), 0 when nothing does.
func folderInode(dir string) uint64 {
	fi, err := os.Lstat(dir)
	if err != nil {
		return 0
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}

// recordDelete writes down the sessions a delete of dir is about to settle, before anything of dir
// is removed. On an error nothing is written down and the folder must stay. undo strikes off what
// this call added, for a removal that failed.
func recordDelete(dir string, settle []session.Meta) (undo func(), err error) {
	if len(settle) == 0 {
		return func() {}, nil
	}
	unfinished.mu.Lock()
	defer unfinished.mu.Unlock()
	path := unfinishedPath(dir)
	r := unfinished.m[path]
	if r == nil {
		r = &unfinishedDelete{Dir: dir, Sessions: map[string]uint64{}}
		unfinished.m[path] = r
	}
	inode := folderInode(dir)
	var added []string
	for _, m := range settle {
		// One an earlier delete of this path left keeps what that delete saw.
		if _, held := r.Sessions[m.Name]; !held {
			r.Sessions[m.Name] = inode
			added = append(added, m.Name)
		}
	}
	strike := func() {
		if unfinished.m[path] != r {
			return
		}
		for _, n := range added {
			delete(r.Sessions, n)
		}
		saveUnfinishedOrLogLocked(path)
	}
	if err := saveUnfinishedLocked(path); err != nil {
		strike()
		return nil, fmt.Errorf("%w: %w", errDeleteNotRecorded, err)
	}
	return func() {
		unfinished.mu.Lock()
		defer unfinished.mu.Unlock()
		strike()
	}, nil
}

// recordFolderGone notes that dir is known to be gone, for a removal that failed all the same.
func recordFolderGone(dir string) {
	unfinished.mu.Lock()
	defer unfinished.mu.Unlock()
	path := unfinishedPath(dir)
	r := unfinished.m[path]
	if r == nil {
		return
	}
	for n := range r.Sessions {
		r.Sessions[n] = 0
	}
	saveUnfinishedOrLogLocked(path)
}

// recordSettled strikes off the sessions in tried, less the ones named in failed, which stay (or
// come in) as sessions of a folder that is gone.
//
// onlyHeld keeps a failed session that was released meanwhile from coming back in.
func recordSettled(dir string, tried []session.Meta, failed map[string]bool, onlyHeld bool) {
	unfinished.mu.Lock()
	defer unfinished.mu.Unlock()
	path := unfinishedPath(dir)
	r := unfinished.m[path]
	if r == nil {
		if len(failed) == 0 || onlyHeld {
			return
		}
		r = &unfinishedDelete{Dir: dir, Sessions: map[string]uint64{}}
		unfinished.m[path] = r
	}
	for _, m := range tried {
		if !failed[m.Name] {
			delete(r.Sessions, m.Name)
		}
	}
	for n := range failed {
		if _, held := r.Sessions[n]; held || !onlyHeld {
			r.Sessions[n] = 0
		}
	}
	saveUnfinishedOrLogLocked(path)
}

// ReleaseFromDelete strikes the session off every unfinished delete: it went to the trash, or a
// person is taking it off the shelf, which a later retry must not undo. Call it before the write
// that brings the session back, under the lock of that write, so that a retry in flight, which asks
// again under the same lock, cannot shelve it once more.
func ReleaseFromDelete(name string) {
	releaseUnfinished(func(r *unfinishedDelete) bool {
		_, held := r.Sessions[name]
		delete(r.Sessions, name)
		return held
	})
}

// ReleaseRestoredFolder forgets the unfinished delete of dir: the folder is back from the trash, and
// its sessions with it.
func ReleaseRestoredFolder(dir string) {
	releaseUnfinished(func(r *unfinishedDelete) bool {
		if r.Dir != dir {
			return false
		}
		clear(r.Sessions)
		return true
	})
}

// strikeOff takes names off dir's record.
func strikeOff(dir string, names []string) {
	if len(names) == 0 {
		return
	}
	releaseUnfinished(func(r *unfinishedDelete) bool {
		if r.Dir != dir {
			return false
		}
		for _, n := range names {
			delete(r.Sessions, n)
		}
		return true
	})
}

// releaseUnfinished saves every record strike changed, and every one still stale.
func releaseUnfinished(strike func(*unfinishedDelete) bool) {
	unfinished.mu.Lock()
	defer unfinished.mu.Unlock()
	for path, r := range unfinished.m {
		if filepath.Dir(path) == unfinishedDir() && (strike(r) || r.stale) {
			saveUnfinishedOrLogLocked(path)
		}
	}
}

// fallsOutOf reports whether a launch of m would land outside dir because a folder m names is not
// there. A Subdir missing from a dir that is there again is not that: Meta.CWD then falls back to
// the root of the working copy, inside dir, as it does for any session.
func fallsOutOf(dir string, m session.Meta) bool {
	if !session.DirExists(m.Dir) {
		return true
	}
	return m.Subdir != "" &&
		!session.DirExists(filepath.Join(m.Dir, filepath.FromSlash(m.Subdir))) &&
		!newDirMatch(dir).has(session.Meta{Dir: m.Dir})
}

// neverTaken reports whether the folder a delete decided on, by its inode then, is still at dir. Only
// meaningful while no delete of dir is in flight.
func neverTaken(dir string, inode uint64) bool { return inode != 0 && inode == folderInode(dir) }

// LaunchHeldByDelete reports whether a launch of m, started or derived from the session src, must
// be refused because a delete that took src's folder has not settled src yet. A folder that is
// there, again or because the delete never got to it, holds nothing back, nor does one m no longer
// leads to (the retry leaves that session alone too, unsettledIn). Ask it inside the launch
// gate, after ReserveLaunch (which answers for a delete in flight) and before reading whether src
// was settled: a session is struck off only once it is, so one of the answers refuses.
func LaunchHeldByDelete(src string, m session.Meta) bool {
	deletes := map[string]uint64{}
	unfinished.mu.Lock()
	for path, r := range unfinished.m {
		if inode, ok := r.Sessions[src]; ok && filepath.Dir(path) == unfinishedDir() {
			deletes[r.Dir] = inode
		}
	}
	unfinished.mu.Unlock()
	held := false
	for dir, inode := range deletes {
		held = held || (!neverTaken(dir, inode) && newDirMatch(dir).has(m) && fallsOutOf(dir, m))
	}
	if !held {
		return false
	}
	// On the shelf it is settled, whoever put it there.
	cur, st := session.ReadMetaState(src)
	return st == session.MetaUnreadable || (st == session.MetaOK && !cur.Archived)
}

// LoadUnfinishedDeletes reads what the previous process left, in place of what memory holds. Call
// it before anything can start a session.
func LoadUnfinishedDeletes() {
	unfinished.mu.Lock()
	defer unfinished.mu.Unlock()
	root := unfinishedDir()
	for path := range unfinished.m {
		if filepath.Dir(path) == root {
			delete(unfinished.m, path)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("unfinished deletes: could not be read: %v", err)
		}
		return
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(root, e.Name())
		var r unfinishedDelete
		b, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(b, &r)
		}
		if err == nil && (r.Dir == "" || path != unfinishedPath(r.Dir)) {
			err = errors.New("it names no folder of its own")
		}
		if err != nil {
			log.Printf("unfinished deletes: %s left as it is: %v", path, err)
			continue
		}
		if r.Sessions == nil {
			r.Sessions = map[string]uint64{}
		}
		unfinished.m[path] = &r
	}
}

// RetryUnfinishedDeletes settles the sessions LoadUnfinishedDeletes found. One that still cannot be
// settled stays written down, and refused, until the next start or until a person shelves it.
func RetryUnfinishedDeletes() {
	unfinished.mu.Lock()
	var dirs []string
	for path, r := range unfinished.m {
		if filepath.Dir(path) == unfinishedDir() {
			dirs = append(dirs, r.Dir)
		}
	}
	unfinished.mu.Unlock()
	sort.Strings(dirs)
	for _, dir := range dirs {
		if err := retryUnfinishedDelete(dir); err != nil {
			log.Printf("delete %s: its sessions are still not settled: %v", dir, err)
		}
	}
}

func unfinishedSessions(dir string) map[string]uint64 {
	unfinished.mu.Lock()
	defer unfinished.mu.Unlock()
	out := map[string]uint64{}
	if r := unfinished.m[unfinishedPath(dir)]; r != nil {
		for n, inode := range r.Sessions {
			out[n] = inode
		}
	}
	return out
}

// retryUnfinishedDelete is the end of a delete run again: with dir marked as being deleted, so that
// no restore puts the folder back, and no lock lands, while its sessions are shelved.
func retryUnfinishedDelete(dir string) error {
	var end func()
	why := ""
	withDeletionGate(func() {
		if UnderDeletion(dir) {
			why = "it is being deleted again"
			return
		}
		// What needs no settling is struck off without the mark, which a launch into a folder that
		// is there would refuse.
		var names, done []string
		for n, inode := range unfinishedSessions(dir) {
			if m, st := session.ReadMetaState(n); neverTaken(dir, inode) || (st != session.MetaUnreadable && !unsettledIn(dir, m, st)) {
				done = append(done, n)
			} else {
				names = append(names, n)
			}
		}
		strikeOff(dir, done)
		if len(names) == 0 {
			return
		}
		why = "a session is starting there"
		for reread := 0; reread <= MaxLaunchRereads; reread++ {
			e, out, busy := MarkAgainstLaunches(dir, "", LaunchEpoch(), names)
			if busy != "" {
				why = busy
			}
			if end = e; out != MarkReread {
				return
			}
		}
	})
	if end == nil {
		if why == "" {
			return nil
		}
		return errors.New(why)
	}
	defer end()

	live, err := tmuxx.LiveSessionNamesChecked()
	if err != nil {
		return fmt.Errorf("could not tell which sessions run: %w", err)
	}
	s := DirSessions{live: live}
	var tried, settle []session.Meta
	var errs error
	failed := map[string]bool{}
	keep := func(name, why string) {
		failed[name] = true
		errs = errors.Join(errs, fmt.Errorf("session %s %s", name, why))
	}
	for name := range unfinishedSessions(dir) {
		m, st := session.ReadMetaState(name)
		tried = append(tried, session.Meta{Name: name})
		switch {
		case st == session.MetaUnreadable:
			keep(name, "could not be read")
		case !unsettledIn(dir, m, st):
		case m.Locked:
			keep(name, "is locked")
		case s.alive(m):
			keep(name, "is running")
		default:
			settle = append(settle, m)
		}
	}
	// Asked again right before each session is shelved or trashed: a person may have taken it off
	// the shelf, or out of the trash, since the read above.
	belongs := func(m session.Meta) bool {
		_, held := unfinishedSessions(dir)[m.Name]
		return held && unsettledIn(dir, m, session.MetaOK)
	}
	settleErr := settleSessions(settle, belongs, failed)
	recordSettled(dir, tried, failed, true)
	return errors.Join(errs, settleErr)
}

// unsettledIn reports whether m, as just read with st, still has to be settled for the delete of
// dir: it is not on the shelf, lives in dir, and would start outside it.
func unsettledIn(dir string, m session.Meta, st session.MetaState) bool {
	return st == session.MetaOK && !m.Archived && newDirMatch(dir).has(m) && fallsOutOf(dir, m)
}
