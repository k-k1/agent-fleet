// Package transcript is the output vocabulary the claude/codex/opencode parsers share
// (docs/log/23 P1-W5). The JSON tags pair with the Console's types; never change them.
package transcript

// CauseAuth is Part.Cause for a failure that clears by signing in again. Every kind's
// classifier sets this one value, because the Console offers its re-authentication route
// (Settings > Agents, on the session's own kind) for it alone.
const CauseAuth = "auth"

// Part is one ordered piece of a turn: rendered text, a faint tool trace, a
// subagent delegation, an AskUserQuestion the user can answer inline, an
// ExitPlanMode plan, or a turn-level failure the agent recorded instead of an answer.
type Part struct {
	Kind string `json:"kind"`           // "text" | "thinking" | "tool" | "delegation" | "question" | "plan" | "userfile" | "error"
	Text string `json:"text,omitempty"` // kind=text/thinking: Markdown / kind=error: the provider's message
	Tool string `json:"tool,omitempty"` // kind=tool/delegation/question/plan/userfile: tool name
	Info string `json:"info,omitempty"` // kind=tool/delegation: short human-facing label / kind=error: error name + HTTP status
	// Cause is kind=error only: the machine-readable reason the Console keys its
	// recovery guidance off ("auth" = signing in again clears it; "cli_warning" = the CLI
	// refused the input itself, e.g. an unknown slash command; "" = no guidance).
	// The label above is the provider's own name and changes between versions, so the
	// Console must not pattern-match it; this field is the stable axis. Optional —
	// an agent that cannot classify its failures simply omits it.
	Cause  string `json:"cause,omitempty"`
	Output string `json:"output,omitempty"` // kind=tool/delegation: output/final result, truncated
	// Command is kind=tool only: a shell tool's whole command (CapOutput-bounded), sent when
	// Info, its first line cut to 80 runes, does not hold all of it. Without it the mirror
	// cannot say what a `bash -c '…'` or a heredoc actually ran.
	Command string `json:"command,omitempty"`
	// CodexExecID marks a Code Mode shell observed in Codex's runtime. The mirror
	// can attach runs that recorded the same ID, even when the shell finished later.
	CodexExecID string `json:"codexExecId,omitempty"`
	// NoShell marks a Code Mode cell that only prints a literal.
	NoShell   bool       `json:"noShell,omitempty"`
	Prompt    string     `json:"prompt,omitempty"`    // kind=delegation: full instruction sent to the child
	AgentType string     `json:"agentType,omitempty"` // kind=delegation: Explore/general-purpose/task name
	Status    string     `json:"status,omitempty"`    // kind=delegation: requested/running/completed/failed
	Model     string     `json:"model,omitempty"`     // kind=delegation: explicitly selected child model
	Questions []Question `json:"questions,omitempty"` // kind=question: AskUserQuestion
	Answer    string     `json:"answer,omitempty"`    // kind=question: the chosen answer text
	// Declined marks kind=question only: claude's tool_result was a decline (Escape out
	// of the modal, e.g. docs/build/92 §92.1.3's preview free-text bug) rather than a genuine
	// answer — Answer then holds claude's own rejection boilerplate, not a pick, and the
	// Console must not render it as an answered card (see QuestionBlock).
	Declined bool `json:"declined,omitempty"`
	// Errored marks kind=plan: the call's tool_result was is_error (the user's rejection, or
	// claude refusing the call). Such a result must never badge the plan as approved: the refusal
	// outside plan mode says "already approved".
	Errored bool   `json:"errored,omitempty"`
	Plan    string `json:"plan,omitempty"`  // kind=plan: ExitPlanMode plan Markdown
	File    string `json:"file,omitempty"`  // kind=tool: edit/write target (openable as a diff)
	Edits   []Edit `json:"edits,omitempty"` // kind=tool: before/after per edit (Edit/Write/MultiEdit)
	// Verb qualifies File for the changed-files list (docs/log/68): "add" | "edit" | "delete".
	// Only a parser that KNOWS says so — codex reads it out of the patch header, and its
	// delete branch carries no Edits at all. Everyone else omits it and EditVerb derives
	// add/edit from the before/after, because "no Edits" must not be read as a deletion
	// (a kind that simply carries no diff bodies would have every file labelled "deleted").
	Verb    string   `json:"verb,omitempty"`
	Files   []string `json:"files,omitempty"`   // kind=userfile: SendUserFile paths, browse-root-relative (openable in a pane)
	Caption string   `json:"caption,omitempty"` // kind=userfile: optional caption the agent attached
	QID     string   `json:"qid,omitempty"`     // kind=question/plan/delegation: tool_use id, so the Console can patch a late-arriving answer (see CollectInteractionAnswers) onto an already-delivered turn

	// ViewImageCallID/ViewImageData carry a codex view_image tool_result's inline
	// "data:image/...;base64,..." payload(s) from the pure rollout parser up to
	// readTranscript, which persists them to a servable file and appends a sibling
	// kind=userfile Part with the result — never serialized to the Console (json:"-"),
	// and cleared once persisted. kind=tool (Tool="view_image") only.
	ViewImageCallID string   `json:"-"`
	ViewImageData   []string `json:"-"`
	// CallID is kind=tool's own tool_use id, for a parser that pairs the call with its
	// result only on request (claude.CollectAllTurns, the Markdown export). Never sent.
	CallID string `json:"-"`
}

// Edit is one before/after pair for an edit-family tool, so the Console can render
// a diff. Write is a single all-added entry (Old=""); MultiEdit is one entry per edit.
type Edit struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// Question mirrors one AskUserQuestion entry (header + prompt + options).
type Question struct {
	// ID identifies the runtime-side Interaction this pending question belongs to
	// (docs/log/27 §5). Only managed-driver sessions fill it, and the Console answers a
	// question that carries an id with a structured POST /respond. A question coming from a
	// TUI (hooks/probe/rollout) leaves it empty and keeps driving the TUI modal through
	// keys/seq. An optional added field, so the existing wire stays compatible.
	ID          string   `json:"id,omitempty"`
	Header      string   `json:"header,omitempty"`
	Question    string   `json:"question"`
	MultiSelect bool     `json:"multiSelect,omitempty"`
	Options     []Option `json:"options,omitempty"`
}

type Option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	// Preview is the mockup / code snippet the agent attached to this option (claude's
	// AskUserQuestion `preview`) so the choices can be COMPARED before one is picked —
	// the material the question is about, not decoration. Dropping it here left the
	// mirror showing two labels whose difference was only visible in the CLI. Whitespace
	// is load-bearing (ASCII box drawings), so it travels verbatim. Optional: the other
	// agents' question tools have no equivalent and simply omit it.
	Preview string `json:"preview,omitempty"`
}

// SourcePeer marks a user turn that ANOTHER SESSION sent into this one (Turn.Source).
// Its home is the Agent's session_injections.go, which owns the whole Source vocabulary
// and stamps most of it by matching what AF itself injected. This one value also has to
// be settable by a PARSER — claude's own cross-session channel delivers messages AF never
// saw, so there is nothing in the injection store to match them against (docs/log/58 §58.16).
// **Two spellings of "peer" would mean the badge appears for one delivery path and not
// the other**, so both sides use this constant.
const SourcePeer = "peer"

// Turn is one displayable conversation turn.
type Turn struct {
	Role  string `json:"role"`  // "user" | "assistant"
	Parts []Part `json:"parts"` // ordered text/tool pieces
	Text  string `json:"text"`  // concatenated text only (for copy / fallback)
	// Source attributes a user turn's origin: "operator" = injected by the fleet operator
	// (an af_write assistant's create_session / send_to_session), "" = the user's own input
	// (composer or raw terminal). Set server-side by matching the operator-injection store
	// (docs/log/30 ②), so the mirror can badge operator-driven prompts distinctly. The full
	// vocabulary lives in the Agent's session_injections.go; SourcePeer is spelled here
	// because a parser sets it straight off the transcript line (see PeerFrom).
	Source string `json:"source,omitempty"`
	// PeerFrom names the SESSION that sent a Source=="peer" turn, when the parser could
	// read it off the line. May be empty: AF's own peer sends put the name in the body's
	// envelope (`[agent-fleet:peer from=…]`), which the Console can read instead. This field
	// is for a delivery that has NO envelope, i.e. claude's own cross-session channel
	// (docs/log/58 §58.16), where `origin.name` is the only place the name comes from.
	PeerFrom string `json:"peerFrom,omitempty"`
	// Notice is what an Agent notice says, as data, for the chat view to word (notice.go). Set
	// with Source, from the same record; nil for a turn whose record has none.
	Notice *Notice `json:"notice,omitempty"`
	// Project marks the user turn the Agent put a project's text in front of (ADR 0158). The chat
	// view folds that text only here: the same marks in another turn are the member's quote.
	Project   bool   `json:"project,omitempty"`
	Model     string `json:"model,omitempty"`     // assistant only: the model that answered
	Effort    string `json:"effort,omitempty"`    // assistant only: reasoning effort/variant (codex reasoning_effort, opencode variant); "" when the agent records none (claude)
	CtxWindow int    `json:"ctxWindow,omitempty"` // assistant only: the model's real context-window size when the agent records it (codex model_context_window; opencode the declared provider limit); 0 = let the Console guess from the model name
	// ContextSnapshot is the session-level reading attached to the last parsed turn.
	// It can mark the context unknown while preserving every turn's billing fields.
	ContextSnapshot *Context `json:"-"`
	Sidechain       bool     `json:"sidechain,omitempty"` // true = a subagent (Task) sidechain turn
	Branch          string   `json:"branch,omitempty"`    // git branch at the time of the turn
	Cwd             string   `json:"cwd,omitempty"`       // working dir at the time of the turn
	// Token usage (assistant only), per event; the Console sums output across a turn's
	// events and takes the last event's input/cache as the context size.
	InTok       int `json:"inTok,omitempty"`
	OutTok      int `json:"outTok,omitempty"`
	CacheRead   int `json:"cacheRead,omitempty"`
	CacheCreate int `json:"cacheCreate,omitempty"`
	// Open marks a turn that can still grow although the session's live state does not say so:
	// the last turn of a subagent its agent reports as running, or the running parent's own
	// newest answer while a subagent turn follows it. In a usage reading it is also the first
	// subagent turn behind a running parent's prompt that no answer shows for yet: that answer
	// can still sort ahead of it. opencode runs a subagent beside the parent's turn and past its
	// end, so later turns can follow it. /output keeps its cursor at the earliest one, and the
	// usage fold records nothing from there on.
	Open bool `json:"-"`
	// Conv is the conversation a usage reading was taken of, set only by a kind whose slot can
	// leave one while the fold holds rows of it back (agents.UsageConversations). Ledger-only.
	Conv string `json:"-"`
	// ConvRecorded: Conv was the slot's recorded conversation when it was read, not one found some
	// other way. Ledger-only.
	ConvRecorded bool `json:"-"`
	// Copied: the call was copied into this conversation by a fork; it ran in the source one.
	// Ledger-only.
	Copied bool `json:"-"`
	// ReqID names the API response this row came out of, for parsers whose agent writes ONE
	// response as several rows and repeats the SAME usage numbers on each of them (claude:
	// thinking, text and tool_use rows share a requestId and every one of them carries the
	// response's final output_tokens). Since output is SUMMED across a turn's events, a
	// parser must leave the usage on one row per response and zero it on the rest — this
	// field is how it tells them apart. Never leaves the Agent (json:"-"): the Console reads
	// the already-deduplicated numbers, and adding a wire field would only invite a second,
	// divergent dedup there. Empty = this kind has one usage record per row.
	ReqID string `json:"-"`
	// Injected: input that arrived while a turn was running and joined it, so it does not end
	// that turn (claude's queued_command).
	Injected bool `json:"-"`
	// UsageKey names a committed provider call independently of its position in
	// the transcript. The usage fold records it once even if earlier rows disappear.
	UsageKey string `json:"-"`
	// CostUSD is the USD cost the agent itself reported for this row (opencode's per-message
	// `cost`: its own catalog price times this LLM call's tokens). Ledger-only, so json:"-":
	// the usage fold writes it as the row's cost_usd, beside — never added to — the
	// cost_est_usd the Agent derives from tokens. 0 = not reported.
	CostUSD float64 `json:"-"`
	// CostOnly marks an accounting row: a billed call with nothing to display, carrying only
	// CostUSD. Only an agents.UsageReader returns one, never the chat. A fold adds its cost to
	// the logical turn it falls in and never lets it open, close or split one — an extra logical
	// turn would renumber every later one past the fold's watermark. AnchorID carries the
	// message's own stable id: a cost-only ledger row is identified by it, not by position.
	CostOnly bool `json:"-"`
	// Route and Billing are the per-call evidence of where this call ran and how it was
	// charged (usagex.Route*/Billing*), read by the parser off the call's own record. Ledger-only
	// (json:"-"). Empty = the transcript does not prove it; the usage fold must never fill the
	// gap from the session's current settings.
	Route   string `json:"-"`
	Billing string `json:"-"`
	// Connection is the per-call binding of the credential that served the call (ADR 0138 D5b,
	// internal/credbind), under the same rule as Route: only from the call's own record.
	Connection string `json:"-"`
	TS         string `json:"ts"` // RFC3339 from the transcript line, "" if absent
	// ExactTS is TS with the fraction the agent recorded, set only by a parser that writes TS to the
	// second (opencode). TS keeps the second there because the usage ledger's row keys and
	// watermarks are built from it and compared as text: another format would count recorded calls
	// again. Served by GET /answer-turns alone.
	ExactTS string `json:"-"`
	Idx     int    `json:"idx"` // transcript line index — a stable render key
	// AnchorID is the AGENT's own stable identifier for this turn, opaque to the Console:
	// claude = message uuid, codex = turn id, opencode = message id ("msg_…"). It is the
	// handle "branch from this message" (docs/log/55) passes back to POST /fork {"at": …}.
	// Idx cannot serve: it is a line/message ordinal that moves under compaction, and a
	// branch taken from a silently shifted point looks entirely plausible to the user.
	// Empty = this kind has no such id (or the row predates it) — the Console then hides
	// the affordance for that turn instead of guessing.
	AnchorID string `json:"anchorId,omitempty"`
	// EndTS is when an assistant turn FINISHED (RFC3339). The Console shows a block's
	// end time in its footer, not its start: a turn that runs tools for minutes would
	// otherwise be stamped with the moment the model began (its first thinking/tool
	// event), which reads as the wrong date entirely on a long turn.
	// Agents that write one turn as MANY rows (claude, codex) leave this empty — the
	// Console folds those rows into one block and the last row's TS already is the end.
	// It is for agents that record a whole turn as a SINGLE row (opencode's message,
	// copilot's turn_start…turn_end span), where TS alone can only be the start.
	// "" = unknown; the Console falls back to TS.
	EndTS string `json:"endTs,omitempty"`
	// Compact: this "turn" is claude's auto-compaction summary (jsonl isCompactSummary),
	// written as a user message. The Console shows it as a collapsible "context compacted"
	// block instead of a normal user prompt.
	Compact bool `json:"compact,omitempty"`
	// Reset: this "turn" is the divider where a conversation of the session ended and the next
	// began; ResetGone says that the one above it can no longer be read.
	Reset bool `json:"reset,omitempty"`
	// Left, on a divider, is the conversation above it; Note what was handed over from it.
	Left      string `json:"-"`
	Note      string `json:"note,omitempty"`
	ResetGone bool   `json:"resetGone,omitempty"`
}

// Context is a session-level reading reported by the agent. The Console draws
// the total against the window when it uses this reading instead of the
// transcript's token breakdown.
type Context struct {
	Tokens int    `json:"tokens"`       // current context fill (agent-reported estimate)
	Window int    `json:"window"`       // context-window size the fill is against
	At     string `json:"at,omitempty"` // RFC3339 scrape time (staleness hint)
	// Preferred overrides older per-turn usage, including when the value is unknown.
	Preferred    bool   `json:"preferred,omitempty"`
	Unknown      bool   `json:"unknown,omitempty"`
	Model        string `json:"-"`
	WindowSource string `json:"-"`
	Incomplete   bool   `json:"-"`
}

// LatestContextSnapshot is the session-level reading attached by the parser.
func LatestContextSnapshot(turns []Turn) *Context {
	if len(turns) == 0 {
		return nil
	}
	return turns[len(turns)-1].ContextSnapshot
}

// Task is a ToDo task reconstructed from the transcript's Task tool calls. Unlike
// TodoWrite (which resends the whole list each time), TaskCreate/TaskUpdate are
// incremental.
type Task struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Active  string `json:"activeForm,omitempty"`
	Status  string `json:"status"` // pending | in_progress | completed
}
