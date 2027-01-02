package claude

// The reset of a coordinator's conversation from the Console (ADR 0158): /clear typed for the
// member. The change is the SessionStart hook's to record, as for one typed by hand.

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var (
	// resetHooked marks a slot whose claude was launched with the hook that gives the block after
	// /clear. A process from before it reports nothing the block could follow.
	resetHooked = agents.NewSidStore("claude-reset-hook")
	// resetTyped is the conversation /clear was typed into. It stays until the next launch, which
	// ends whatever is still on its way into the old process.
	resetTyped = agents.NewSidStore("claude-reset-typed")
)

var _ agents.TerminalResetter = agentImpl{}

func (agentImpl) ResetCommand() string { return "/clear" }

func (agentImpl) ConversationID(m session.Meta) string { return LiveSID(session.UUID(m.Dir, m.Name)) }

func (agentImpl) ConversationEmpty(m session.Meta) bool {
	lines, _, _ := TranscriptRead(session.UUID(m.Dir, m.Name))
	return !HasConversation(lines)
}

func (agentImpl) ResetReported(m session.Meta) bool {
	return resetHooked.Read(session.UUID(m.Dir, m.Name)) != ""
}

func (agentImpl) ResetTyped(m session.Meta) string {
	return resetTyped.Read(session.UUID(m.Dir, m.Name))
}

func (agentImpl) NoteResetTyped(m session.Meta, conversation string) {
	if slot := session.UUID(m.Dir, m.Name); conversation == "" {
		resetTyped.Remove(slot)
	} else {
		resetTyped.Write(slot, conversation)
	}
}

// noteResetLaunch is BuildLaunch's part: what the new process reports, and nothing on its way.
func noteResetLaunch(slot string, hooked bool) {
	resetTyped.Remove(slot)
	if hooked {
		resetHooked.Write(slot, "1")
	} else {
		resetHooked.Remove(slot)
	}
}
