package sessionx

// What a project's current coordinator may start (ADR 0158, note of 2027-01-01): a child in a new
// worktree of a repository on the project's list, or a reviewer in the working copy of a child it
// started. SVN has no worktree, so there it is the listed working copy itself, under the ordinary
// rule for one in use. The role is asked at every create, so the limits end with it.
//
// They prevent a slip, and are no boundary: any shell can write the records the role is read from
// (ADR 0158, "What this does not protect").

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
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
// A shared working copy is judged only at the end (checkCoordinatorPlacement).
func (c *createRun) checkCoordinatorChild() bool {
	project, err := coordinatedProject(c.spawnParent)
	if err != nil {
		httpx.WriteErr(c.w, http.StatusInternalServerError, "projects_unavailable", err.Error())
		return false
	}
	if project == "" {
		return true
	}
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
		if folder == "" {
			why = dir + " is in no repository of the project"
			break
		}
		// Asked before a worktree is made: another repository under the listed name would keep the
		// branch after the refusal.
		_, err := projectx.ForLaunch(c.r.Context(), project, folder)
		switch {
		case errors.Is(err, projectx.ErrNotListed):
			why = dir + " is in no repository of the project"
		case errors.Is(err, projectx.ErrRepoNotUsable):
			why = dir + " is not known to hold the repository the project lists (it has to be linked again)"
		case err != nil:
			httpx.WriteErr(c.w, http.StatusInternalServerError, "projects_unavailable", err.Error())
			return false
		// A folder inside the copy would pass the test for a copy in use, which compares
		// directories.
		case !c.req.Worktree && !sameDir(dir, workingCopyAbove(dir)):
			why = dir + " is a folder inside a working copy (pass dir as " + workingCopyAbove(dir) + " and name the folder with subdir)"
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

// checkCoordinatorPlacement judges where the child will run, as the role is now. It runs once the
// working copy is settled and the child has joined, or not.
func (c *createRun) checkCoordinatorPlacement() bool {
	project, err := coordinatedProject(c.spawnParent)
	if err != nil {
		httpx.WriteErr(c.w, http.StatusInternalServerError, "projects_unavailable", err.Error()+c.undoWorktree())
		return false
	}
	if project == "" {
		return true
	}
	why := c.coordinatorPlacement(project)
	if why == "" {
		return true
	}
	ref := coordinatorRefusal(project, why)
	left := c.takeBackWorktree()
	httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message+left)
	return false
}

// coordinatorMoved is checkCoordinatorPlacement at the last look before the process starts: the
// role can have come back to the parent while the start waited.
func (c *createRun) coordinatorMoved() *SpawnRefusal {
	project, err := coordinatedProject(c.spawnParent)
	if err != nil {
		return &SpawnRefusal{Status: http.StatusInternalServerError, Code: "projects_unavailable", Message: err.Error() + c.takeBackWorktree()}
	}
	if project == "" {
		return nil
	}
	why := c.coordinatorPlacement(project)
	if why == "" {
		return nil
	}
	ref := coordinatorRefusal(project, why)
	ref.Message += c.takeBackWorktree()
	return ref
}

// takeBackWorktree is undoWorktree that also says which branch stays.
func (c *createRun) takeBackWorktree() string {
	branch := ""
	if c.createdWorktree != "" && !c.req.UseExisting {
		branch = c.created.Branch
	}
	left := c.undoWorktree()
	if left == "" && branch != "" {
		left = fmt.Sprintf(" (the branch %q made for this launch is still there)", branch)
	}
	return left
}

// undoCoordinatorsWorktree takes the new worktree back when a coordinator's create is refused before
// the folder is settled, where checkCoordinatorPlacement is never reached.
func (c *createRun) undoCoordinatorsWorktree() string {
	if project, err := coordinatedProject(c.spawnParent); project == "" || err != nil {
		return ""
	}
	return c.takeBackWorktree()
}

// coordinatorPlacement is why the child may not run where it would, "" when it may.
func (c *createRun) coordinatorPlacement(project string) string {
	if c.req.Space != nil || strings.TrimSpace(c.req.RemoteURL) != "" {
		return "its children do not run in spaces or new clones"
	}
	cwd := session.Meta{Dir: c.req.Dir, Subdir: c.subdir, SubdirOwned: c.req.subdirOwned}.CWD()
	root := workingCopyAbove(cwd)
	dir, err := filepath.EvalSymlinks(c.req.Dir)
	if err != nil {
		return c.req.Dir + " could not be read"
	}
	const leaves = "the folder the child would run in is not in that working copy"
	switch {
	case c.childCopy:
		if root != dir {
			return leaves
		}
		return "" // wherever the child's copy is
	case c.req.Worktree:
		if c.createdWorktree == "" {
			return "no new worktree was made for the child"
		}
		if root != dir {
			return leaves
		}
	case c.req.AllowSharedWorkingCopy:
		return c.req.Dir + " is not the working copy of a child you started"
	default:
		place := PlaceOf(root)
		if root != dir {
			return leaves
		}
		if place == nil || place.Kind != session.PlaceRepo || !isSvnRepo(root) {
			return "a child does not work in a repository's own working copy"
		}
	}
	if c.req.projectID != project {
		return c.req.Dir + " is not known to hold a repository of the project (one that is shown as missing has to be linked again)"
	}
	return ""
}
