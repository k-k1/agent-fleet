// Package session holds the session model (wire structs, persisted meta, kind constants) and
// its helpers (tmux naming convention, UUID, meta persistence). Extracted from package main
// (docs/log/23 remaining item 1 Wave A): the JSON tags and the on-disk layout must stay
// byte-identical to what main wrote.
package session

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
)

// Canonical kind list. These are the persisted Meta.Kind / wire Session.Kind
// values; kindTable below lists each one, and internal/agentreg registers its agent. Keep them
// in sync with the Console's Session type.
const (
	KindClaude   = "claude"
	KindOpencode = "opencode"
	KindCodex    = "codex"
	KindCursor   = "cursor"
	KindGrok     = "grok"
	KindKiro     = "kiro"
	KindAgy      = "agy"
	KindCopilot  = "copilot"
	KindShell    = "shell"
	KindSSM      = "ssm"
	KindLcpp     = "lcpp"
	KindMuse     = "muse"
	KindPi       = "pi"
)

// KindInfo is one registered kind in the table below.
type KindInfo struct {
	Kind string
	// Label is the kind's outward product name, as the notification bridge writes it; the
	// Console's agent registry (console/src/agents/registry.ts) is the naming source of truth,
	// so keep the two in sync. "" means the kind has none and is shown by its id.
	Label string
}

// kindTable is every kind, in registration order, next to the Kind* constants it lists. A
// loop over the registry runs in this order, so moving a line can change behaviour: the managed
// kinds appear in the order main.go reconciles them and shutdown.go aborts and shuts them down
// (opencode, codex, copilot, cursor, kiro, lcpp, muse).
//
// It lives here because the packages the agent packages import (bridge) must be able to ask
// for a kind's label, and internal/agentreg, which imports every agent package, cannot be
// imported by them. internal/kinds is the reader; agentreg builds its registry from the agents
// themselves and a test holds the two to the same set.
var kindTable = [...]KindInfo{
	{KindClaude, "Claude Code"},
	{KindOpencode, "opencode"},
	{KindCodex, "Codex"},
	{KindCopilot, "GitHub Copilot"},
	{KindCursor, "Cursor"},
	{KindGrok, "Grok"},
	{KindKiro, "Kiro"},
	{KindAgy, "Antigravity"},
	{KindLcpp, ""},
	{KindMuse, "Muse Code"},
	{KindPi, "Pi"},
	{KindShell, ""},
	{KindSSM, ""},
}

// KindTable returns the kind table in registration order, as a slice the caller may keep.
func KindTable() []KindInfo { return append([]KindInfo(nil), kindTable[:]...) }

// Driver (docs/log/27 §2, §9.2, ADR 0015): a session's control route. tui is the traditional
// TUI inside tmux (AF writes with send-keys and reads by scraping/hooks). managed is a shared
// runtime plus structured RPC — AF is the only writer and there is no tmux pane. kind is NOT
// split along this line: transcript / settings / auth / models are shared with tui, so driver
// is a field on Meta instead (ADR 0015 decision 9.2).
const (
	DriverTUI     = "tui"
	DriverManaged = "managed"
)

// A session's origin (docs/log/46 §2-c, ADR 0029 §6): whose consumption this session is. It
// is a different axis from where a turn was injected from (transcript.Turn.Source), and it
// exists so usage accounting can separate "a session I opened myself" from "a session an
// operator raised on its own" — the latter grows unattended once autonomous runs and
// scheduled execution are in play.
const (
	OriginUser     = "user"     // a person started it from the Console's launch flow (default)
	OriginOperator = "operator" // create_session by the af_write assistant (and its conversation)
	OriginSchedule = "schedule" // raised by scheduled execution (docs/log/38)
	OriginHandoff  = "handoff"  // grown out of a handoff (formerly fork)
	OriginSession  = "session"  // create_session by another SESSION (ADR 0073) — see OriginSession field
	// OriginQueue is a session a message queue's delivery started (ADR 0137 §5). Set only from
	// a create that carries a queue delivery, never from the origin field: ValidOrigin does not
	// accept it, so no client can label a session a queue's without its envelope.
	OriginQueue = "queue"
	// OriginUnknown is a session that predates this feature. It keeps "neither zero nor user".
	OriginUnknown = "unknown"
)

// Who last set a session's display title (Meta.TitleSetBy). Only these two spellings and the
// empty string exist; they are constants rather than literals because three packages compare
// against them (the rename refusal, the MCP tool, the wire) and a typo on one side would read
// as "nobody set it" — the value that refuses nothing.
const (
	TitleSetByUser   = "user"   // the user renamed it in the Console; the parent may not rewrite it
	TitleSetByParent = "parent" // the spawning parent renamed it with rename_child_session
)

// SpawnChildLimitDefault is how many children one session may have at a time when the user has
// chosen nothing (ADR 0073 decision 6). Deliberately small: this is the first session-side
// capability that consumes the shared host's memory with nobody watching.
//
// It is NOT a measured resource limit — it is the number a refusal can name, and the tool
// description states it so a caller learns the ceiling before planning around one it does not
// have. Making it configurable did not change that: SpawnChildLimit is read afresh at every
// point that says the number out loud, so no caller is ever told a figure that is not in force.
const SpawnChildLimitDefault = 3

// SpawnChildLimitMax is the largest value the setting may take (ADR 0073 decision 6, amendments
// 2026-09-10 and 2026-09-24). A live claude session measures 340-435 MB and this host's cgroup is
// 10 GiB (docs/log/88 §88.9.2), so ten children plus their parent is under half of the host —
// leaving room for the sessions the user opened themselves.
//
// The ceiling has to be well under what the host can hold, because this budget is PER PARENT and
// nothing bounds their number: two parents at ten is already twenty-two agents. Refusing to have an
// upper bound at all would give back the one property the limit exists for — a ceiling a refusal
// can name before the host runs out of memory instead of after.
const SpawnChildLimitMax = 10

// SpawnChildLimitPref answers the user's configured child limit, RAW: whatever number is stored,
// or 0 for missing or malformed. Wired by internal/uiprefs, which cannot be imported from here
// (it depends on this package). Nil means "nothing is wired", i.e. the default.
//
// The range and the fallback live in NormalizeSpawnChildLimit rather than in the setter, so the
// Agent (which enforces the budget) and the MCP layer (which advertises it and writes it into
// refusals) cannot drift into two answers.
var SpawnChildLimitPref func() int

// SpawnChildLimit is the child limit in force. Call it at the moment the number is needed —
// enforcing, advertising, refusing — never once into a variable: the user can change the setting
// between two turns of the same session, and a stale figure in a refusal is exactly the invisible
// limit decision 6 refuses to have.
func SpawnChildLimit() int {
	if SpawnChildLimitPref == nil {
		return SpawnChildLimitDefault
	}
	return NormalizeSpawnChildLimit(SpawnChildLimitPref())
}

// NormalizeSpawnChildLimit narrows a stored value into the permitted range. Anything outside
// 1..SpawnChildLimitMax reads as the default rather than as the nearest bound: the Console offers
// a fixed set of choices, so an out-of-range value can only be a hand-edited or stale prefs file,
// and "what the workspace does with no setting" is a better answer to that than a number nobody
// picked. Same rule as the other uiprefs accessors — invalid is not a choice.
func NormalizeSpawnChildLimit(n int) int {
	if n < 1 || n > SpawnChildLimitMax {
		return SpawnChildLimitDefault
	}
	return n
}

// ValidOrigin narrows an origin arriving from outside into the recordable vocabulary. The
// create wire field is reachable from any client, so an unknown value degrades to user (a
// person's action, which passes with no label) and no arbitrary string enters the accounting
// dimension.
func ValidOrigin(s string) string {
	switch s {
	case OriginUser, OriginOperator, OriginSchedule, OriginHandoff, OriginSession, OriginUnknown:
		return s
	}
	return OriginUser
}

// OriginOf is the origin used for accounting. A pre-existing meta without the field reads as
// unknown; guessing user would overstate "what people opened themselves".
func OriginOf(m Meta) string {
	if m.Origin == "" {
		return OriginUnknown
	}
	return m.Origin
}

// InUnattendedChain reports whether m sits inside a chain of sessions that grew with nobody
// opening one — the question the recursion limit answers (ADR 0073 decision 5).
//
// ⚠️ Never open-code this as `OriginSession != ""`. That WAS the whole predicate while
// origin_session had a single producer, and it still reads as obviously right, which is
// exactly why the check lives behind a name: OriginSession now also carries "which session
// proposed the handoff a person launched from", and that session is origin=user.
//
// Both terms are load-bearing, in opposite directions:
//   - a lineage alone is not enough — a handoff proposal's launch has one and IS a human
//     re-entry, the one decision 5 deliberately leaves open;
//   - origin alone is not enough either — forking a child stamps origin=handoff while keeping
//     the lineage, so a rule reading origin would let the fork spawn.
//
// user is the only origin that reads as attended. handoff, session, schedule, operator and a
// meta too old to say (unknown) all answer true when a lineage is present: when in doubt about
// a chain nobody is watching, refuse.
func InUnattendedChain(m Meta) bool {
	return m.OriginSession != "" && OriginOf(m) != OriginUser
}

// tmux session naming: friendly name "slot01" <-> tmux "claude_slot01".
const TmuxPrefix = "claude_"

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

// ValidName reports whether s is a well-formed session name (slug).
func ValidName(s string) bool { return nameRe.MatchString(s) }

// QueueTurn is the end of a queue delivery's first turn. Outcome is clean, turn-failed or
// turn-aborted, the words a scheduled run records, and empty for a kind that records no reason.
// Ms runs from the turn's start to its end; EndedAt is RFC 3339.
type QueueTurn struct {
	Outcome string `json:"outcome"`
	Ms      int64  `json:"ms"`
	EndedAt string `json:"endedAt"`
}

// Wakers counts the subscriptions a session owns that can start it again or put input into it:
// the ones with a due time (Timers) and the rest (Watches), built-in ones and one whose notice is
// being delivered included.
type Wakers struct {
	Watches int `json:"watches"`
	Timers  int `json:"timers"`
	// Listed is how many subscriptions the member's watch list shows for the session (timers
	// included, built-in and claimed notices not), the number the Console prints as "N watches".
	// Always sent by this Agent, so a row without it comes from an older one.
	Listed int `json:"listed"`
	// Holders names what is counted in Watches and Timers (id and source), so "waiting on a watch"
	// can say which one. Omitted from an older Agent.
	Holders []WakerHolder `json:"holders,omitempty"`
}

// WakerHolder is one subscription counted in Wakers.
type WakerHolder struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Builtin bool   `json:"builtin,omitempty"`
	Timer   bool   `json:"timer,omitempty"`
}

// PendingPeers is the peer messages addressed to a session that have not reached it yet: waiting
// for its user, being delivered, or held for a Managed runtime that has not taken them.
type PendingPeers struct {
	Count int `json:"count"`
	// NewestAt is the queue time of the newest of them (RFC 3339, the Agent's clock).
	NewestAt string `json:"newestAt"`
}

// Session is the wire representation of a Claude session (one tmux session).
type Session struct {
	Name string `json:"name"`
	Tmux string `json:"tmux"`
	Dir  string `json:"dir"`
	Kind string `json:"kind"` // "claude" | "opencode" | "codex" | "shell"
	// Driver mirrors Meta.Driver on the wire ("" = tui). A managed session has no tmux
	// pane, so the Console reads this, skips the terminal view and renders the mirror
	// (chat) as the primary UI (docs/log/27 §10).
	Driver string `json:"driver,omitempty"`
	// Route mirrors Meta.Route (ADR 0128): the explicit route selection, absent for a session
	// that has none. The Control Plane reads it to refuse a scheduled fire whose route does not
	// match the session it would send to.
	Route *routes.Selection `json:"route,omitempty"`
	// LaunchRoute mirrors Meta.LaunchRoute (ADR 0138 D11): what the session was launched on,
	// absent for a session created before the record existed.
	LaunchRoute *routes.Launch `json:"launchRoute,omitempty"`
	// Subdir mirrors Meta.Subdir: the folder beneath Dir the agent actually runs in
	// ("" = Dir itself). Dir stays the working copy, so the Console keeps grouping
	// sessions by copy and only shows this as extra "where inside it" detail.
	Subdir string `json:"subdir,omitempty"`
	// Origin / OriginSession mirror Meta's provenance onto the wire (ADR 0073). Origin is
	// always present (OriginOf, so a session older than the feature reads "unknown");
	// OriginSession is the session this one came from — the parent that spawned it
	// (origin=session), or the one whose handoff proposal a person launched (origin=user).
	//
	// The consumer the earlier note here waited for is list_child_sessions (docs/log/89): a
	// parent asking "which of these are mine" reads exactly this pair off GET /sessions, which
	// also gets it the live state and the archived/TTL filtering the list already applies.
	Origin        string `json:"origin,omitempty"`
	OriginSession string `json:"originSession,omitempty"`
	// ScheduleID mirrors Meta.ScheduleID: the schedule that started the session, set only under
	// origin=schedule. The Schedules view groups scheduled sessions under their schedule by it.
	ScheduleID string `json:"scheduleId,omitempty"`
	// QueueCategoryID mirrors Meta.QueueCategoryID: the message-queue category whose delivery
	// started the session, set only under origin=queue. The Auto-run view groups a run whose
	// delivery has left its history window under that category by it.
	QueueCategoryID string `json:"queueCategoryId,omitempty"`
	// ProjectID mirrors Meta.ProjectID. ProjectPrompt is the session's first prompt while it has not
	// arrived as far as the Agent knows (ADR 0158 decision 6). The Control Plane's sessionWire has
	// to carry them too.
	ProjectID     string         `json:"projectId,omitempty"`
	ProjectPrompt *ProjectPrompt `json:"projectPrompt,omitempty"`
	// Coordinator: this session is the current coordinator of its project.
	Coordinator bool `json:"coordinator,omitempty"`
	// RepositorySession: the coordinator started it into its project, and it still belongs to it. The
	// Console tells it from a worker by this.
	RepositorySession bool `json:"repositorySession,omitempty"`
	// WorkerOf names the repository session a project's worker runs under.
	WorkerOf string `json:"workerOf,omitempty"`
	// ConversationUnsaved: claude's last change of conversation is not written to the Agent's ledger.
	// "pending" while the Agent holds it and tries again, "lost" when it is gone and the session shows
	// the conversation from before it.
	ConversationUnsaved string `json:"conversationUnsaved,omitempty"`
	// MayMerge: a repository session whose project lets it merge now. list_child_sessions answers it.
	MayMerge bool `json:"mayMerge,omitempty"`
	// HeldByPause has the projects whose last pause, now over, still holds back messages or watches
	// of this session, until the member takes them up (ADR 0158 decision 15). Only a list sets it.
	HeldByPause []string `json:"heldByPause,omitempty"`
	// UnderProject: the session, or one above it, belongs to a project, so that no scheduled run
	// starts another session in its place. Only the archived list sets it.
	UnderProject bool `json:"underProject,omitempty"`
	// Studio / InitialPromptState mirror Meta's (ADR 0100 decision 2): which image studio this
	// session is bound to, and how far its initial prompt got. The studio pane reads both off
	// the list; the Control Plane's sessionWire has to carry them too or they vanish there.
	Studio             string `json:"studio,omitempty"`
	InitialPromptState string `json:"initialPromptState,omitempty"`
	// InitialPromptReason says why InitialPromptState is failed when the Agent knows (Meta's).
	InitialPromptReason string `json:"initialPromptReason,omitempty"`
	// InitialPromptDetail narrows InitialPromptReason (Meta's). A Console that does not know it
	// reads the reason alone, so the reason must stay a complete answer.
	InitialPromptDetail string `json:"initialPromptDetail,omitempty"`
	Repo                string `json:"repo"` // working dir basename (display)
	// Space is the space folder the session runs in (ADR 0142), decided by the Agent from Dir's
	// root, because a space and a repository can share a folder name and Repo alone cannot tell
	// them apart. A pointer so "no space" is stated: a live row carries "" when the directory
	// resolves outside ~/spaces now (a link re-pointed away), which a client must tell from nil,
	// a row the Agent did not judge (an older Agent, a stopped Workspace's mirror), where it falls
	// back to the stored Place. The Control Plane's sessionWire has to carry it too.
	Space *string `json:"space,omitempty"`
	// SpaceFromRoot is true when Space was judged on the root the session's process entered at its
	// launch (Meta.LaunchRoot) rather than on what Dir resolves to now. Only a live row without a
	// Subdir says so. A client then trusts Space as where the process is, "" included, over the
	// place stored at create; without it a running row's stored place has to stand, since a link
	// re-pointed under the process cannot be told from one re-pointed before it resumed. Absent
	// from an older Agent, which leaves that fallback in force. The Control Plane's sessionWire
	// has to carry it too.
	SpaceFromRoot bool `json:"spaceFromRoot,omitempty"`
	// Place is Meta's Place: where the session runs, decided once at create. nil for a session
	// created before the field existed; a client then falls back to Space and the folder name.
	// The Control Plane's sessionWire has to carry it too.
	Place         *Place `json:"place,omitempty"`
	WorkingCopyID string `json:"workingCopyId,omitempty"`
	Title         string `json:"title"` // user-supplied display title (optional, any kind)
	// Terminal display facts are sampled live for shell and SSM sessions.
	TermTitle      string `json:"termTitle,omitempty"`
	CurrentCommand string `json:"currentCommand,omitempty"`
	CurrentPath    string `json:"currentPath,omitempty"`
	LastUsedAt     string `json:"lastUsedAt,omitempty"`
	LastOutputAt   string `json:"lastOutputAt,omitempty"`
	// SSM is the non-secret target of an SSM session (ADR 0142 decision 10, open question 4): the
	// Console groups the Terminal view by machine from it, and a title is no key because it can be
	// renamed. nil for every other kind. The Control Plane's sessionWire has to carry it too.
	SSM *SSMTarget `json:"ssm,omitempty"`
	// Moving / MovedTo mirror Meta's (ADR 0115 decision 11.7): the row of a source whose move
	// is under way or pending offers retry and cancel, and a moved one says where the
	// conversation went. The Control Plane's sessionWire has to carry them too.
	Moving  string `json:"moving,omitempty"`
	MovedTo string `json:"movedTo,omitempty"`
	// Retired is true while Meta.RetiredAt is set: a retire ended everything that could start
	// this session on its own, so a schedule aimed at it is refused with session_retired until a
	// person starts it. The Console's Schedules rail badges such a target from it. The Control
	// Plane's sessionWire has to carry it too.
	Retired bool `json:"retired,omitempty"`
	// QueueReplaces are earlier names of this queue node, oldest first.
	QueueReplaces []string `json:"queueReplaces,omitempty"`
	// QueueSuccessor persists queue ownership when a person reopens the source.
	QueueSuccessor string `json:"queueSuccessor,omitempty"`
	// QueueDelivery is the queue delivery this root owns, including a committed replacement
	// (ADR 0137 §6). The Control Plane finds the session a delivery created by it, so its
	// sessionWire has to carry it too.
	QueueDelivery string `json:"queueDelivery,omitempty"`
	// QueueTurn is how the first turn of that delivery ended (ADR 0137 §7), on the row of a
	// session that has QueueDelivery. Absent until the turn ends, when the prompt was never
	// delivered, and for good when the Agent cannot show that the end it saw was the first
	// turn's. The Control Plane's circuit breaker reads it, so its sessionWire has to carry it.
	QueueTurn *QueueTurn `json:"queueTurn,omitempty"`
	// Wakers is what would start this session again, or put input into it, while it waits
	// (ADR 0137 §6). Omitted when it holds nothing; WakersUnknown says the Agent could not read
	// its watch state, which is not the same as holding nothing. The Control Plane keeps both
	// with the row, so its sessionWire has to carry them too.
	Wakers        *Wakers `json:"wakers,omitempty"`
	WakersUnknown bool    `json:"wakersUnknown,omitempty"`
	// PendingPeers is what is still on its way to this session as peer messages, omitted when
	// nothing is. A queue run's tree is not finished while a message to a member is in transit
	// (#5270), so the Control Plane's sessionWire has to carry it too.
	PendingPeers *PendingPeers `json:"pendingPeers,omitempty"`
	// TitleSetBy mirrors Meta.TitleSetBy ("user" | "parent" | ""): who last set Title. It
	// rides the wire so a reader outside this process can tell a name the user chose from one
	// a parent wrote — the same reason Origin / OriginSession are here. Display-only for now;
	// the refusal itself is enforced at the Agent's rename endpoint, never on the wire.
	TitleSetBy string `json:"titleSetBy,omitempty"`
	// PlanReviewers mirrors Meta.PlanReviewers: which session reviewed each plan this one
	// wrote. It rides the list so every device that reads the list offers "Review again";
	// the Control Plane's sessionWire has to carry it too or it vanishes there. Always emitted
	// (never omitted, [] when empty): its presence tells the Console this Agent knows the
	// field, so an absent link means "unlinked", not "an older Agent".
	PlanReviewers []PlanReviewer `json:"planReviewers"`
	Display       string         `json:"display"`   // human-readable name (title → claude label → repo@time); never the slug alone
	Color         string         `json:"color"`     // terminal background hue (hex); SSM carries its host color
	Label         string         `json:"label"`     // claude --name display name (claude only)
	Started       string         `json:"started"`   // "01/02 15:04" local time, for the list
	CreatedAt     string         `json:"createdAt"` // RFC3339
	// StoppedAt is when the Agent first saw this session's pane gone (Meta.StoppedAt, RFC3339), set
	// only on a stopped row and omitted on a live one or one stopped before the Agent stamped it.
	// The Console's Active view lists a stopped session for a day after this instant, so a missing
	// value must read as "unknown", never as "just now".
	StoppedAt string `json:"stoppedAt,omitempty"`
	RemoteUrl string `json:"remoteUrl"` // claude.ai Remote Control URL, when RC is bridged
	State     string `json:"state"`     // claude live state: working | idle | question | ""
	Alive     bool   `json:"alive"`     // true = live tmux session; false = stopped
	Resumable bool   `json:"resumable"` // false = stopped agent session whose working dir is gone (shell/ssm stay true)
	// BackgroundBusy: state is idle (turn done) but work an earlier turn started is still
	// running — claude: a run_in_background task under the pane; muse: a tool call still in
	// progress; managed codex: a background terminal. Lets the Console mark a session that is
	// waiting for input as "still working in bg".
	BackgroundBusy bool `json:"backgroundBusy"`
	// BackgroundBusyReason: WHAT is running behind the idle prompt — "process" (a
	// run_in_background worker, or a muse tool other than bash), "subagent" (a background
	// Task/Workflow agent, which spawns no process), "shell" (a Monitor / waiting background
	// shell, a muse bash, a codex background terminal). Display only: the badge lights on
	// BackgroundBusy, this only chooses its wording, so an unknown
	// (or dropped) value falls back to the generic "running in background".
	BackgroundBusyReason string `json:"backgroundBusyReason,omitempty"`
	// BackgroundSince (RFC3339) is when the current BackgroundBusy period began: the first poll
	// that observed it, in memory (resets when the Agent restarts or the flag goes false).
	// BackgroundAgeSec is its age on the Workspace's own clock, which is what the Control Plane
	// compares with background_hold_max so that clock skew cannot lapse a row (#2338). Absent =
	// not background-busy, or an older Agent: the CP then keeps holding.
	BackgroundSince  string `json:"backgroundSince,omitempty"`
	BackgroundAgeSec int    `json:"backgroundAgeSec,omitempty"`
	// ProgressAt (RFC3339) is the newest sign that a working / compacting row is still doing
	// something: its state file, the kind's own state source, a pane repaint, or a live tool
	// process (now). The Control Plane stops letting a busy row hold the Workspace awake once
	// it is older than an hour — decided on ProgressAgeSec below, never by reading this string.
	// "" = unknown, not busy or not observable for this kind — the CP then keeps holding.
	ProgressAt string `json:"progressAt,omitempty"`
	// ProgressAgeSec is the age of ProgressAt on the Workspace's own clock, which the CP
	// compares with its threshold so that a Workspace clock behind or ahead of the CP's cannot
	// lapse a live row. 0 / absent = fresh or unknown: both hold.
	ProgressAgeSec int `json:"progressAgeSec,omitempty"`
	// StateSince (RFC3339) is when a working / compacting row's current state began, so the
	// admin forecast can show how long a session has been holding the Workspace. Approximate:
	// the older of the first poll that observed the state (in memory, resets when the Agent
	// restarts) and, for hook kinds, the status file's mtime. "" = not busy.
	StateSince string `json:"stateSince,omitempty"`
	// RateLimitResumeAt is the automatic resume time (RFC3339) of a current window limit.
	// It can survive a stop when the scheduler has a booking.
	RateLimitResumeAt string `json:"rateLimitResumeAt,omitempty"`
	// StoppedLimit is the confirmed limit kind ("limited" or "spend_limit") of a stopped
	// session. State and Alive retain their stopped-row values.
	StoppedLimit string `json:"stoppedLimit,omitempty"`
	// ForkAtTerminal: a Terminal (CLI) session that can still fork from a past message, because
	// its kind forks through an API this launch route reaches (opencode 2 on af's shared serve).
	// The Console offers "fork from here" on a Terminal session only when it is set; managed
	// sessions do not need it. Absent = not offered.
	ForkAtTerminal bool `json:"forkAtTerminal,omitempty"`
	// AuthOkAt is when the agent's login in force RIGHT NOW was written (RFC3339), claude
	// and codex, empty when there is nothing to judge on (claude.AuthOKAt). Display only, and
	// read against a TURN'S time rather than the clock: an error block whose turn is older
	// than this has already been re-authenticated, so the mirror stops offering a fix for
	// something the user has already fixed (docs/log/47 §4-11).
	AuthOkAt string `json:"authOkAt,omitempty"`
	// Context: current context-window fill (newest assistant turn's prompt tokens), nil when
	// none recorded yet or for a kind whose transcript carries no usage (agy, shell, ssm). Drives the Console's ContextBar in
	// both the terminal and chat heads without a separate transcript poll.
	Context *ContextUsage `json:"context,omitempty"`
	// Branch is the session's start branch (Meta.Branch). CurrentBranch is the
	// working copy's branch right now; it is set ONLY when it differs from Branch, at
	// which point BranchDrift is true — the working tree was switched under the session
	// (a checkout that bypassed the guard). The Console badges the row so the mishap is
	// visible even though it can't be prevented at the git layer.
	Branch        string `json:"branch,omitempty"`
	CurrentBranch string `json:"currentBranch,omitempty"`
	BranchDrift   bool   `json:"branchDrift,omitempty"`
	// Worktree marks a session running in a linked git worktree — the Console offers
	// branch rename (deferred naming) only for these, since renaming a standalone
	// clone's branch is a different, rarer intent.
	Worktree bool `json:"worktree,omitempty"`
	// ExitReason explains why a STOPPED session's agent process terminated, when the
	// pane exit recorder caught an abnormal end: "oom" (memory-killed), "killed"
	// (SIGKILL, non-OOM), or "crashed" (fault / non-zero exit). Empty for live sessions,
	// clean quits, and deliberate stops — those show the plain "stopped" chip. ExitCode is
	// the raw pane wait status (128+signal on a kill; 137 = OOM SIGKILL) and ExitSignal
	// the derived signal number, both surfaced in the row tooltip.
	ExitReason string `json:"exitReason,omitempty"`
	ExitCode   int    `json:"exitCode,omitempty"`
	ExitSignal int    `json:"exitSignal,omitempty"`
	// Carried is the kind of interaction that was on screen when the session was folded
	// away ("question" | "plan" | "permission"). Set only on stopped rows
	// (docs/log/75 §75.6.5).
	//
	// Why the list needs it: a stopped session's state is the single word "stopped", and
	// the fact that a question is waiting for an answer showed up nowhere at all. Once
	// waiting on a person can be folded away (docs/log/75 P2), a folded question that is
	// invisible in the list cannot be told apart from one silently lost. The card is there
	// if you open the mirror, but nobody opens it without a reason to.
	Carried string `json:"carried,omitempty"`
	// CarriedLive is the kind of a carried interaction that is still there on a LIVE row
	// (a session started again without answering the card). Carried stays stopped-only so the
	// session list does not change; this field is what lets the Control Plane keep an
	// auto-run open until the card is answered, discarded or expired. Never set on a stopped row.
	CarriedLive string `json:"carriedLive,omitempty"`
	// HandoffPending: the LAST successor's first prompt this session proposed
	// (propose_session_handoff) has not been launched. It clears the moment that proposal is
	// launched or discarded — or a newer one is launched in its place, since proposals are
	// kept after launch and an older one a later proposal replaced is not pending work.
	//
	// Why the list needs it, for the same reason as Carried above: the proposal exists only
	// as a card in the mirror and raises no notification, while the session that made it goes
	// idle — the chip of a session with nothing left to do. The next step of the work is then
	// invisible until someone happens to open that conversation. Sent on stopped rows too: a
	// session folded away with an unlaunched handoff is exactly the one nobody will reopen.
	HandoffPending bool `json:"handoffPending,omitempty"`
	// Locked mirrors Meta.Locked: the user pinned this session against deletion, so
	// every removal path (stop=forget meta / delete / TTL prune / a working-copy
	// delete that would take it down with it) refuses until it is unlocked. The
	// Console badges the row and disables its delete item off this flag.
	Locked   bool `json:"locked,omitempty"`
	Archived bool `json:"archived,omitempty"`
	// ArchivedAt mirrors Meta.ArchivedAt (RFC 3339), sent on the shelf rows only. The work-folder
	// expiry counts its seven days from it, so without it nothing outside the Agent can check
	// that rule. Omitted when the meta carries no stamp.
	ArchivedAt string `json:"archivedAt,omitempty"`
	// ArchivedBy mirrors Meta.ArchivedBy, sent on the shelf rows only.
	ArchivedBy string `json:"archivedBy,omitempty"`
	// ChildStarts mirrors Meta.ChildStarts, for list_child_sessions.
	ChildStarts int `json:"childStarts,omitempty"`
	// KeepAwakeUntil mirrors Meta.KeepAwakeUntil: while it is in the future the
	// idle-stop reaper leaves this session AND its workspace alone (docs/log/75). Carried
	// on stopped rows too — a pin that is set has to be visible before it expires, or it
	// cannot be released.
	KeepAwakeUntil string `json:"keepAwakeUntil,omitempty"`
	// LastTurnEndAt is when this session's newest turn actually ENDED (RFC3339), and empty
	// when nothing here can say so. It answers "is this one finished?" for a reader with no
	// eyes on the mirror — a parent polling its children (ADR 0073 decision 9), where the
	// state word alone cannot distinguish a child that has finished from one that has not
	// started.
	//
	// ⚠️ It is present only while the newest thing that happened IS a turn ending: a session
	// that is mid-turn, or that was restarted since (SessionStart resets the marker), reads
	// empty. That is the point rather than a gap — the underlying bit exists precisely to keep
	// "the turn ended" apart from "an idle we cannot explain" (status.SessionStatus.TurnEnd,
	// docs/log/51), and a fabricated time would be read as evidence of completion.
	LastTurnEndAt string `json:"lastTurnEndAt,omitempty"`
	// LastTurnEndReason qualifies LastTurnEndAt for Terminal kinds that expose
	// their failure evidence to auto-run.
	LastTurnEndReason string `json:"lastTurnEndReason,omitempty"`
	// TurnEndReadAt is, for a kind whose turn end is only polled (agy, copilot, cursor, kiro), the
	// instant (RFC 3339, this host's clock) this row began to read the session's state, on a row
	// that is idle with the end of its latest turn known to be that turn's own: every input the
	// session took was written before it. Empty when the end was only inferred, and for the other
	// kinds, whose LastTurnEndAt is told by the kind itself. The Control Plane takes a queue run
	// to end there when it reads the run's last answer.
	TurnEndReadAt string `json:"turnEndReadAt,omitempty"`
	// LastTurnStartAt is when this session's newest turn STARTED (RFC 3339, this host's clock),
	// "" when none was seen (status.TurnStart). It survives a stop. The Control Plane drops a
	// queue run's hand-back (defer_queue_item) when a turn of the run's tree started after the
	// call.
	LastTurnStartAt string `json:"lastTurnStartAt,omitempty"`
	// LastTurnRanFromAt is set when the newest start was recorded late: when the host first
	// recorded that turn, earlier than LastTurnStartAt. The hand-back check reads it instead.
	LastTurnRanFromAt string `json:"lastTurnRanFromAt,omitempty"`
	// InputNotDelivered is true while the session reads idle because the last input never reached
	// the CLI (hook-less kinds and opencode Terminal: the input did not show up in the kind's source
	// within its window). It is not a turn end: LastTurnEndAt is not set and no idle watch version exists.
	// It clears when the input appears late or the next input starts a turn.
	InputNotDelivered bool `json:"inputNotDelivered,omitempty"`
	// LastSay is the opening line of the agent's newest utterance — one line, whitespace
	// collapsed, capped at 120 runes by the agent that produced it (ADR 0078 decision 12).
	// Empty when the session has not spoken yet, and for agy, shell and ssm, which are not
	// read for it (sessionx/overview_facts.go).
	//
	// The capping is deliberately on THIS side of the wire: a card shows one ellipsized line
	// whatever arrives, so a whole answer relayed to the Console would be payload nobody
	// reads, multiplied by every session on a 4 s poll. Display only — nothing decides
	// anything from this text.
	LastSay string `json:"lastSay,omitempty"`
	// LastAnswerAt is when the agent's newest COMPLETED answer was recorded (RFC 3339, the
	// time the CLI's own store gives that answer), and LastAnswerModel the model that wrote it.
	// Both describe the answer LastSay shows for the kinds whose reader owns them
	// (agents.AnswerReader), and are empty when the store gives no trustworthy value. Unlike
	// LastTurnEndAt they survive a new prompt, a restart and a failed or cancelled later turn,
	// because they are read off the store rather than observed. Display only.
	LastAnswerAt    string `json:"lastAnswerAt,omitempty"`
	LastAnswerModel string `json:"lastAnswerModel,omitempty"`
	// SelectedModel is the model the session is set to run (Meta.Model: the launch choice or a
	// later switch), relayed only for the kinds whose answers record their own model
	// (agents.AnswerReader). It is what a card falls back to, labelled as such, until an answer
	// records the model that actually wrote it; a switch alone never relabels an earlier answer.
	SelectedModel string `json:"selectedModel,omitempty"`
	// TokenSpends is each recent REPLY's newly-consumed tokens (uncached input + newly-cached
	// + output), oldest first, capped at the newest two dozen — the trend the overview card
	// draws beside the context gauge (ADR 0078 decision 13). Empty for agy, shell and ssm.
	//
	// One point per reply, not per transcript row: an agent writes a reply's text and each of
	// its tool calls as separate records, and the Console folds exactly that run into one
	// block, so the two sides must fold it the same way or the card and the chat would draw
	// different trends for one session. Display only.
	TokenSpends []int `json:"tokenSpends,omitempty"`
	// PR is the newest GitHub pull request whose head is the branch this session works on, with
	// its state and the CI rollup of its head commit (#1062). Absent for other providers, for a
	// Workspace without a GitHub connection, for the repository's default branch, and until the
	// background refresh has answered — the list itself never waits on GitHub (internal/branchpr).
	PR *branchpr.PR `json:"pr,omitempty"`
	// PRUnread says PR is absent because no call has answered yet, not because the branch has none.
	PRUnread bool `json:"-"`
	// Ports are the TCP ports this session's own processes listen on, reachable on
	// http://127.0.0.1 — what the row offers to open in the browser pane (#1062). Live sessions
	// only, attributed by the process's AF_SESSION_NAME, so another session's server never
	// shows here (internal/listenports).
	Ports []int `json:"ports,omitempty"`
	// Links are the work items and PRs the session is linked to, the launch item first as
	// "started" (#3134, LinksOf). Read from the meta alone, so a stopped row has them too.
	Links []WorkItemLink `json:"links,omitempty"`
	// StopAfterTurnAt mirrors Meta.StopAfterTurnAt: the session is armed to stop itself at
	// the end of the running turn (docs/log/85). The row has to say so, because the arm is
	// usually set from inside the conversation (the MCP tool) where the user only sees prose
	// claiming it was set, and because a session that is about to fold itself away must be
	// cancellable before it does.
	StopAfterTurnAt string `json:"stopAfterTurnAt,omitempty"`
	// SpendCapUSD / SpendCapHitAt mirror Meta's spend budget (#1054): the row's "paused:
	// budget" badge and the budget dialog's starting value. The spend itself is NOT here —
	// it is a whole-transcript read, kept off this 4 s poll (GET /sessions/{name}/spend).
	SpendCapUSD   float64 `json:"spendCapUsd,omitempty"`
	SpendCapHitAt string  `json:"spendCapHitAt,omitempty"`
	// GeneratedImages / GeneratedImagesPath: how many images generate_image has stored for
	// this session, and the folder they are in, browse-root relative (ADR 0080 decision 8).
	// Both absent when there are none, which is what the Console's "Generated images (N)"
	// menu item turns on — an entry that is only offered when there is something to open.
	//
	// The path rides the wire rather than being derived on the far side: the folder is named
	// by uuidV5(dir + "|" + name), an Agent-internal rule the Console could reproduce and
	// would then have to keep in step forever. Asking an endpoint at click time was the other
	// option, and it decides "is there anything" AFTER the menu is already open.
	GeneratedImages     int    `json:"generatedImages,omitempty"`
	GeneratedImagesPath string `json:"generatedImagesPath,omitempty"`
}

// CatalogEntry is one row of GET /sessions/catalog, the sharing inventory the Control Plane
// mirrors into shared_session_catalog. It carries only what that sync stores. The catalog
// lists archived sessions too, so it grows with the member's whole history; sending the full
// Session (lastSay, context, display, …) took a real 1,174-session catalog past the CP's
// read limit. A field added here must also be stored by the CP's syncCatalogLocked, which is
// its only reader.
type CatalogEntry struct {
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Dir           string `json:"dir"`
	Repo          string `json:"repo"` // FolderLabel: display only, a share is matched by WorkingCopyID
	WorkingCopyID string `json:"workingCopyId,omitempty"`
	Title         string `json:"title,omitempty"`
	Label         string `json:"label,omitempty"`
	CreatedAt     string `json:"createdAt"`
	// State is the live state (working | idle | question | …), sent only while Alive: the CP
	// drops it for a stopped session, so computing it there would be wasted work.
	State    string `json:"state,omitempty"`
	Alive    bool   `json:"alive"`
	Archived bool   `json:"archived,omitempty"`
}

// CatalogResponse is the body of GET /sessions/catalog.
//
// Without a "since" query it is {"sessions": [...]}, exactly as before, so an older Control
// Plane reads it unchanged. With "since" present (empty on a first call) it also carries Cursor.
// With a cursor the Agent still recognises (same Epoch, not older than what it kept) Delta is
// true, Sessions holds only the rows that changed after it and Deleted the names that are gone;
// otherwise Sessions is the whole catalog and Delta is false — the reader replaces its copy.
// A reader that gets no Delta flag (an Agent from before this existed) must treat the body as
// the whole catalog. Cursor is "<epoch>.<revision>": the epoch is random per Agent process and
// the revision a counter, so no wall clock is involved and a restarted Agent never matches an
// old cursor.
//
// was: map[string]any{"sessions": items}
type CatalogResponse struct {
	Sessions []CatalogEntry `json:"sessions"`
	Cursor   string         `json:"cursor,omitempty"`
	Delta    bool           `json:"delta,omitempty"`
	Deleted  []string       `json:"deleted,omitempty"`
}

// ContextUsage is a claude session's current context fill — the newest assistant
// turn's prompt token breakdown. It is serialized into Session.Context so the
// Console can render the /context-like gauge in BOTH the terminal and chat heads
// straight off the sessions list, with no separate transcript poll. The field
// names match the Console's ContextBar props (read / create / fresh / model).
type ContextUsage struct {
	Read   int    `json:"read"`   // cache_read_input_tokens (reused cache)
	Create int    `json:"create"` // cache_creation_input_tokens (newly cached)
	Fresh  int    `json:"fresh"`  // input_tokens (uncached)
	Model  string `json:"model"`
	// Window and WindowSource mirror usagex.ContextUsage's own fields (session.ts's
	// SessionContextUsage has carried them since before any kind populated them here): the
	// context-window size the fill was measured against, and whether the agent knows it
	// exactly ("recorded", e.g. lcpp's own engine catalog window) or the Console has to guess
	// it from the model name (absent, ContextBar's own contextWindow() fallback). Zero/absent
	// means "let the Console guess" — never a fabricated window.
	Window       int    `json:"window,omitempty"`
	WindowSource string `json:"windowSource,omitempty"`
	// CompactAt is where the fill tops out below the model's window (claude's auto-compact
	// point), the value an estimated Window drops back to. The chat mirror reads a newer fill
	// from the transcript than this snapshot, and after a compaction Window alone would leave it
	// against the full window. Zero when nothing lowers the window.
	CompactAt int `json:"compactAt,omitempty"`
	// ModelWindow is the window the model runs with when the Agent knows it is smaller than the
	// name suggests (claude's CLAUDE_CODE_DISABLE_1M_CONTEXT): the next step past CompactAt.
	ModelWindow int `json:"modelWindow,omitempty"`
}

func TmuxName(name string) string { return TmuxPrefix + name }

// ExitRecorder is the command the launch appends to a session's pane program, so it also
// marks the pane the session was launched in: claude's hook-origin check finds that pane by
// this string among any the user split off.
func ExitRecorder(name string) string { return "workspace-agent record-exit '" + name + "'" }

// ExactTarget returns a tmux target that matches NAME exactly. Without the leading
// '=', tmux's -t resolution prefix-matches, so a target like "claude_agent-fleet"
// would match an unrelated "claude_agent-fleet-sh" — wrongly reporting "already
// running" (blocking session creation) or killing the sibling on
// stop/archive/recreate.
func ExactTarget(tn string) string { return "=" + tn }

// Meta records how to (re)launch a session. tmux destroys a session when
// its program exits (e.g. the user quits claude), losing the kind/dir/model we
// need to relaunch. We persist it in the home volume (MetaDir) so the session stays
// listed and clicking it re-runs claude --resume in the SAME session id (derived from
// dir+name). Home survives Stop→Start and Recreate (which deletes only ~/repos), so a
// stopped session remains listed across both. After a Recreate an agent session's
// working dir is usually gone, so it is listed as not resumable; shell and ssm sessions
// stay resumable (shell falls back to home, ssm starts there). The dir is denylisted in the file
// browser.
// MaxPlanReviewers bounds Meta.PlanReviewers; the oldest link is dropped first.
const MaxPlanReviewers = 16

// PlanReviewer links one plan file of a planner session to the session that reviewed it.
type PlanReviewer struct {
	Path     string `json:"path"`
	Reviewer string `json:"reviewer"`
	// Auto is the optional "review automatically, up to N rounds" setting of this review and
	// the loop's own progress (nil = never set). It lives on the link, next to the reviewer,
	// so the Agent can run the loop with no tab open and the count survives an Agent restart.
	Auto *PlanAuto `json:"auto,omitempty"`
}

// PlanAuto is the state of one review's automatic re-review loop. Enabled is the only switch:
// every way the loop ends (approve, the round limit, any failure) clears it and records why in
// Stop, so a stopped loop never restarts on its own.
type PlanAuto struct {
	Enabled bool `json:"enabled"`
	// Max bounds Round: the number of automatic re-reviews this loop may send.
	Max int `json:"max"`
	// Round counts the re-reviews already sent. It is written BEFORE a send, so a crash between
	// the write and the send costs a round rather than allowing an extra one.
	Round int `json:"round"`
	// Verdict is the reviewer's latest reply not yet acted on: "changes-requested" (the only
	// value that lets the next re-presented plan go out) or "" (nothing waiting).
	Verdict string `json:"verdict,omitempty"`
	// VerdictAt (RFC3339) dates Verdict; an old one is not acted on (see planAutoVerdictTTL).
	VerdictAt string `json:"verdictAt,omitempty"`
	// Plan is the fingerprint of the plan text the last automatic re-review was sent for.
	Plan string `json:"plan,omitempty"`
	// Stop says why the loop ended: approved | max_rounds | verdict_unclear | send_failed |
	// reject_failed | dialog_not_shown | not_plan_mode | plan_changed | stale | ambiguous_reviewer |
	// interrupted. "" while it runs.
	Stop string `json:"stop,omitempty"`
	// Gen names this loop instance: every switch-on, switch-off and change of reviewer moves it,
	// and a round in flight re-checks it before each side effect, so a round claimed before the
	// member changed the setting never sends or rejects afterwards.
	Gen int `json:"gen,omitempty"`
	// Inflight is true from the moment a round is claimed until its reject went through. An Agent
	// that finds it set at boot died inside a round and ends the loop ("interrupted").
	Inflight bool `json:"inflight,omitempty"`
	// Prompt is the follow-up text with {session} {path} {rev} placeholders, in the language the
	// Console was displaying when the loop was switched on (the Agent has no catalogue of its own).
	Prompt string `json:"prompt,omitempty"`
}

// Place kinds. PlaceOther is a directory that is none of the named places (outside ~/repos and
// ~/spaces, or not directly under either); it carries no ID, because a folder name there names
// nothing a client can group by.
const (
	PlaceRepo     = "repo"
	PlaceWorktree = "worktree"
	PlaceSpace    = "space"
	PlaceHome     = "home"
	PlaceOther    = "other"
)

// Place is where a session runs, as Meta.Place and Session.Place carry it.
type Place struct {
	// Kind is one of the Place* constants.
	Kind string `json:"kind"`
	// ID is the folder name: under ~/repos for repo and worktree, under ~/spaces for space; ""
	// for home and other.
	ID string `json:"id,omitempty"`
	// Parent is, for a worktree, the folder under ~/repos of the main working copy it hangs
	// off; "" otherwise, and when that copy lies outside ~/repos.
	Parent string `json:"parent,omitempty"`
}

// Clone returns a copy of p, so a wire row never aliases the meta's value.
func (p *Place) Clone() *Place {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// ProjectPrompt names a stored first prompt that can be sent (POST /projects/deliver).
type ProjectPrompt struct {
	ID string `json:"id"`
	// Waiting: it was never sent, because its attachments were to follow. Otherwise
	// InitialPromptState says how the last delivery ended.
	Waiting bool `json:"waiting,omitempty"`
	// Replaces is set for a prompt that makes its session the project's coordinator: the one the
	// member agreed to replace, "" for none. With another one there now, a delivery is refused until
	// the member names that one.
	Replaces *string `json:"replaces,omitempty"`
	// MayHaveArrived: an earlier delivery ended with no known outcome, also when the last one
	// certainly sent nothing.
	MayHaveArrived bool `json:"mayHaveArrived,omitempty"`
}

// SpawnStartsPerMember is how many sessions a session may start between two messages of its
// member: archiving frees a slot without a person, so this is what bounds the total (ADR 0073).
const SpawnStartsPerMember = 30

type Meta struct {
	// FromMCP: the session was told something an MCP server answered (a first prompt from the
	// Assistant's draft, or a conversation copied from one). No extract of it goes to a model. Set
	// before the session is published and before any input reaches it.
	FromMCP bool   `json:"fromMcp,omitempty"`
	Name    string `json:"name"`
	Dir     string `json:"dir"`
	// Subdir narrows the agent's CWD to a folder BENEATH Dir (slash-relative, e.g.
	// "console/src"), chosen at launch. Dir stays the working copy root so everything
	// that reasons about the copy — worktree pruning, the checkout guard, cleanup
	// grouping, the Console's per-repo grouping — keeps working unchanged; only the
	// launched process starts deeper (see CWD). "" = start at Dir, the default.
	Subdir string `json:"subdir,omitempty"`
	// SubdirOwned marks a Subdir that was made for this session inside its parent's space (ADR 0142,
	// the sub-folder amendment). Such a session never falls back to Dir, which is the folder its
	// parent works in: CWD keeps naming the Subdir, and a launch without it is refused
	// (sessionx.reserveLaunchIf).
	SubdirOwned bool `json:"subdirOwned,omitempty"`
	// LaunchRoot is the physical working-copy root the session's process entered at its latest
	// launch (sessionx.resolveLaunchRoot), recorded once so a link re-pointed under a running
	// session cannot move it. Only a live session is judged by it: a stopped one enters whatever
	// Dir resolves to at its next launch. "" = never recorded (a row from before the field, or a
	// shell), and the root is then derived from Dir as it resolves now.
	LaunchRoot string `json:"launchRoot,omitempty"`
	Model      string `json:"model"`
	// Effort / Mode are the desired thread settings. They live beside Model so a change
	// survives Agent/workspace restarts and is inherited by fork/recreate: a Managed change
	// is written here by the settings endpoint, a switch made in a TUI is read back from the
	// CLI's own store when the slot is resumed (agents.SettingsRecaller).
	Effort string `json:"effort,omitempty"`
	Mode   string `json:"mode,omitempty"`
	// SkipPermissions is this session's answer to "skip the permission prompts?"
	// (docs/log/76): true = launch with the fleet's default bypass (claude
	// --dangerously-skip-permissions and each kind's equivalent flag), false = ask for
	// approval on every tool run. Being THREE-valued is the point: nil means unspecified,
	// i.e. follow the per-kind default in ui-prefs. Without separating false from nil there
	// is no way to express "off in settings, back on for this one session".
	// It only takes effect at launch (a TUI needs a restart). A plan launch drops the
	// bypass for every kind, so mode=plan still prompts even when this is true.
	SkipPermissions *bool `json:"skipPermissions,omitempty"`
	// MuseContributorMode is the Muse Code contributor mode this session runs with (#2535),
	// resolved from ui-prefs museContributorMode when the session is created and passed as
	// `--contributor-mode` every time a host is spawned for it. It is recorded rather than read
	// at each spawn because the flag is per process: a restart reading the current setting
	// would move a conversation the member started with it off into product-improvement use.
	// A meta written before the field existed reads false, which is off.
	MuseContributorMode bool   `json:"museContributorMode,omitempty"`
	Kind                string `json:"kind"`
	// Driver selects the control route (docs/log/27): "" | "tui" = the traditional TUI
	// inside tmux, "managed" = a shared runtime plus structured RPC (no pane). The default
	// tui persists as "", keeping existing metas byte-identical on disk.
	Driver string `json:"driver,omitempty"`
	// Route is the explicit route selection (ADR 0128 decision 3): the route id and a stable
	// reference to the connection it runs on. nil is "keep the kind's own resolution rules" and
	// is what every session written before the field existed reads as, so a meta without it is
	// byte-identical on disk and behaves exactly as before. Never a fallback: a session whose
	// connection is gone stops with a reason instead of moving to another.
	Route *routes.Selection `json:"route,omitempty"`
	// LaunchRoute is the route and credential binding this session's create resolved to, with or
	// without an explicit selection (ADR 0138 D11). Written once, when the session is created, and
	// never re-resolved: it is the launch-time evidence a policy judges the session on. nil on a
	// session created before the record existed.
	LaunchRoute *routes.Launch `json:"launchRoute,omitempty"`
	Title       string         `json:"title"` // user-supplied display title (optional); "" = auto
	// SuggestedTitle is a headless-LLM-generated candidate the Console offers via a
	// dismissible banner once the session has had a couple of exchanges and has no
	// user title yet. "" = none pending (not generated yet, already accepted into
	// Title, or dismissed).
	SuggestedTitle string `json:"suggestedTitle,omitempty"`
	// SuggestedTitleDismissed latches true once the user accepts OR dismisses a
	// suggestion, so a session is offered one at most once (v1: no re-suggestion loop).
	SuggestedTitleDismissed bool `json:"suggestedTitleDismissed,omitempty"`
	// TitleSetBy records WHO last set Title: TitleSetByUser, TitleSetByParent, or "" for
	// the title a create carried (ADR 0073 decision 4, amended 2026-09-11). It exists for
	// one refusal — a parent may rename its own child, but not over a name the user chose
	// in the Console — and the asymmetry is the point: the user's rename always wins, so
	// the only value that refuses anything is "user".
	//
	// Clearing the title resets this to "", for the same reason it re-opens auto-suggestion:
	// the session is back in the state a fresh one is in, and nothing is being overwritten.
	TitleSetBy string `json:"titleSetBy,omitempty"`
	// PlanReviewers remembers which session reviewed each plan FILE this session wrote, newest
	// last, at most MaxPlanReviewers. It lives here (not in the browser) so the "Review again
	// in <reviewer>" shortcut follows the user to another device. Only the reviewer's NAME is
	// stored; the Console labels it from the live list, and a name that is no longer in the
	// list is never offered.
	PlanReviewers []PlanReviewer `json:"planReviewers,omitempty"`
	Color         string         `json:"color"` // terminal background hue (hex); set at create (SSM host color)
	Label         string         `json:"label"` // claude --name (display); derived from Title at create/recreate
	Repo          string         `json:"repo"`  // working dir basename
	// Place is where the session runs (a repository, a linked worktree, a space or home),
	// decided once when the meta is created (sessionx.PlaceOf) and never re-derived from the
	// folder name: a space and a repository can share one. nil on a meta written before the
	// field existed, and readers must then fall back to the directory.
	Place *Place `json:"place,omitempty"`
	// Branch is the git branch the working copy (Dir) was on when this session was
	// created/recreated. Compared against Dir's current branch on each list to flag
	// drift — a `git checkout` that slipped past the checkout guard (agent/manual
	// shell inside the session). "" when Dir isn't a git working tree, or for
	// pre-existing sessions minted before this field. Never rewritten after create,
	// so the drift comparison stays meaningful.
	Branch    string `json:"branch,omitempty"`
	CreatedAt string `json:"createdAt"` // RFC3339, set at create
	StoppedAt string `json:"stoppedAt"` // RFC3339, set lazily when first seen exited; "" while live
	Archived  bool   `json:"archived"`  // true = hidden from the active list, restorable (jsonl kept)
	// ArchivedAt is when the session went onto the shelf (RFC3339); "" while it is live and on
	// a row archived before the field existed. The af-work prune stamps such a row the first
	// time it sees it, and removes ~/.af-work/<name> once the stamp is a week old.
	ArchivedAt string `json:"archivedAt,omitempty"`
	// ArchivedBy names the parent session that archived this one, "" when the member did (or the
	// idle expiry). ArchiveKept says the member restored it from such an archive.
	ArchivedBy  string `json:"archivedBy,omitempty"`
	ArchiveKept bool   `json:"archiveKept,omitempty"`
	// FinishedStopAt is the StoppedAt of a stop that found the session idle with its last turn
	// ended: the evidence a stop leaves, since it removes the status record (ADR 0073, #7101).
	FinishedStopAt string `json:"finishedStopAt,omitempty"`
	// ChildStarts counts the sessions this one started since its member last wrote to it.
	ChildStarts int `json:"childStarts,omitempty"`
	// ShelfRevision identifies one stay on the shelf across an incomplete space restore.
	ShelfRevision string `json:"shelfRevision,omitempty"`
	// Locked pins the session against deletion: /stop (forgetting the meta), DELETE
	// /sessions/{name}, the stopped-TTL auto prune and being taken down together with a
	// deleted working copy are all refused while it is locked (archiving is reversible, so
	// it stays allowed). Release with POST /sessions/{name}/lock {"locked":false}. The
	// protection lives in the Agent's REST layer, so a deletion coming from the Console, an
	// operator (MCP) or the bridge is stopped the same way.
	Locked bool `json:"locked,omitempty"`
	// KeepAwakeUntil pins the session (and with it the workspace) against the idle-stop
	// reaper until this instant (RFC3339). Empty / past = not pinned.
	//
	// Why an instant rather than a boolean (docs/log/75 §75.5): a pin nobody remembers to
	// clear becomes the same thing as a forgotten terminal tab — something that quietly
	// keeps billing. A real reason not to stop lasts a few hours; anything else should
	// expire on its own, and extending is one more press.
	//
	// Why it is needed at all: for shell / ssm sessions af cannot tell whether a job is
	// running right now (by foreground command name an abandoned less looks like a build,
	// and ssm always holds aws). Rather than guessing, the decision was to have the user
	// declare it.
	KeepAwakeUntil string `json:"keepAwakeUntil,omitempty"`
	// StopAfterTurnAt arms a one-shot self-stop (docs/log/85): the instant (RFC3339) the arm
	// was set. At the first end of turn observed AFTER it, the session is halted — the
	// resumable stop, so nothing is lost and the user can pick the session back up.
	//
	// Why an instant rather than a boolean, the same reason as KeepAwakeUntil and the
	// opposite of it (one says "do not stop", this one says "stop"): the value doubles as the
	// lower bound the completion evidence is cut by, so a leftover end-of-turn marker from
	// the PREVIOUS turn cannot fire it, and an arm nobody consumed expires on its own
	// (stopArmMaxAge) instead of folding a session away hours later, in the middle of
	// unrelated work.
	StopAfterTurnAt string `json:"stopAfterTurnAt,omitempty"`
	// StopArmID names this arm (StopArmKey). Every write that sets an arm gives it a new one.
	StopArmID string `json:"stopArmId,omitempty"`
	// StopRunArmAt is the StopAfterTurnAt value that a scheduled run's stop wrote, and StopRunAt
	// (RFC3339Nano) when that run began. The arm is the run's exactly while the first equals
	// StopAfterTurnAt, and is live only while RunStopStands says so.
	StopRunArmAt string `json:"stopRunArmAt,omitempty"`
	StopRunAt    string `json:"stopRunAt,omitempty"`
	// BackgroundNudge is the last background-done nudge (sessionx/background_wake.go, #4581).
	// On the meta rather than in memory so an Agent restart cannot nudge the same finished
	// turn twice, and so the hourly cap that stops a nudge loop survives one.
	BackgroundNudge *BackgroundNudge `json:"backgroundNudge,omitempty"`
	// SpendCapUSD is the session's spend budget in US dollars (#1054); 0 = none. The spend it
	// is compared with is an estimate (spend_cap.go), so this is a guard against a runaway
	// session, not a billing limit.
	SpendCapUSD float64 `json:"spendCapUsd,omitempty"`
	// SpendCapHitAt is the instant (RFC3339) the spend was first seen at or over the cap. While
	// it is set, a new prompt re-arms the stop-after-turn instead of releasing it, so every
	// further turn ends in a stop until the cap is raised above the spend (which clears it).
	SpendCapHitAt string `json:"spendCapHitAt,omitempty"`
	// SpendCapArmAt is the StopAfterTurnAt value the budget itself wrote. The arm is the budget's
	// exactly while the two are equal (SpendCapOwnsArm); a user or schedule arm has its own
	// instant, so the budget never releases a stop it did not set.
	SpendCapArmAt string `json:"spendCapArmAt,omitempty"`
	// SpendCapArmPrev is the arm the budget's earlier one displaced — a user's or schedule's stop
	// whose instant came after the crossing turn ended and so would have missed it. Lifting the
	// crossing puts it back, so raising the cap never cancels a stop someone else asked for.
	SpendCapArmPrev string `json:"spendCapArmPrev,omitempty"`
	// SpendFrom is the instant (RFC3339Nano) the session's own spend starts from, set on a fork.
	// CreatedAt keeps whole seconds, and a fork's copied history can end in the same second it
	// was made: cut at CreatedAt, those copied turns would be charged to the fork. Empty = from
	// CreatedAt (a fresh session has no copied history to exclude).
	SpendFrom string `json:"spendFrom,omitempty"`
	// ForkFrom is the SOURCE conversation id this session was forked from, in the
	// kind's own id space: claude = the source slot's sid (jsonl), opencode = its
	// ses_… id, codex = its session uuid. It only affects the FIRST launch — each
	// kind's BuildLaunch turns it into the CLI's fork invocation (claude --resume
	// <id> --fork-session --session-id <ownsid> / opencode --session <id> --fork /
	// codex fork <id>), which copies the source history into this session's own
	// conversation. Once that exists, later launches resume normally and ForkFrom
	// is ignored — a restart never re-forks. Empty for non-forked sessions.
	ForkFrom string `json:"forkFrom,omitempty"`
	// ForkSids is every session this one was forked from, nearest last, as session UUIDs
	// (session.UUID of each ancestor). A fork's conversation is a copy of its source's, so the
	// absolute paths the source's prompts point at — its pasted files under
	// ~/.cache/agent-fleet/pasted/<sid> — are in this session's history too, and in its own
	// forks' after it. The cache orphan scan keeps those directories while any descendant
	// lives. Unlike ForkFrom it is kept for good and is the same id space for every kind.
	ForkSids []string `json:"forkSids,omitempty"`
	// ForkAt narrows ForkFrom to a POINT in the source conversation: this session
	// carries the source's history up to — but NOT including — the anchored turn
	// (docs/log/55 §55.3). The value is whatever the kind's ForkAtResolver produced from the
	// Console's anchor, already translated into that engine's inclusivity (opencode =
	// the exclusive messageID, codex = the inclusive lastTurnId of the PREVIOUS turn).
	// Empty = whole-conversation fork, the pre-existing behaviour. Like ForkFrom it only
	// affects the FIRST launch; afterwards the session resumes its own conversation.
	ForkAt string `json:"forkAt,omitempty"`
	// Origin / OriginConv are this session's origin (the Origin* constants, ADR 0029 §6):
	// the axis that separates consumption a person started from consumption an operator or
	// a schedule ran unattended. Unset = a session older than the feature, which OriginOf
	// reads as unknown rather than folding it into the default user. OriginConv is the
	// originating assistant conversation's slug when origin=operator. A recreate inherits
	// the original origin; a handoff sets handoff.
	//
	// OriginSession names the session this one CAME FROM. It has two producers, and Origin
	// is what tells them apart (ADR 0073 decision 1 and its 2026-09-10 amendment):
	//   - origin=session — a session started this one through create_session. Resolved
	//     server-side from the calling MCP server's own $AF_SESSION_NAME, never from the wire.
	//   - origin=user — a person launched this one from that session's handoff PROPOSAL.
	//     Origin stays user because a person opened it, so ADR 0029 §6's accounting axis does
	//     not move; the pair arrives on the wire and is verified against the proposing
	//     session's stored proposals before it is recorded (CreateOrigin).
	//
	// Three rules read it and they deliberately do not agree. Steering and the child budget
	// need origin==session AND a matching OriginSession (only your own children, and a
	// person's fork must not spend your budget); the recursion limit asks the wider question
	// InUnattendedChain — never `OriginSession != ""`, which would refuse the human re-entry
	// the second producer records. Only fork and recreate inherit it, and fork only from a
	// source that is itself in an unattended chain.
	Origin     string `json:"origin,omitempty"`
	OriginConv string `json:"originConv,omitempty"`
	// OriginSession names the session that raised this one (ADR 0073). See Origin above.
	OriginSession string `json:"originSession,omitempty"`
	// ScheduleID is the schedule whose fire created this session (the create's schedule_id), set
	// only under origin=schedule and "" otherwise or for a session created before the field.
	// Never inherited by fork or recreate: those are not a fire of the schedule.
	ScheduleID string `json:"scheduleId,omitempty"`
	// QueueCategoryID is the message-queue category whose delivery created this session (the
	// create's queue_delivery.queue), set only under origin=queue and "" otherwise or for a
	// session created before the field. Never inherited by fork or recreate.
	QueueCategoryID string `json:"queueCategoryId,omitempty"`
	// ProjectID is the project this session belongs to (ADR 0158), "" for none. Written when the
	// member starts it from the project, never derived from the repository. Deleting the project
	// leaves the id here: ids are not used again, so one that names no project means none.
	ProjectID string `json:"projectId,omitempty"`
	// UnderProjects are the other projects this session is paused with: those of the sessions above
	// it when it was made. It is kept for when they cannot be asked any more: a deleted parent, or a
	// move, whose target has no parent.
	UnderProjects []string `json:"underProjects,omitempty"`
	// CoordinatorKey is set on a session started as its project's coordinator, and dropped when it is
	// archived. It is the coordinator only while the project's reference holds the same key (sessionx
	// session_coordinator.go). Never inherited by fork, recreate or move.
	CoordinatorKey string `json:"coordinatorKey,omitempty"`
	// RepositorySessionOf is the project this session may start workers in although a session
	// started it (ADR 0073 decision 5, #7626). Written only at a create by that project's
	// coordinator; recreate carries it, fork and move do not.
	RepositorySessionOf string `json:"repositorySessionOf,omitempty"`
	// NoticeProject is kept on a repository session replaced by a recreate, which takes its lineage
	// away: the workers it started still name it, and their notifications stay the project's. It
	// gives no right to anything.
	NoticeProject string `json:"noticeProject,omitempty"`
	// Studio is the image studio this session is bound to (ADR 0100 decision 2), "" for none.
	// It is a COPY kept for advertising the studio tools: the truth of the binding is the
	// studio's own `session`, and the two cannot be written atomically, so every studio tool
	// checks the studio side again when it is called. Fork does not inherit it (one studio,
	// one session); recreate does, because it is the same slot started empty.
	Studio string `json:"studio,omitempty"`
	// InitialPromptState is how far the create's initial_prompt got (ADR 0100 decision 2):
	// "" when there was none, pending from the create until the delivery finishes, then
	// delivered / failed / unknown (the delivery ended without evidence either way). The studio
	// pane reads it to decide whether to offer a resend; while it is pending a resend would be
	// a second persona turn, so none is offered. A pending left by a previous Agent process can
	// never finish — RecoverPendingInitialPrompts turns it into unknown at start.
	InitialPromptState string `json:"initialPromptState,omitempty"`
	// InitialPromptReason names why the state is failed, when it is known: one of
	// InitialPromptReasonAuthExpired and InitialPromptReasonNoPane, or the code of a kind's
	// agents.SubmitGate. Empty for every other failure and for any other state;
	// it is written just before the state settles to failed and cleared whenever a delivery
	// starts again, so a stale reason never outlives its failure.
	InitialPromptReason string `json:"initialPromptReason,omitempty"`
	// InitialPromptDetail says more about InitialPromptReason, when the Agent knows (one of the
	// InitialPromptDetail* constants). Written and cleared with the reason. It is a field of its
	// own, not a reason value, because a Console from before it existed reads an unknown reason
	// as "not sent, send it again", which is wrong for a prompt left in the input box.
	InitialPromptDetail string `json:"initialPromptDetail,omitempty"`
	// QueueDelivery is the id of the queue delivery whose create started this session (ADR 0137
	// §6), "" for every other session. Recreate and fork do not inherit it: one delivery names
	// one session.
	QueueDelivery string `json:"queueDelivery,omitempty"`
	// RetiredAt is when POST /sessions/{name}/retire ended everything the Agent holds that could
	// start this session (ADR 0137 §6), RFC 3339. While it is set and the session is stopped,
	// no watch notice, built-in subscription, timer or booked usage-limit resume may start it;
	// a person starting it clears the mark, and it is an ordinary session again.
	RetiredAt string `json:"retiredAt,omitempty"`
	// RetireID names the retire that wrote RetiredAt; RetireClearedID is the one whose mark a
	// person's start cleared. Both are written by the same meta update as the mark and its
	// clearing, so a recovery can tell a session a retire never reached (neither) from one a
	// person resumed (RetireClearedID).
	RetireID        string `json:"retireID,omitempty"`
	RetireClearedID string `json:"retireClearedID,omitempty"`
	// PersonActMark is the Agent's act mark (sessionx session_actmark.go) as it stood when a
	// person last started this session or put input into it, 0 for none. A retire that carries
	// ifNoActSince leaves a session whose mark is at or above it alone: that act came after the
	// session list the retire was decided on.
	PersonActMark int64 `json:"personActMark,omitempty"`
	// PersonActIncarnation is the run of the Agent's act counter (sessionx actMarks) that handed
	// PersonActMark out. A retire whose list came from an earlier run releases a session whose act
	// was recorded in this one. Empty for an act recorded before this field existed.
	PersonActIncarnation string `json:"personActIncarnation,omitempty"`
	// SSM holds the (non-secret) coordinates for a kind=ssm session: which instance,
	// run-as document, region, and the SSO profile to authenticate with. Persisted so
	// a relaunch regenerates ~/.aws/config and re-runs `aws sso login` (if the cached
	// token expired) before start-session. No AWS credentials are stored anywhere —
	// the aws CLI obtains them via SSO at launch and caches them in the home volume.
	SSM *SSMMeta `json:"ssm,omitempty"`
	// WorkItem is the item a work-item launch was started for (ADR 0103 decision 8), so a
	// rename through POST /repos/{name}/branch-name keeps {ref} and the kind. nil for every
	// other launch.
	WorkItem *WorkItemRef `json:"workItem,omitempty"`
	// WorkItemState is the last state seen of the launch item when it is a PR (links.go
	// SetLinkState): a session launched from a PR works on it, and its merge is that session's news.
	WorkItemState string `json:"workItemState,omitempty"`
	// WorkItemFacts are the launch PR's merge conditions as last observed (links.go SetLinkFacts),
	// kept beside WorkItemState for the same reason.
	WorkItemFacts *PRFacts `json:"workItemFacts,omitempty"`
	// WorkItemSince is when the launch item was first linked, set on a session that was recreated,
	// moved or forked from another (CarryWorkItems, RFC3339); "" means CreatedAt. Without it a
	// successor made before the PR's first read takes a merge that happened in between as history.
	WorkItemSince string `json:"workItemSince,omitempty"`
	// Links are the session's other work items and PRs, each with its role (#3134, links.go).
	// Written only through AddLink / RemoveLink, which keep one link per item and the list
	// bounded.
	Links []WorkItemLink `json:"links,omitempty"`
	// Unlinked are the items removed by hand (RemoveLink), so the branch-PR lookup does not link
	// them again: a GitHub key bare, any other "provider:key" (unlinkedEntry). Bounded like Links;
	// linking the item again by hand clears it.
	Unlinked []string `json:"unlinked,omitempty"`
	// Moving names the session this one is being moved to (ADR 0115 decision 11), MovedTo the
	// session it was moved to once that exists. Either closes the session's input: every path
	// that can start a turn or a process on it refuses through internal/lifegate. They are on
	// the meta, not in memory, so a moved source stays closed across an Agent restart. Only
	// the move primitives in sessionx and the user's explicit reopen write them.
	Moving         string            `json:"moving,omitempty"`
	MovedTo        string            `json:"movedTo,omitempty"`
	QueueMove      *QueueMoveLineage `json:"queueMove,omitempty"`
	QueueSuccessor string            `json:"queueSuccessor,omitempty"`
	// RouteSwitches are the boundaries at which the session's route selection changed (ADR 0128
	// decision 10), oldest first. Route is the selection after the last one. They are what lets the
	// usage ledger file a turn under the route it ran on rather than the one the session holds when
	// the turn is folded (decision 8), and what keeps the limit evidence of the route that was left
	// from reading as evidence on the route entered. Written only by the switch itself, in the
	// same write as Route.
	RouteSwitches []RouteSwitch `json:"routeSwitches,omitempty"`
}

// RouteSwitch is one change of a session's route selection. Everything stamped at or after At
// ran on To; everything before it ran on From (nil = the session had no explicit selection and
// its turns stay unresolved, as they always were).
type RouteSwitch struct {
	At   string            `json:"at"` // RFC3339, the instant the new route's process was about to start
	From *routes.Selection `json:"from,omitempty"`
	To   routes.Selection  `json:"to"`
}

// RouteAt is the selection in force at t, and false when it cannot be told: the session has
// switched and t is not a readable instant. A session that never switched answers its Route for
// every t, exactly as before.
func (m Meta) RouteAt(t time.Time) (*routes.Selection, bool) {
	if len(m.RouteSwitches) == 0 {
		return m.Route, true
	}
	if t.IsZero() {
		return nil, false
	}
	for _, sw := range m.RouteSwitches {
		at, err := time.Parse(time.RFC3339Nano, sw.At)
		if err != nil {
			return nil, false
		}
		if t.Before(at) {
			return sw.From, true
		}
	}
	return m.Route, true
}

// RouteSince is the instant the current selection took effect, zero for a session that never
// switched. Evidence older than this belongs to an earlier route.
func (m Meta) RouteSince() time.Time {
	if len(m.RouteSwitches) == 0 {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, m.RouteSwitches[len(m.RouteSwitches)-1].At)
	if err != nil {
		// Unreadable boundary: treat everything as older than now, the safe side for evidence.
		return time.Now()
	}
	return at
}

// WorkItemRef is the part of a work item the branch-name resolver renders from.
type WorkItemRef struct {
	Provider string   `json:"provider,omitempty"`
	Key      string   `json:"key"`
	Title    string   `json:"title,omitempty"`
	Type     string   `json:"type,omitempty"`
	Labels   []string `json:"labels,omitempty"`
	// Kind is what the launch knew the item to be: ItemKindPR, ItemKindIssue, or "" for not
	// known. A GitHub or Bitbucket key of a pull request and of an issue look the same, and a
	// launch item carries no URL, so without this a PR is not read until a session reaches its
	// branch.
	Kind string `json:"kind,omitempty"`
	// URL is a GitLab or Gitea / Forgejo item's page, "" for any other provider. Their keys name
	// the server by host only, and the page is what tells two servers of one host apart.
	URL string `json:"url,omitempty"`
}

// The values of Meta.InitialPromptState. unknown means the prompt was typed and nothing showed
// whether it landed (it also marks a pending prompt the Agent's restart could no longer settle).
// A Terminal create reaches delivered when the kind's source shows the prompt: claude's
// conversation log, opencode's store, codex's rollout and copilot's event stream. Every other kind
// (agy, cursor, kiro, shell) ends unknown, so a caller must not assume delivered.
const (
	InitialPromptPending   = "pending"
	InitialPromptDelivered = "delivered"
	InitialPromptFailed    = "failed"
	InitialPromptUnknown   = "unknown"
)

// InitialPromptReasonAuthExpired is Meta.InitialPromptReason for a prompt that was not typed
// because the workspace's Claude login has expired.
const InitialPromptReasonAuthExpired = "auth_expired"

// InitialPromptReasonNoPane is Meta.InitialPromptReason for a prompt that was not typed because
// the session never showed a terminal to type into within the wait.
const InitialPromptReasonNoPane = "no_pane"

// InitialPromptDetailModelLoadFailed is Meta.InitialPromptDetail of a "prompt_left_in_box" reason
// whose held text stayed because the CLI's model load failed after the hold.
const InitialPromptDetailModelLoadFailed = "model_load_failed"

// SSMMeta is the persisted, non-secret description of an SSM login target.
type SSMMeta struct {
	Profile   string `json:"profile"`   // ~/.aws/config profile name (derived from alias)
	Target    string `json:"target"`    // EC2 instance id (i-...)
	Document  string `json:"document"`  // run-as SSM document ("" = default shell)
	Region    string `json:"region"`    // instance region ("" = profile default)
	StartURL  string `json:"startUrl"`  // SSO access-portal start URL ("" = use existing ~/.aws)
	SSORegion string `json:"ssoRegion"` // SSO region
	AccountID string `json:"accountId"` // SSO account id
	RoleName  string `json:"roleName"`  // SSO permission-set role name
	// Role chaining (issue #1109). With RoleARN set, Profile assumes that role from
	// SourceProfile and StartURL / SSORegion / AccountID / RoleName describe the SOURCE
	// sso profile. All of them are non-secret.
	RoleARN         string `json:"roleArn,omitempty"`
	SourceProfile   string `json:"sourceProfile,omitempty"`
	ExternalID      string `json:"externalId,omitempty"`
	RoleSessionName string `json:"roleSessionName,omitempty"`
	DurationSeconds int    `json:"durationSeconds,omitempty"`
	// SSOSession is the sso-session of a profile in a shared sign-in (ADR 0125), af-<name>;
	// "" is af-<Profile>, a sign-in of its own. SSOOwnerID is the owner of that login's token:
	// the sign-in's id, or the profile's. Neither is a secret.
	SSOSession string `json:"ssoSession,omitempty"`
	SSOOwnerID string `json:"ssoOwnerId,omitempty"`
}

// SSMTarget is the part of SSMMeta the session list carries: which machine, and under which
// profile and run-as document. It leaves out the sign-in details (start URL, role, chaining),
// which the list has no use for.
type SSMTarget struct {
	Target    string `json:"target"`              // EC2 instance id (i-...)
	Region    string `json:"region,omitempty"`    // instance region ("" = profile default)
	AccountID string `json:"accountId,omitempty"` // SSO account id of the profile
	Profile   string `json:"profile,omitempty"`   // ~/.aws/config profile name
	Document  string `json:"document,omitempty"`  // run-as SSM document ("" = default shell)
}

// SSMTargetOf is the list's view of m's SSM target; nil when m is not an SSM session.
//
// AccountID is the account the instance lives in. For a role-chained profile SSMMeta.AccountID
// describes the SOURCE sign-in (ssm.go of the Control Plane stores src.AccountID) and the target
// account is the one in RoleARN, so a direct login and an assume-role login to one machine group
// together instead of splitting by the account that happened to sign in.
func SSMTargetOf(m Meta) *SSMTarget {
	if m.SSM == nil {
		return nil
	}
	acct := m.SSM.AccountID
	if a := roleARNAccount(m.SSM.RoleARN); a != "" {
		acct = a
	}
	return &SSMTarget{Target: m.SSM.Target, Region: m.SSM.Region, AccountID: acct, Profile: m.SSM.Profile, Document: m.SSM.Document}
}

// roleARNAccount is the account id of an IAM role ARN (arn:<partition>:iam::<12 digits>:role/<name>);
// "" for anything else, so a malformed value leaves the stored account in force.
func roleARNAccount(arn string) string {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) < 6 || parts[0] != "arn" || parts[1] == "" || parts[2] != "iam" || parts[3] != "" || len(parts[4]) != 12 || !strings.HasPrefix(parts[5], "role/") {
		return ""
	}
	for _, c := range parts[4] {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return parts[4]
}

// DriverKind normalizes Meta.Driver ("" → tui). Always branch through it: comparing raw
// Meta.Driver makes each call site handle the default (empty string) its own way.
func (m Meta) DriverKind() string {
	if m.Driver == "" {
		return DriverTUI
	}
	return m.Driver
}

// StoppedArchiveDefault is the stopped-session archive period when neither the user's setting
// nor AF_SESSION_STOPPED_TTL says otherwise (ADR 0097).
const StoppedArchiveDefault = 7 * 24 * time.Hour

// StoppedArchiveNever is the stored value for "do not auto-archive" (ui-prefs
// sessionStoppedArchiveDays). Zero is taken: it is what a missing or malformed key reads as, and
// that has to mean "the deployment default", not "never".
const StoppedArchiveNever = -1

// StoppedArchiveDayChoices are the periods, in days, a user may pick. The Console offers exactly
// these (drift-tested against console/src/lib/settings.ts); anything else stored reads as unset.
var StoppedArchiveDayChoices = []int{1, 3, 7, 14, 30}

// StoppedArchiveDaysPref answers the user's archive-period setting RAW: the stored number, or 0
// for missing or malformed. Wired by internal/uiprefs, which cannot be imported from here (it
// depends on this package). Nil means nothing is wired, i.e. the deployment default.
var StoppedArchiveDaysPref func() int

// NormalizeStoppedArchiveDays narrows a stored value to a choice the Console offers, or 0 for
// "not set". Out of range reads as unset rather than as the nearest choice, the same rule as
// NormalizeSpawnChildLimit: a value no button produces is a hand-edited or stale prefs file.
func NormalizeStoppedArchiveDays(n int) int {
	if n == StoppedArchiveNever || slices.Contains(StoppedArchiveDayChoices, n) {
		return n
	}
	return 0
}

// StoppedTTL is how long a stopped (exited) session stays in the ACTIVE list before it is
// auto-archived (ADR 0097 — archived, never deleted, so the conversation is still restorable
// from the shelf afterwards). ok=false means the user turned auto-archive off.
//
// Precedence: the user's setting (Settings > Sessions), then AF_SESSION_STOPPED_TTL, then
// StoppedArchiveDefault. Call it when the period is needed, never once into a variable: the list
// handler applies a changed setting on its next poll with no Agent restart, and a refusal that
// quotes the period has to quote the one in force.
//
// The window spans Stop→Start (metas persist). A session running at shutdown is marked stopped
// on the next list after restart, starting its TTL then.
func StoppedTTL() (d time.Duration, ok bool) {
	if StoppedArchiveDaysPref != nil {
		switch n := NormalizeStoppedArchiveDays(StoppedArchiveDaysPref()); {
		case n == StoppedArchiveNever:
			return 0, false
		case n > 0:
			return time.Duration(n) * 24 * time.Hour, true
		}
	}
	if v := os.Getenv("AF_SESSION_STOPPED_TTL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d, true
		}
	}
	return StoppedArchiveDefault, true
}

// FolderLabel is the folder a session is shown by: its working copy (Repo), else the directory's
// own name, because a space or home session records no Repo and would otherwise be shown by
// its opaque slug. Display only; never a key.
func FolderLabel(m Meta) string {
	if m.Repo != "" || m.Dir == "" {
		return m.Repo
	}
	return filepath.Base(m.Dir)
}

// Display derives a human-readable session name, mirroring the Console's
// displayName (lib/sessionview.ts): the user title if set; else a claude session's
// --name label (minus the "[AF:<name>] " tag, label.go); else "{repo}@MMDD-HHMM". The random slug
// (Name) is never surfaced alone — it's an opaque id users don't recognize, so callers
// (e.g. the Fleet Operator) should report Display, not Name.
func Display(m Meta) string {
	if m.Title != "" {
		return m.Title
	}
	if m.Label != "" {
		return StripLabel(m.Label)
	}
	base := FolderLabel(m)
	if base == "" {
		base = m.Name
	}
	if m.CreatedAt != "" {
		if t, err := time.Parse(time.RFC3339, m.CreatedAt); err == nil {
			return base + " @" + t.Local().Format("0102-1504")
		}
	}
	return base
}

// DirExists reports whether p is an existing directory.
func DirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// CWD is the directory the session's agent process actually starts in: Dir, or the
// Subdir beneath it when one was chosen at launch. A Subdir that no longer exists
// (deleted, or a branch switch that removed the folder) falls back to Dir rather than
// failing the launch — a session must stay startable, and the working copy root is
// always a defensible place to land. Except for a SubdirOwned session, whose Dir is its
// parent's folder: it keeps the Subdir, there or not.
func (m Meta) CWD() string {
	if m.Subdir == "" {
		return m.Dir
	}
	p := filepath.Join(m.Dir, filepath.FromSlash(m.Subdir))
	if !m.SubdirOwned && !DirExists(p) {
		return m.Dir
	}
	return p
}

// CleanSubdir normalizes a launch-time subdir into the slash-relative form Meta
// stores, and reports whether it is acceptable at all. Absolute paths and any ".."
// escape are rejected outright: the field means "beneath the working copy", and a
// caller that wants another copy passes a different dir.
func CleanSubdir(s string) (string, bool) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\\", "/"))
	if s == "" {
		return "", true
	}
	// Rejected BEFORE the slashes are trimmed: "/x" is almost always someone pasting an
	// absolute path, and quietly reading it as repo-relative would land them elsewhere.
	if strings.HasPrefix(s, "/") || filepath.IsAbs(s) || strings.HasPrefix(s, "~") {
		return "", false
	}
	if s = strings.Trim(s, "/"); s == "" {
		return "", true
	}
	c := path.Clean(s)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", false
	}
	return c, true
}

// BackgroundNudge records the last background-done nudge of a session (Meta.BackgroundNudge).
type BackgroundNudge struct {
	// Mark is the kind's finished-turn mark the nudge was sent for; the same mark is never
	// nudged again.
	Mark string `json:"mark"`
	// At (RFC3339) is when it was sent.
	At string `json:"at"`
	// Recent (RFC3339) holds the send times of the last hour, this one included: the loop
	// guard counts them over a rolling hour.
	Recent []string `json:"recent,omitempty"`
}
