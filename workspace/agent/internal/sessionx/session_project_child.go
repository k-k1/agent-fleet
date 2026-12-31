package sessionx

// A child that a project's coordinator starts (ADR 0158 decision 4). It joins the project when it
// runs in a repository of the list; the Agent derives that from the parent and the directory, and
// create_session has no argument for it. Every other child follows ADR 0073 alone.

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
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
	folder := baseFolder(sessionPlaceOf(c.req.Dir, c.subdir))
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
	c.req.projectID, c.req.projectStill = parent.ProjectID, launch.Still
	c.childBlock = launch.Block
	return true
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
// no block.
func (c *createRun) composeChildPrompt() {
	task := strings.TrimSpace(strings.TrimPrefix(c.req.InitialPrompt, spawnLine(c.spawnParent)))
	if c.childBlock == "" || task == "" {
		return
	}
	p := projectPrompt{ID: newProjectPromptID(), Project: c.req.projectID, Spawn: c.spawnParent, Block: c.childBlock, Task: task, Attempts: 1}
	c.req.InitialPrompt = p.prompt(c.kind, c.driver == session.DriverManaged)
	c.req.projectPrompt = &p
}
