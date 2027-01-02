package sessionx

// A child that a project's coordinator or a repository session starts (ADR 0158 decision 4). It joins the project when it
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
	for range 3 {
		if settled, err := c.tryJoin(); err != nil {
			return refuse(err)
		} else if settled {
			return true
		}
	}
	return refuse(errors.New("the project or its repository kept changing while the session was being started; try again"))
}

// tryJoin decides the membership once. settled is false when the project or the folder changed
// meanwhile.
func (c *createRun) tryJoin() (settled bool, err error) {
	project, coordinator, err := projectStartedFor(c.spawnParent)
	if project == "" || err != nil {
		return true, err
	}
	// What the runtime enters is worked out the same way each time: a folder can come and go.
	copyNow := func() projectx.Copy {
		return projectx.CopyAt(workingCopyAbove(session.Meta{Dir: c.req.Dir, Subdir: c.subdir, SubdirOwned: c.req.subdirOwned}.CWD()))
	}
	own := copyNow()
	place := PlaceOf(own.Dir)
	folder := baseFolder(place)
	if folder == "" {
		return true, nil
	}
	base := own
	if place.Kind == session.PlaceWorktree {
		base = projectx.CopyIn(folder)
	}
	if childNoted != nil {
		childNoted()
	}
	launch, err := projectx.ForLaunch(c.r.Context(), project, folder)
	switch {
	case err == nil:
	case errors.Is(err, projectx.ErrRepoNotUsable):
		// What is in the folder is not known to be the repository of the list.
		log.Printf("session %s: a child in %s does not join the project: %v", c.spawnParent, folder, err)
		return true, nil
	case errors.Is(err, projectx.ErrNotListed), errors.Is(err, projectx.ErrNotFound):
		return true, nil
	default:
		return true, err
	}
	if childJudged != nil {
		childJudged()
	}
	if !base.Holds(launch.Copy) {
		return false, nil // the folder held something else when the project was read
	}
	// The role is asked again between two looks at the same revision of the project: so there was a
	// moment at which the parent had the role and the repository was listed.
	now, still, err := projectStartedFor(c.spawnParent)
	if now != project || still != coordinator || err != nil {
		return true, err
	}
	var mayMerge bool
	switch p, err := projectx.Get(project); {
	case errors.Is(err, projectx.ErrNotFound):
		return true, nil
	case err != nil:
		return true, err
	case p.Revision != launch.Revision:
		return false, nil
	default:
		mayMerge = p.MayMerge()
	}
	c.req.projectID, c.childBlock = project, launch.Block
	// Only what the coordinator itself starts becomes a repository session.
	if c.repositorySession = coordinator; coordinator {
		c.childBlock = projectx.WithMergePermission(projectx.WithRepositoryRole(launch.Block), mayMerge)
	}
	// Its own copy says enough: a worktree keeps its data in the base, so it does not outlive a base
	// that was replaced.
	c.req.projectStill = func() bool { return own.Same(copyNow()) }
	return true, nil
}

// projectStartedFor is the project a child of the session name can join: the one name coordinates,
// or the one it looks after a repository of. coordinator says which.
func projectStartedFor(name string) (project string, coordinator bool, err error) {
	if project, err = coordinatedProject(name); project != "" || err != nil {
		return project, project != "", err
	}
	m, _ := session.ReadMeta(name)
	return repositorySessionOf(m), false, nil
}

// coordinatedProject is the project the session name coordinates now, "" for none.
func coordinatedProject(name string) (string, error) {
	m, st := session.ReadMetaState(name)
	if st == session.MetaUnreadable {
		return "", errors.New("the record of the parent session could not be read")
	}
	if is, err := isCoordinator(m); !is || err != nil {
		return "", err
	}
	return m.ProjectID, nil
}

// childNoted is a test seam between noting the child's working copy and reading the project. Nil in
// production.
var childNoted func()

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

// childOpening is the task of a child its parent gave none.
const childOpening = "Confirm in one line that you are ready, then wait for your instructions."

// composeChildPrompt puts the project's block between the parent's envelope and the task of a child
// that joins. It comes after everything else that is added to the task. A child without a task has to
// have the block before its first instruction all the same, so it is given the Agent's own opening,
// after whatever the Agent says to it (SharedWorkingCopyWarning). A task that starts with a slash is
// no command behind the envelope, so the block breaks nothing.
func (c *createRun) composeChildPrompt() {
	if c.childBlock == "" {
		return
	}
	task := strings.TrimSpace(strings.TrimPrefix(c.req.InitialPrompt, spawnLine(c.spawnParent)))
	if !c.spawnTask {
		task = strings.TrimSpace(task + "\n\n" + childOpening)
	}
	p := projectPrompt{ID: newProjectPromptID(), Project: c.req.projectID, Spawn: c.spawnParent, Block: c.childBlock, Task: task, Opening: !c.spawnTask, Attempts: 1}
	c.req.InitialPrompt = p.prompt(c.kind, c.driver == session.DriverManaged)
	c.req.projectPrompt = &p
}
