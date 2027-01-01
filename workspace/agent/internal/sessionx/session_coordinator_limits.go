package sessionx

// What a project's current coordinator may start (ADR 0158, note of 2027-01-01): a child in a new
// worktree of a repository on the project's list, or a reviewer in the working copy of a child it
// started. SVN has no worktree, so there it is the listed working copy itself, under the ordinary
// rule for one in use. The role is asked at every create, so the limits end with it.
//
// They prevent a slip, and are no boundary: any shell can write the records the role is read from
// (ADR 0158, "What this does not protect").

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// coordinatorRefusal is the refusal of a coordinator's create_session, which says what to do
// instead: the caller is a model, and one told only "no" does the work itself.
func coordinatorRefusal(project, why string) *SpawnRefusal {
	msg := "you are the coordinator of a project and " + why + ". Start the child in a new worktree of one of the project's repositories: " +
		"leave worktree at its default (true) and pass dir"
	if p, err := projectx.Get(project); err == nil && len(p.Repos) > 0 {
		var dirs []string
		for _, r := range p.Repos {
			dirs = append(dirs, filepath.Join(gitx.ReposRoot(), r.Folder))
		}
		msg += " as one of " + strings.Join(dirs, ", ")
	}
	msg += " (an SVN working copy of the list has no worktree: pass worktree=false). A reviewer may join the working copy of a child you started, " +
		"with worktree=false and allow_shared_working_copy=true. If no repository of the project fits, tell your user."
	return &SpawnRefusal{Status: http.StatusConflict, Code: "coordinator_child_place", Message: msg}
}

// checkCoordinatorChild refuses, before anything is made, a child that a coordinator may not start.
// A shared working copy is judged once it is known whose it is (claimDir).
func (c *createRun) checkCoordinatorChild() bool {
	project, err := coordinatedProject(c.spawnParent)
	if err != nil {
		httpx.WriteErr(c.w, http.StatusInternalServerError, "projects_unavailable", err.Error())
		return false
	}
	if project == "" {
		return true
	}
	c.coordinates = project
	why := ""
	switch {
	case c.req.Space != nil:
		why = "its children do not run in spaces"
	case strings.TrimSpace(c.req.RemoteURL) != "":
		why = "its children do not run in a new clone"
	case !c.req.Worktree && c.req.AllowSharedWorkingCopy:
	default:
		dir := strings.TrimSpace(c.req.Dir)
		if dir == "" {
			dir = homeDir()
		} else if !filepath.IsAbs(dir) {
			dir = filepath.Join(homeDir(), dir)
		}
		place := PlaceOf(workingCopyAbove(dir))
		folder := baseFolder(place)
		p, err := projectx.Get(project)
		if err != nil {
			httpx.WriteErr(c.w, http.StatusInternalServerError, "projects_unavailable", err.Error())
			return false
		}
		listed := folder != "" && slices.ContainsFunc(p.Repos, func(r projectx.Repo) bool { return r.Folder == folder })
		switch {
		case !listed:
			why = dir + " is in no repository of the project"
		case !c.req.Worktree && (place.Kind != session.PlaceRepo || !isSvnRepo(filepath.Join(gitx.ReposRoot(), folder))):
			why = "a child does not work in a repository's own working copy"
		}
	}
	if why != "" {
		ref := coordinatorRefusal(project, why)
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	return true
}

// checkCoordinatorShare is checkCoordinatorChild for a shared working copy: only that of a child
// the coordinator started. A grant with no siblings is the coordinator's own folder, and no grant
// is a folder nobody answers for.
func (c *createRun) checkCoordinatorShare(grant *sharedCopyGrant) bool {
	if c.coordinates == "" || !c.req.AllowSharedWorkingCopy {
		return true
	}
	if grant == nil || len(grant.Siblings) == 0 {
		ref := coordinatorRefusal(c.coordinates, c.req.Dir+" is not the working copy of a child you started")
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	c.childCopy = true
	return true
}

// coordinatorChildOutside refuses a coordinator's child that did not join the project: the folder
// was judged too early to be sure, or turned out to hold something else. One that joins a child's
// copy is allowed wherever that copy is.
func (c *createRun) coordinatorChildOutside() bool {
	if c.coordinates == "" || c.childCopy || c.req.projectID != "" {
		return true
	}
	now, err := coordinatedProject(c.spawnParent)
	if err == nil && now != c.coordinates {
		return true // not the coordinator any more
	}
	ref := coordinatorRefusal(c.coordinates, c.req.Dir+" is not known to hold a repository of the project (one that is shown as missing has to be linked again)")
	httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message+c.undoWorktree())
	return false
}
