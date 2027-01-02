// Package agents is the type layer of the coding-agent abstraction: the Agent interface and
// its input/output types. It depends on internal/session and internal/transcript only; the
// implementations (claude/opencode/codex/shell/ssm) and the registry live elsewhere, so every
// kind can import this package without a cycle.
package agents

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// DirGoneErr is the "can't (re)launch — working dir removed" error shared by the
// agents that require their real project dir (claude/opencode/codex).
func DirGoneErr(dir string) error {
	return fmt.Errorf("作業フォルダが存在しないため再開できません: %s", dir)
}

// ErrSSMNoTarget is returned when an ssm session has no connection target recorded.
var ErrSSMNoTarget = errors.New("SSM セッションの接続先が指定されていません")

// --- Whether to skip the permission prompt (docs/log/76) ---------------------------
//
// The fleet default is to skip it: --dangerously-skip-permissions for claude, and the
// equivalent flag for the other kinds (cursor --force / copilot --allow-all / kiro
// --trust-all-tools / agy --dangerously-skip-permissions). The container is itself a sandbox,
// and a TUI stopped on an approval dialog could not be answered from the Console at the time.
// docs/log/76 makes it the USER's choice, with the default unchanged (true).
//
// The value resolves through three layers; the first one that decides wins:
//
//	1. session.Meta.SkipPermissions — set for this session alone at launch
//	2. ui-prefs agentLaunchDefaults[kind].skipPermissions — the per-kind default under
//	   Settings > Agents
//	3. true — as before
//
// Layer 2 is read in-process rather than over HTTP so the same default reaches the launch
// paths that do not come from the Console (MCP create_session, scheduled execution, restart,
// fork, recreate). Resolving it on the Console side only would give "turned off in the
// settings, yet the scheduled session alone runs with bypass".

// SkipPermissionsPref is the ui-prefs lookup seam (layer 2); package main plugs the real
// implementation (ui_prefs.go's skipPermissionsPref) in at startup. ok=false means the kind
// has no setting. No default value is written here, so that a build which cannot read prefs
// (tests) still falls the old way — the resolution default belongs to SkipPermissions.
var SkipPermissionsPref = func(kind string) (v bool, ok bool) { return false, false }

// SkipPermissions resolves the three layers for m. "A plan launch shows the approvals" is
// each kind's own decision in buildProgram/spawn (it has to be handled together with adding
// the plan flag), so it is not consulted here — this function answers the user's choice only.
func SkipPermissions(m session.Meta) bool {
	if m.SkipPermissions != nil {
		return *m.SkipPermissions
	}
	if v, ok := SkipPermissionsPref(m.Kind); ok {
		return v
	}
	return true
}

// BypassPermissions folds in plan mode: a plan launch drops bypass whatever the kind is
// (starting in plan is pointless when every tool is auto-approved). Each kind's BuildLaunch /
// Driver.Resume calls this to decide "add the bypass flag?" from a single bool.
func BypassPermissions(m session.Meta) bool {
	return m.Mode != "plan" && SkipPermissions(m)
}

// Coding-agent abstraction. A session's "kind" (claude/opencode/codex/shell/ssm)
// used to be a bare string branched on in ~50 places — a new agent meant touching
// every switch/if. This package makes kind a canonical const list (now
// session.Kind*, internal/session) and folds the per-kind behavior behind an
// Agent interface + registry, so the diverging logic (how to launch the tmux
// program, what live state to surface, which capabilities exist) lives in ONE
// implementation per agent. Adding an agent = one Agent impl + one registry
// entry. The wire contract (session.Session/session.Meta JSON, HTTP shapes) is
// unchanged: the field VALUES are computed exactly as before, only the dispatch moved.

// Caps flags the optional features a kind supports, replacing the scattered
// `kind == "claude"` guards at the HTTP endpoints.
type Caps struct {
	CanFork       bool // POST /fork — copy the conversation into a new session (claude)
	CanTranscript bool // GET /output & /messages — read the jsonl transcript (claude)
	UsesLabel     bool // set a claude --name display label at create/recreate (claude)
	// PermissionChoice marks the kinds where the user may choose whether to skip the
	// permission prompt (docs/log/76). The condition for setting it is that a pending
	// approval can be ANSWERED from the Console: dropping the flag works for any kind, but a
	// session stopped on an approval dialog that exists only in the pane (or not even there,
	// for managed) is, to the user, silently frozen. Set it only for kinds where that path
	// was measured — never claim an unverified cap.
	PermissionChoice bool
	// CanForkAt narrows CanFork: POST /fork {"at": …} can branch at a PAST turn instead
	// of copying the whole conversation (docs/log/55). Implies the kind also implements
	// ForkAtResolver and fills transcript.Turn.AnchorID. Never true without CanFork.
	CanForkAt bool
	// ManagedOnly marks a kind that has NO Terminal(CLI) route at all (ADR 0093 decision 2 —
	// lcpp is the first: there is no tmux pane program to launch, only a managed runtime this
	// process owns in-process). Setting it changes three things: BuildLaunch is expected to
	// always error, POST /sessions/{name}/driver refuses a "tui" target with 400
	// (driver_unsupported) instead of switching, and POST /sessions (create) defaults an
	// unspecified driver to "managed" instead of "tui". The zero value (false) is "has a
	// terminal route like every other kind today" — leave it unset unless a kind truly has no
	// pane program, or these three places start behaving differently for it.
	ManagedOnly bool
	// ManagedDefault marks a kind where tui vs managed is a real choice and a caller that
	// cannot drive a pane (MCP create_session, the scheduler) should get managed when it names
	// no driver. A ManagedOnly kind needs no flag: it has nothing else.
	ManagedDefault bool
	// MCPClient says whether the kind's sessions receive af's MCP servers, and so whether an
	// MCP definition may be scoped to it (mcpreg.ServedKinds, the CP's admin validation). The
	// zero value reads "unverified", never "no": a kind that has not said is not refused
	// quietly — the catalog test fails instead.
	MCPClient Tri
}

// Tri is a capability answer that keeps "not measured" apart from "measured: no". The zero
// value is TriUnverified, so a field a kind never set cannot be read as "unsupported".
type Tri string

const (
	TriUnverified Tri = ""
	TriYes        Tri = "yes"
	TriNo         Tri = "no"
)

// Wire is the value the kind catalog serves: "yes" / "no" / "unverified".
func (t Tri) Wire() string {
	if t == TriUnverified {
		return "unverified"
	}
	return string(t)
}

// LaunchOpts carries the per-launch inputs that aren't in session.Meta.
type LaunchOpts struct {
	SSMForce bool // ssm: force re-login (logout+login) instead of reusing a cached token
}

// LaunchPlan is what an Agent hands back to startSessionTmux: the pane program and
// the directory to launch it in (which may differ from meta.Dir — shell/ssm fall
// back to home).
type LaunchPlan struct {
	Program string
	Cwd     string
	// Env is KEY=VALUE pairs injected into the pane process via `tmux new-session
	// -e` (verified to reach the pane process on the image's tmux 3.3a). Secrets
	// belong here, NOT prefixed onto Program — a command-string prefix lands in
	// /proc/*/cmdline and tmux's pane_start_command, readable by anything in the
	// container.
	Env []string
	// Notices are user-visible facts the launch itself caused (the Notice* keys). The
	// caller records them for the mirror; nil for a launch that has nothing to say, which
	// is every kind but the ones that name a notice below.
	Notices []string
	// OnStarted, when set, runs after the pane has actually started. A launch that leaves
	// state meaning "first launch not finished" clears it here rather than while the plan is
	// built: a failure between the two (tmux new-session) must leave the state for the retry.
	// It must be idempotent: the caller runs it again once after a failure, and when it still
	// fails the caller stops the pane and fails the launch, so the retry starts from the
	// same state.
	OnStarted func() error
}

// Notice keys a LaunchPlan can carry. The Console owns the wording per key.
const (
	// NoticeTranscriptRestored: the conversation log was gone and the Agent's backup copy
	// was put back. Reported only for a restore that succeeded.
	NoticeTranscriptRestored = "transcript_restored"
)

// LiveInfo is the slice of a wire Session whose values depend on the kind and live
// state. wireSession fills the static fields and asks the agent for this.
type LiveInfo struct {
	UsageLimitWait bool
	State          string                // claude/opencode/codex live state; "" for shell/ssm
	RemoteURL      string                // claude Remote Control URL, "" otherwise
	Context        *session.ContextUsage // context fill; nil = sessionx derives it from Transcript()
	Resumable      bool                  // false = stopped agent whose working dir is gone
	// BackgroundBusy: the state does not say it, but work goes on. An idle session whose earlier
	// turn left something running, or one that shows a question while its turn runs on.
	BackgroundBusy bool
	// BackgroundBusyReason names WHAT is running (claude.BGReason*): "process" | "subagent"
	// | "shell". "" when nothing is. Display-only — the badge lights on BackgroundBusy.
	BackgroundBusyReason string
	// LastSay is the opening line of the agent's newest utterance, already folded to one
	// line and capped (claude.TailFacts). "" leaves it to sessionx, which derives it from
	// Transcript() for the kinds that do not read it themselves (overview_facts.go).
	LastSay string
	// TokenSpends is each recent reply's newly-consumed tokens, oldest first — the trend the
	// overview card draws. nil leaves it to sessionx, as for LastSay.
	TokenSpends []int
}

// AttachmentInstructor is a kind whose CLI needs its own words in front of the paths of attached
// files, as the Console's buildImagePrompt writes them.
type AttachmentInstructor interface{ AttachmentInstruction() string }

// AttachmentEcho is a kind whose logged user turn holds more than the prompt of a Managed input
// that had attachments: their paths, or the CLI's own tags for them.
type AttachmentEcho interface {
	// PromptOfTurn takes off the end of a logged text exactly what these attachments add to it.
	// ok is false when the text does not end that way, or when they add nothing.
	PromptOfTurn(text string, attachments []string) (prompt string, ok bool)
}

// Agent is the per-kind behavior seam. Implementations are stateless value types
// (the registry holds one of each); all session state is derived from the passed
// meta and the on-disk stores.
type Agent interface {
	Kind() string
	Caps() Caps
	// BuildLaunch returns the tmux pane program + launch dir for m, or an error when
	// the session can't start (e.g. its working dir is gone). The common tmux
	// plumbing + toolchain prefix is applied by startSessionTmux.
	BuildLaunch(m session.Meta, opts LaunchOpts) (LaunchPlan, error)
	// WireLive computes the live-dependent Session fields for the sessions list.
	WireLive(m session.Meta, alive bool) LiveInfo
	// ClearResume forgets any captured per-slot resume id so recreate starts a fresh
	// conversation. No-op for agents that pin their own session id (claude) or keep
	// no resume state (shell/ssm).
	ClearResume(sid string)
	// Transcript returns the session's full chronological chat turns (normalized to the
	// common transcript.Turn model) plus diagnostics and the reconstructed ToDo list, for agents
	// whose native store isn't claude's <sid>.jsonl (codex rollout, opencode SQLite).
	// ok=false means the agent has no generic transcript source — claude uses its own
	// jsonl path in handleSessionMessages instead. The generic /messages handler windows
	// the turns and surfaces the tasks.
	Transcript(m session.Meta) (TranscriptData, bool)
}

// GracefulStopper is an optional Agent capability: a chance for the CLI to
// exit on its own terms before the pane is hard-killed. agy needs it because
// v1.1.4 flushes its cwd→conversation map (the resume-UUID source) ONLY on a
// graceful exit (measured in the integration E2E — docs/log/32); kill-session
// would lose the id for good. Returning true means the tmux session already
// ended and the caller must skip its own kill.
type GracefulStopper interface {
	GracefulStop(m session.Meta) bool
}

// ManagedRuntime is an optional Agent capability: the kind keeps Managed runtime handles, keyed
// by session name, and sessionx reaches them only through this. Every kind with a Managed route
// (Caps().ManagedOnly / ManagedDefault, or a managedDrivers entry) must implement it — a kind
// that does not reads as stopped and idle, and stop / halt / archive leave its runtime running
// (sessionx's TestManagedRuntimeFollowsCaps).
type ManagedRuntime interface {
	ManagedRuntime() ManagedRuntimeOps
}

// SlotPurger is implemented by a kind that keeps per-conversation state under the Agent's
// own state dir, which nothing else removes once the session is gone. It runs when a session
// is purged from the trash for good (a restorable session in the trash keeps its state), and
// must be safe to call for a slot that never launched. trashed are the sessions other trash
// archives still hold: their metas are gone from the live list, but restoring one resumes
// its conversation, so state shared with them must stay.
type SlotPurger interface {
	PurgeSlot(m session.Meta, trashed []session.Meta)
}

// ManagedRuntimeOps are the kind package's own handle functions. They are function values
// rather than methods so a test can pin, by identity, which package each kind dispatches to.
// Every field is required.
type ManagedRuntimeOps struct {
	// Alive: a live runtime handle exists (the Managed counterpart of tmux has-session).
	Alive func(name string) bool
	// Busy: a turn is running or queued — the refusal condition for an exclusive driver switch.
	Busy func(name string) bool
	// InFlight: the handle holds an entry it took from its queue and has not settled; input
	// still queued does not count.
	InFlight func(name string) bool
	// Drop aborts the running turn and forgets the handle; the conversation's own store stays,
	// so a resume reconnects to it.
	Drop func(name string)
	// RemoveLedger drops the ClientMessageID ledger, and the slot's identity with it.
	RemoveLedger func(name string)
}

// ModelChoice is one launch-time model option for the Console's model picker:
// ID is what the launch command receives (`codex -m` / `opencode --model`),
// Label what the picker shows. Served by GET /agents/{kind}/models.
type ModelChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Provider is the id of the company that MADE the model ("anthropic", "zhipuai"), which
	// the picker draws as a brand mark. It is resolved centrally in model_provider.go, not by
	// each kind's package, because an id says which route it is billed through and not who
	// built it. "" means nothing could be said — the picker then draws no mark.
	Provider      string   `json:"provider,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty"`
	// Info is what the picker can say about the model beyond its name — list price, context
	// window, release date, retirement (Issue #1021). Filled centrally in model_info.go and only
	// when the caller asks (?info=1): MCP list_models reads this same answer, and an agent
	// choosing a model id has no use for ~100 extra bytes per row. nil means nothing is known.
	Info *ModelInfo `json:"info,omitempty"`
}

// ModelInfo is the models.dev (and, for codex, the CLI's own) catalog facts about one model.
// Every field is optional: a model upstream does not know keeps the zero value, and the
// picker draws nothing for it rather than a guess.
type ModelInfo struct {
	// Price is the API LIST price in USD per 1M tokens on the kind's own billing route
	// (opencode: the gateway's). It is not what a subscription-billed member pays.
	Price *ModelPrice `json:"price,omitempty"`
	// PriceFrom is the models.dev provider the price was read from ("openai", "opencode").
	PriceFrom string `json:"priceFrom,omitempty"`
	// Context is the context window in tokens.
	Context int `json:"context,omitempty"`
	// Released is models.dev's release_date (YYYY-MM-DD, sometimes YYYY-MM).
	Released string `json:"released,omitempty"`
	// Deprecated is models.dev's `status: deprecated`.
	Deprecated bool `json:"deprecated,omitempty"`
	// Retiring is the CLI's own retirement notice (codex's `upgrade`).
	Retiring *ModelRetiring `json:"retiring,omitempty"`
}

// ModelPrice is a list price in USD per 1M tokens. CacheRead is nil where upstream states
// none, and a real 0 where it states a free cache read.
type ModelPrice struct {
	In        float64  `json:"in"`
	Out       float64  `json:"out"`
	CacheRead *float64 `json:"cacheRead,omitempty"`
}

// ModelRetiring is a vendor's notice that a model is going away. Any field may be empty.
type ModelRetiring struct {
	At        string `json:"at,omitempty"`        // RFC3339, as the vendor wrote it
	Note      string `json:"note,omitempty"`      // the vendor's own sentence, in English
	Successor string `json:"successor,omitempty"` // the model id it points to
}

// TranscriptData is what a non-claude agent's Transcript() yields: the full
// chronological turns, the source path (diagnostics), and the current ToDo list
// (reconstructed from the agent's plan/todo state; nil when none).
type TranscriptData struct {
	Turns []transcript.Turn
	Path  string
	Tasks []transcript.Task
	// Context is the parser's session-level reading, including an unknown
	// reading when there are no usable turns.
	Context *transcript.Context
	// TurnChanges are the working-copy comparisons recorded for this conversation's turns,
	// oldest first. Shared with a cache: read-only.
	TurnChanges []transcript.TurnChange
	// MissingPrefix means a fork's local turns are available but its inherited
	// history is not. A turn-count cursor must reset when the prefix returns.
	MissingPrefix bool
	// Conversation is the id Turns were read from, for a kind that lays others ahead of them
	// (PastConversations).
	Conversation string
	// Numbering names the page positions of Turns while one of those cannot be read, and is 0 when all
	// of them are. A cursor of another numbering may skip turns.
	Numbering int
	// StepIndexed opts into paging by stable Turn.Idx when turns can materialize
	// between already published turns. Other readers use a turn-count cursor.
	StepIndexed bool
	// Mode is the agent's current permission/collaboration mode, normalized to "plan"
	// (plan mode) or "normal", so the Console can show the plan indicator and drive the
	// plan-mode toggle. "" when unknown.
	Mode string
	// Pending is the question the agent is currently awaiting an answer to (codex
	// request_user_input / opencode question tool), or nil. Surfaced like claude's
	// pending questions so the Console can render it interactively.
	Pending []transcript.Question
	// PendingID is the id of the call that asks Pending, from the same read, where the form does not
	// carry it: a question in codex's rollout has an id of its own, which names the field ("fruit")
	// and is the same each time it is asked.
	PendingID string
	// PendingApproval is the tool approval currently awaiting allow/deny, or nil. It is a
	// DIFFERENT channel from Pending: a question asks the member to choose and the agent
	// carries on either way, while an approval blocks a tool until it is answered. Only a
	// kind whose approval can actually be answered from the Console fills it — for a TUI kind
	// the dialog lives in the pane and is driven by keystrokes instead.
	PendingApproval *ApprovalRequest
	// PendingApprovalID is the Interaction id POST /sessions/{name}/respond answers it by.
	PendingApprovalID string
	// Queued are prompts typed into the RUNNING turn but not yet injected as a user
	// message (opencode's session_input rows awaiting promotion) — surfaced as the
	// mirror's "queued" badge, like claude's queue-operation reconstruction.
	Queued []string
	// QueuedItems is the driver-held queue with ids, origins and states (ADR 0105 decision
	// 5), and Discards what stops discarded and the driver keeps for return (decision 4).
	// Managed drivers only; the TUI routes leave both empty.
	QueuedItems  []QueueItem
	Discards     []Discard
	DurableQueue bool // QueuedItems also applies while the child is stopped.
	// Compacting reports the agent is compacting its conversation right now
	// (opencode's in-flight compaction summary) — surfaced as the mirror's "compacting" badge.
	Compacting bool
	// Retry is set while the runtime retries a failing provider call (opencode's "retry"
	// session status) and, with Failed, after the driver ended the turn because the message
	// can never succeed. Nil otherwise. Managed drivers only.
	Retry *RetryInfo
}

// RetryInfo is a provider error under retry. Without it the session reads as plain "working"
// with an empty answer for as long as the runtime keeps trying.
type RetryInfo struct {
	Attempt int    `json:"attempt"`
	Message string `json:"message"`
	// NextMs is when the next attempt starts, in epoch milliseconds; 0 when the runtime
	// does not say.
	NextMs int64 `json:"nextMs,omitempty"`
	// Failed means the driver stopped retrying and failed the turn with Message.
	Failed bool `json:"failed,omitempty"`
}

// AnswerReader is an optional Agent capability for the kinds whose newest COMPLETED answer
// has to be read off the CLI's own store rather than folded from Transcript(): a transcript
// mixes commentary, final text and live fragments, and carries no per-answer model. It is
// called from the overview card's background refresh (sessionx/overview_facts.go), never from
// a request, and a kind that implements it is not also read through Transcript() there: its
// Answer carries the usage facts too.
//
// ok=false is a failed or unreadable store; the caller keeps the last good Answer. An Answer
// with an empty Say is a readable store with no completed answer yet. alive says the session
// is running now: an answer whose completion cannot be proven from the store alone (no phase
// recorded) is trusted only when no turn can still be in flight.
type AnswerReader interface {
	LastAnswer(m session.Meta, alive bool) (Answer, bool)
}

// Answer is the card's view of an agent's newest completed answer.
type Answer struct {
	// Say is the answer's opening line, already folded to one capped line (SayLine).
	Say string
	// At is when the answer was recorded (RFC 3339); "" when the store gives no trustworthy time.
	At string
	// Model is the model that wrote the answer; "" when the store did not record it.
	Model string
	// Ctx and Spends are the context fill and per-reply token spends the same pass found in the
	// store (transcript.UsageFacts), nil when it records none. Ctx.Model is left empty: the
	// model that answered is Model, and a context reading's model belongs to the newest reply,
	// which need not be this answer's.
	Ctx    *session.ContextUsage
	Spends []int
}

// FinalAnswerReader is an optional Agent capability: the whole final text of the session's newest
// turn, proven by the CLI's own log. Unlike AnswerReader it never falls back to an older turn or to
// the session's state, because its reader quotes the text as what the work came to.
//
// The log must hold its own record that the turn completed, and that record must name the text or
// stand right behind it. A turn that was interrupted, failed, still runs or was overtaken by
// another one answers a zero FinalAnswer. ok=false says that the log could not be read far enough
// to tell. A kind whose log has no such record does not implement it.
type FinalAnswerReader interface {
	FinalAnswer(m session.Meta) (ans FinalAnswer, ok bool)
	// Conversation names the CLI's conversation that FinalAnswer reads, for comparison only. A session can go on
	// with another one without a turn, and then the answer it gave before is no longer its last.
	Conversation(m session.Meta) string
}

// FinalAnswer is a completed turn's final text; the zero value says that there is none.
type FinalAnswer struct {
	Text string
	// At is when the log says the text or the turn's end was written, by this host's clock.
	At time.Time
}

// SayMax caps the utterance a card shows in RUNES, here rather than in the Console: a card
// shows one ellipsized line whatever the number, so anything longer is payload nobody reads, on
// every poll, for every session. 120 fills a wide card and truncates a narrow one.
const SayMax = 120

// SayLine folds an utterance into the single line a card can show: every run of whitespace
// — the paragraph breaks and the indentation of a Markdown answer included — becomes one
// space, and the result is capped at SayMax runes. Runes, not bytes: cutting a Japanese answer
// mid-codepoint would emit invalid UTF-8 onto the wire. It lives here, not in the claude
// package, because claude cannot be imported by every kind's reader (claude -> imagegen -> agy).
func SayLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > SayMax {
		return strings.TrimRight(string(r[:SayMax]), " ") + "…"
	}
	return s
}

// SettingsRecaller is an optional Agent capability for TUI sessions: what the conversation
// itself last ran with, read from the CLI's own store. The launch command passes meta.Model /
// meta.Effort / meta.Mode as flags, and those flags beat whatever the conversation switched
// to in the terminal (`/model`, an effort picker, a mode toggle), so without this every
// stop/resume silently reverts the switch to the launch settings (#987). The resume path
// folds a recalled value into the meta before building the command and persists it, which
// also keeps fork/recreate and the Console in step.
//
// An empty field means "nothing recorded" and keeps the meta's value. Called only when an
// existing slot is relaunched; a kind whose store records nothing does not implement it.
type SettingsRecaller interface {
	RecallSettings(m session.Meta) RecalledSettings
}

// RecalledSettings is what a SettingsRecaller found. Values use the same vocabulary as the
// meta fields (what the kind's launch flag accepts), never a display name.
type RecalledSettings struct {
	Model  string
	Effort string
	// Mode is "plan" or "normal"; "" = not recorded.
	Mode string
	// ClearModel / ClearEffort mean the conversation went back to the CLI's own default, so
	// the launch must stop passing the flag at all.
	ClearModel  bool
	ClearEffort bool
}

// Apply folds r into m and reports whether anything changed.
func (r RecalledSettings) Apply(m *session.Meta) bool {
	before := [3]string{m.Model, m.Effort, m.Mode}
	switch {
	case r.ClearModel:
		m.Model = ""
	case r.Model != "":
		m.Model = r.Model
	}
	switch {
	case r.ClearEffort:
		m.Effort = ""
	case r.Effort != "":
		m.Effort = r.Effort
	}
	// "" and "normal" both launch without the plan flag; do not churn the meta between them.
	if r.Mode == "plan" || (r.Mode == "normal" && m.Mode == "plan") {
		m.Mode = r.Mode
	}
	return before != [3]string{m.Model, m.Effort, m.Mode}
}

// ContextReporter is an optional Agent capability for a session-level context-fill reading.
// A reading can supplement the transcript or override it when the live agent has a more
// current view (for example, immediately after compaction). Called ONLY from the
// /messages handler (the chat mirror's poll), NOT from the bulk /sessions/usage
// aggregation, so a fleet-wide usage query never triggers the underlying
// (expensive, PTY-scrape) refresh. nil = no reading yet.
type ContextReporter interface {
	ContextFill(m session.Meta) *transcript.Context
}

// BackgroundReporter is an optional Agent capability: whether work an earlier turn left
// running (a command, a task) is still going behind an idle prompt, and what it is — the
// LiveInfo.BackgroundBusy pair. A kind that reports it in WireLive implements this too, so the
// /messages handler can put the same answer in the mirror header without running a whole
// WireLive; the two surfaces must not disagree. Only asked while the session is idle, and it
// must not block: it runs on the list poll.
type BackgroundReporter interface {
	BackgroundWork(m session.Meta) (busy bool, reason string)
}

// PanelessRunner is an optional Agent capability: whether a Terminal slot's turn can keep running
// on a server after its pane is gone (opencode's shared serve), so that no pane is no proof the
// session has stopped. A caller that must never touch a running session leaves such a slot alone.
type PanelessRunner interface {
	RunsWithoutPane(m session.Meta) bool
}

// BackgroundWaker is an optional Agent capability, and the opt-in to the background-done
// nudge (sessionx/background_wake.go, #4581): the kind's CLI is supposed to start a turn by
// itself when background work an earlier turn left running finishes, and is known to miss it
// sometimes. FinishedTurnMark identifies the newest finished turn in the kind's own state
// source; the nudge fires only while it has not moved since the background work began, so a
// turn the CLI did start (and finish) on its own cancels it. ok=false when the source cannot
// say, which never nudges. InputIdle reports that the pane sits at the idle prompt (no turn
// running on screen), the last guard before typing into it: the state source can lag a turn
// that has just begun. Neither may block: they run on the watch's tick.
type BackgroundWaker interface {
	FinishedTurnMark(m session.Meta) (mark string, ok bool)
	InputIdle(m session.Meta) bool
}

// ProgressReporter is an optional Agent capability: the mtime of the file or store the kind's
// own working verdict is read from (transcript, events.jsonl, rollout, conversation DB). It
// feeds LiveInfo-adjacent Session.ProgressAt, so it must be one stat, never a parse, and must
// name a source private to THIS session — a database shared by every session would move on
// someone else's writes and keep a dead turn looking alive.
type ProgressReporter interface {
	StateSourceModTime(m session.Meta) (time.Time, bool)
}

// QuotaRefusalReader is an optional Agent capability: whether a failed headless call's error text
// is the kind's own usage-quota refusal for the model that was called, and when the provider says
// it lifts (zero when it names no time). routehealth parks that model until then; without it the
// generic reading can take a multi-day quota for a one-minute rate limit and never fail over.
type QuotaRefusalReader interface {
	QuotaRefusal(msg string, now time.Time) (resetAt time.Time, ok bool)
}

// UsageReader is an optional Agent capability: the conversation as the usage fold reads it,
// when that differs from Transcript's turns — today opencode, whose billed calls with nothing to
// display come back as transcript.Turn.CostOnly rows so their reported cost is not lost.
type UsageReader interface {
	UsageTurns(m session.Meta) []transcript.Turn
}

// UsageSource is the session's own transcript as the usage fold reads it, with a fingerprint of
// what that read covers. Stamp is empty when there is nothing to fingerprint. Turns reports
// ok=false when any file it needed could not be read in full, or a cached parse could not be
// brought up to date: the turns are then possibly stale and the caller must not record the stamp
// as seen.
type UsageSource struct {
	Stamp string
	Turns func() (turns []transcript.Turn, ok bool)
}

// UsageSourcer is an optional Agent capability: UsageSource, built from Stat calls on the kind's
// memoized path lookups (no directory sweep beyond the one lookup the read itself needs, no
// read). The stamp is taken before the read, from the same paths the read uses. ok=false means
// "no cheap source": the fold parses with UsageTurns as it always did. A kind that cannot promise
// the stamp covers everything its read touches, and report a failed read, must not implement it.
type UsageSourcer interface {
	UsageSource(m session.Meta) (UsageSource, bool)
}

// PositionalUsageMigrator identifies an agent whose ledger predates the stable IDs in its transcripts.
type PositionalUsageMigrator interface {
	MigratesPositionalUsage()
}

// UsageSettler is an optional Agent capability: the usage fold's reading for a settle, the last one
// taken of a session that is being deleted or shelved. No later pass is sure to follow it, so
// SettleUsage asks another source the kind has before it answers with a reading that lacks
// something. It must not add turns ahead of ones an ordinary pass can have recorded without
// them. ok is as in UsageSource.Turns.
type UsageSettler interface {
	SettleUsage(m session.Meta) (turns []transcript.Turn, ok bool)
}

// UsageConversations is an optional Agent capability of a kind whose slot can leave a
// conversation while the usage fold holds rows of it back (transcript.Turn.Open): opencode's
// /new while a subagent runs. Its usage readings name their conversation (transcript.Turn.Conv).
type UsageConversations interface {
	// RecordedConversation is the conversation recorded as the slot's own, "" for none.
	RecordedConversation(m session.Meta) string
	// ConversationUsage reads the conversation id, which a usage reading of m named, wherever the
	// slot is now.
	ConversationUsage(m session.Meta, id string) ConversationUsage
}

// ConversationUsage is one conversation read for the fold.
type ConversationUsage struct {
	Turns []transcript.Turn
	// LastActive is the newest time any record of it, or of a subagent, carries. A turn's own
	// time is when it began.
	LastActive time.Time
	Live       bool // it, or a subagent of it, can still be writing
	Unsure     bool // nothing says whether it can, so Live and the turns' Open marks mean nothing
	OK         bool // every message was read
}

// UsageMissMemo is an optional Agent capability for the usage fold ONLY: it may remember that a
// session had neither a transcript nor subagent transcripts, so a pass over a session that
// never talked costs no directory sweep. The fold is accounting with a watermark that catches up,
// so a remembered miss only delays the first turn's accounting; no other reader (resume, delivery,
// reports, the reaper) may consult it.
type UsageMissMemo interface {
	// UsageMissHeld reports a remembered miss that is still trusted.
	UsageMissHeld(m session.Meta) bool
	// UsageMissNote records that this pass found no transcript and no subagent transcripts.
	UsageMissNote(m session.Meta)
}

// TextReader is an optional Agent capability: the turns as a reader of their text (the search
// index) wants them, when UsageReader's differ — claude, whose usage turns carry no text.
type TextReader interface {
	TextTurns(m session.Meta) []transcript.Turn
}

// LegacyCappedUsage marks an Agent whose usage fold once read a capped transcript, so its
// older watermarks count from the first visible turn (see rebaseCappedMark in internal/usagesvc/usage_fold.go).
type LegacyCappedUsage interface {
	LegacyCappedUsage()
}

// SubagentUsageReader is an optional Agent capability: the transcripts a session's subagents
// write apart from its own (claude's subagents/ and Workflow agents). A usage figure that
// reads only the session's transcript leaves them out. Kinds that write a subagent inline, or
// not at all, do not implement it.
type SubagentUsageReader interface {
	// SubagentLogs lists the session's subagent transcripts grouped by agent: one group per
	// agent, holding every copy of its transcript found on disk.
	SubagentLogs(m session.Meta) [][]string
	// SubagentID names one group from SubagentLogs by what stays the same when a copy is added
	// or the project directory changes (claude: its path below the subagents directory).
	SubagentID(paths []string) string
	// SubagentTurns parses one group in full, the copies merged, every turn marked Sidechain.
	// An error means a file could not be read, never that the agent spent nothing; turns that
	// come back with one are what the readable copies hold, to use but not to cache.
	SubagentTurns(paths []string) ([]transcript.Turn, error)
}

// Forker is the optional fork capability behind Caps().CanFork: ForkSource resolves
// the source session's provider-native conversation id (claude sid / opencode ses_… /
// codex session uuid) for the new session's ForkFrom, or an error when there is no
// forkable conversation yet. The fork itself happens on the new session's first
// launch (each kind's BuildLaunch turns ForkFrom into its CLI's fork invocation).
type Forker interface {
	ForkSource(m session.Meta) (string, error)
}

// ForkSourceChecker is implemented by a kind whose ForkSource can name a conversation that its
// runtime still refuses to copy. The fork handler calls it with ForkSource's answer before anything
// is created. It is apart from ForkSource because every session list poll reads ForkSource too, and
// the extra read does not belong there.
type ForkSourceChecker interface {
	CheckForkSource(m session.Meta, src string) error
}

// ForkDiscarder is implemented by a kind whose launch of a fork writes state of its own under
// the fork's slot before the pane starts (claude's point fork writes a truncated transcript and
// a first-launch marker). The fork handler calls it when the fork fails before its meta is
// saved: a retry allocates a new slug, so nothing else would ever read or remove what the
// first attempt left. m is the fork's would-be meta; the slot is brand new, so everything under
// it belongs to the failed attempt. The caller guarantees no pane or runtime of m is alive.
type ForkDiscarder interface {
	DiscardForkLaunch(m session.Meta) error
}

// LaunchDiscarder is implemented by a kind whose launch leaves state of its own that nothing lists
// once the launch failed or was refused before its meta was saved (opencode: the conversation on
// the serve, and the slot's pointer to it). The launch handlers call it for a create, a fork and a
// recreate; the slot is brand new, so everything it names belongs to the failed attempt. The
// caller guarantees no pane or runtime of m is alive. A failure is only logged.
type LaunchDiscarder interface {
	DiscardUnpublishedLaunch(m session.Meta) error
}

// ForkAtResolver is the optional "fork at a point" capability behind Caps().CanForkAt
// (docs/log/55). It is DELIBERATELY separate from Forker: adding a method there would break
// the kinds that only do whole-conversation forks.
//
// ResolveForkAt validates an anchor (transcript.Turn.AnchorID, echoed back by the
// Console) against this session's own conversation and returns the value the kind's fork
// path needs — which is NOT always the anchor itself, because the engines disagree on
// inclusivity: opencode's messageID is exclusive and passes straight through, codex's
// lastTurnId is inclusive so the PREVIOUS turn's id comes back. Every kind resolves to
// the same user-facing meaning: keep the history up to, but not including, the anchored
// turn. An unknown / unusable anchor is an error — never a silent fall back to a
// whole-conversation fork, which would look like it worked.
type ForkAtResolver interface {
	ResolveForkAt(m session.Meta, at ForkPoint) (string, error)
}

// TerminalForkAtter is implemented by a kind whose Terminal (CLI) sessions can take a fork point
// on some launch routes only. ForkAtOnTerminal answers for one session, as it is now; "when in
// doubt, false". It is a hint for the Console's affordance (session wire: forkAtTerminal), never
// the gate: ResolveForkAt still decides, because the route can change between the two.
type TerminalForkAtter interface {
	ForkAtOnTerminal(m session.Meta) bool
}

// ForkAtPinner is a ForkAtResolver that also names the conversation the point was resolved
// against ("" = not known). The fork handler forks exactly that one: ForkSource reads the current
// conversation again, and a Terminal pane can switch conversation (/new, reconnect) between the two
// reads, which would pair a point from one conversation with the source of another. A point that
// resolves to "" (the whole conversation) cannot be checked afterwards, so the pair has to be
// fixed here.
type ForkAtPinner interface {
	ResolveForkAtPinned(m session.Meta, at ForkPoint) (point, source string, err error)
}

// ForkPoint is what the user pointed at, before any per-engine translation.
type ForkPoint struct {
	// Anchor is the transcript.Turn.AnchorID of the USER turn the user clicked.
	Anchor string
	// Include keeps that turn and the reply it got, branching from just AFTER them
	// ("continue from this message") instead of just before them ("redo this message").
	//
	// Both are the same operation one exchange apart, which is why they share a resolver:
	// each kind converts (anchor, include) into its own "keep up to here" value, and
	// everything downstream — session.Meta.ForkAt, the launch paths — stays unchanged.
	// A kind resolves Include on the LAST exchange to "" (= the whole conversation),
	// which is the correct answer there: keeping everything through the final turn IS
	// the whole conversation.
	Include bool
}

// ErrForkAtRoute is what a ForkAtResolver returns (wrapped, so the message can say which
// kind and why) when the session's LAUNCH ROUTE cannot carry a fork point at all — not
// when the anchor is bad. The two need separating because the user's next move differs:
// a route problem means "this session can never do it" (switch to managed, or don't offer
// the affordance), a bad anchor means "try again / reload the mirror".
//
// The rule is per-kind, not global: opencode and codex can only fork at a point through
// their runtime APIs, so their CLI-route sessions refuse; claude has no managed driver at
// all and does the cut on its own transcript, so a TUI session is the only route it has.
var ErrForkAtRoute = errors.New("this session's launch route cannot fork at a past message")

// NoGenericTranscript is the Transcript() default for agents that either have no
// readable transcript (shell/ssm) or use their own path (claude). Embedding it keeps
// the interface satisfied without a per-agent stub.
type NoGenericTranscript struct{}

func (NoGenericTranscript) Transcript(session.Meta) (TranscriptData, bool) {
	return TranscriptData{}, false
}

// PromptPaste is an optional Agent capability: the kind's composer needs a prompt as a
// bracketed paste rather than literal keys, for the texts PasteNeeded answers true. A kind
// without it gets literal send-keys. sessionx resolves it by exact registry key, so an alias or
// alternate spelling gets literal keys, as an unregistered kind always did.
type PromptPaste interface {
	// PasteNeeded reports whether text must reach the composer as a paste.
	PasteNeeded(text string) bool
}

// PasteAlways is the PromptPaste answer for a kind that wants every prompt pasted (measured
// per kind: a literal Enter right after the text is eaten by the TUI's paste coalescing).
func PasteAlways(string) bool { return true }

// How a kind receives the member's instructions (InstructionsShape.Delivery). The Console
// picks its wording from the value.
const (
	DeliveryFile    = "file"    // drop a file AF owns outright
	DeliveryCompose = "compose" // compose into a file shared with others, between markers
	DeliveryConfig  = "config"  // an AF-owned file, referenced from the CLI's own config
	DeliveryPrompt  = "prompt"  // no artifact: AF's own harness folds it into the system prompt
)

// What instrState checks on disk to say an instruction is "applied" (InstructionsShape.Measure).
const (
	MeasureBlock  = "block"  // the user-notes block is present in Path
	MeasureFile   = "file"   // Path exists
	MeasureConfig = "config" // Path exists and the CLI's config refers to it
	MeasurePrompt = "prompt" // nothing on disk: what is saved is what the next turn sends
)

// InstructionsShape is where one kind's instructions go. Delivery and Measure are separate on
// purpose: claude drops an AF-owned file's worth of text (DeliveryFile) into a CLAUDE.md the
// member also writes, so "applied" has to be the block's presence, not the file's.
type InstructionsShape struct {
	Delivery, Measure string
	// Path is the artifact the state row shows; "" for DeliveryPrompt.
	Path string
	// PreviewBlock names the marker block of Path the Console's preview shows ("user-notes"),
	// for a kind whose file also carries other text it should not echo. "" means the whole file.
	PreviewBlock string
}

// Instructions is an optional Agent capability: the kind takes the member's instructions
// (Settings > Agent instructions). A kind without it is either listed as unsupported with a
// reason or runs no agent CLI. The agent resolves it by exact registry key
// (workspace/agent agent_instructions.go).
type Instructions interface {
	Instructions() InstructionsOps
}

// InstructionsUnsupported is the other answer to "does this kind take the member's
// instructions": no, and why. The returned code is shown as the row's reason (the Console
// translates it through its reason catalogue) and as GET /agents/kinds' instructionsReason, so
// it must be non-empty. A kind implements this or Instructions, never both. A kind with
// neither is unverified (shell, ssm, or one just added), which is not the same as "no".
type InstructionsUnsupported interface {
	InstructionsUnsupported() string
}

// MoveTarget is the kind's measured answer to "may a session be moved to me": the handover
// lives in a file outside the target's working folder (ADR 0115 decision 9; measurements in its
// 2026-10-20 addendum), so a kind qualifies only once its CLI has been shown to read that file
// without a prompt. It is a measured fact, not a capability, which is why the kind declares it
// and nothing derives it. A kind with no declaration is not offered as a target (shell and ssm
// run no agent).
type MoveTarget interface {
	MoveTarget() MoveTargetState
}

// MoveTargetState is what a kind declares through MoveTarget. Zero is not a valid answer, so a
// forgotten return value cannot read as "measured".
type MoveTargetState int

const (
	// MoveTargetMeasured: the read was measured through the real driver; a move may target the kind.
	MoveTargetMeasured MoveTargetState = iota + 1
	// MoveTargetUnmeasured: stays off until the read is measured through the real driver; the bare
	// CLI's result does not cover the driver's trust handling and flags. Returning
	// MoveTargetMeasured instead is the whole change once that measurement exists.
	MoveTargetUnmeasured
	// MoveTargetCannotRead: this runtime cannot read the handover file.
	MoveTargetCannotRead
)

// InstructionsOps are the kind package's own apply functions. Each func-valued field may be nil
// where the kind has nothing to write there; the body of every apply is "" to remove.
type InstructionsOps struct {
	// Shape is evaluated per call: opencode's depends on the installed major version.
	Shape func() InstructionsShape
	// Fleet composes the baked workspace guide; nil for a kind that gets it from the image
	// (claude's managed policy) or builds its own system prompt.
	Fleet func(fleet string) error
	// SkillsDir is the user skills root the fleet topic files are registered in; nil when the
	// CLI has none to write into.
	SkillsDir func() string
	// User writes the member's instructions; Memory the memory guidance. nil for lcpp, whose
	// harness reads both on every turn.
	User, Memory func(body string) error
}
