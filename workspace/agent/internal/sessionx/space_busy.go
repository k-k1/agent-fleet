package sessionx

import (
	"fmt"
	"net/http"
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// errCodeSpaceBusy answers a launch into an existing space where an AI session is running. The
// Console reads it to ask "start in a new space, or here anyway"; other clients see the message.
const errCodeSpaceBusy = "space_busy"

// spaceBusyError is the body of the space_busy refusal. Beyond the stable code it names the
// running session, because the only useful next step is to pick another place or to say "here
// anyway" knowing who else is there.
type spaceBusyError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Session string `json:"session"`
	Title   string `json:"title,omitempty"`
	// Display is the session's name as shown now (session.Display): the caller's own list can
	// predate a rename, or a title that was cleared.
	Display string `json:"display"`
}

// spaceBusySession is the live AI session running in the space at dir, if any. A space has no
// branch and no worktree to split work into, so two agents in it edit the same files. The create
// asks it for a regular (not session-spawned) AI session that names an existing space by
// space.folder, whichever client sent it; a create that sends dir is not checked here.
//
// Shells do not count: a person's terminal in the folder is not a second writer racing the agent.
// Stopped and archived sessions do not count either: what is guarded is two processes at once.
// The space side is compared by workingCopyKey, the spawn guard's identity, and each session by
// sessionRootKey, the place its process really entered: the root recorded at its launch, so a link
// re-pointed since moves neither the busy mark nor the space the session holds.
func spaceBusySession(dir string) (session.Meta, bool) {
	target := workingCopyKey(dir)
	for _, m := range session.ListMetas() {
		if m.Archived || m.Dir == "" {
			continue
		}
		switch NormalizeKind(m.Kind) {
		case session.KindShell, session.KindSSM:
			continue
		}
		if sessionRootKey(m) != target || !sessionAliveFn(m) {
			continue
		}
		return m, true
	}
	return session.Meta{}, false
}

// sessionRootKey is the working copy m's process runs in: the root recorded when it was launched
// (Meta.LaunchRoot), else the one Dir resolves to now (resolveLaunchRoot). Only a live session is
// judged by it, which is why the recorded root may win: a link re-pointed under a running session
// does not move the process.
func sessionRootKey(m session.Meta) string {
	if m.LaunchRoot != "" {
		return m.LaunchRoot
	}
	return resolveLaunchRoot(m)
}

// resolveLaunchRoot is the working copy a launch of m enters, by the rule Meta.CWD launches with.
// With a Subdir the path is Joined first, which cleans `link/..` lexically, so the cleaned Dir is
// the root (workingCopyKey). Without one the raw Dir is entered and the kernel takes `..` after
// following the link, so the raw spelling is resolved as it is. Meta.Dir keeps whatever spelling
// the create used, and only this decides which of the two places a `link/..` Dir names.
//
// Decided by the stored Subdir alone, never by whether that folder exists now: a running
// session's folder can be renamed under it, and its space must not change with that.
func resolveLaunchRoot(m session.Meta) string {
	if m.Subdir == "" {
		if real, err := filepath.EvalSymlinks(m.Dir); err == nil {
			if abs, err := filepath.Abs(real); err == nil {
				return abs
			}
		}
	}
	return workingCopyKey(m.Dir)
}

// spaceFolderOf is the space m runs in, as the Console marks it, or "" when it is none. A live
// session without a Subdir is judged on the root its process entered (Meta.LaunchRoot), the same
// identity spaceBusySession counts it by. Any other row is spacex.FolderOf, which refuses a symlink
// and so misses a session started through an alias (~/alias -> ~/spaces/<f>), and then the place
// the process would enter (resolveLaunchRoot). Without the second step the busy check refuses a
// launch into a space whose Running badge the Console never shows.
//
// A Subdir row keeps the second rule even when live: its recorded root is the cleaned Dir, which
// the stored place already names, while the wire `space` of such a row is read from the raw Dir
// (the Agent's delete rule holds it in both, and the Console lists it by each).
//
// Only the wire rows ask this. Whatever decides what a session may do (memory, spawn, paste, place)
// keeps spacex.FolderOf, which never follows a link.
func spaceFolderOf(m session.Meta, alive bool) string {
	if enteredRootJudges(m, alive) {
		return spacex.FolderOfReal(m.LaunchRoot)
	}
	if f := spacex.FolderOf(m.Dir); f != "" {
		return f
	}
	if m.Dir == "" || !filepath.IsAbs(m.Dir) {
		return ""
	}
	return spacex.FolderOfReal(resolveLaunchRoot(m))
}

// enteredRootJudges reports whether m's space is read from the root its process entered: it runs
// now, the launch recorded one, and it has no Subdir (see spaceFolderOf).
func enteredRootJudges(m session.Meta, alive bool) bool {
	return alive && m.LaunchRoot != "" && m.Subdir == ""
}

// spaceWireOf is spaceFolderOf as the wire carries it: a value, "" included, wherever the Agent
// judged the row. Dropping an empty folder (omitempty on a string) left the Console unable to tell
// "now outside every space" from "not judged", and it then trusted a stored place a re-pointed
// link had made stale.
//
// A directory that does not resolve (a link now dangling, or a path that is gone) is not judged: it
// says nothing about where the session lives, so the field stays absent and the stored place
// stands, as before. With a Subdir the process root is the cleaned dir, which needs no resolving,
// and a recorded root is judged as it stands whatever Dir resolves to now.
func spaceWireOf(m session.Meta, alive bool) *string {
	f := spaceFolderOf(m, alive)
	if f == "" && m.Subdir == "" && !enteredRootJudges(m, alive) && filepath.IsAbs(m.Dir) {
		if _, err := filepath.EvalSymlinks(m.Dir); err != nil {
			return nil
		}
	}
	return &f
}

// writeSpaceBusy answers 409 space_busy naming m, with hint as the next step.
func writeSpaceBusy(w http.ResponseWriter, folder string, m session.Meta, hint string) {
	who := m.Name
	if m.Title != "" {
		who = fmt.Sprintf("%s (%s)", m.Title, m.Name)
	}
	httpx.WriteJSON(w, http.StatusConflict, struct {
		Error spaceBusyError `json:"error"`
	}{spaceBusyError{
		Code:    errCodeSpaceBusy,
		Message: fmt.Sprintf("session %s is already running in space %q; %s", who, folder, hint),
		Session: m.Name,
		Title:   m.Title,
		Display: session.Display(m),
	}})
}
