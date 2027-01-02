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

func (agentImpl) ConversationEmpty(m session.Meta) (bool, bool) {
	lines, ok := TranscriptLinesChecked(LiveSID(session.UUID(m.Dir, m.Name)))
	return ok && !HasConversation(lines), ok
}

func (agentImpl) ResetReported(m session.Meta) bool {
	return resetHooked.Read(session.UUID(m.Dir, m.Name)) != ""
}

// noteHooks is the launch record of a process with a hook for the note's part.
const noteHooks = "2"

func (agentImpl) NoteReported(m session.Meta) bool {
	return resetHooked.Read(session.UUID(m.Dir, m.Name)) == noteHooks
}

func (agentImpl) ResetTyped(m session.Meta) (string, error) {
	return resetTyped.Lookup(session.UUID(m.Dir, m.Name))
}

func (agentImpl) NoteResetTyped(m session.Meta, conversation string) error {
	slot := session.UUID(m.Dir, m.Name)
	if conversation == "" {
		resetTyped.Remove(slot)
		return nil
	}
	return resetTyped.Put(slot, conversation)
}

// noteResetLaunch is BuildLaunch's part: what the new process reports, and nothing on its way.
func noteResetLaunch(slot string, hooked bool) {
	resetTyped.Remove(slot)
	if hooked {
		resetHooked.Write(slot, noteHooks)
	} else {
		resetHooked.Remove(slot)
	}
}
