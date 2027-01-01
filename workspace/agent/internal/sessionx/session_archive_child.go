package sessionx

// A parent archives a finished child it started, and the cap on how many it starts (ADR 0073,
// note of 2027-01-01, #7101). Archiving frees the child's slot and keeps its conversation, working
// copy and branch; only the member restores it. Because a slot now frees without a person, what
// bounds a parent is session.SpawnStartsPerMember since the member last wrote to it.
//
// The judgement is POST /sessions/archive-stopped's, under the same lifecycle gate, with what a
// parent has to show on top: the child is its own, it finished its turn, nothing is queued for
// it, and it has no children left of its own.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// Reasons only a parent's request is skipped for, beside archiveSkip*.
const (
	archiveSkipNotChild    = "not_your_child"
	archiveSkipCoordinator = "coordinator"
	archiveSkipKept        = "restored_by_member"
	archiveSkipChildren    = "has_children"
	archiveSkipUnfinished  = "unfinished"
	archiveSkipQueued      = "queued_input"
)

// archiveChildAdvice is what the parent can do about a skip, in the words the tool hands back.
var archiveChildAdvice = map[string]string{
	archiveSkipNotFound:    "there is no such session",
	archiveSkipNotChild:    "you can archive only a session you started yourself",
	archiveSkipArchived:    "it is archived already",
	archiveSkipLocked:      "your user locked it against deletion",
	archiveSkipTerminal:    "a shell session has nothing to archive",
	archiveSkipMoving:      "it is being moved or switched; try again later",
	archiveSkipLive:        "it is running; stop it first (stop_session, or stop_session_after_turn while it works)",
	archiveSkipNeedsMember: "it waits for your user: a question, a plan, a permission or a handoff they have not taken",
	archiveSkipQueued:      "input is queued for it and not delivered yet",
	archiveSkipUnfinished:  "it is not known to have finished its turn: resume_session it, let it finish, stop it and try again, or leave it to your user",
	archiveSkipUnverified:  "its stop cannot be proven from here; leave it to your user",
	archiveSkipCoordinator: "it is the coordinator of a project",
	archiveSkipKept:        "your user restored it after it was archived, so it is theirs to archive",
	archiveSkipChildren:    "it has sessions of its own that are not archived",
	archiveSkipBusy:        "an input or a start is under way for it; try again",
	archiveSkipTimeout:     "the check ran out of time; try again",
}

// HandleArchiveChild (POST /sessions/{name}/archive-child {"parent": p}) archives name for the
// session that started it. The route is not in the Control Plane's proxy.
//
// "parent" is the caller's word. The "own children only" rule binds the MCP tool, which sends its
// own session's name; a process holding the Agent's token can name any session, as it can call
// every other route of this Agent.
func HandleArchiveChild(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req struct {
		Parent string `json:"parent"`
	}
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	parent, ok := session.ReadMeta(req.Parent)
	if !session.ValidName(req.Parent) || !ok || parent.Archived {
		httpx.WriteErr(w, http.StatusForbidden, "unknown_parent", "the calling session was not found")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), archiveStoppedBudget)
	defer cancel()
	res := archiveUnderGate(ctx, name, req.Parent)
	switch res.Outcome {
	case archiveOutcomeArchived:
		httpx.WriteJSON(w, http.StatusOK, res)
	case archiveOutcomeFailed:
		httpx.WriteErr(w, http.StatusInternalServerError, "archive_failed", res.Reason)
	default:
		httpx.WriteErr(w, http.StatusConflict, "archive_child_"+res.Reason,
			fmt.Sprintf("%s was not archived: %s", name, archiveChildAdvice[res.Reason]))
	}
}

// childSkipReason is what a parent's request adds to archiveSkipReason, judged under the gate.
func childSkipReason(m session.Meta, parent string) string {
	switch {
	case m.Name == parent || !spawnedChildOf(m, parent):
		return archiveSkipNotChild
	case m.ArchiveKept:
		return archiveSkipKept
	}
	if is, err := isCoordinator(m); is || err != nil {
		return archiveSkipCoordinator
	}
	if countChildren(m.Name) > 0 {
		return archiveSkipChildren
	}
	return ""
}

// haltArmed is the stop of an arm that came due. Unlike a person's halt it stops only while that arm
// still stands once the gate is held: an input let in ahead of it may have released it and begun a
// turn. Without the gate it stops nothing and leaves the arm for the next sweep.
func haltArmed(m session.Meta) (halted session.Meta, stopped bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), haltProveWait)
	defer cancel()
	x, err := lifegate.Lock(ctx, m.Name)
	if err != nil {
		return m, false, fmt.Errorf("stop after the turn: input is on its way in: %w", err)
	}
	defer x.Unlock()
	cur, ok := session.ReadMeta(m.Name)
	if !ok || session.StopArmKey(cur) != session.StopArmKey(m) {
		return m, false, nil
	}
	if _, live := session.StopArmedAt(cur, time.Now()); !live {
		return m, false, nil
	}
	halted, err = haltSession(cur, true, true)
	return halted, err == nil, err
}

// queuedInputFor reports input the session has not been given yet. An error means it could not be
// told, which refuses the archive: archiving drops what is queued.
func queuedInputFor(name string) (bool, error) { return agents.QueuedInput(name) }

// turnFinished reports that the stopped session m is known to have ended its last turn.
//
// A Managed session is judged by what its halt saw and by nothing else (Meta.FinishedStopAt): its
// runtime is shared and outlives the Agent, so an ended turn left in the status record says nothing
// about a later input that an Agent which died never recorded. Any other session is judged by its
// status record, and by the halt's observation once the stop removed that.
func turnFinished(m session.Meta) bool {
	if m.DriverKind() != session.DriverManaged {
		sid := session.UUID(m.Dir, m.Name)
		if _, ok := status.Read(sid); ok {
			return status.LatestTurnEndExact(sid).At != ""
		}
	}
	return m.FinishedStopAt != "" && m.FinishedStopAt == m.StoppedAt
}

// idleAtHalt reports, before a halt drops the process, that no turn is running or queued and the
// last one ended. A Managed session without a handle here is not known to be idle. The caller holds
// the session's exclusive gate, so no input arrives between this and the stop (haltProving).
func idleAtHalt(m session.Meta) bool {
	if m.DriverKind() == session.DriverManaged && (!ManagedAlive(m) || managedBusy(m) || managedInFlight(m)) {
		return false
	}
	return status.LatestTurnEndExact(session.UUID(m.Dir, m.Name)).At != ""
}

// forgetFinishedStop drops the proof an earlier stop left. Every path that starts a process calls it
// before the start and starts nothing when it fails: a mark that outlives a new process would let an
// Agent that dies later take that process for finished. A meta that cannot be read refuses only a
// start (starting), not input to a runtime already running.
//
// It looks without the meta lock first: every input to a live runtime passes here, and that lock is
// held across tmux calls by unrelated sessions' deletes.
func forgetFinishedStop(name string, starting bool) error {
	if cur, st := session.ReadMetaState(name); st == session.MetaAbsent || (st == session.MetaOK && cur.FinishedStopAt == "") {
		return nil
	}
	_, _, err := updateSessionMetaChecked(name, func(m *session.Meta) bool {
		if m.FinishedStopAt == "" {
			return false
		}
		m.FinishedStopAt = ""
		return true
	})
	if err != nil && (starting || !errors.Is(err, errMetaUnreadable)) {
		return fmt.Errorf("could not record that the session runs again: %w", err)
	}
	return nil
}

// haltProveWait bounds the wait for the gate ahead of a halt. A halt that cannot have it stops the
// session all the same and records no proof. A test seam.
var haltProveWait = 5 * time.Second

// haltProving is haltSessionMeta for a caller that holds no lease on the session: it stops under
// the exclusive gate, which is what lets the stop record that it found the session finished.
func haltProving(m session.Meta) (session.Meta, error) {
	ctx, cancel := context.WithTimeout(context.Background(), haltProveWait)
	defer cancel()
	x, err := lifegate.Lock(ctx, m.Name)
	if err != nil {
		return haltSessionMeta(m)
	}
	defer x.Unlock()
	return haltSession(m, true, true)
}

// provenStop reports that m's stop is proven for a parent's archive although stopUnprovable says
// otherwise for its kind: a Managed session whose halt found it idle. Its runtime had ended the
// turn before the handle was dropped, so there is nothing left for it to run.
func provenStop(m session.Meta) bool {
	return m.DriverKind() == session.DriverManaged && turnFinished(m)
}

// --- the cap ---------------------------------------------------------------------------------

// spawnStartsRefusal is the refusal once parent started as many sessions as it may without its
// member. The caller holds spawnInflight.mu.
func spawnStartsRefusal(have int, key, parent string) error {
	if have < session.SpawnStartsPerMember {
		return nil
	}
	if project, ok := strings.CutPrefix(key, projectStartsKey); ok {
		// The same question memberWrote asks: only the current coordinator's messages count again.
		now, err := coordinatorOf(project)
		if err != nil {
			return err
		}
		if now == "" {
			return fmt.Errorf("このプロジェクトの木全体で子セッションを %d 本起動しました（上限 %d）。プロジェクトには今まとめ役がいません。"+
				"利用者に、Console のプロジェクトから「まとめ役を始める」で起動して、そのまとめ役へ書いてもらうよう頼んで待ってください", have, session.SpawnStartsPerMember)
		}
		if now != parent {
			title := now
			if m, ok := session.ReadMeta(now); ok && m.Title != "" {
				title = m.Title
			}
			return fmt.Errorf("利用者がまとめ役「%s」へ最後に書いてから、このプロジェクトの木全体で子セッションを %d 本起動しました（上限 %d）。"+
				"利用者に、まとめ役「%s」へ書いてもらうよう頼んで待ってください。このセッションに書いても数え直しません", title, have, session.SpawnStartsPerMember, title)
		}
	}
	return fmt.Errorf("このセッションは、利用者が最後にこのセッションへ書いてから子セッションを %d 本起動しました（上限 %d）。"+
		"利用者に状況を伝えて、返事を待ってください。利用者がこのセッションに書くと数え直します",
		have, session.SpawnStartsPerMember)
}

// memberWrote starts the count of the sessions name started again: its member wrote to it. Only
// input attributed to the member calls it — never a peer, a watch, /mcp, a queue or a schedule.
func memberWrote(name string) {
	spawnInflight.mu.Lock()
	defer spawnInflight.mu.Unlock()
	m, ok := session.ReadMeta(name)
	if !ok {
		return
	}
	// A project's count starts again only with a message to its coordinator.
	if m.ProjectID != "" && m.CoordinatorKey != "" {
		key := projectStartsKey + m.ProjectID
		if now, err := coordinatorOf(m.ProjectID); err != nil || now != name {
			return
		}
		if err := projectStarts.Write(m.ProjectID, projectStartCount{Count: spawnInflight.starts[key]}); err != nil {
			log.Printf("count the starts of project %s again: %v", m.ProjectID, err)
		}
		return
	}
	if m.ChildStarts == 0 {
		return
	}
	UpdateSessionMeta(name, func(m *session.Meta) bool {
		// A create still in flight starts its child after this message: it stays counted, and
		// gives the start back to this count if it fails.
		m.ChildStarts = spawnInflight.starts[name]
		return true
	})
}
