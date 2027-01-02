package agents

import (
	"errors"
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
	// NoteReported: it was also launched with room for a handover note after the block.
	NoteReported(m session.Meta) bool
	// ResetTyped is the conversation a reset was typed into whose outcome is not known yet, "" for
	// none. NoteResetTyped records it, or drops the note with "". An error is not "none": the note is
	// all that keeps the command from being typed twice.
	ResetTyped(m session.Meta) (string, error)
	NoteResetTyped(m session.Meta, conversation string) error
}

// ManagedResetter is an agent whose Managed conversation is started over by its runtime (ADR 0158).
type ManagedResetter interface {
	// ResetState is the conversation the session is in, and why it cannot be reset now.
	ResetState(m session.Meta) (ResetState, error)
	// HasLeft: a reset took the session out of conversation.
	HasLeft(m session.Meta, conversation string) bool
	// Unstarted: nothing was said yet in the conversation the session is recorded in, and it holds no
	// handover note.
	Unstarted(m session.Meta) bool
	// SendIfIdle starts a turn with prompt only if the session is idle in conversation; no other
	// input can come between the look and the send.
	SendIfIdle(m session.Meta, conversation, prompt string) error
	// ResetConversation starts an empty conversation in place of from. On an error the session
	// stays in from.
	ResetConversation(m session.Meta, from string) error
}

// ResetState is what a Managed session says about a reset.
type ResetState struct {
	Conversation string
	Empty        bool // nothing was said in it
	Queued       int  // inputs that wait and go to the next one
}

// Why a Managed conversation is not reset; anything else reads as not ready.
var (
	ErrResetStopped = errors.New("the session is stopped")
	ErrResetBusy    = errors.New("a turn is running, or input is going in")
	ErrResetAsking  = errors.New("a question waits for the member")
	ErrResetChanged = errors.New("the conversation changed")
)

// ResetBlock composes the project's block for a conversation that starts empty in the same session,
// "" for a session that has none. from is the conversation being left: what is composed counts only
// once the session is no longer in it. Installed by the session layer; nil in a test binary without it.
var ResetBlock func(name, from string) (string, error)

// ConversationLeaver is an agent whose sessions can be reset: it says which conversation the last
// reset left, "" for none.
type ConversationLeaver interface {
	LastLeft(m session.Meta) string
}

// TurnStarted is told that a Managed session began a turn in conversation; nil until installed.
var TurnStarted func(m session.Meta, conversation string)

// PastConversations is an agent that keeps the conversations a reset left apart from its
// Transcript, which is the current one alone.
type PastConversations interface {
	// WithPast is td with them ahead of it, each closed by a divider, in one numbering.
	WithPast(m session.Meta, td TranscriptData) TranscriptData
}
