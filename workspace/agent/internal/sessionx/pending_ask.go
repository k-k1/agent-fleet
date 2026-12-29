package sessionx

import (
	"encoding/json"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Ask is the interaction a session waits on.
type Ask struct {
	Kind string // "question" | "plan" | "permission"
	// ID names this one asking: the same question put twice has two ids. "" when the kind gives
	// nothing to tell them apart by.
	ID string
	// Put is when an asking without an id was last put, "" when not known. A notification that repeats
	// moves it, so it says that something may be new and never which asking it is.
	Put       string
	Questions []transcript.Question
	// Permission marks a question that asks whether a tool may run (agents.Interaction.Permission).
	Permission bool
	Plan       string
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
	a := Ask{Kind: c.Kind, ID: c.AskID, Put: c.PutAt, Plan: c.Plan}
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
	pm, ok := mr.PendingModal(m)
	if !ok {
		return Ask{}, false
	}
	return Ask{Kind: pm.Kind, ID: pm.AskID(), Questions: pm.Questions, Plan: pm.Plan}, true
}

func hookAsk(sid string) (Ask, bool) {
	if raw, id, ok := status.PendingQuestionCall(sid); ok && len(raw) > 0 {
		a := Ask{Kind: "question", ID: id}
		return a, json.Unmarshal(raw, &a.Questions) == nil && len(a.Questions) > 0
	}
	if plan, id, ok := status.ReadPendingPlanCall(sid); ok && plan != "" {
		return Ask{Kind: "plan", ID: id, Plan: plan}, true
	}
	if at, ok := status.PendingPermissionAt(sid); ok {
		// No id: claude's notification does not say which call its dialog is for.
		return Ask{Kind: "permission", Put: at.UTC().Format(time.RFC3339Nano)}, true
	}
	return Ask{}, false
}

func managedAsk(m session.Meta) (Ask, bool) {
	h, ok := liveHandleOf(m)
	if !ok {
		return Ask{}, false
	}
	return askOfHandle(h)
}

// liveHandleOf is the running handle of a managed session. It never starts one.
func liveHandleOf(m session.Meta) (agents.ThreadHandle, bool) {
	d, ok := driverOf(m)
	if !ok {
		return nil, false
	}
	lh, ok := d.(agents.LiveHandles)
	if !ok {
		return nil, false
	}
	h, ok := lh.LiveHandle(m)
	return h, ok && h != nil
}

func askOfHandle(h agents.ThreadHandle) (Ask, bool) {
	snap, err := h.Snapshot()
	if err != nil || snap.Interaction == nil {
		return Ask{}, false
	}
	in := snap.Interaction
	if in.Kind == agents.InteractionApproval {
		return Ask{Kind: "permission", ID: in.ID}, true
	}
	return Ask{Kind: "question", ID: in.ID, Questions: in.Questions, Permission: in.Permission}, true
}
