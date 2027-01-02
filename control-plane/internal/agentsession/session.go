// Package agentsession holds the session shapes the Control Plane reads from the workspace Agent, and
// the judgements made on them alone: what a row is doing, and what the Agent that sent it can do.
// It makes no request and reads no store, so any family of the control plane may import it.
package agentsession

import (
	"encoding/json"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// PlanReviewer is one plan file → reviewer session link of Session.PlanReviewers.
type PlanReviewer struct {
	Path     string `json:"path"`
	Reviewer string `json:"reviewer"`
	// Auto: the automatic re-review loop of this link (the Agent's session.PlanAuto). Relayed
	// whole; absent = never set.
	Auto *PlanAuto `json:"auto,omitempty"`
}

// PlanAuto mirrors the Agent's session.PlanAuto field for field, so a value the Control
// Plane does not know about is not silently dropped on the way to the Console.
type PlanAuto struct {
	Enabled   bool   `json:"enabled"`
	Max       int    `json:"max"`
	Round     int    `json:"round"`
	Verdict   string `json:"verdict,omitempty"`
	VerdictAt string `json:"verdictAt,omitempty"`
	Plan      string `json:"plan,omitempty"`
	Stop      string `json:"stop,omitempty"`
	Gen       int    `json:"gen,omitempty"`
	Inflight  bool   `json:"inflight,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
}

// Place mirrors the Agent's session.Place field for field (kind repo, worktree, space,
// home or other; id the folder under ~/repos or ~/spaces; parent a worktree's main working copy),
// so a key the Control Plane does not copy is not silently dropped on the way to the Console.
type Place struct {
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Parent string `json:"parent,omitempty"`
}

// ProjectPrompt mirrors the Agent's session.ProjectPrompt field for field. Replaces is a pointer
// because "" says something: the prompt makes its session the coordinator, in place of none.
type ProjectPrompt struct {
	ID             string  `json:"id"`
	Waiting        bool    `json:"waiting,omitempty"`
	Replaces       *string `json:"replaces,omitempty"`
	MayHaveArrived bool    `json:"mayHaveArrived,omitempty"`
}

// Session is the session shape exchanged with the Agent and the Console. The
// CP mirrors it into the DB so it can be re-served while the container is down.
type Session struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Driver (docs/log/27 P1.5): "managed" = a paneless session driven by the shared
	// runtime. This struct is a relay that decodes the Agent response and re-emits it, so
	// any field absent here is silently dropped — without this one the Console's
	// isManagedSession stays false forever and the managed UI never starts. The DB mirror
	// (re-serving while stopped) has no column for it, so a stopped session displays as
	// tui and returns to the right driver on the first poll after it resumes.
	Driver string `json:"driver,omitempty"`
	// Route is the session's explicit model route selection (ADR 0128), as the Agent reports it;
	// absent for a session with none. Same relay caveat as the fields around it, and the DB
	// mirror has no column, so it is known only from a live Agent answer: a scheduled fire to an
	// existing session reads it there.
	Route *agentroutes.Selection `json:"route,omitempty"`
	// LaunchRoute is what the session was launched on (ADR 0138 D11): the route its create
	// resolved to and the binding of the credential behind it, as the Agent recorded it. Absent
	// for a session created before the record existed. Same relay caveat as Route.
	LaunchRoute *agentroutes.Launch `json:"launchRoute,omitempty"`
	Dir         string              `json:"dir"`
	// Subdir: the folder BENEATH Dir the agent actually runs in ("" = Dir itself).
	// Same relay caveat as the fields around it — absent here, the Console never sees
	// which folder a session was launched in. The DB mirror has no column for it, so it is
	// absent while stopped.
	Subdir string `json:"subdir,omitempty"`
	Repo   string `json:"repo"`
	// Space: the space folder the session runs in (ADR 0142). Same relay caveat as its
	// neighbours: absent here, the Console files a space session under the repository that
	// happens to share its folder name. A pointer because a live Agent states "" when the
	// directory now resolves outside every space, which must reach the Console apart from
	// absent. No DB-mirror column, and the mirror fallback does not derive it from Place: a
	// space reported while stopped sends the Console asking a stopped Agent for space names,
	// and the live value follows the directory's current root, which the stored place does not.
	// The stopped list carries Place for the Console to group by instead (and no `space`).
	Space *string `json:"space,omitempty"`
	// SpaceFromRoot: the Agent judged Space on the root the session's process entered at launch,
	// so the Console reads it as where the process is, not as a guess from the stored place.
	// Same relay caveat as Space: dropped here, a running row's stale stored place keeps it in
	// the old space's busy mark and delete list. Absent while stopped (no DB-mirror column).
	SpaceFromRoot bool `json:"spaceFromRoot,omitempty"`
	// Place: where the session runs (repository, worktree, space or home), as the Agent stored it
	// once at create (#5219); absent for a session created before that. Same relay caveat as its
	// neighbours. Mirrored in the nullable session.place column, so a stopped Workspace's list
	// still tells a space from the repository that shares its folder name.
	Place         *Place `json:"place,omitempty"`
	WorkingCopyID string `json:"workingCopyId,omitempty"`
	// SSM: the non-secret target of an SSM session (ADR 0142 decision 10). Same relay caveat as
	// its neighbours: absent here, the Terminal view cannot group SSM sessions by machine. No
	// DB-mirror column; a stopped Workspace's list carries none.
	SSM *SSMTarget `json:"ssm,omitempty"`
	// Title: the user-supplied display title, which the Console's displayName prefers above
	// everything else. Dropping it in the relay barely shows for claude kinds (title is
	// baked into label too) — only shell/ssm, which use no label, fall back to a wrong
	// display name. The DB mirror (re-serving while stopped) has no column for it.
	Title string `json:"title,omitempty"`
	// Terminal display facts are live-only and have no DB mirror columns.
	TermTitle      string `json:"termTitle,omitempty"`
	CurrentCommand string `json:"currentCommand,omitempty"`
	CurrentPath    string `json:"currentPath,omitempty"`
	LastUsedAt     string `json:"lastUsedAt,omitempty"`
	LastOutputAt   string `json:"lastOutputAt,omitempty"`
	// TitleSetBy: who last set Title — "user" (the Console's rename dialog), "parent" (the
	// session that spawned this one, rename_child_session) or absent for the title a create
	// carried (ADR 0073 decision 4). Same relay caveat as its neighbours: absent here it is
	// silently dropped and the Console can never tell a name its user typed from one a parent
	// wrote. No DB-mirror column — it describes a title whose writers both need the Agent
	// running, and a stale copy would claim authorship for a rename that has since changed.
	TitleSetBy string `json:"titleSetBy,omitempty"`
	// PlanReviewers: which session reviewed each plan file this session wrote (the Agent's
	// Meta.PlanReviewers), so "Review again" is offered on every device. Same relay caveat as
	// its neighbours. A pointer: absent = an Agent that predates the field (the Console then
	// trusts its local cache), [] = the Agent knows the field and holds no link. No DB-mirror column: the link is only
	// useful with the Agent up (the reviewer has to take a message).
	PlanReviewers *[]PlanReviewer `json:"planReviewers,omitempty"`
	Display       string          `json:"display"` // human-readable name from the Agent (title → label → repo@time)
	// Color: terminal background hue (hex; SSM sessions carry their host color).
	// Dropped in the relay, an SSM session's background always arrives through the CP as
	// the default colour. The DB mirror has no column for it, so it is absent while stopped.
	Color   string `json:"color,omitempty"`
	Label   string `json:"label"`
	Started string `json:"started"`
	// StoppedAt: when the Agent first saw the session stopped (RFC3339), "" while live or for a
	// session stopped before the Agent stamped it. Relayed live and mirrored in session.stopped_at,
	// so a stopped Workspace's list still tells the Console's Active view how recent a stop is.
	// Same relay caveat as its neighbours: absent here it is silently dropped.
	StoppedAt string `json:"stoppedAt,omitempty"`
	CreatedAt string `json:"createdAt"`
	RemoteUrl string `json:"remoteUrl"`
	State     string `json:"state"`
	Alive     bool   `json:"alive"`
	Resumable bool   `json:"resumable"`
	// Locked is the user's deletion lock. Session decode→re-emits the Agent
	// response for both GET /api/sessions and SSE, so omitting this field makes a
	// successfully saved lock immediately disappear from the Console.
	Locked   bool `json:"locked,omitempty"`
	Archived bool `json:"archived,omitempty"`
	// BackgroundBusy passes through the Agent's "idle but a run_in_background task is
	// still running" flag so the Console can badge it. Not persisted to the DB mirror
	// (a stopped workspace has no live background work).
	BackgroundBusy bool `json:"backgroundBusy"`
	// BackgroundBusyReason passes through WHAT is running ("process" | "subagent" |
	// "shell"), which only picks the badge's wording. Dropping it here would not hide the
	// badge, just silently pin every session to the generic "running in background" wording.
	BackgroundBusyReason string `json:"backgroundBusyReason,omitempty"`
	// BackgroundSince / BackgroundAgeSec pass through when the current background-busy period
	// began (RFC3339) and its age on the Agent's clock, the value the reaper compares with
	// background_hold_max. Dropped here, a dev server's wrapper shell holds the Workspace
	// forever (#2338). Not persisted to the DB mirror.
	BackgroundSince  string `json:"backgroundSince,omitempty"`
	BackgroundAgeSec int    `json:"backgroundAgeSec,omitempty"`
	// ProgressAt passes through the Agent's last sign of progress for a busy row (RFC3339).
	// Dropped here, the reaper never sees it and a frozen "working" row holds the Workspace
	// forever. Not persisted to the DB mirror (a stopped workspace has no busy row).
	ProgressAt string `json:"progressAt,omitempty"`
	// ProgressAgeSec is the Agent-computed age of ProgressAt, the value the reaper compares
	// with its threshold (the CP's clock may disagree with the Workspace's). Dropped here,
	// nothing ever lapses.
	ProgressAgeSec int `json:"progressAgeSec,omitempty"`
	// StateSince passes through when the row's busy state began (RFC3339, approximate: the
	// Agent's first observation or its status file). Dropped here, the admin forecast cannot say
	// how long a session has been holding the Workspace. Not persisted to the DB mirror.
	StateSince string `json:"stateSince,omitempty"`
	// RateLimitResumeAt and StoppedLimit pass through the Agent's current limit observation.
	// Stopped workspace lists omit historical limits. The queue can use a mirrored stopped
	// limit to veto a stale clear report.
	RateLimitResumeAt string `json:"rateLimitResumeAt,omitempty"`
	StoppedLimit      string `json:"stoppedLimit,omitempty"`
	// ForkAtTerminal passes through whether a Terminal session can fork from a past message.
	// Dropped here, the Console never offers "fork from here" on an opencode 2 Terminal session.
	// No DB-mirror column: it describes a running pane's route.
	ForkAtTerminal bool `json:"forkAtTerminal,omitempty"`
	// AuthOkAt passes through when the agent's current login was written (RFC3339, claude
	// only). Dropped, an error block in the mirror goes on offering "re-authenticate" for a
	// failure the user already dealt with, and the Console cannot tell a fixed login failure
	// from a live one. No DB-mirror column: it describes the credentials in a RUNNING
	// workspace, and a stale copy would claim a login is current when nothing has been read.
	AuthOkAt string `json:"authOkAt,omitempty"`
	// Context: claude's remaining context (the source data for ContextBar). The shape is
	// owned by the Agent and the Console (chat view) and the CP does not interpret it, so
	// it is relayed as RawMessage. Dropped in the relay, ContextBar never appears through
	// the CP.
	Context json.RawMessage `json:"context,omitempty"`
	// Branch/worktree metadata passed through from the Agent (this struct decodes the
	// Agent's /sessions response and is re-emitted to the Console, so any field absent
	// here is silently dropped). Drives the branch-drift badge and the worktree branch-
	// rename menu. omitempty so the DB-mirror path (stopped workspace) omits them.
	Branch        string `json:"branch,omitempty"`
	CurrentBranch string `json:"currentBranch,omitempty"`
	BranchDrift   bool   `json:"branchDrift,omitempty"`
	Worktree      bool   `json:"worktree,omitempty"`
	// Exit cause of a STOPPED session (docs/log/26): "oom" | "killed" | "crashed"; empty
	// after a clean or deliberate stop. ExitCode is the pane's raw wait status (137 = OOM
	// SIGKILL), ExitSignal the derived signal number. Dropped in the relay, the docs/log/26
	// exit chip (OOM / crash) never shows through the CP. The DB mirror has no column, so
	// it is absent while stopped — an accepted trade-off, since only stopped sessions have
	// an exit and the chip therefore disappears while the Agent is down.
	// NOTE: the Agent wire also carries tmux ("claude_"+name), which the Console does not
	// use and could derive; it is deliberately not relayed. When adding a field to the
	// Agent-side wire (Session in internal/session), remember that forgetting it here is a
	// silent drop.
	ExitReason string `json:"exitReason,omitempty"`
	ExitCode   int    `json:"exitCode,omitempty"`
	ExitSignal int    `json:"exitSignal,omitempty"`
	// KeepAwakeUntil: the deadline until which the user declared this session protected
	// from idle auto-stop (RFC3339, docs/log/75). Absent here it is silently dropped and
	// the pin never reaches the reaper — "I pinned it and it stopped anyway". No DB-mirror
	// column: a stopped Workspace has no running job to protect (the Agent declares it
	// again the next time it wakes).
	KeepAwakeUntil string `json:"keepAwakeUntil,omitempty"`
	// StopAfterTurnAt: the session is armed to stop itself at the end of the turn it is
	// running (docs/log/85). Missing here it is silently dropped, and the row would give no
	// sign that the session is about to fold itself away — the arm is usually set from
	// inside the conversation, so the badge is the only place a user who is not reading the
	// transcript can see it, or cancel it. No DB-mirror column: a stopped session has no
	// turn to end, and every fold consumes the arm.
	StopAfterTurnAt string `json:"stopAfterTurnAt,omitempty"`
	// SpendCapUSD / SpendCapHitAt: the session's spend budget and when it was crossed
	// (#1054) — the budget dialog's value and the row's "paused: budget" badge. No DB-mirror
	// column: the budget is the Agent's (it is what enforces it), and a stopped Workspace's
	// rows simply show no badge until the Agent answers again.
	SpendCapUSD   float64 `json:"spendCapUsd,omitempty"`
	SpendCapHitAt string  `json:"spendCapHitAt,omitempty"`
	// Carried is the kind of interaction that was waiting for an answer when the session
	// was folded away (docs/log/75 §75.6.5). A gap in the relay is a silent drop, so it is
	// needed in BOTH this struct and the DB mirror: while running the list is built from
	// this Agent-supplied value, while stopped from the column baked in by ReplaceSessions.
	// With only one of the two, the badge lies by vanishing the moment the Workspace stops.
	Carried string `json:"carried,omitempty"`
	// CarriedLive is the kind of a carried interaction still there on a LIVE row: the session
	// was started again without answering it. It is only read (a message queue's run stays
	// open on it, ADR 0137 section 6), never mirrored: Carried above is the stopped-only badge.
	CarriedLive string `json:"carriedLive,omitempty"`
	// HandoffPending: the last successor's first prompt the session proposed has not been
	// launched. Missing here it is silently dropped, and the row goes back to the plain
	// "waiting for input" chip — which is the whole problem the flag exists for, since the
	// proposal is a card in the mirror and raises no notification. No DB-mirror column: the
	// proposals live in the Workspace's home, so while it is stopped there is nothing to read
	// them from and no launch can happen anyway.
	HandoffPending bool `json:"handoffPending,omitempty"`
	// LastSay: the opening line of the agent's newest utterance, already folded to one line
	// and capped by the Agent (ADR 0078 decision 12). Absent here it is silently dropped and
	// every card in the sessions overview loses the line — the whole feature, with the
	// Console's type check and its tests both silent about it, because the field is optional
	// and those tests build their Session objects by hand. No DB-mirror column: the text is
	// read out of the live transcript, so while the Workspace is stopped there is nothing to
	// read it from, and a stale copy would age silently on a card that offers no other clue
	// to how old it is.
	LastSay string `json:"lastSay,omitempty"`
	// LastAnswerAt / LastAnswerModel: when the agent's newest completed answer was recorded
	// and which model wrote it, the age and model the overview card shows beside LastSay.
	// Absent here they are silently dropped and the card loses both while the line beside
	// them keeps working. SelectedModel: the model the session is set to run, the card's
	// labelled fallback until an answer records its own. No DB-mirror columns, for the same
	// reason as lastSay: they are read out of the live store, and the offline Workspace
	// catalog stays free of anything the agent said.
	LastAnswerAt    string `json:"lastAnswerAt,omitempty"`
	LastAnswerModel string `json:"lastAnswerModel,omitempty"`
	SelectedModel   string `json:"selectedModel,omitempty"`
	// TokenSpends: each recent reply's newly-consumed tokens, the trend the overview card
	// draws beside its context gauge (ADR 0078 decision 13). Relayed as the plain number
	// series it is; absent here it is silently dropped and every card loses its sparkline
	// while the gauge beside it keeps working — the kind of half-working display that reads
	// as "this session has no token history" rather than as a missing field. No DB-mirror
	// column, for the same reason as lastSay: it is read out of the live transcript.
	TokenSpends []int `json:"tokenSpends,omitempty"`
	// PR: the GitHub pull request of the branch the session works on, with its state and CI
	// rollup (#1062). Relayed as raw JSON, like Context: the CP reads nothing in it. Absent here
	// it is silently dropped and no row shows a PR. No DB-mirror column: the Agent reads it from
	// a cache it keeps in memory, so while the Workspace is stopped there is nothing current to
	// show, and an old "open" left on a stopped row would outlive the merge that ended it.
	PR json.RawMessage `json:"pr,omitempty"`
	// Ports: the TCP ports the session's own processes listen on, each a link into the browser
	// pane (#1062). Absent here, every row loses them. No DB-mirror column: a port is only real
	// while the session runs.
	Ports []int `json:"ports,omitempty"`
	// Links: the work items and PRs the session is linked to (#3134). Relayed as raw JSON while
	// the Agent answers; absent here, every row loses its links. The DB mirror keeps them in
	// session_work_link (store.SessionLinksFromJSON), so a stopped Workspace's rows still show them.
	Links json.RawMessage `json:"links,omitempty"`
	// OriginSession: the session this one came from (ADR 0073). The left rail derives its
	// whole worktree hierarchy and its family colours from this one key (docs/log/94), and
	// it is the only link there is — a worktree's folder and branch carry a random slug.
	// Absent here it is silently dropped, every family collapses to size 1, and NOTHING of
	// that display appears; because the Console declares it optional, the type check never
	// complains either. The DB mirror keeps it, so the stopped list carries the lineage too.
	OriginSession string `json:"originSession,omitempty"`
	// ScheduleID: the schedule that started a session of origin "schedule". Absent here the
	// Schedules view cannot group scheduled sessions under their schedule. The DB mirror keeps
	// it, so the stopped list carries it too.
	ScheduleID string `json:"scheduleId,omitempty"`
	// QueueCategoryID: the message-queue category whose delivery started a session of origin
	// "queue". Absent here the Auto-run view files a run whose delivery has left its history
	// window under "Other runs". The DB mirror keeps it, so the stopped list carries it too.
	QueueCategoryID string `json:"queueCategoryId,omitempty"`
	// ProjectID: the project the member started the session from (ADR 0158). Absent here the
	// Console cannot name it. ProjectPrompt: its first prompt while that has not arrived; dropped
	// here, the Console could neither send a prompt that waits for its files nor offer it again.
	// No DB-mirror columns: the prompt only means something while the Agent answers.
	ProjectID     string         `json:"projectId,omitempty"`
	ProjectPrompt *ProjectPrompt `json:"projectPrompt,omitempty"`
	// Coordinator: the current coordinator of its project. Absent here the Console would offer a
	// second one, and the acts the Agent refuses for it.
	Coordinator bool `json:"coordinator,omitempty"`
	// RepositorySession: absent here the Console could not name the levels of a project.
	RepositorySession bool `json:"repositorySession,omitempty"`
	// MayMerge: a repository session that may merge now.
	MayMerge bool `json:"mayMerge,omitempty"`
	// WorkerOf: the repository session a worker runs under, for the same labels.
	WorkerOf string `json:"workerOf,omitempty"`
	// ConversationUnsaved: claude's last change of conversation is not written yet, or was lost.
	// Absent here the Console would show the session as if nothing were wrong.
	ConversationUnsaved string `json:"conversationUnsaved,omitempty"`
	// HeldByPause: the projects whose ended pause holds something back for the session. Absent here
	// the Console could not offer to take it up, and it would wait for good.
	HeldByPause []string `json:"heldByPause,omitempty"`
	// UnderProject: no scheduled run replaces this archived session. Absent here the Console would
	// announce a new session in its place.
	UnderProject bool `json:"underProject,omitempty"`
	// Origin: who raised the session (ADR 0073) — "session" marks a child another session
	// spawned, the one thing originSession cannot say (a fork or a launched handoff proposal
	// carries a lineage too). The Console's "don't notify when a child session is waiting for
	// input" setting reads it; absent here that setting silently does nothing.
	Origin string `json:"origin,omitempty"`
	// InboxOrigin: the inbox item a session was launched from and its sender (ADR 0111
	// decision 3). Filled from the CP's own record (applyInboxOrigins), never relayed from the
	// workspace; the Console's provenance badge reads it.
	InboxOrigin json.RawMessage `json:"inboxOrigin,omitempty"`
	// GeneratedImages / GeneratedImagesPath: how many images this session has generated and
	// the folder holding them, browse-root relative (ADR 0080 decision 8). They are what the
	// Console's "Generated images (N)" entry turns on, so a gap here does not degrade the
	// display — the entry never appears at all, on every session, for ever. Nothing else in
	// the stack would say so: the Console declares both optional and its own tests build
	// Session objects by hand, on the far side of this relay. No DB-mirror column: the gallery
	// reads the folder through the Agent's file API, so an entry offered while the Workspace
	// is stopped could only open a pane that cannot load.
	GeneratedImages     int    `json:"generatedImages,omitempty"`
	GeneratedImagesPath string `json:"generatedImagesPath,omitempty"`
	// Studio: the image studio this session is bound to (ADR 0100 decision 2). The Console
	// sends a studio session to the studio pane instead of the mirror, so a gap here opens
	// the same conversation in two panes that overwrite each other's draft and echo. It has a
	// DB-mirror column: which studio a session belongs to does not change while the
	// Workspace is stopped, and the pane has to route correctly on the first paint.
	Studio string `json:"studio,omitempty"`
	// InitialPromptState: how far the create's initial prompt got — pending / delivered /
	// failed / unknown (ADR 0100 decision 2). The studio pane offers a resend on it, and never
	// while it is pending. No DB-mirror column: a delivery only happens in a running
	// Workspace, and the Agent turns a pending it can no longer finish into unknown on start.
	InitialPromptState string `json:"initialPromptState,omitempty"`
	// InitialPromptReason: why a failed initial prompt failed, when the Agent knows
	// ("auth_expired": the Claude login has expired). The Console toasts it once, on seeing the
	// state move from pending to failed. No DB-mirror column, like the state.
	InitialPromptReason string `json:"initialPromptReason,omitempty"`
	// InitialPromptDetail narrows the reason ("model_load_failed" under "prompt_left_in_box":
	// the held text stayed because Copilot's model load failed). Dropped here, the Console falls
	// back to the reason's own line. No DB-mirror column, like the reason.
	InitialPromptDetail string `json:"initialPromptDetail,omitempty"`
	// Moving / MovedTo: the session this one is being moved to, or was moved to (ADR 0115
	// decision 11.7). Dropped here, a moved source's row cannot say where the conversation
	// went or offer "resume here anyway", and a pending move offers neither retry nor cancel.
	Moving  string `json:"moving,omitempty"`
	MovedTo string `json:"movedTo,omitempty"`
	// Retired: the Agent's retire mark is set, so an automatic start of this session is refused
	// (session_retired). Dropped here, the Schedules rail cannot warn that a schedule aimed at
	// the session will not resume it. No DB-mirror column: the badge is only read from a
	// Workspace that answers.
	Retired bool `json:"retired,omitempty"`
	// QueueReplaces preserves the earlier names of a queue node after its move.
	QueueReplaces  []string `json:"queueReplaces,omitempty"`
	QueueSuccessor string   `json:"queueSuccessor,omitempty"`
	// QueueDelivery is the ID of the queue launch this root owns. Reconciliation uses it when
	// the Agent cannot say what became of a create (internal/memosrv/delivery_settle.go). QueueReplaces recovers the
	// launch name if the root moved.
	// Dropped here, a create whose answer was lost is closed as unknown although its session
	// exists. No DB-mirror column: that lookup only happens with the Agent answering.
	QueueDelivery string `json:"queueDelivery,omitempty"`
	// InputNotDelivered: the Agent settled a session (hook-less kinds, opencode Terminal) to idle
	// because the input of its last turn never reached the CLI (status.PersistInputNotDelivered). Dropped here, the row
	// reads as an ordinary idle with an unsent prompt in the composer. No DB-mirror column: the
	// flag is only true for a live session, and the Agent clears it on resend or the next turn.
	InputNotDelivered bool `json:"inputNotDelivered,omitempty"`
	// Wakers is what would start the session again or put input into it while it waits (ADR 0137
	// section 6), as the Agent reports it, omitted when it holds nothing. WakersUnknown says the
	// Agent could not read its watch state, which is not the same as holding nothing. Only an
	// Agent that sends the envelope's queueReport says either, so an absent Wakers means "nothing"
	// only when that marker came with it (Envelope.QueueReport). Dropped here, a
	// delivery would close under a session a watch can still wake. No DB-mirror column: the queue
	// keeps what it last read with the delivery instead (store MemoDelivery.HeldBy).
	Wakers        *Wakers `json:"wakers,omitempty"`
	WakersUnknown bool    `json:"wakersUnknown,omitempty"`
	// PendingPeers is the peer messages still on their way to the session, as the Agent reports
	// it, omitted when none are. A queue run is not closed while one is in transit to a member of
	// its tree (treePeerInTransit, #5270). An older Agent never sends it, which reads as none: the rule
	// such a workspace had before. No DB-mirror column, like Wakers.
	PendingPeers *PendingPeers `json:"pendingPeers,omitempty"`
	// QueueTurn is how the first turn of the session's queue delivery ended, on the row of a
	// session that has QueueDelivery. The delivery keeps a copy when it first appears. No
	// DB-mirror column: the copy on the delivery is what survives a stop.
	QueueTurn *QueueTurn `json:"queueTurn,omitempty"`
	// LastTurnStartAt is when the session's latest turn started (RFC 3339, the Agent's clock), ""
	// when none was seen. A hand-back (defer_queue_item) is dropped when a turn of the delivery's
	// tree started after the call. No DB-mirror column: only a running Agent's report applies one.
	LastTurnStartAt string `json:"lastTurnStartAt,omitempty"`
	// LastTurnRanFromAt is when the Agent's host first recorded that turn, on a start recorded
	// late, "" otherwise. The hand-back check reads it in place of LastTurnStartAt. No DB-mirror
	// column, like it.
	LastTurnRanFromAt string `json:"lastTurnRanFromAt,omitempty"`
	// LastTurnEndAt is when the session's newest turn ended (RFC 3339, the Agent's clock), "" while
	// mid-turn or when no end was seen. No DB-mirror column.
	LastTurnEndAt     string `json:"lastTurnEndAt,omitempty"`
	LastTurnEndReason string `json:"lastTurnEndReason,omitempty"`
	// TurnEndReadAt is, for a kind whose turn end the Agent polls (agy, copilot, cursor, kiro), the
	// instant (RFC 3339, the Agent's clock) it began to read this row: the session was idle then,
	// after the end of its own latest turn. "" when the Agent only inferred that end, for the other
	// kinds, and from an older Agent. No DB-mirror column.
	TurnEndReadAt string `json:"turnEndReadAt,omitempty"`
}

// Wakers is the Agent's count of the subscriptions a session owns that can start it: the
// ones with a due time (Timers) and the rest (Watches).
type Wakers struct {
	Watches int `json:"watches"`
	Timers  int `json:"timers"`
	// Listed is the Agent's count of what the member's watch list shows; nil from an older Agent.
	Listed *int `json:"listed,omitempty"`
	// Holders names the subscriptions counted above; nil from an older Agent.
	Holders []WakerHolder `json:"holders,omitempty"`
}

// PendingPeers mirrors the Agent's session.PendingPeers: how many peer messages to the
// session have not reached it, and the queue time of the newest (RFC 3339, the Agent's clock).
type PendingPeers struct {
	Count    int    `json:"count"`
	NewestAt string `json:"newestAt"`
}

// WakerHolder is one subscription counted in Wakers (id and source).
type WakerHolder struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Builtin bool   `json:"builtin,omitempty"`
	Timer   bool   `json:"timer,omitempty"`
}

// SSMTarget mirrors the Agent's session.SSMTarget.
type SSMTarget struct {
	Target    string `json:"target"`
	Region    string `json:"region,omitempty"`
	AccountID string `json:"accountId,omitempty"`
	Profile   string `json:"profile,omitempty"`
	Document  string `json:"document,omitempty"`
}

// QueueTurn is the end of a queue delivery's first turn. Outcome is clean, turn-failed or
// turn-aborted and empty for a kind that records no reason. EndedAt is RFC 3339.
type QueueTurn struct {
	Outcome string `json:"outcome"`
	Ms      int64  `json:"ms"`
	EndedAt string `json:"endedAt"`
}

func (s *Session) ApplyMirrorMove(m store.SessionMove) {
	s.Moving, s.MovedTo = m.Moving, m.MovedTo
	s.QueueReplaces, s.QueueSuccessor = m.QueueReplaces, m.QueueSuccessor
	if m.PromptPending {
		s.InitialPromptState = "pending"
	}
}
