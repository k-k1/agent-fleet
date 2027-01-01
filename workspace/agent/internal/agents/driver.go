// Driver-layer types (docs/log/27 §3-§6). The seam for adding thread-level control (write)
// and subscription (live) on top of the read layer (the Agent interface) while leaving that
// layer intact. These types plus the HTTP entry points (POST /sessions/{name}/turn and
// /respond, session_turn.go in package main) are the whole contract the managed drivers
// (opencode serve, codex app-server) implement.
//
// The TUI route (the classic TUI inside tmux) does not implement ThreadHandle — a TUI has no
// Events/Snapshot to offer, so rather than force the interface onto it the /turn handler
// delegates straight to the existing tmux path (type+submit / send-keys in session_io.go).
// Console makes the same call for either driver.
package agents

import (
	"errors"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// TurnInput is the payload of Send (the turn/start equivalent) and Steer (turn/steer).
type TurnInput struct {
	Prompt string
	// Attachments are absolute paths of files attached to this turn (docs/log/27 §10: managed
	// attaches through the API instead of pasting into tmux). On the TUI route Console still
	// weaves the paths into the prompt body, so only a managed driver interprets this field
	// (codex turn/start input items, opencode serve file parts).
	Attachments []string
	// ClientMessageID is the AF-issued idempotency key (§4): it makes a resend, or a double
	// submission after a reconnect, idempotent. The ledger that backs it holds operational
	// metadata only, never conversation content (§9.5).
	ClientMessageID string
	// Origin is who this input came from (ADR 0105 decision 1). Every constructor of a
	// TurnInput sets it; the stop rules read it to tell the member's own input from the rest.
	Origin Origin
	// Schedule names the scheduled run a schedule-origin input belongs to, so a held prompt
	// that is dropped before it runs can be recorded against that run (heldpeers.go). Empty
	// for every other origin, and for a Control Plane that does not send it.
	Schedule ScheduleRef
	// RunAt is when the scheduled run of this input began, by the Agent's clock. It can be well before
	// the input is queued. Zero when the Control Plane does not name it.
	RunAt time.Time
	// Instr is the instruction-ledger row an operator or scheduled input fulfils (chatx), so a
	// held input is found by its row whatever id the driver gives it, and a drop names the row.
	// Empty for input that owes no report.
	Instr string
	// OwnTurn keeps the input out of a running turn: it waits in the queue for one of its own. For an
	// input whose outcome somebody waits for, because a steer without a clear answer has none and is
	// repeated from the queue.
	OwnTurn bool
	// Draft names what the text was drafted from, nil for text nobody drafted (draftlapse.go).
	Draft *DraftRef

	// queuedAt is when a held input was first queued, kept across a restart (heldpeers.go).
	queuedAt time.Time
	// restored marks a held input DeliverHeld sends again after a restart.
	restored bool
	// kept marks an input held whatever its origin says (TurnQueue.CommitKeeping).
	kept bool
	// onDisk: the input's held file was written. Whoever removes it first owns the input: the
	// queue's Commit (it runs) or a drop (it is reported as not run), never both.
	onDisk bool
	// judged answers for the draft while JudgeDraftAhead is in force.
	judged *bool
}

// ScheduleRef identifies one scheduled run: the schedule and the slot it fired for (RFC 3339).
type ScheduleRef struct {
	ID   string `json:"id,omitempty"`
	Slot string `json:"slot,omitempty"`
}

// Origin kinds. The spelling is the mirror's injection-badge vocabulary (sessionx
// TurnSource*), plus "member" for the input the badge leaves unmarked, so a driver, the
// messages payload and the Console name an origin the same way.
const (
	OriginMember         = "member"
	OriginPeer           = "peer"
	OriginSpawn          = "spawn"
	OriginOperator       = "operator"
	OriginSchedule       = "schedule"
	OriginScheduleManual = "schedule-manual"
	OriginDiscord        = "discord"
	OriginSlack          = "slack"
	OriginAutoResume     = "auto-resume"
	OriginNotice         = "notice"
	OriginMCP            = "mcp"
	OriginQueue          = "queue"
)

// Origin says where a TurnInput came from.
type Origin struct {
	Kind string `json:"kind"`
	// From names the sending session for OriginPeer and the parent for OriginSpawn; empty
	// otherwise.
	From string `json:"from,omitempty"`
}

// IsMember reports whether the input is what a person typed as this session's user: the
// Console's own composer and the chat bridge (ADR 0105 decision 1). An empty Kind is not
// member input: a constructor that forgot to set it must not end a stop episode.
func (o Origin) IsMember() bool {
	switch o.Kind {
	case OriginMember, OriginDiscord, OriginSlack:
		return true
	}
	return false
}

// ThreadSettings is a dynamic settings update (§9.4-3: changing the model/effort of a
// running session is possible only under managed). An empty field means "leave unchanged".
type ThreadSettings struct {
	Model       string
	Effort      string
	Mode        string // "plan" | "normal" (same vocabulary as TranscriptData.Mode)
	ClearModel  bool   // explicit reset to the runtime/provider default
	ClearEffort bool   // explicit reset to the selected model's default
}

// InteractionKind names what an Interaction is asking for.
//
// Plan confirmation is still future work; the two that exist differ in what the operator is
// being asked, not merely in wording. A QUESTION asks the member to choose an answer, and the
// agent carries on either way. An APPROVAL asks whether a tool may run, and refusing it stops
// that tool — so it carries the subject (the command, the tool, the parsed argv of each stage)
// rather than a list of options, and its reply is allow/deny rather than an answer.
const (
	InteractionQuestion = "question"
	InteractionApproval = "approval"
)

// Interaction generalises approval, question and plan confirmation (§5).
//
// The form of a question is carried as a transcript.Question list, the same as the existing
// Pending UI — claude's AskUserQuestion puts several questions in one modal, so that shape
// fits reality better than the single Options of design §5. An approval carries Approval
// instead: folding it into a two-option question would discard everything the member needs to
// decide with (ADR 0095 decision 13).
type Interaction struct {
	ID   string
	Kind string // InteractionQuestion | InteractionApproval (future: "plan")
	// Prompt is the explanation that ran before the question (the mirror's pendingText). For
	// an approval it is the one-line subject, so a surface that only knows how to render text
	// still says something true.
	Prompt    string
	Questions []transcript.Question // Kind == InteractionQuestion
	// Permission marks a question that really asks whether a tool may run: the runtime lists its own
	// options for that, so it cannot be an InteractionApproval, and an answer can grant more than once.
	Permission bool
	Approval   *ApprovalRequest // Kind == InteractionApproval
}

// ApprovalRequest is what the member is being asked to allow, for an Interaction of kind
// approval. Every field is optional except Summary: a kind that can only say "this tool wants
// to run" still produces a usable card, and a kind that knows more fills more in.
type ApprovalRequest struct {
	// Summary is the one line the card leads with — the command for a shell approval, the
	// tool name otherwise. Never empty.
	Summary string `json:"summary"`
	// Tool is the tool's own name, when the runtime reports one separately from the command.
	Tool string `json:"tool,omitempty"`
	// Command is the shell command line as the agent wrote it, unparsed.
	Command string `json:"command,omitempty"`
	// Stages are the parsed argv of each stage of a pipeline, in order. A member approving
	// `a | b` is approving both, and only the parsed form shows what the second one is.
	Stages [][]string `json:"stages,omitempty"`
	// ProtectedWrite marks a write the runtime itself considers dangerous.
	ProtectedWrite bool `json:"protectedWrite,omitempty"`
	// JudgeEscalated marks an approval a runtime-side judge escalated to the member rather
	// than deciding itself — worth showing, because it means the runtime was unsure.
	JudgeEscalated bool `json:"judgeEscalated,omitempty"`
}

// Decision is the reply verb for an Interaction (§5).
type Decision string

const (
	DecisionAllow  Decision = "allow"
	DecisionDeny   Decision = "deny"
	DecisionCancel Decision = "cancel"
	DecisionAnswer Decision = "answer" // question kind: Answers carries the body
)

// Scope is how long an allow/deny decision sticks (§5).
type Scope string

const (
	ScopeOnce   Scope = "once"
	ScopeTurn   Scope = "turn"
	ScopeThread Scope = "thread"
)

// InteractionAnswer is one question's answer inside a reply. A multi-question form
// (claude AskUserQuestion) replies with one entry per question, in order.
type InteractionAnswer struct {
	Text    string `json:"text,omitempty"`    // free text (the "Type something" entry)
	Options []int  `json:"options,omitempty"` // option indexes (several when multi-select)
}

// InteractionReply is the wire body of POST /sessions/{name}/respond and the
// argument of ThreadHandle.Respond.
type InteractionReply struct {
	ID       string              `json:"id"`
	Decision Decision            `json:"decision"`
	Scope    Scope               `json:"scope,omitempty"`
	Answers  []InteractionAnswer `json:"answers,omitempty"`
	// Strict: a prompt that somebody else settled first is ErrInteractionNotPending also where the
	// driver otherwise reports success, for a caller that records which answer was given.
	Strict bool `json:"-"`
}

// TurnState is a state of the turn state machine (§4). It is projected onto the existing
// WireLive vocabulary (working / idle / question / compacting); the wire contract is unchanged.
type TurnState string

const (
	TurnQueued             TurnState = "queued" // ClientMessageID assigned, not yet handed to the runtime
	TurnStarting           TurnState = "starting"
	TurnRunning            TurnState = "running"
	TurnWaitingInteraction TurnState = "waiting_interaction"
	TurnInterrupting       TurnState = "interrupting"
	TurnCompleted          TurnState = "completed"
	TurnFailed             TurnState = "failed"
	TurnCancelled          TurnState = "cancelled"
	TurnUnknown            TurnState = "unknown" // the honest state on a disconnect — settled by the §6 procedure
	// TurnAborted is a turn that died before producing an answer but can carry on if it is
	// resent (dropped connection, transient rate limit). It is kept apart from TurnFailed
	// because a failure a resend cannot fix (out of credit, prompt too long) and an
	// interruption a resend does fix call for opposite actions from the operator
	// (docs/log/47).
	TurnAborted TurnState = "aborted"
)

// Event is a live notification from a managed runtime. The vocabulary is deliberately broad,
// since it settles alongside the subscription implementations. Events are never replayed (no
// EventReplay) — a gap is recovered by Snapshot reconciliation (§6).
type Event struct {
	Kind        string // "turn_state" | "interaction" | "settings" (extended as drivers land)
	TurnState   TurnState
	Interaction *Interaction
	Settings    *ThreadSettings
}

// ThreadSnapshot is the reconciliation (§6) view of where a thread stands: the material for
// settling the turn state against the native history (the read layer) after a disconnect or a
// daemon restart.
type ThreadSnapshot struct {
	TurnState   TurnState
	Interaction *Interaction // its contents while waiting_interaction
	Settings    ThreadSettings
}

// ThreadHandle is the per-thread write/subscribe surface (§3). Driver.Resume returns it, and
// it does not know where the process runs (app-server / serve / which generation).
type ThreadHandle interface {
	Send(in TurnInput) error  // the turn/start equivalent
	Steer(in TurnInput) error // the turn/steer equivalent (extra input into a running turn)
	// Interrupt is the Console's stop (ADR 0105 decisions 1-3): a first stop ends the running
	// turn and the queue continues; a stop inside the stop episode, or one with
	// DiscardQueue, also discards everything still cancellable and reports it.
	Interrupt(opts InterruptOpts) (InterruptResult, error)
	// RemoveQueued takes one queued entry out by id while it is cancellable (decision 5):
	// ErrAlreadyStarted once it is committed, ErrNotQueued for an id the queue does not hold.
	RemoveQueued(id string) (QueueItem, error)
	// DismissDiscard drops a kept discard once the member restored or dismissed it
	// (decision 4). false when it is already gone.
	DismissDiscard(id string) bool
	UpdateSettings(s ThreadSettings) error
	Respond(reply InteractionReply) error
	Events() <-chan Event
	Snapshot() (ThreadSnapshot, error)
}

// LiveHandles is implemented by a Managed driver that can return a session's handle without
// starting anything. The /turn queue edits (remove, dismiss_discard) use it: the queue and the
// kept discards live with the handle, so a session whose runtime is down has none, and Resume
// would start a daemon or a host only to answer "nothing there". nil, false = no live handle.
type LiveHandles interface {
	LiveHandle(m session.Meta) (ThreadHandle, bool)
}

// LiveInteractionHandles is implemented by drivers whose interactions belong
// to a particular running process. Answering one must never start a new child.
type LiveInteractionHandles interface {
	LiveInteractionHandle(m session.Meta) (ThreadHandle, bool)
}

// DurableQueueRemover lets a session edit saved input without starting a child.
type DurableQueueRemover interface {
	RemoveDurableInput(m session.Meta, id string) (QueueItem, error)
}

// TerminalResponder is implemented by a driver that can answer a Terminal (CLI) slot's pending
// Interaction by id through the runtime's own API instead of keys into the pane (the TUI follows
// the answer). A slot it cannot reach that way returns ErrTerminalRespond, and the Console keeps
// driving the modal with keys.
type TerminalResponder interface {
	RespondTerminal(m session.Meta, reply InteractionReply) error
}

// ErrInteractionNotPending: the Interaction a respond named is not waiting for an answer (already
// answered, cancelled, or forgotten by the runtime). Drivers wrap it with the id; the respond
// handler maps it to the interaction_not_pending code, which the Console words per language.
var ErrInteractionNotPending = errors.New("interaction is not pending")

// ErrReplyNotTaken: the reply did not reach the runtime, or the runtime refused it, so nothing was
// answered. An error with neither this nor ErrInteractionNotPending says nothing about that.
var ErrReplyNotTaken = errors.New("the runtime did not take the reply")

type replyNotTaken struct{ error }

func (e replyNotTaken) Unwrap() error        { return e.error }
func (e replyNotTaken) Is(target error) bool { return target == ErrReplyNotTaken }

// ReplyNotTaken marks err as ErrReplyNotTaken and keeps its message, which the member reads.
func ReplyNotTaken(err error) error { return replyNotTaken{err} }

// ErrTerminalRespond: this Terminal slot has no API route for its pending Interaction.
var ErrTerminalRespond = errors.New("this terminal session cannot be answered by id")

// ErrDeliveryUnconfirmed: a Send or Steer wrote the input to the runtime and then lost the
// runtime's acknowledgement (a timeout, or the connection closing first), so the input may
// already be in the session. A driver wraps its own error with it only once the command is on
// the wire; a failure before that stays plain, because nothing was delivered. runtimeFailure
// answers it 502 delivery_unconfirmed, the code the CP's memo send and the Console's send
// dialog already read as "check the session before sending again"; a plain runtime failure
// reads as a refusal there.
var ErrDeliveryUnconfirmed = errors.New("the input was written to the agent runtime but its acknowledgement did not arrive; it may already be in the session, so check before sending again")

// QueueingSender is implemented by a handle whose Send can hold input behind a running turn.
// SendQueued is Send that also says which happened: queued = true when the input waits in the
// driver's queue for the running turn to end, false when it went to the runtime as a turn of
// its own. A sender that is not watching (a peer session) needs the difference — a queued
// message has not been seen yet, and a model that proceeds as if it had goes wrong.
type QueueingSender interface {
	SendQueued(in TurnInput) (queued bool, err error)
}

// Capabilities is the capability declaration Console renders from (§3.1). Console holds no
// `kind == "codex"` branch; it derives the affordances from here, the same discipline that
// folded 50 kind branches in agents.go into Caps.
type Capabilities struct {
	// ProcessModel names where the turn actually runs. "shared-daemon" and "per-session-child"
	// cover a real OS process (a daemon this Agent talks to over RPC, or a child it owns
	// outright); "tui" is the classic pane route. "in-process" (ADR 0093 decision 4, lcpp) is
	// the fourth value: no child process and no daemon at all — Resume returns a goroutine +
	// channels living inside this very Agent process. ProcessModel does not reach the wire
	// (confirmed in the ADR's Review: no Console reader exists for it today) — a managed
	// driver fills it purely for whoever reads Capabilities in-process; adding this value does
	// not change that.
	ProcessModel    string // "shared-daemon" | "per-session-child" | "tui" | "in-process"
	Steer           bool
	Fork            bool
	DynamicModel    bool
	DynamicEffort   bool
	DynamicMode     bool
	Permissions     bool // supported Interaction kind (approval)
	Questions       bool // supported Interaction kind (question)
	EventReplay     bool // expected false for all kinds → recovery is snapshot reconciliation (§6)
	EphemeralThread bool // isolated one-shot thread (room for chat integration, §9.3)
	TUIAttach       bool // OpenCode only (attach a TUI to serve without stopping it)
}

// Driver is the per-kind managed implementation (§3): it inherits the read layer (Agent) as
// is and adds thread-level control and subscription.
type Driver interface {
	Agent
	Capabilities() Capabilities
	Resume(m session.Meta) (ThreadHandle, error) // starts a new thread when there is none
}
