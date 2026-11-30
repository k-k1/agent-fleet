package sessionx

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// spaceLaunches counts the AI creates in flight per space, keyed by workingCopyKey. The busy test
// reads published metas, and a create publishes its meta only after its process started, so
// without this two creates reaching the same idle space at once both pass the test and two agents
// end up editing the same files (#5577). The busy test and the reservation run under one lock, so
// of two creates one sees the other's reservation.
var spaceLaunches = struct {
	sync.Mutex
	inFlight map[string]*spaceLaunch
}{inFlight: map[string]*spaceLaunch{}}

// spaceLaunch is one space's creates in flight: how many, and who the earliest still held is,
// for the refusal to name.
type spaceLaunch struct {
	count int
	who   string
}

// reserveSpaceLaunch reserves the space at dir for a create of an AI session, and answers the
// release to call once that create has published its meta or given up (safe more than once).
// It first refuses, writing 409 space_busy, a space where an AI session is live (checkLive) or
// another create is in flight (checkInFlight); a create that checks neither (allow_busy) only
// reserves, so a checked create still sees it. who names this create in a refusal another create
// meets.
func reserveSpaceLaunch(w http.ResponseWriter, folder, dir string, checkLive, checkInFlight bool, who string) (func(), bool) {
	key := workingCopyKey(dir)
	spaceLaunches.Lock()
	defer spaceLaunches.Unlock()
	if checkLive {
		if m, busy := spaceBusySession(dir); busy {
			writeSpaceBusy(w, folder, m)
			return nil, false
		}
	}
	if checkInFlight {
		if cur := spaceLaunches.inFlight[key]; cur != nil {
			writeSpaceStarting(w, folder, cur.who)
			return nil, false
		}
	}
	return reserveSpaceLaunchLocked(key, who), true
}

// reserveSpaceLaunchLocked adds one create to the space at key. The caller holds spaceLaunches.
func reserveSpaceLaunchLocked(key, who string) func() {
	cur := spaceLaunches.inFlight[key]
	if cur == nil {
		cur = &spaceLaunch{who: who}
		spaceLaunches.inFlight[key] = cur
	}
	cur.count++
	var once sync.Once
	return func() {
		once.Do(func() {
			spaceLaunches.Lock()
			defer spaceLaunches.Unlock()
			if cur.count--; cur.count == 0 && spaceLaunches.inFlight[key] == cur {
				delete(spaceLaunches.inFlight, key)
			}
		})
	}
}

// spaceLaunchWho is how a create in flight is named to another create it keeps out: its title, or
// its kind while it has none. It has no session name yet (identify comes later).
func spaceLaunchWho(title, kind string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	return NormalizeKind(kind)
}

// writeSpaceStarting answers 409 space_busy for a space another create is starting an agent in.
// The same code as a running session, so a client offers the same "new space or here anyway"; the
// session field is empty because that session has no name yet.
func writeSpaceStarting(w http.ResponseWriter, folder, who string) {
	httpx.WriteJSON(w, http.StatusConflict, struct {
		Error spaceBusyError `json:"error"`
	}{spaceBusyError{
		Code: errCodeSpaceBusy,
		Message: fmt.Sprintf("a session (%s) is being started in space %q; start in a new space, "+
			"or send space.allow_busy=true to start here anyway", who, folder),
		Display: who,
	}})
}

// subdirInSpace reports whether the subdir beneath the space at dir, symlinks followed, is still
// inside that space. The busy and being-deleted tests look at the space, so a subdir that leads
// out of it (a link to another space) would run an agent where neither test looked. A path that
// cannot be resolved is not inside.
func subdirInSpace(dir, subdir string) bool {
	root := workingCopyKey(dir)
	real, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(subdir)))
	if err != nil {
		return false
	}
	if abs, err := filepath.Abs(real); err == nil {
		real = abs
	}
	rel, err := filepath.Rel(root, real)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// isSpaceDir reports whether dir is a space's root (session.PlaceSpace).
func isSpaceDir(dir string) bool {
	return PlaceOf(dir).Kind == session.PlaceSpace
}

// createSpaceReserved makes a new space and reserves it for this create in one step: the space is
// listed from the moment its marker exists, and a checked create naming it by folder then has to
// see this create in flight. Without the lock held across both, it could look in between.
func createSpaceReserved(create func() (string, error), who string) (dir string, release func(), err error) {
	spaceLaunches.Lock()
	defer spaceLaunches.Unlock()
	if dir, err = create(); err != nil {
		return "", nil, err
	}
	return dir, reserveSpaceLaunchLocked(workingCopyKey(dir), who), nil
}
