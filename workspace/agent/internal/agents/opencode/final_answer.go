package opencode

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.FinalAnswerReader = agentImpl{}

// finalAnswerTail is how many of the newest messages are read; one execution's end needs a few.
const finalAnswerTail = 20

// FinalAnswer reads the conversation's newest idle message, which opencode writes when an execution
// ends and which says how, and the assistant message right before it.
//
// Only the conversation recorded for the slot is read. The fallback of v2Session, the newest one in
// the directory, can be another session's.
func (agentImpl) FinalAnswer(m session.Meta) (agents.FinalAnswer, bool) {
	id := sids.Read(session.UUID(m.Dir, m.Name))
	if id == "" {
		return agents.FinalAnswer{}, true
	}
	msgs, whole, err := v2TargetFor(m).newestMessages(id, finalAnswerTail)
	if err != nil {
		return agents.FinalAnswer{}, false
	}
	ans, decided := finalAnswerV2(msgs)
	return ans, decided || whole
}

// newestMessages is the last n messages of conversation id, oldest first; whole says that there are
// no older ones. The store is read when the daemon is gone or does not have the conversation.
func (t apiTarget) newestMessages(id string, n int) (msgs []v2Msg, whole bool, err error) {
	if !t.offline {
		p, err := t.page(sessionPath(id) + "/message?order=desc&limit=" + strconv.Itoa(n))
		if err == nil {
			msgs = slices.Clone(p.msgs) // the page is shared with the cache
			slices.Reverse(msgs)
			return msgs, len(msgs) < n, nil
		}
		if !daemonGone(err) && !errors.Is(err, statusError(http.StatusNotFound)) {
			return nil, false, err
		}
	}
	if _, err := storeSessionByID(id); err != nil {
		return nil, false, err
	}
	msgs, _, skipped, err := storeRead(id)
	if err == nil && skipped {
		err = errors.New("opencode store: a row could not be read")
	}
	return msgs, true, err
}

// finalAnswerV2 is the verdict over the newest messages; decided=false when they ran out first.
func finalAnswerV2(msgs []v2Msg) (ans agents.FinalAnswer, decided bool) {
	var end *v2Msg
	for i := len(msgs) - 1; i >= 0; i-- {
		msg := &msgs[i]
		switch msg.Type {
		case "system", "model-switched", "agent-switched":
			continue // written beside the turns, by a switch or a notice
		case "idle":
			if end != nil {
				return agents.FinalAnswer{}, true
			}
			// This ends a compaction, not an answer. One the user asked for is an execution of its
			// own and leaves the turn before it as it was; one inside a turn has no idle before it,
			// so nothing is quoted.
			if i > 0 && msgs[i-1].Type == "compaction" {
				i--
				continue
			}
			if msg.Outcome != "succeeded" || msg.Error != nil || msg.Time.Created == 0 {
				return agents.FinalAnswer{}, true
			}
			end = msg
			continue
		}
		// "stop" is the one finish that says the model had nothing left to do: "length" is a text
		// that was cut off, "tool-calls" one said on the way.
		if end == nil || msg.Type != "assistant" || msg.Error != nil || msg.Time.Completed == 0 || msg.Finish != "stop" {
			return agents.FinalAnswer{}, true
		}
		text := closingText(msg.Content)
		if text == "" {
			return agents.FinalAnswer{}, true
		}
		return agents.FinalAnswer{Text: text, At: time.UnixMilli(end.Time.Created)}, true
	}
	return agents.FinalAnswer{}, false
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
