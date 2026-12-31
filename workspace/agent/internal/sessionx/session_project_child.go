package sessionx

// A child that a project's coordinator starts (ADR 0158 decision 4). It joins the project when it
// runs in a repository of the list; the Agent derives that from the parent and the directory, and
// create_session has no argument for it. Every other child follows ADR 0073 alone.

import (
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/svnx"
)

// joinProject puts a child of a current coordinator into the project. It runs once the working copy
// is settled, because the folder decides. A child whose membership cannot be read is refused:
// started outside, it would lack the project's instructions and nobody would be told.
func (c *createRun) joinProject() bool {
	if c.spawnParent == "" {
		return true
	}
	refuse := func(err error) bool {
		httpx.WriteErr(c.w, http.StatusInternalServerError, "projects_unavailable", err.Error()+c.undoWorktree())
		return false
	}
	parent, st := session.ReadMetaState(c.spawnParent)
	if st == session.MetaUnreadable {
		return refuse(errors.New("the record of the parent session could not be read"))
	}
	is, err := isCoordinator(parent)
	if err != nil {
		return refuse(err)
	}
	if !is {
		return true
	}
	cwd := session.Meta{Dir: c.req.Dir, Subdir: c.subdir, SubdirOwned: c.req.subdirOwned}.CWD()
	place := PlaceOf(workingCopyAbove(cwd))
	folder := baseFolder(place)
	if folder == "" {
		return true
	}
	launch, err := projectx.ForLaunch(c.r.Context(), parent.ProjectID, folder)
	switch {
	case err == nil:
	case errors.Is(err, projectx.ErrRepoNotUsable):
		// What is in the folder is not known to be the repository of the list.
		log.Printf("session %s: a child in %s does not join the project: %v", parent.Name, folder, err)
		return true
	case errors.Is(err, projectx.ErrNotListed), errors.Is(err, projectx.ErrNotFound):
		return true
	default:
		return refuse(err)
	}
	if childJudged != nil {
		childJudged()
	}
	// Asked again: the member can have named another coordinator before the list above was read, and
	// the repository can have been added for that one.
	if is, err = isCoordinator(parent); err != nil {
		return refuse(err)
	} else if !is {
		return true
	}
	c.req.projectID, c.childBlock = parent.ProjectID, launch.Block
	if place.Kind == session.PlaceRepo {
		// A child in a worktree does not run in the copy that was judged, so what becomes of that
		// one until the start does not concern it.
		c.req.projectStill = launch.Still
	}
	return true
}

// childJudged is a test seam between reading the project and asking for the role again. Nil in
// production.
var childJudged func()

// workingCopyAbove is the root of the working copy that a process started in cwd works in, "" for
// none. Links are followed first: a folder of a listed repository can lead into another one.
func workingCopyAbove(cwd string) string {
	dir, err := filepath.EvalSymlinks(cwd)
	if err != nil || !filepath.IsAbs(dir) {
		return ""
	}
	for ; ; dir = filepath.Dir(dir) {
		if gitx.IsGitRepo(dir) || svnx.IsRepo(dir) {
			return dir
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// baseFolder is the folder under ~/repos of the main working copy a session at p works in, "" for
// none.
func baseFolder(p *session.Place) string {
	switch {
	case p == nil:
		return ""
	case p.Kind == session.PlaceRepo:
		return p.ID
	case p.Kind == session.PlaceWorktree:
		return p.Parent
	}
	return ""
}

// composeChildPrompt puts the project's block between the parent's envelope and the task of a child
// that joins. It comes after everything else that is added to the task. A child without a task gets
// no block, also when the Agent has something of its own to say to it (SharedWorkingCopyWarning). One
// that starts with a slash does: behind the envelope it is no command, so the block breaks nothing.
func (c *createRun) composeChildPrompt() {
	if c.childBlock == "" || !c.spawnTask {
		return
	}
	task := strings.TrimSpace(strings.TrimPrefix(c.req.InitialPrompt, spawnLine(c.spawnParent)))
	p := projectPrompt{ID: newProjectPromptID(), Project: c.req.projectID, Spawn: c.spawnParent, Block: c.childBlock, Task: task, Attempts: 1}
	c.req.InitialPrompt = p.prompt(c.kind, c.driver == session.DriverManaged)
	c.req.projectPrompt = &p
}
