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

// TerminalResetter is an agent whose Terminal (CLI) conversation is started over by a command typed
// into its input box (ADR 0158). The change itself is recorded as a typed command's is: by the
// agent's own hook.
type TerminalResetter interface {
	// ResetCommand is what is typed.
	ResetCommand() string
	// ConversationID is the conversation the session is in now.
	ConversationID(m session.Meta) string
	// ConversationEmpty: nothing was said in it, so there is nothing to reset. known is false when
	// it could not be read whole, which is not the same as empty.
	ConversationEmpty(m session.Meta) (empty, known bool)
	// ResetReported: the running process was launched so that a reset is followed by the project
	// block again.
	ResetReported(m session.Meta) bool
	// ResetTyped is the conversation a reset was typed into whose outcome is not known yet, "" for
	// none. NoteResetTyped records it, or drops the note with "". An error is not "none": the note is
	// all that keeps the command from being typed twice.
	ResetTyped(m session.Meta) (string, error)
	NoteResetTyped(m session.Meta, conversation string) error
}
