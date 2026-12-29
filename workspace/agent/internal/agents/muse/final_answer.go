package muse

import (
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.FinalAnswerReader = agentImpl{}

// FinalAnswer reads the store's newest turn, proven by the terminal AF records for it (turnend.go).
// Unlike LastAnswer it takes no other proof: neither a later item nor the session's idle state.
func (agentImpl) FinalAnswer(m session.Meta) (agents.FinalAnswer, bool) {
	sid := slotSid(m)
	native, ok := readSession(sid)
	if !ok {
		return agents.FinalAnswer{}, true
	}
	items, meta, torn, err := openStore(sid).readItemsWhole(true)
	if err != nil {
		return agents.FinalAnswer{}, false
	}
	ans, turn := finalAnswerOf(items)
	for _, it := range items {
		// Something was lost after this turn began: its last message, or the next turn's start.
		if turn != "" && str(it.TurnID) == turn && meta[it.ItemID].line < torn {
			return agents.FinalAnswer{}, false
		}
	}
	// The store belongs to the slot. When the host lost the conversation the slot goes on with a
	// new one, below the old one's items.
	if from, ok := mintedAt(native.ID); ok && ans.At.Before(from) {
		return agents.FinalAnswer{}, true
	}
	return ans, true
}

// mintedAt is the time inside a UUIDv7, which every id AF mints for a conversation is. A fork's id
// is the host's own and may be of another version.
func mintedAt(id string) (time.Time, bool) {
	u, err := uuid.Parse(id)
	if err != nil || u.Version() != 7 {
		return time.Time{}, false
	}
	var ms int64
	for _, b := range u[:6] {
		ms = ms<<8 | int64(b)
	}
	return time.UnixMilli(ms), true
}

// finalAnswerOf is the verdict over the folded items, and the newest turn it is about.
func finalAnswerOf(items []msp.Item) (_ agents.FinalAnswer, turn string) {
	// The newest turn is the one that began last: an item of an older one can reach the store late.
	started := map[string]bool{}
	var end *msp.Item
	var ans *msp.Item
	for i := range items {
		it := &items[i]
		if isSidechain(*it) && !ownDelegation(*it) {
			continue
		}
		id := str(it.TurnID)
		if id == "" {
			switch it.Kind {
			case msp.ItemKindUserMessage, msp.ItemKindUserShell, msp.ItemKindDamagedRange:
				// The member went on, or items are lost, and nothing says of which turn.
				turn, end, ans = "", nil, nil
			}
			continue
		}
		if !started[id] {
			started[id] = true
			turn, end, ans = id, nil, nil
		}
		if id != turn {
			continue
		}
		switch it.Kind {
		case itemKindTurnEnd:
			end = it
		case msp.ItemKindAgentMessage:
			ans = nil
			if it.Status == msp.ItemStatusCompleted && !isTrue(it.CutOff) && !isTrue(it.Truncated) &&
				strings.TrimSpace(str(it.Text)) != "" &&
				(it.MessagePhase == nil || *it.MessagePhase != msp.MessagePhaseCommentary) {
				ans = it
			}
		case msp.ItemKindUserMessage, msp.ItemKindToolCall, msp.ItemKindWebSearch, itemKindTurnError,
			msp.ItemKindSubagent, msp.ItemKindWorkflow, msp.ItemKindReminderChild:
			ans = nil // the turn went on, so what was said before is not what it ended on
		}
	}
	if turn == "" || end == nil || ans == nil || end.Status != msp.ItemStatusCompleted {
		return agents.FinalAnswer{}, turn
	}
	// The message's own time, not the terminal's: a resume records the terminal of a turn that
	// ended unseen with the time of the resume.
	at, err := time.Parse(time.RFC3339Nano, str(ans.RecordedAt))
	if err != nil {
		return agents.FinalAnswer{}, turn
	}
	return agents.FinalAnswer{Text: str(ans.Text), At: at}, turn
}

func isTrue(b *bool) bool { return b != nil && *b }

// ownDelegation reports the parent's own record of handing work to a child: it carries the child's
// id, and is still a step of the parent's turn.
func ownDelegation(it msp.Item) bool {
	switch it.Kind {
	case msp.ItemKindSubagent, msp.ItemKindWorkflow, msp.ItemKindReminderChild:
		return it.ParentSubagentID == nil || *it.ParentSubagentID == ""
	}
	return false
}
