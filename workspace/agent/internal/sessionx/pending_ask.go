package sessionx

import (
	"encoding/json"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Ask is the interaction a session waits on.
type Ask struct {
	Kind string // "question" | "plan" | "permission"
	// ID names this one asking: the same question put twice has two ids. "" when the kind gives
	// nothing to tell them apart by.
	ID        string
	Questions []transcript.Question
	Plan      string
}

// PendingAskOf reads what m waits on without resuming it, sending anything or healing its state.
// alive is the liveness of the row the caller describes: a running session is asked for what is up
// now, a stopped one for what was carried over (status.Carried), as the row itself does. ok is false
// when nothing readable is pending, which says nothing about the screen.
func PendingAskOf(m session.Meta, alive bool) (Ask, bool) {
	if alive {
		return liveAsk(m)
	}
	c, ok := status.ReadCarried(session.UUID(m.Dir, m.Name))
	if !ok {
		return Ask{}, false
	}
	a := Ask{Kind: c.Kind, ID: c.AskID, Plan: c.Plan}
	if a.ID == "" {
		a.ID = "carried:" + c.CapturedAt
	}
	if len(c.Questions) > 0 && json.Unmarshal(c.Questions, &a.Questions) != nil {
		a.Questions = nil
	}
	return a, true
}

func liveAsk(m session.Meta) (Ask, bool) {
	if m.DriverKind() == session.DriverManaged {
		return managedAsk(m)
	}
	if terminalTraits(m.Kind).HookPending {
		return hookAsk(session.UUID(m.Dir, m.Name))
	}
	mr, ok := AgentOf(m.Kind).(agents.ModalReporter)
	if !ok {
		return Ask{}, false
	}
	// The id is of the form that was read only when it names the same call before and after.
	id := liveAskID(m, "question")
	pm, ok := mr.PendingModal(m)
	if !ok {
		return Ask{}, false
	}
	a := Ask{Kind: pm.Kind, Questions: pm.Questions, Plan: pm.Plan}
	if pm.Kind == "question" && id != "" && liveAskID(m, "question") == id {
		a.ID = id
	}
	return a, true
}

// liveAskID is the id of the interaction of that kind that is up in a running session, "" for the
// kinds whose source names none (agy, copilot, cursor and kiro in a Terminal).
func liveAskID(m session.Meta, kind string) string {
	if m.DriverKind() == session.DriverManaged {
		if a, ok := managedAsk(m); ok && a.Kind == kind {
			return a.ID
		}
		return ""
	}
	if kind == "question" && m.Kind == session.KindCodex {
		return codex.PendingQuestionID(m)
	}
	return ""
}

func hookAsk(sid string) (Ask, bool) {
	if raw, id, ok := status.PendingQuestionCall(sid); ok && len(raw) > 0 {
		a := Ask{Kind: "question", ID: id}
		return a, json.Unmarshal(raw, &a.Questions) == nil && len(a.Questions) > 0
	}
	if plan, id, ok := status.ReadPendingPlanCall(sid); ok && plan != "" {
		return Ask{Kind: "plan", ID: id, Plan: plan}, true
	}
	if _, ok := status.PendingPermissionAt(sid); ok {
		return Ask{Kind: "permission", ID: status.PendingPermissionID(sid)}, true
	}
	return Ask{}, false
}

func managedAsk(m session.Meta) (Ask, bool) {
	d, ok := driverOf(m)
	if !ok {
		return Ask{}, false
	}
	lh, ok := d.(agents.LiveHandles)
	if !ok {
		return Ask{}, false
	}
	h, ok := lh.LiveHandle(m)
	if !ok || h == nil {
		return Ask{}, false
	}
	snap, err := h.Snapshot()
	if err != nil || snap.Interaction == nil {
		return Ask{}, false
	}
	in := snap.Interaction
	if in.Kind == agents.InteractionApproval {
		return Ask{Kind: "permission", ID: in.ID}, true
	}
	return Ask{Kind: "question", ID: in.ID, Questions: in.Questions}, true
}
