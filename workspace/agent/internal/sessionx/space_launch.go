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

// spaceLaunches holds the AI creates in flight per space, keyed by the space's physical root
// (launchRootKey). The busy test reads published metas, and a create publishes its meta only
// after its process started, so without this two creates reaching the same idle space at once
// both pass the test and two agents end up editing the same files (#5577).
//
// The lock covers the map alone. The busy test runs after this create's own entry is in, outside
// the lock: a liveness probe can wait on tmux for seconds, and creates into other spaces must not
// queue behind it. Entering first is what keeps that sound: a create that publishes keeps its
// entry until after the publish, so a later create either meets the entry or reads the meta.
var spaceLaunches = struct {
	sync.Mutex
	inFlight map[string][]*spaceLaunch
}{inFlight: map[string][]*spaceLaunch{}}

// spaceLaunch is one create in flight; who names it in a refusal another create meets.
type spaceLaunch struct {
	who string
	// seat is the physical path of the sub-folder this create is making for its session
	// (makeSpaceSubdir), "" for every other create.
	seat string
}

// launchRootKey is the physical root of the working copy a session with dir and subdir runs in,
// by the rule its launch follows (resolveLaunchRoot): with a subdir the path is Joined, which drops a
// `link/..` lexically, and without one the raw dir is entered.
func launchRootKey(dir, subdir string) string {
	return resolveLaunchRoot(session.Meta{Dir: dir, Subdir: subdir})
}

// reserveSpaceLaunch enters a create of an AI session into the space at root, and answers the
// release to call once that create has published its meta or given up (safe more than once).
// It refuses, writing 409 space_busy and holding nothing, when checkInFlight is set and another
// create is in flight there, or checkLive is set and an AI session is live there. A create that
// checks neither only enters, so a checked create still meets it. folder names the space in the
// refusal, who names this create in a refusal another create meets, and hint is the refusal's
// next step (spaceBusyHint).
func reserveSpaceLaunch(w http.ResponseWriter, folder, root string, checkLive, checkInFlight bool, who, hint string) (func(), bool) {
	me := &spaceLaunch{who: who}
	spaceLaunches.Lock()
	if held := spaceLaunches.inFlight[root]; checkInFlight && len(held) > 0 {
		other := held[0].who
		spaceLaunches.Unlock()
		writeSpaceStarting(w, folder, other, hint)
		return nil, false
	}
	spaceLaunches.inFlight[root] = append(spaceLaunches.inFlight[root], me)
	spaceLaunches.Unlock()
	release := spaceLaunchRelease(root, me)
	// The entry is in the map and nobody owns its release yet: a panic in the busy test (recovered
	// by the HTTP server) would otherwise leave a create in flight there until the Agent restarts.
	handed := false
	defer func() {
		if !handed {
			release()
		}
	}()
	if checkLive {
		if m, busy := spaceBusySession(root); busy {
			writeSpaceBusy(w, folder, m, hint)
			return nil, false
		}
	}
	handed = true
	return release, true
}

// spaceLaunchRelease removes me from the space at root, once however often it is called.
func spaceLaunchRelease(root string, me *spaceLaunch) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			spaceLaunches.Lock()
			defer spaceLaunches.Unlock()
			held := spaceLaunches.inFlight[root]
			for i, e := range held {
				if e == me {
					held = append(held[:i:i], held[i+1:]...)
					break
				}
			}
			if len(held) == 0 {
				delete(spaceLaunches.inFlight, root)
			} else {
				spaceLaunches.inFlight[root] = held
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

// Next steps a space_busy refusal offers. A spawned child cannot be let in by space.allow_busy
// (its guard ignores it), so its refusal must not offer it.
const (
	spaceBusyHintRegular = "start in a new space, or send space.allow_busy=true to start here anyway"
	spaceBusyHintSpawn   = "start the child in another space"
)

// writeSpaceStarting answers 409 space_busy for a space another create is starting an agent in.
// The same code as a running session, so a client offers the same "new space or here anyway"; the
// session field is empty because that session has no name yet.
func writeSpaceStarting(w http.ResponseWriter, folder, who, hint string) {
	httpx.WriteJSON(w, http.StatusConflict, struct {
		Error spaceBusyError `json:"error"`
	}{spaceBusyError{
		Code:    errCodeSpaceBusy,
		Message: fmt.Sprintf("a session (%s) is being started in space %q; %s", who, folder, hint),
		Display: who,
	}})
}

// subdirInSpace reports whether the subdir beneath dir, symlinks followed, is still inside the
// space whose physical root is root. The busy and being-deleted tests look at the space, so a
// subdir that leads out of it (a link to another space) would run an agent where neither test
// looked. The subdir is Joined as the launch Joins it. A path that cannot be resolved is not
// inside.
func subdirInSpace(root, dir, subdir string) bool {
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

// reserveSpace is the end of stage 6 for a create whose working copy is a space: it enters this
// create into the space (reserveSpaceLaunch), checking what the way the space was named calls
// for. It runs once the subdir has been judged, so a subdir that leads out of the space is refused
// as such rather than as space_busy. A create that made its space holds an entry already, a shell
// is no second agent, and a dir that is no space has nothing to reserve. root and folder are the
// resolution the subdir check judged on (folder is empty for a create naming its space, which
// carries its own sp.Folder); neither is resolved again here.
func (c *createRun) reserveSpace(root, folder string) bool {
	if c.releaseSpace != nil || NormalizeKind(c.req.Kind) == session.KindShell {
		return true
	}
	spawned := c.spawnParent != ""
	// A spawn without the shared-copy opt-in passed the spawn guard on the metas published then;
	// one published since, by a create that has also left the map, is seen only by the busy test
	// run here, after this create's entry is in.
	spawnAlone := spawned && !c.req.AllowSharedWorkingCopy
	var checkLive, checkInFlight bool
	if sp := c.req.Space; sp != nil {
		// Named, and looked up already: the space is not judged again by its path, which a stale
		// resolution of the spaces root could fail to recognise.
		folder = sp.Folder
		checkLive = (!spawned && !sp.AllowBusy) || spawnAlone
		checkInFlight = checkLive
	} else {
		if folder == "" {
			return true
		}
		// A create that names the space by dir is not held to the busy test (spaceBusySession), as
		// before; it still enters, so a create naming the space by folder meets it.
		checkLive, checkInFlight = spawnAlone, spawnAlone
	}
	hint := spaceBusyHintRegular
	if spawned {
		hint = spaceBusyHintSpawn
	}
	release, ok := reserveSpaceLaunch(c.w, folder, root, checkLive, checkInFlight, spaceLaunchWho(c.title, c.req.Kind), hint)
	if !ok {
		return false
	}
	c.releaseSpace = release
	return true
}

// reserveNewSpace enters a create into the space it is making, without a check. spacex calls it
// before the space's marker is written, so before any create can name the space by folder.
func (c *createRun) reserveNewSpace(dir string) {
	if NormalizeKind(c.req.Kind) == session.KindShell {
		return
	}
	root := launchRootKey(dir, "")
	me := &spaceLaunch{who: spaceLaunchWho(c.title, c.req.Kind)}
	spaceLaunches.Lock()
	spaceLaunches.inFlight[root] = append(spaceLaunches.inFlight[root], me)
	spaceLaunches.Unlock()
	c.releaseSpace = spaceLaunchRelease(root, me)
}
