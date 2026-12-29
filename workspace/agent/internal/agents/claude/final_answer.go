package claude

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.FinalAnswerReader = agentImpl{}

// FinalAnswer reads the newest real record of the transcript: an end_turn carries the text it ends
// on. The file is chosen as the limit reading chooses it, so both judge the same turn.
func (agentImpl) FinalAnswer(m session.Meta) (agents.FinalAnswer, bool) {
	for _, p := range jsonlByMtime(session.UUID(m.Dir, m.Name)) {
		lines, truncated := tailLines(p)
		if ans, ok, found := finalAnswerFrom(lines); found {
			return ans, ok
		}
		if truncated {
			return agents.FinalAnswer{}, false
		}
	}
	return agents.FinalAnswer{}, false
}

// finalAnswerFrom decides from one window of lines; found=false when it holds no real record.
func finalAnswerFrom(lines [][]byte) (ans agents.FinalAnswer, ok, found bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		if len(bytes.TrimSpace(lines[i])) == 0 {
			continue
		}
		if !json.Valid(lines[i]) {
			return agents.FinalAnswer{}, false, true // half written: it may be the next prompt
		}
		r, real := terminalRecord(lines[i])
		if !real {
			continue
		}
		if r.Type != "assistant" || r.IsAPIError || r.Message.StopReason != "end_turn" || turnGoesOnAfter(lines, i) {
			return agents.FinalAnswer{}, true, true
		}
		// A turn wrapped up at the usage limit ends like any other, with its work left undone.
		if _, wrapped, _ := wrapUpFrom(lines); wrapped {
			return agents.FinalAnswer{}, true, true
		}
		at, err := time.Parse(time.RFC3339Nano, r.Timestamp)
		if err != nil {
			return agents.FinalAnswer{}, false, true
		}
		text := AssistantText(lines[i])
		if strings.TrimSpace(text) == "" {
			return agents.FinalAnswer{}, true, true
		}
		return agents.FinalAnswer{Text: text, At: at}, true, true
	}
	return agents.FinalAnswer{}, false, false
}
