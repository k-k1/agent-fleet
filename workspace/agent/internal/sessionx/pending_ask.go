package sessionx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"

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
	ID        string
	Questions []transcript.Question
	Plan      string
}

// PendingAskOf reads what m waits on without resuming it, sending anything or healing its state.
// ok is false when nothing readable is pending, which for most Terminal kinds says nothing about
// the screen: only claude's hooks record what they ask.
func PendingAskOf(m session.Meta) (Ask, bool) {
	if m.DriverKind() == session.DriverManaged {
		if a, ok := managedAsk(m); ok {
			return a, true
		}
	}
	sid := session.UUID(m.Dir, m.Name)
	if terminalTraits(m.Kind).HookPending {
		if raw, ok := status.ReadPendingQuestion(sid); ok && len(raw) > 0 {
			var qs []transcript.Question
			if json.Unmarshal(raw, &qs) == nil && len(qs) > 0 {
				id := ""
				if at, ok := status.PendingQuestionAt(sid); ok {
					id = askID("question", raw, strconv.FormatInt(at.UnixNano(), 36))
				}
				return Ask{Kind: "question", ID: id, Questions: qs}, true
			}
		}
		if plan, id, ok := status.ReadPendingPlanCall(sid); ok && plan != "" {
			return Ask{Kind: "plan", ID: id, Plan: plan}, true
		}
		if at, ok := status.PendingPermissionAt(sid); ok {
			return Ask{Kind: "permission", ID: askID("permission", nil, strconv.FormatInt(at.UnixNano(), 36))}, true
		}
	}
	if c, ok := status.ReadCarried(sid); ok {
		a := Ask{Kind: c.Kind, Plan: c.Plan, ID: askID(c.Kind, append([]byte(c.Plan), c.Questions...), c.CapturedAt)}
		if len(c.Questions) > 0 && json.Unmarshal(c.Questions, &a.Questions) != nil {
			a.Questions = nil
		}
		return a, true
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

func askID(kind string, body []byte, at string) string {
	h := sha256.New()
	h.Write([]byte(kind + "\x00" + at + "\x00"))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil)[:12])
}
