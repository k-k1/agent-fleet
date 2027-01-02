package agents

import (
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// ConversationSaver is an agent that writes down which conversation a session is in, and may fail
// to (claude/unsaved.go).
type ConversationSaver interface {
	// SaveConversation writes a change held in memory, and says what the member has to know about
	// the last one: "" when it is saved.
	SaveConversation(m session.Meta) (unsaved string)
	// HoldConversationSwitch takes a change a hook process could not write.
	HoldConversationSwitch(m session.Meta, live, source string, at time.Time) bool
}
