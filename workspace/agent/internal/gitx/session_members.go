package gitx

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// Which sessions live in a folder. A working-copy or space delete asks it at every step (the
// running and locked guards, the names its mark records, the shell sessions it trashes, the
// tombstone's shelf list, the shelving after the move, the restore), and so do the guards and
// counts outside a delete (sessionx.LiveSessionsInDir, LockedSessionsInDir). With one rule a
// session cannot be refused by one step and missed by the next because of how its path is spelt.
//
// There are two answers, one wider than the other. SessionLivesIn is where the session's paths
// lead now, and decides what a delete settles: shelving or trashing a session whose folder is
// elsewhere would take it from a folder that stays. SessionMayRunIn adds the lexical clean of
// those paths and decides what a delete or a checkout refuses: a session started through a link
// that has been re-pointed since still runs in the folder its process entered, which the clean
// names when the link preceded `..`, and refusing for one too many is the safe side. For a session
// that runs, LiveIn adds the folder its launch recorded, which no later re-pointing hides.

// SessionLivesIn reports whether m lives in dir: its Meta.Dir, or the folder its process starts in
// (Dir joined with the stored Subdir), lies at or under dir, by its spelling or by where the kernel
// takes it. It is the comparison a launch's reservation is judged by (launchPath.under), so a
// session a delete settles is one whose launch that delete would have refused.
func SessionLivesIn(m session.Meta, dir string) bool {
	if dir == "" {
		return false
	}
	return newDirMatch(dir).has(m)
}

// SessionMayRunIn is SessionLivesIn, or a lexical clean of m's paths, resolved, lies in dir: what
// a guard refuses on.
func SessionMayRunIn(m session.Meta, dir string) bool {
	if dir == "" {
		return false
	}
	return newDirMatch(dir).mayRun(m)
}

// MayRunIn is SessionMayRunIn with dir resolved once, for a caller that tests many sessions.
func MayRunIn(dir string) func(session.Meta) bool {
	if dir == "" {
		return func(session.Meta) bool { return false }
	}
	return newDirMatch(dir).mayRun
}

// LiveIn is MayRunIn for sessions that run now. It also counts the folder m's process entered when
// it was launched (Meta.LaunchRoot), so a session started through a link stays in the folder it
// runs in after the link is re-pointed. Never ask it about a stopped session: that one enters
// whatever its Dir leads to at its next launch, and its recorded root would hold a folder it left.
func LiveIn(dir string) func(session.Meta) bool {
	if dir == "" {
		return func(session.Meta) bool { return false }
	}
	d := newDirMatch(dir)
	return func(m session.Meta) bool { return d.mayRun(m) || d.entered(m) }
}

type dirMatch struct{ raw, real, key string }

func newDirMatch(dir string) dirMatch {
	real := launchRealPath(dir)
	// A folder that is itself a link is removed as the link alone (rmtree, a rename): what lives in
	// its target stays, so only the link's own spelling is the folder here. The guards still resolve
	// it (key), and refuse while a session runs in the target, as before.
	if fi, err := os.Lstat(dir); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		real = filepath.Join(launchRealPath(filepath.Dir(filepath.Clean(dir))), filepath.Base(dir))
	}
	return dirMatch{raw: filepath.Clean(dir), real: real, key: markKey(dir)}
}

// sessionPaths is the folders m holds: its Dir, and the Subdir beneath it as stored, not Meta.CWD,
// which falls back to Dir once the Subdir is gone (reserveLaunch reserves the same two).
func sessionPaths(m session.Meta) []string {
	if m.Dir == "" {
		return nil
	}
	if m.Subdir == "" {
		return []string{m.Dir}
	}
	return []string{m.Dir, filepath.Join(m.Dir, filepath.FromSlash(m.Subdir))}
}

func (d dirMatch) has(m session.Meta) bool {
	for _, p := range sessionPaths(m) {
		if newLaunchPath(p).under(d.raw, d.real) {
			return true
		}
	}
	return false
}

// spelt reports whether m's Meta.Dir, as written, lies in dir: the rule a delete settled by before
// SessionLivesIn, kept for what appears in the folder while a delete runs. dir is the physical path
// of a working copy, while a session's Meta.Dir is spelt under ReposRoot, so with ~/repos a link
// that spelling counts too, as long as it still leads into dir: ~/repos re-pointed during the delete
// names another folder.
func (d dirMatch) spelt(m session.Meta) bool {
	if m.Dir == "" {
		return false
	}
	if underPath(m.Dir, d.raw) {
		return true
	}
	entry, ok := ResolveRepoDir(filepath.Base(d.raw))
	return ok && underPath(m.Dir, entry) && d.has(m)
}

func (d dirMatch) mayRun(m session.Meta) bool {
	if d.has(m) {
		return true
	}
	for _, p := range sessionPaths(m) {
		if underPath(markKey(p), d.key) {
			return true
		}
	}
	return false
}

// entered reports whether the folder m's process was launched in lies in dir, false when the launch
// recorded none (a shell, a row from before the field). It says where m is only while m runs.
func (d dirMatch) entered(m session.Meta) bool {
	return m.LaunchRoot != "" && d.mayRun(session.Meta{Dir: m.LaunchRoot, Subdir: m.Subdir})
}

// DirSessions is one read of the sessions in a folder, with whether each runs.
type DirSessions struct {
	// members live in the folder (SessionLivesIn); guarded may run in it (SessionMayRunIn, and
	// LiveIn for the ones that run), a superset.
	members, guarded []session.Meta
	live             map[string]bool
}

// unpublishedLaunches covers a launch whose meta write and subsequent stop both failed.
// The launch reservation is still held when the entry is recorded. A later checked
// observation releases it once the process is gone.
var unpublishedLaunches sync.Map

func NoteUnpublishedLaunch(m session.Meta) {
	unpublishedLaunches.Store(session.MetaPath(m.Name), &m)
}

// ReadDirSessions reads every session meta and tmux's running sessions once and keeps the sessions
// in dir. It fails rather than answer a short list when the sessions directory cannot be listed,
// when a meta file exists but cannot be read (it may be a session running or locked in dir), or
// when tmux cannot say what runs: a delete that took any of these for "nothing there" would remove
// a folder under a running or locked session.
func ReadDirSessions(dir string) (DirSessions, error) {
	// Snapshot before checking tmux, so a probe started before the failure cannot discard
	// a record for a process it did not yet see.
	var unpublished []*session.Meta
	unpublishedLaunches.Range(func(key, value any) bool {
		m := value.(*session.Meta)
		if key == session.MetaPath(m.Name) {
			unpublished = append(unpublished, m)
		}
		return true
	})
	metas, unreadable, err := session.ListMetasChecked()
	if err != nil {
		return DirSessions{}, fmt.Errorf("the sessions could not be listed: %w", err)
	}
	if len(unreadable) > 0 {
		sort.Strings(unreadable)
		return DirSessions{}, fmt.Errorf("the record of session(s) %s cannot be read, so whether they live here is unknown; repair or remove %s",
			strings.Join(unreadable, ", "), filepath.Join(session.MetaDir(), "<name>.json"))
	}
	live, err := tmuxx.LiveSessionNamesChecked()
	if err != nil {
		return DirSessions{}, fmt.Errorf("could not tell which sessions are running: %w", err)
	}
	d := newDirMatch(dir)
	out := DirSessions{live: live}
	for _, m := range metas {
		switch {
		case d.has(m):
			out.members = append(out.members, m)
			out.guarded = append(out.guarded, m)
		case d.mayRun(m), d.entered(m) && out.alive(m):
			out.guarded = append(out.guarded, m)
		}
	}
	for _, m := range unpublished {
		if !out.alive(*m) {
			unpublishedLaunches.CompareAndDelete(session.MetaPath(m.Name), m)
		} else if d.mayRun(*m) || d.entered(*m) {
			out.guarded = append(out.guarded, *m)
		}
	}
	return out, nil
}

func (s DirSessions) alive(m session.Meta) bool {
	return s.live[m.Name] || (m.DriverKind() == session.DriverManaged && managedAlive(m)) ||
		deps.ManagedChildRunning(m.Name)
}

// Running lists live sessions that may run in the folder and any archived
// sessions whose Managed children are still exiting.
func (s DirSessions) Running() []string { return s.RunningExcept(nil) }

// RunningExcept is Running less the sessions named in stop that live in the folder: the ones a
// delete may stop (haltNamed). One that only may run in it (a link onto a folder it uses by
// another path, say) is not passed: deleting the link would stop it and settle nothing.
func (s DirSessions) RunningExcept(stop map[string]bool) []string {
	var out []string
	for _, m := range s.runningMetas(stop) {
		out = append(out, session.Display(m))
	}
	sort.Strings(out)
	return out
}

// RunningNames is the session names (not display names) of Running, sorted: what a client matches
// against its own session list.
func (s DirSessions) RunningNames() []string { return s.RunningNamesExcept(nil) }

// RunningNamesExcept is RunningExcept as session names.
func (s DirSessions) RunningNamesExcept(stop map[string]bool) []string {
	var out []string
	for _, m := range s.runningMetas(stop) {
		out = append(out, m.Name)
	}
	sort.Strings(out)
	return out
}

// Unlisted is the names of the sessions a delete of the folder would settle (living in it, not
// archived) that listed does not hold, sorted. nil listed means the client named none, which is no
// restriction.
func (s DirSessions) Unlisted(listed map[string]bool) []string {
	if listed == nil {
		return nil
	}
	var out []string
	for _, m := range s.members {
		if !m.Archived && !listed[m.Name] {
			out = append(out, m.Name)
		}
	}
	sort.Strings(out)
	return out
}

// DeleteSession is one session a delete of the folder settles or is refused for.
type DeleteSession struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	// Settles: the delete takes it along (archive for an AI session, trash for a shell). False for one
	// that only may run here, or is archived: the delete can neither stop nor settle it.
	Settles bool `json:"settles"`
	Running bool `json:"running"`
	Locked  bool `json:"locked"`
}

// ForDelete lists those sessions, so a confirm dialog shows what the delete acts on: a client
// cannot follow a link to the folder itself.
func (s DirSessions) ForDelete() []DeleteSession {
	member := map[string]bool{}
	for _, m := range s.members {
		member[m.Name] = true
	}
	running := map[string]bool{}
	for _, m := range s.runningMetas(nil) {
		running[m.Name] = true
	}
	seen := map[string]bool{}
	out := []DeleteSession{}
	for _, m := range s.guarded {
		e := DeleteSession{
			Name:    m.Name,
			Label:   session.Display(m),
			Kind:    m.Kind,
			Settles: member[m.Name] && !m.Archived,
			Running: running[m.Name],
			Locked:  m.Locked,
		}
		if seen[m.Name] || !(e.Settles || e.Running || e.Locked) {
			continue
		}
		seen[m.Name] = true
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s DirSessions) runningMetas(stop map[string]bool) []session.Meta {
	member := map[string]bool{}
	for _, m := range s.members {
		member[m.Name] = true
	}
	var out []session.Meta
	for _, m := range s.guarded {
		if m.Archived {
			// Archive can detach a child before it exits, and an archived row
			// cannot be halted by a working-copy delete.
			if deps.ManagedChildRunning(m.Name) {
				out = append(out, m)
			}
		} else if !(stop[m.Name] && member[m.Name]) && s.alive(m) {
			out = append(out, m)
		}
	}
	return out
}

// Locked is the display names of the deletion-locked sessions that may run in the folder, running
// or not, archived included.
func (s DirSessions) Locked() []string {
	var out []string
	for _, m := range s.guarded {
		if m.Locked {
			out = append(out, session.Display(m))
		}
	}
	sort.Strings(out)
	return out
}

// Names is the names of every session that may run in the folder: what a delete's mark records,
// so a lock on any of them is refused while the delete runs.
func (s DirSessions) Names() []string {
	out := make([]string, 0, len(s.guarded))
	for _, m := range s.guarded {
		out = append(out, m.Name)
	}
	return out
}

// ToSettle is the sessions a delete of the folder settles: living in it, not running, not locked,
// not already on the shelf.
func (s DirSessions) ToSettle() []session.Meta {
	var out []session.Meta
	for _, m := range s.members {
		if s.alive(m) || m.Locked || m.Archived {
			continue
		}
		out = append(out, m)
	}
	return out
}

// haltNamed stops the sessions named in stop that live in the folder and are running, and leaves
// every other session alone: a name the client sent for a session elsewhere stops nothing. It
// fails with the display name of a session that could not be stopped.
func (s DirSessions) haltNamed(ctx context.Context, stop map[string]bool) (name string, err error) {
	for _, m := range s.members {
		if !stop[m.Name] || m.Archived || !s.alive(m) {
			continue
		}
		if err := deps.HaltSessionForRepoDelete(ctx, m); err != nil {
			return session.Display(m), err
		}
	}
	return "", nil
}

// ErrSessionLeftFolder is what a trash for a folder's sake answers for a session that no longer
// lives in the folder by the time it would be removed (a link it is spelt through was re-pointed):
// the session is left as it is, and the delete goes on.
var ErrSessionLeftFolder = errors.New("the session no longer lives in the folder being deleted")

// RemoveWithShellTrash prepares the decided shell / ssm sessions' archives before remove runs.
// Each must still belong to dir when its meta goes. On a failed remove their metas come back.
// A nonempty failed name identifies a shell whose trash preparation failed.
//
// The sessions in settle are written down before remove runs (recordDelete), and nothing is removed
// when they cannot be. settleAfterRemoval strikes them off.
func RemoveWithShellTrash(dir string, settle []session.Meta, remove func() error) (failed string, err error) {
	var shells []session.Meta
	in := newDirMatch(dir)
	for _, m := range settle {
		if m.Kind == session.KindShell || m.Kind == session.KindSSM {
			shells = append(shells, m)
		}
	}
	return deps.RemoveWithShellTrash(shells, in.has, func() error {
		undo, err := recordDelete(dir, settle)
		if err != nil {
			return err
		}
		if err := remove(); err != nil {
			// A removal can fail with the folder already gone. Its sessions then stay written down.
			if _, gone := os.Lstat(dir); errors.Is(gone, os.ErrNotExist) {
				recordFolderGone(dir)
			} else {
				undo()
			}
			return err
		}
		return nil
	})
}

// settleAfterRemoval settles the stopped sessions of dir once it has been removed or moved: AI
// sessions to the shelf, a shell / ssm one left (or come in) since the trash step to the trash.
// The sessions the delete decided before the removal (before) are taken as their meta is now and
// only while they still live in dir (a link into the folder is followed even once it dangles), so
// one re-pointed elsewhere meanwhile stays where it is. Beyond them, unless onlyDecided, a session
// whose Meta.Dir is spelt inside dir (dirMatch.spelt) is taken (one restored into the folder while the delete ran,
// say), as before: a link re-pointed into the folder after the decision is not a session anyone
// decided to settle. onlyDecided is for a delete whose client was shown the sessions (a space or
// working-copy dialog's expect): nothing it was not shown is settled. When tmux cannot be asked, the decided
// sessions are settled all the same, since the mark keeps every launch out of dir (ReserveLaunch)
// and they are still stopped; only the search for others is given up. A session that could not be
// settled stays written down as an unfinished delete's (recordSettled).
func settleAfterRemoval(dir string, before []session.Meta, onlyDecided bool) error {
	decided := map[string]bool{}
	for _, b := range before {
		decided[b.Name] = true
	}
	live, err := tmuxx.LiveSessionNamesChecked()
	var metas []session.Meta
	if err != nil {
		log.Printf("delete %s: could not tell which sessions run, so only the sessions decided before the removal are settled: %v", dir, err)
		live = map[string]bool{}
	} else {
		metas = session.ListMetas()
	}
	d := newDirMatch(dir)
	belongs := func(m session.Meta) bool {
		if decided[m.Name] {
			return d.has(m)
		}
		return !onlyDecided && d.spelt(m)
	}
	s := DirSessions{live: live}
	for _, m := range metas {
		if !decided[m.Name] && belongs(m) {
			s.members = append(s.members, m)
		}
	}
	var readErr error
	failed := map[string]bool{}
	for _, b := range before {
		switch m, st := session.ReadMetaState(b.Name); st {
		case session.MetaUnreadable:
			failed[b.Name] = true
			readErr = errors.Join(readErr, fmt.Errorf("could not read session %s", b.Name))
		case session.MetaOK:
			if belongs(m) {
				s.members = append(s.members, m)
			}
		}
	}
	settleErr := settleSessions(s.ToSettle(), belongs, failed)
	recordSettled(dir, before, failed, false)
	return errors.Join(readErr, settleErr)
}

// settleSessions shelves the AI sessions in settle and trashes the shell / ssm ones. belongs is
// asked of each again at the moment it is settled, and one it no longer holds for is left as it is.
// It adds the name of each one it could not settle to failed.
func settleSessions(settle []session.Meta, belongs func(session.Meta) bool, failed map[string]bool) error {
	var settleErr error
	for _, m := range settle {
		guard := func() error {
			if cur, st := session.ReadMetaState(m.Name); st == session.MetaOK && !belongs(cur) {
				return ErrSessionLeftFolder
			}
			return nil
		}
		if m.Kind == session.KindShell || m.Kind == session.KindSSM {
			if err := trashSession(m, belongs); err != nil && !errors.Is(err, ErrSessionLeftFolder) {
				if _, st := session.ReadMetaState(m.Name); st != session.MetaAbsent {
					failed[m.Name] = true
					settleErr = errors.Join(settleErr, fmt.Errorf("could not trash session %s: %w", m.Name, err))
				}
			}
		} else if guard() != nil {
			// Asked before as well: shelving folds the session's runtime away before it asks.
			continue
		} else if err := deps.ShelveSession(m, guard); err != nil && !errors.Is(err, ErrSessionLeftFolder) {
			failed[m.Name] = true
			settleErr = errors.Join(settleErr, fmt.Errorf("could not shelve session %s: %w", m.Name, err))
		}
	}
	return settleErr
}
