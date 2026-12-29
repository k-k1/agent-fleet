package codex

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.FinalAnswerReader = agentImpl{}

// FinalAnswer reads the rollout's newest task_complete, which carries the turn's id, its error and
// its last message in one record (measured 0.180.0), so end and text cannot be of two turns.
//
// Only a managed session has an answer: in a terminal /new and /resume open another thread, and no
// hook tells the Agent before the next prompt.
func (agentImpl) FinalAnswer(m session.Meta) (agents.FinalAnswer, bool) {
	if m.Driver != session.DriverManaged {
		return agents.FinalAnswer{}, true
	}
	path := rolloutPath(agentImpl{}.Conversation(m))
	if path == "" {
		return agents.FinalAnswer{}, false
	}
	return rolloutFinalAnswer(rolloutTailLines(path))
}

func (agentImpl) Conversation(m session.Meta) string {
	return sids.Read(session.UUID(m.Dir, m.Name))
}

func rolloutFinalAnswer(lines [][]byte) (agents.FinalAnswer, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		if len(bytes.TrimSpace(lines[i])) == 0 {
			continue
		}
		var ev struct {
			TS      string `json:"timestamp"`
			Type    string `json:"type"`
			Payload struct {
				Type  string          `json:"type"`
				Last  string          `json:"last_agent_message"`
				Error json.RawMessage `json:"error"`
			} `json:"payload"`
		}
		if json.Unmarshal(lines[i], &ev) != nil {
			return agents.FinalAnswer{}, false // it may be the start of another turn
		}
		if ev.Type != "event_msg" {
			continue
		}
		switch ev.Payload.Type {
		case "task_started", "turn_aborted":
			return agents.FinalAnswer{}, true
		case "task_complete":
			at, err := time.Parse(time.RFC3339Nano, ev.TS)
			if err != nil {
				return agents.FinalAnswer{}, false
			}
			failed := len(ev.Payload.Error) > 0 && string(ev.Payload.Error) != "null"
			if failed || strings.TrimSpace(ev.Payload.Last) == "" {
				return agents.FinalAnswer{}, true
			}
			return agents.FinalAnswer{Text: ev.Payload.Last, At: at}, true
		}
	}
	return agents.FinalAnswer{}, false
}
