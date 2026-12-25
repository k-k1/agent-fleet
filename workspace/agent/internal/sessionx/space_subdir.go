package sessionx

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// A child session in a sub-folder of its parent's space (ADR 0142, the sub-folder amendment). The
// folder is a seat of its own: made here for one session, so no busy test is needed to hand it out,
// and kept from every other session's create while that session starts or runs. The space's root
// stays busy through the rules every session with a Subdir already follows (spaceBusySession).

const (
	errCodeSpaceSubdirExists = "space_subdir_exists"
	errCodeSpaceSubdirNotOwn = "space_subdir_not_own"
	errCodeSpaceSubdirGone   = "space_subdir_gone"
)

// validateSpaceSubdir checks SpaceTarget.NewSubdir before any side effect.
func (c *createRun) validateSpaceSubdir() bool {
	sp := c.req.Space
	sp.NewSubdir = strings.TrimSpace(sp.NewSubdir)
	if sp.NewSubdir == "" {
		return true
	}
	msg := ""
	switch {
	case c.spawnParent == "":
		msg = "new_subdir is only for a session started by another session, in the space that session runs in"
	case sp.Folder == "":
		msg = "new_subdir needs folder: the space the parent session runs in"
	case strings.TrimSpace(c.req.Subdir) != "" || c.req.AllowSharedWorkingCopy:
		msg = "new_subdir cannot be combined with subdir or allow_shared_working_copy"
	case !spacex.ValidSubfolder(sp.NewSubdir):
		msg = fmt.Sprintf("%q cannot name a sub-folder: use one name of letters and digits, with '-', '_' or '.' between them (%q is the space's own)",
			sp.NewSubdir, spacex.AttachmentsDir)
	default:
		return true
	}
	httpx.WriteErr(c.w, http.StatusBadRequest, "bad_space", msg)
	return false
}

// makeSpaceSubdir makes the folder c.req.Space.NewSubdir names in the parent's own space and points
// the create at it: Dir is the space, Subdir the new folder. The mkdir is the guard between two
// creates; the seat is entered before it, so a create that finds the folder finds the seat too
// (seatLaunchHolding) or the meta published since.
//
// A create that fails after this point keeps the folder, for the reason one that made a space
// keeps that (resolveWorkingCopy): somebody else can be in it already.
func (c *createRun) makeSpaceSubdir() bool {
	sp := c.req.Space
	phys, err := physicalDir(c.req.Dir)
	if err != nil || !spawnOwnWorkingCopy(c.spawnParent, phys) {
		httpx.WriteErr(c.w, http.StatusConflict, errCodeSpaceSubdirNotOwn,
			fmt.Sprintf("a sub-folder is only made in the space the parent session is running in right now, started there by a path without a symlink, and space %q is not that; "+
				"start the child in a new space instead (leave space, dir and worktree unset)", sp.Folder))
		return false
	}
	root := launchRootKey(phys, sp.NewSubdir)
	me := &spaceLaunch{who: spaceLaunchWho(c.title, c.req.Kind), seat: filepath.Join(root, sp.NewSubdir)}
	spaceLaunches.Lock()
	spaceLaunches.inFlight[root] = append(spaceLaunches.inFlight[root], me)
	spaceLaunches.Unlock()
	c.releaseSpace = spaceLaunchRelease(root, me) // createSession defers it, a refusal below included
	switch err := spacex.MakeSubfolder(sp.Folder, sp.NewSubdir); {
	case err == nil:
	case errors.Is(err, spacex.ErrSubfolderExists):
		httpx.WriteErr(c.w, http.StatusConflict, errCodeSpaceSubdirExists,
			fmt.Sprintf("space %q already has %q; a child gets a new folder of its own, so choose another name", sp.Folder, sp.NewSubdir))
		return false
	case errors.Is(err, spacex.ErrNotFound):
		httpx.WriteErr(c.w, http.StatusNotFound, "space_not_found", "no such space: "+sp.Folder)
		return false
	default:
		httpx.WriteErr(c.w, http.StatusInternalServerError, "space_create_failed", err.Error())
		return false
	}
	c.req.Dir, c.req.Subdir, c.req.subdirOwned = phys, sp.NewSubdir, true
	c.req.InitialPrompt = spaceSubdirNote(c.spawnParent, c.req.InitialPrompt)
	return true
}

// spaceSubdirNote adds to a child's first prompt where it runs and how far it may reach. Built here
// for the reason SharedWorkingCopyWarning is: a caller cannot omit it. Without a task it is the
// first instruction itself.
func spaceSubdirNote(parent, prompt string) string {
	note := "[agent-fleet:space-subfolder] Your working directory is a folder made for you inside the space your " +
		"parent session works in. Create and change files only in your own folder: what is above it belongs to your parent " +
		"and to other sessions, so read there only what your task needs and never edit, move or delete it. Your parent can " +
		"read and change the files in your folder."
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return SpawnEnvelope(parent, note+" No task has been given yet: wait for one.")
	}
	return prompt + "\n\n" + note
}

// ownedSeat is the physical path of the sub-folder that was made for m, "" when it has none.
func ownedSeat(m session.Meta) string {
	if !m.SubdirOwned || m.Subdir == "" {
		return ""
	}
	return filepath.Join(sessionRootKey(m), filepath.FromSlash(m.Subdir))
}

// subdirGoneRefusal refuses to start m when the folder made for it is gone. The process would run
// in the space's root beside the parent, or, with tmux, in the home directory without a word.
func subdirGoneRefusal(m session.Meta) *SpawnRefusal {
	if !m.SubdirOwned || m.Subdir == "" || session.DirExists(m.CWD()) {
		return nil
	}
	return &SpawnRefusal{Status: http.StatusConflict, Code: errCodeSpaceSubdirGone,
		Message: "this session works in its own folder inside a space, and that folder is gone, so it was not started; put it back to go on: " + m.CWD()}
}

// underAny reports whether one of paths is seat or lies in it.
func underAny(paths []string, seat string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		return p == seat || strings.HasPrefix(p, seat+string(filepath.Separator))
	})
}

// seatLaunchHolding is the create in flight that is making a seat one of targets lies in.
func seatLaunchHolding(targets []string) (who, seat string) {
	spaceLaunches.Lock()
	defer spaceLaunches.Unlock()
	for _, held := range spaceLaunches.inFlight {
		for _, l := range held {
			if l.seat != "" && underAny(targets, l.seat) {
				return l.who, l.seat
			}
		}
	}
	return "", ""
}

// seatRefusal keeps a spawn that names a child's own folder by dir out of it.
func seatRefusal(seat, who string) *SpawnRefusal {
	return &SpawnRefusal{Status: http.StatusConflict, Code: "spawn_working_copy_busy",
		Message: fmt.Sprintf("%s は、スペースの中でセッション %s のために作られたフォルダで、そのセッションが動いています。"+
			"別のフォルダで起動してください。自分のスペースにあるこのフォルダを意図して共有するなら、dir ではなく "+
			"space（自分のスペースのフォルダ名）・subdir・allow_shared_working_copy=true を指定します", seat, who)}
}
