package codex

import (
	"encoding/json"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// TurnStartedSince is agents.LiveStateTraits.InitialTurnSeen: whether the session's rollout
// records a turn that started at or after since. Without it a Terminal create's initial prompt
// can never be called delivered, because codex has no per-input mark to compare against.
//
// known=false while the hook has not yet told the Agent the codex session id (the rollout cannot
// be found), when the rollout is not there yet, and for a Managed session, whose driver reports
// its own turns. A "not seen" is only a known negative once the rollout is readable.
func TurnStartedSince(m session.Meta, since time.Time) (seen, known bool) {
	if m.DriverKind() == session.DriverManaged {
		return false, false
	}
	path := rolloutPath(sids.Read(session.UUID(m.Dir, m.Name)))
	if path == "" {
		return false, false
	}
	return rolloutTurnStartedSince(rolloutTailLines(path), since), true
}

// rolloutTurnStartedSince reports a task_started record stamped at or after since.
func rolloutTurnStartedSince(lines [][]byte, since time.Time) bool {
	for i := len(lines) - 1; i >= 0; i-- {
		var ev struct {
			TS      string `json:"timestamp"`
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
			} `json:"payload"`
		}
		if json.Unmarshal(lines[i], &ev) != nil || ev.Type != "event_msg" || ev.Payload.Type != "task_started" {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, ev.TS)
		if err != nil {
			continue
		}
		return !ts.Before(since)
	}
	return false
}
