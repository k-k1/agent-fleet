package muse

import (
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.FinalAnswerReader = agentImpl{}

// FinalAnswer reads the store's newest turn, proven by the terminal AF records for it (turnend.go).
// Unlike LastAnswer it takes no other proof: neither a later item nor the session's idle state.
func (agentImpl) FinalAnswer(m session.Meta) (agents.FinalAnswer, bool) {
	items, _, torn, err := openStore(slotSid(m)).readItemsWhole(true)
	if err != nil || torn {
		return agents.FinalAnswer{}, false
	}
	return finalAnswerOf(items), true
}

func finalAnswerOf(items []msp.Item) agents.FinalAnswer {
	// The newest turn is the one that began last: an item of an older one can reach the store late.
	started := map[string]bool{}
	turn := ""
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
			if it.Status == msp.ItemStatusCompleted && !(it.CutOff != nil && *it.CutOff) &&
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
		return agents.FinalAnswer{}
	}
	at, err := time.Parse(time.RFC3339Nano, str(end.RecordedAt))
	if err != nil {
		return agents.FinalAnswer{}
	}
	return agents.FinalAnswer{Text: str(ans.Text), At: at}
}

// ownDelegation reports the parent's own record of handing work to a child: it carries the child's
// id, and is still a step of the parent's turn.
func ownDelegation(it msp.Item) bool {
	switch it.Kind {
	case msp.ItemKindSubagent, msp.ItemKindWorkflow, msp.ItemKindReminderChild:
		return it.ParentSubagentID == nil || *it.ParentSubagentID == ""
	}
	return false
}
