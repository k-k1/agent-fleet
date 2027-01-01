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
	"fmt"
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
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
// session that started it. Only the Agent's own MCP server calls it: the route is not in the
// Control Plane's proxy.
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

// queuedInputFor reports input the session has not been given yet.
func queuedInputFor(name string) bool {
	return agents.HeldCount(name) > 0 || len(agents.PendingPeers(name)) > 0
}

// turnFinished reports that the stopped session m is known to have ended its last turn. With a
// status record, the record says so; a stop removes it, and then the halt's own observation does
// (Meta.FinishedStopAt, which a later start and stop replaces).
func turnFinished(m session.Meta) bool {
	sid := session.UUID(m.Dir, m.Name)
	if _, ok := status.Read(sid); ok {
		return status.LatestTurnEndExact(sid).At != ""
	}
	return m.FinishedStopAt != "" && m.FinishedStopAt == m.StoppedAt
}

// idleAtHalt reports, before a halt drops the process, that no turn is running or queued and the
// last one ended.
func idleAtHalt(m session.Meta) bool {
	if m.DriverKind() == session.DriverManaged && (managedBusy(m) || managedInFlight(m)) {
		return false
	}
	return status.LatestTurnEndExact(session.UUID(m.Dir, m.Name)).At != ""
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
func spawnStartsRefusal(have int) error {
	if have < session.SpawnStartsPerMember {
		return nil
	}
	return fmt.Errorf("このセッションは、利用者が最後にこのセッションへ書いてから子セッションを %d 本起動しました（上限 %d）。"+
		"利用者に状況を伝えて、返事を待ってください。利用者がこのセッションに書くと数え直します",
		have, session.SpawnStartsPerMember)
}

// countChildStart records one session that parent started. The caller holds spawnInflight.mu.
func countChildStart(parent string) {
	UpdateSessionMeta(parent, func(m *session.Meta) bool {
		m.ChildStarts++
		return true
	})
}

// memberWrote starts the count of the sessions name started again: its member wrote to it. Only
// input attributed to the member calls it — never a peer, a watch, /mcp, a queue or a schedule.
func memberWrote(name string) {
	spawnInflight.mu.Lock()
	defer spawnInflight.mu.Unlock()
	if m, ok := session.ReadMeta(name); !ok || m.ChildStarts == 0 {
		return
	}
	UpdateSessionMeta(name, func(m *session.Meta) bool {
		m.ChildStarts = 0
		return true
	})
}
