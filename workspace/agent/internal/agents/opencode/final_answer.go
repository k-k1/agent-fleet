package opencode

import (
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.FinalAnswerReader = agentImpl{}

// FinalAnswer reads the conversation's newest idle message, which opencode writes when an execution
// ends and which says how, and the assistant message right before it.
func (agentImpl) FinalAnswer(m session.Meta) (agents.FinalAnswer, bool) {
	c, err := v2TargetFor(m).conversation(m)
	if err != nil || c.Info == nil || c.Partial || c.Unread || c.Skipped {
		return agents.FinalAnswer{}, false
	}
	return finalAnswerV2(c.Msgs), true
}

func finalAnswerV2(msgs []v2Msg) agents.FinalAnswer {
	var end *v2Msg
	for i := len(msgs) - 1; i >= 0; i-- {
		msg := &msgs[i]
		switch msg.Type {
		case "system", "model-switched", "agent-switched":
			continue // written beside the turns, by a switch or a notice
		case "idle":
			if end != nil || msg.Outcome != "succeeded" || msg.Error != nil || msg.Time.Created == 0 {
				return agents.FinalAnswer{}
			}
			end = msg
			continue
		}
		// "stop" is the one finish that says the model had nothing left to do: "length" is a text
		// that was cut off, "tool-calls" one said on the way.
		if end == nil || msg.Type != "assistant" || msg.Error != nil || msg.Time.Completed == 0 || msg.Finish != "stop" {
			return agents.FinalAnswer{}
		}
		text := closingText(msg.Content)
		if text == "" {
			return agents.FinalAnswer{}
		}
		return agents.FinalAnswer{Text: text, At: time.UnixMilli(end.Time.Created)}
	}
	return agents.FinalAnswer{}
}

// closingText is the text content ends on: what stands before a tool call was said on the way.
func closingText(content []v2Content) string {
	var out []string
	for _, c := range content {
		switch c.Type {
		case "text":
			if strings.TrimSpace(c.Text) != "" {
				out = append(out, c.Text)
			}
		case "tool":
			out = nil
		}
	}
	return strings.Join(out, "\n\n")
}
