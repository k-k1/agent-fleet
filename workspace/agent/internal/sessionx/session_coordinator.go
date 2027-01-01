package sessionx

// The coordinator of a project (ADR 0158 decisions 2, 4 and 9): an ordinary session that the member
// starts from the project, in a folder the Agent keeps for it. A project has at most one. Which one
// it is takes two records that agree: the project's reference names a session and a key, and the
// session's meta carries that key. Moving the reference is therefore one atomic write that ends the
// old coordinator and makes the new one, and an archive ends it by dropping the key from the meta,
// so that a restore does not bring it back.
//
// The reference moves as part of the first prompt's delivery, right before it is sent: a session
// that has not been given its block and task is not the coordinator yet, and one that certainly did
// not get them gives the role back (unappoint).

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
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
	// Attempt is the delivery of the first prompt that made the appointment, and Prev the reference
	// it replaced: what unappoint needs.
	Attempt int             `json:"attempt,omitempty"`
	Prev    *coordinatorRef `json:"prev,omitempty"`
}

var coordinatorRefs = fstore.JSON[coordinatorRef](paths.AgentStateDir, "project-coordinator", ".json")

// writeCoordinatorRef is a seam: a test makes the write fail.
var writeCoordinatorRef = coordinatorRefs.Write

// loadCoordinatorRef is a seam: a test changes the reference between two reads.
var loadCoordinatorRef = coordinatorRefs.Load

// canCoordinate reports whether a kind can be a coordinator under an execution method.
func canCoordinate(kind, driver string) bool {
	a, _ := RegisteredAgent(NormalizeKind(kind))
	c, ok := a.(agents.Coordinating)
	return ok && c.CanCoordinate(driver)
}

// CoordinatorDrivers is the execution methods under which a kind can be a coordinator, nil for none.
func CoordinatorDrivers(kind string) []string {
	var out []string
	for _, d := range []string{session.DriverTUI, session.DriverManaged} {
		if canCoordinate(kind, d) {
			out = append(out, d)
		}
	}
	return out
}

// readCoordinatorRef is the reference of a project, the zero value for none. A damaged one is none:
// it names nobody, and treating it as an error would keep the project from ever having another.
//
// A reference whose own attempt failed counts as the one before it: unappoint puts that one back,
// and this holds when it could not.
func readCoordinatorRef(project string) (coordinatorRef, error) {
	ref, _, err := loadCoordinatorRef(project)
	if errors.Is(err, fstore.ErrDamaged) {
		return coordinatorRef{}, nil
	}
	if err != nil || ref.Session == "" {
		return ref, err
	}
	p, ok := projectPrompts.Read(ref.Session)
	if m, found := session.ReadMeta(ref.Session); ok && found && p.Attempts == ref.Attempt && p.unsent(m) {
		if ref.Prev == nil {
			return coordinatorRef{}, nil
		}
		return *ref.Prev, nil
	}
	return ref, nil
}

// unsentAttempts holds the last attempt of a coordinator that certainly was not sent, as session name
// to messageID. A full disk can keep the session's state from being saved as failed and the role from
// being given back, so the outcome has to be known without either.
var unsentAttempts sync.Map

// unsent reports whether the last attempt at m's first prompt certainly did not arrive.
func (p projectPrompt) unsent(m session.Meta) bool {
	id, ok := unsentAttempts.Load(m.Name)
	return ok && id == p.messageID() || m.InitialPromptState == session.InitialPromptFailed
}

// saveUnsent saves m's first prompt as failed when its last attempt p was not sent and that could not
// be saved at the time. Until it is, the session can still read "pending", which refuses a repeat.
func saveUnsent(m session.Meta, p projectPrompt) (session.Meta, error) {
	if m.InitialPromptState == session.InitialPromptFailed {
		return m, nil
	}
	cur, wrote, err := updateSessionMetaChecked(m.Name, func(cur *session.Meta) bool {
		cur.InitialPromptState = session.InitialPromptFailed
		return true
	})
	if err != nil {
		return m, err
	}
	if !wrote {
		return m, fmt.Errorf("the record of session %s is gone", m.Name)
	}
	return cur, nil
}

// isCoordinator reports whether m is the current coordinator of its project.
func isCoordinator(m session.Meta) (bool, error) {
	if m.CoordinatorKey == "" || m.ProjectID == "" || m.Archived {
		return false, nil
	}
	ref, err := readCoordinatorRef(m.ProjectID)
	if err != nil {
		return false, err
	}
	if ref.Session != m.Name || ref.Key != m.CoordinatorKey {
		return false, nil
	}
	_, err = projectx.Get(m.ProjectID)
	if errors.Is(err, projectx.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// mayBeCoordinator is isCoordinator with "cannot tell" as yes, for what must not happen to one.
func mayBeCoordinator(m session.Meta) bool {
	is, err := isCoordinator(m)
	return is || err != nil
}

// wiredCoordinator is isCoordinator with "cannot tell" as no, for what is shown.
func wiredCoordinator(m session.Meta) bool {
	is, err := isCoordinator(m)
	return is && err == nil
}

// startingCoordinator reports whether m was started as a coordinator and its first prompt can still
// make it one: the prompt has not arrived as far as the Agent knows, and appoint would not refuse it
// for another coordinator. What cannot be read counts as yes.
func startingCoordinator(m session.Meta) bool {
	if m.CoordinatorKey == "" || m.Archived {
		return false
	}
	if _, err := projectx.Get(m.ProjectID); errors.Is(err, projectx.ErrNotFound) {
		return false
	}
	p, ok := projectPrompts.Read(m.Name)
	if !ok || p.arrived(m) {
		return false
	}
	now, err := coordinatorOf(m.ProjectID)
	return err != nil || now == "" || now == m.Name || now == p.Replaces
}

// appointing holds the Managed coordinators whose first prompt was given to the runtime's queue and
// has no outcome yet, as session name to the attempt's messageID. Until there is one the role can
// still go back, so nobody replaces the session and the prompt is not sent again. The queue does not
// outlive the Agent, and neither does this.
var appointing sync.Map

func awaitOutcome(m session.Meta, p projectPrompt) {
	if m.CoordinatorKey != "" {
		appointing.Store(m.Name, p.messageID())
	}
}

// settleListedCoordinators keeps one coordinator for each project in a list whose rows were read one
// after the other: the reference can have moved in between.
func settleListedCoordinators(sessions []session.Session) {
	now := map[string]string{}
	for i := range sessions {
		s := &sessions[i]
		if !s.Coordinator {
			continue
		}
		name, ok := now[s.ProjectID]
		if !ok {
			ref, _ := readCoordinatorRef(s.ProjectID)
			name = ref.Session
			now[s.ProjectID] = name
		}
		s.Coordinator = s.Name == name
	}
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
	case st == session.MetaAbsent:
		return "", nil
	}
	if is, err := isCoordinator(m); !is || err != nil {
		return "", err
	}
	return ref.Session, nil
}

// refuseForCoordinator refuses an act that would leave the project with a coordinator that lost its
// first prompt, also while the session is still being started as one: the act and the appointment
// could pass each other. These routes do not need the member's mark, so hiding them in the Console is not
// enough.
func refuseForCoordinator(m session.Meta) *SpawnRefusal {
	if !mayBeCoordinator(m) && !startingCoordinator(m) {
		return nil
	}
	return &SpawnRefusal{Status: http.StatusConflict, Code: "project_coordinator",
		Message: "this session is, or was started to be, the coordinator of a project: start a new coordinator from the project instead"}
}

// checkCoordinatorLaunch refuses what no state could make a coordinator. A task is not needed
// (the Agent has its own, projectx.CoordinatorOpening); one that is sent has to be able to carry the
// block.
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
	case slashCommand.MatchString(task):
		return bad("coordinator_task_command", "a coordinator cannot start with a slash command")
	}
	return nil
}

// claimCoordinator is a coordinator launch's part of stage 3: it refuses early what appoint would
// refuse once the session is up. It runs after the idempotency claim, like the other refusals that
// answer from state that changes: a retry of a launch that succeeded finds its own session in the
// reference.
func (c *createRun) claimCoordinator() bool {
	if !c.req.coordinator {
		return true
	}
	if !uiprefs.FleetSpawn() {
		httpx.WriteErr(c.w, http.StatusConflict, "coordinator_steering_off", "a coordinator needs session steering to be on")
		return false
	}
	now, err := coordinatorOf(c.req.projectID)
	if err == nil {
		err = replaceable(now, c.req.CoordinatorReplaces)
	}
	if err != nil {
		writeAppointErr(c.w, err)
		return false
	}
	return true
}

func newCoordinatorKey() string { return rand.Text() }

var (
	errCoordinatorChanged  = errors.New("the project has another coordinator now")
	errCoordinatorStarting = errors.New("the project's coordinator is still being started")
)

// replaceable refuses to replace a coordinator the member did not see, and one whose first prompt
// is on its way: the role may still go back from it. One that is gone meanwhile needs no replacing.
func replaceable(now, seen string) error {
	if now == "" {
		return nil
	}
	if now != seen {
		return fmt.Errorf("%w: %s", errCoordinatorChanged, now)
	}
	_, waiting := appointing.Load(now)
	if m, _ := session.ReadMeta(now); waiting || promptState(m) == session.InitialPromptPending {
		return fmt.Errorf("%w: %s", errCoordinatorStarting, now)
	}
	return nil
}

func writeAppointErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errCoordinatorChanged):
		httpx.WriteErr(w, http.StatusConflict, "coordinator_changed", err.Error())
	case errors.Is(err, errCoordinatorStarting):
		httpx.WriteErr(w, http.StatusConflict, "coordinator_launching", err.Error())
	case errors.Is(err, projectx.ErrNotFound):
		httpx.WriteErr(w, http.StatusNotFound, "project_not_found", err.Error())
	default:
		httpx.WriteErr(w, http.StatusInternalServerError, "coordinator_not_recorded", "the project's coordinator was not recorded: "+err.Error())
	}
}

// appoint moves the project's reference to the session name, whose first prompt p is about to be
// sent: a child it starts in its first turn has to find it there. It holds the projects' lock, so it
// comes before or after another appointment and the deletion of the project, never beside one. This
// is where the delivery begins: a project deleted later takes nothing back from the prompt, though a
// terminal can still be waiting to type it. It
// does nothing for a session that was not started as a coordinator, or was archived since.
func appoint(ctx context.Context, name string, p projectPrompt) error {
	if m, ok := session.ReadMeta(name); ok && m.CoordinatorKey == "" {
		return nil
	}
	return projectx.Hold(ctx, p.Project, func() error {
		m, st := session.ReadMetaState(name)
		if st != session.MetaOK {
			return fmt.Errorf("the record of session %s could not be read", name)
		}
		if m.CoordinatorKey == "" {
			return nil
		}
		now, err := coordinatorOf(p.Project)
		if err != nil {
			return err
		}
		if now == name {
			return nil // an earlier attempt that may have arrived
		}
		if err := replaceable(now, p.Replaces); err != nil {
			return err
		}
		ref := coordinatorRef{Session: name, Key: m.CoordinatorKey, Attempt: p.Attempts}
		if now != "" {
			prev, err := readCoordinatorRef(p.Project)
			if err != nil {
				return err
			}
			prev.Prev = nil
			ref.Prev = &prev
		}
		return carryStarts(p.Project, name, ref)
	})
}

// carryStarts appoints name with the starts counted on the coordinator before it: only a message of
// the member counts again, and a replacement is none. Both happen under the reservations' lock, so no
// start lands on the old count in between.
func carryStarts(project, name string, ref coordinatorRef) error {
	spawnInflight.mu.Lock()
	defer spawnInflight.mu.Unlock()
	before, err := readCoordinatorRef(project)
	if err != nil {
		return err
	}
	if old, ok := session.ReadMeta(before.Session); ok && before.Session != name && old.ChildStarts > 0 {
		if _, _, err := updateSessionMetaChecked(name, func(m *session.Meta) bool {
			if m.ChildStarts >= old.ChildStarts {
				return false
			}
			m.ChildStarts = old.ChildStarts
			return true
		}); err != nil {
			return err
		}
	}
	return writeCoordinatorRef(project, ref)
}

// unappoint gives the role back when the attempt that took it certainly sent nothing. It runs before
// that attempt is settled, so no other one has begun and nobody has replaced the session. A role
// taken by an earlier attempt stays: that one may have arrived.
//
// When it fails, readCoordinatorRef makes up for it until the next attempt, which has to have it
// done first.
func unappoint(name string) error {
	p, ok := projectPrompts.Read(name)
	if m, found := session.ReadMeta(name); !ok || !found || m.CoordinatorKey == "" {
		return nil
	}
	unsentAttempts.Store(name, p.messageID())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := projectx.Hold(ctx, p.Project, func() error {
		ref, _, err := loadCoordinatorRef(p.Project) // as it is stored
		if errors.Is(err, fstore.ErrDamaged) {
			return nil
		}
		if err != nil || ref.Session != name || ref.Attempt != p.Attempts {
			return err
		}
		if ref.Prev == nil {
			return coordinatorRefs.Delete(p.Project)
		}
		return writeCoordinatorRef(p.Project, *ref.Prev)
	})
	if err == nil || errors.Is(err, projectx.ErrNotFound) {
		return nil
	}
	log.Printf("session %s: its role as coordinator was not taken back on disk: %v", name, err)
	return err
}

// appointCreated is appoint for a session just published. When it fails the session is withdrawn:
// it was given nothing, and the coordinator before it stays.
func (c *createRun) appointCreated(m session.Meta) bool {
	p := c.req.projectPrompt
	if m.CoordinatorKey == "" || p == nil || p.Attempts == 0 {
		return true
	}
	err := appoint(c.r.Context(), m.Name, *p)
	if err == nil {
		return true
	}
	log.Printf("launch %s: not made the coordinator: %v", m.Name, err)
	abandonLaunch(m)
	if staged, stageErr := session.StageMetaRemoval(m.Name); stageErr != nil {
		// It stays listed as a session of the project that was given no task.
		log.Printf("launch %s: the refused session stays listed: %v", m.Name, stageErr)
	} else {
		staged.Commit()
		projectPrompts.Remove(m.Name)
		staged.Release()
	}
	writeAppointErr(c.w, err)
	return false
}
