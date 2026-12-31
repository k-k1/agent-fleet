package sessionx

// The coordinator of a project (ADR 0158 decisions 2, 4 and 9): an ordinary session that the member
// starts from the project, in a folder the Agent keeps for it. A project has at most one. Which one
// it is takes two records that agree: the project's reference names a session and a key, and the
// session's meta carries that key. Moving the reference is therefore one atomic write that ends the
// old coordinator and makes the new one, and an archive ends it by dropping the key from the meta,
// so that a restore does not bring it back.

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

// coordinatorRef is a project's reference to its coordinator, stored under the project's id.
type coordinatorRef struct {
	Session string `json:"session"`
	Key     string `json:"key"` // the session's Meta.CoordinatorKey
}

var coordinatorRefs = fstore.JSON[coordinatorRef](paths.AgentStateDir, "project-coordinator", ".json")

// writeCoordinatorRef is a seam: a test makes the write fail.
var writeCoordinatorRef = coordinatorRefs.Write

// canCoordinate reports whether a kind can be a coordinator: one that gets the project's block back
// after a compaction (ADR 0158, "Measured before the coordinator").
func canCoordinate(kind, driver string) bool {
	switch NormalizeKind(kind) {
	case session.KindClaude:
		return driver != session.DriverManaged
	case session.KindCodex:
		return driver == session.DriverManaged
	}
	return false
}

// readCoordinatorRef is the reference of a project, the zero value for none. A damaged one is none:
// it names nobody, and treating it as an error would keep the project from ever having another.
func readCoordinatorRef(project string) (coordinatorRef, error) {
	ref, _, err := coordinatorRefs.Load(project)
	if errors.Is(err, fstore.ErrDamaged) {
		return coordinatorRef{}, nil
	}
	return ref, err
}

// isCoordinator reports whether m is the current coordinator of its project. What cannot be read
// counts as yes: the callers refuse what a coordinator must not go through, or leave it listed.
func isCoordinator(m session.Meta) bool {
	if m.CoordinatorKey == "" || m.ProjectID == "" || m.Archived {
		return false
	}
	if ref, err := readCoordinatorRef(m.ProjectID); err == nil && (ref.Session != m.Name || ref.Key != m.CoordinatorKey) {
		return false
	}
	_, err := projectx.Get(m.ProjectID)
	return !errors.Is(err, projectx.ErrNotFound)
}

// coordinatorOf is the name of a project's current coordinator, "" for none.
func coordinatorOf(project string) (string, error) {
	ref, err := readCoordinatorRef(project)
	if err != nil || ref.Session == "" {
		return "", err
	}
	m, st := session.ReadMetaState(ref.Session)
	switch {
	case st == session.MetaUnreadable:
		return "", fmt.Errorf("the record of session %s could not be read", ref.Session)
	case st == session.MetaAbsent || !isCoordinator(m):
		return "", nil
	}
	return ref.Session, nil
}

// refuseForCoordinator refuses an act that would leave the project with a coordinator that lost its
// first prompt. These routes do not need the member's mark, so hiding them in the Console is not
// enough.
func refuseForCoordinator(m session.Meta) *SpawnRefusal {
	if !isCoordinator(m) {
		return nil
	}
	return &SpawnRefusal{Status: http.StatusConflict, Code: "project_coordinator",
		Message: "this session is the coordinator of a project: start a new coordinator from the project instead"}
}

// checkCoordinatorLaunch refuses what no state could make a coordinator. The task has to be one
// that can carry the block.
func checkCoordinatorLaunch(req *CreateReq) *SpawnRefusal {
	bad := func(code, msg string) *SpawnRefusal {
		return &SpawnRefusal{Status: http.StatusBadRequest, Code: code, Message: msg}
	}
	task := strings.TrimSpace(req.InitialPrompt)
	switch {
	case req.ProjectRepo != "" || req.Subdir != "" || req.Worktree || req.Branch != "" || req.NewBranch != "":
		return bad("bad_request", "a coordinator runs in the project's own folder: no repository, subfolder, worktree or branch")
	case !canCoordinate(req.Kind, strings.TrimSpace(req.Driver)):
		return bad("coordinator_kind_refused", "this kind of session cannot be a coordinator")
	case task == "" && !req.ProjectFiles:
		return bad("coordinator_task_required", "a coordinator starts with a first task")
	case slashCommand.MatchString(task):
		return bad("coordinator_task_command", "a coordinator cannot start with a slash command")
	}
	return nil
}

// coordinatorLaunches holds the projects a coordinator is being launched for.
var coordinatorLaunches sync.Map

// claimCoordinator is a coordinator launch's part of stage 3. It runs after the idempotency claim,
// like the other refusals that answer from state that changes: a retry of a launch that succeeded
// finds its own session in the reference. The project stays held until releaseCoordinator, so the
// coordinator the member chose to replace is still the current one when the reference moves.
func (c *createRun) claimCoordinator() bool {
	if !c.req.coordinator {
		return true
	}
	if !uiprefs.FleetSpawn() {
		httpx.WriteErr(c.w, http.StatusConflict, "coordinator_steering_off", "a coordinator needs session steering to be on")
		return false
	}
	if _, busy := coordinatorLaunches.LoadOrStore(c.req.projectID, true); busy {
		httpx.WriteErr(c.w, http.StatusConflict, "coordinator_launching", "a coordinator of this project is being started")
		return false
	}
	c.coordinatorHeld = true
	now, err := coordinatorOf(c.req.projectID)
	if err != nil {
		httpx.WriteErr(c.w, http.StatusInternalServerError, "coordinator_unavailable", err.Error())
		return false
	}
	// A coordinator that is gone meanwhile needs no replacing.
	if now != "" && now != c.req.CoordinatorReplaces {
		httpx.WriteErr(c.w, http.StatusConflict, "coordinator_changed", "the project has another coordinator now: "+now)
		return false
	}
	return true
}

func (c *createRun) releaseCoordinator() {
	if c.coordinatorHeld {
		c.coordinatorHeld = false
		coordinatorLaunches.Delete(c.req.projectID)
	}
}

func newCoordinatorKey() string { return rand.Text() }

// appoint moves the project's reference to the session just published, before its first prompt is
// sent: a child it starts in its first turn has to find it there. When that fails the session is
// withdrawn, and the coordinator before it stays.
func (c *createRun) appoint(m session.Meta) error {
	if m.CoordinatorKey == "" {
		return nil
	}
	err := writeCoordinatorRef(m.ProjectID, coordinatorRef{Session: m.Name, Key: m.CoordinatorKey})
	if err == nil {
		return nil
	}
	err = fmt.Errorf("the project's coordinator was not recorded: %w", err)
	log.Printf("launch %s: %v", m.Name, err)
	abandonLaunch(m)
	staged, stageErr := session.StageMetaRemoval(m.Name)
	if stageErr != nil {
		// It stays listed as a session of the project that was given no task.
		log.Printf("launch %s: the refused session stays listed: %v", m.Name, stageErr)
		return err
	}
	staged.Commit()
	projectPrompts.Remove(m.Name)
	staged.Release()
	return err
}
