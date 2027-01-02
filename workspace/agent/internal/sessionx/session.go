package sessionx

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// recordFleetGraphBirth appends the fleet graph's birth line for a session that was just
// minted (create / fork / recreate all mint a fresh name+sid, so all three are births —
// ADR 0096 decision 13, docs/log/101 §101.6 write site ①).
//
// The lane's own conv id is resolved through the SAME path its kind's Forker.ForkSource
// uses (never the id AF handed it at launch — codex/opencode fork edges would miss
// permanently otherwise, docs/log/101 §101.5.1). Right after launch this often is not
// resolvable yet (a fresh claude has not written its jsonl); that is expected and left
// empty rather than guessed — a later conv-id observation fills it in.
func recordFleetGraphBirth(m session.Meta) {
	conv := fleetGraphResolveConv(m)
	fleetgraph.RecordBirth(fleetgraph.Birth{
		Name: m.Name, Kind: m.Kind, Repo: m.Repo,
		Origin: fleetgraph.NormalizeOrigin(session.OriginOf(m)), OriginSession: m.OriginSession,
		Conv: conv, ForkFrom: m.ForkFrom, Display: session.Display(m),
	})
	if conv != "" {
		// The birth row above already carries it — seed the dedup map so the very next
		// list poll's ObserveConv does not write a redundant convid line for it.
		fleetgraph.SeedConv(m.Name, conv)
	}
}

// fleetGraphResolveConv resolves m's own conversation id the same way its kind's
// Forker.ForkSource does (ADR 0096 decision 13) — "" for a kind without CanFork, or one
// that cannot resolve one yet (right after launch, before any conversation exists).
func fleetGraphResolveConv(m session.Meta) string {
	forker, ok := AgentOf(m.Kind).(agents.Forker)
	if !ok {
		return ""
	}
	conv, err := forker.ForkSource(m)
	if err != nil {
		return ""
	}
	return conv
}

// Wire conversion for sessions, plus title/label derivation. The model, meta persistence
// and UUIDs live in internal/session (docs/log/23 remaining item 1 Wave A); tmux in
// session_tmux.go; the HTTP handlers in session_handlers.go; claude's CLI launch command
// in internal/agents/claude/program.go (docs/log/23 remaining item 1 Wave F).

// startedLabel is the short local "MM/DD HH:MM" form of the meta's creation time ("" when
// unset or unparseable).
func startedLabel(m session.Meta) string {
	if m.CreatedAt == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, m.CreatedAt)
	if err != nil {
		return ""
	}
	return t.Local().Format("01/02 15:04")
}

// stoppedResumable is the Resumable verdict every kind's WireLive gives a STOPPED session:
// the working dir still exists (shell and ssm are always resumable — they fall back to home).
// It is the cheap half of WireLive that the archived listing needs without the transcript
// reads; TestStoppedResumableMatchesWireLive pins it to each kind's own answer, so a kind
// that changes its rule fails there instead of drifting silently.
func stoppedResumable(m session.Meta) bool {
	switch NormalizeKind(m.Kind) {
	case session.KindShell, session.KindSSM:
		return true
	}
	return session.DirExists(m.Dir)
}

// wireArchivedRow is the slim row of the archived shelf (GET /sessions/archived), built from
// the meta alone. The restore modal reads only identity, placement, Resumable and Locked;
// everything wireSession adds on top (transcript tails, overview facts, the working-copy
// marker, status / handoff / image files) is per-row I/O that scales with the number of
// archived sessions and the size of their transcripts. Never call wireSession,
// overviewFactsFor or gitx.WorkingCopyID from here: the listing is read-only, and
// WorkingCopyID may write a marker into the working copy.
func wireArchivedRow(m session.Meta) session.Session {
	return session.Session{
		Name: m.Name, Tmux: session.TmuxName(m.Name), Dir: m.Dir, Subdir: m.Subdir, Kind: m.Kind, Driver: m.Driver,
		Repo: m.Repo, Space: spaceWireOf(m, false), Place: m.Place.Clone(), Title: m.Title, TitleSetBy: m.TitleSetBy,
		Display: session.Display(m), Color: m.Color, Label: m.Label,
		Started: startedLabel(m), CreatedAt: m.CreatedAt, Branch: m.Branch,
		Resumable: stoppedResumable(m),
		Locked:    m.Locked, Archived: m.Archived, ArchivedAt: m.ArchivedAt, ArchivedBy: m.ArchivedBy,
		Origin: session.OriginOf(m), OriginSession: m.OriginSession, ScheduleID: m.ScheduleID, QueueCategoryID: m.QueueCategoryID,
		ProjectID: m.ProjectID, QueueDelivery: m.QueueDelivery,
	}
}

// selectedModelOf is the model the card falls back to, for the kinds whose answers record the
// model themselves (agents.AnswerReader). It is not relayed for the others: their cards name a
// model from the context reading as before, and a fallback label there would change every
// existing card for no answer to compare it with.
func selectedModelOf(m session.Meta) string {
	if _, ok := AgentOf(m.Kind).(agents.AnswerReader); !ok {
		return ""
	}
	return m.Model
}

// wireSession builds the API representation from a meta and liveness.
func wireSession(m session.Meta, alive bool) session.Session {
	started := startedLabel(m)
	// Read before the live state: a message delivered from the pending spool while this row is
	// built is then either still seen here, or its /input has returned, and /input records the
	// turn it started before it returns, so the state below reads busy. Read after it, an idle
	// from before the delivery and an empty spool from after it would make one row that shows
	// neither (#5270). Held input a Managed driver commits has no such order (QueuedPeersTo).
	pendingPeers := pendingPeersOf(m.Name)
	// The live-dependent fields (state / remote URL / context / resumable / bg-busy)
	// diverge by kind — the agent computes them (see WireLive per implementation).
	var polled polledRead
	if alive {
		reconcileInputDelivery(m)
		polled = beginPolledRead(m)
		// The sweep's evidence is in claude's raw log. Before WireLive, which reads the state.
		if normalizedTerminalTraits(m.Kind).TranscriptLines {
			sweepListedPermission(m)
		}
	}
	li := AgentOf(m.Kind).WireLive(m, alive)
	if alive && li.State == "idle" {
		li.BackgroundBusy, li.BackgroundBusyReason = withAwaitedTurn(m, li.BackgroundBusy, li.BackgroundBusyReason)
	}
	// The overview card's usage facts, for the kinds whose WireLive does not read them itself
	// (overview_facts.go). A field the agent did fill wins: lcpp knows its window exactly.
	f := overviewFactsFor(m, alive)
	if li.Context == nil {
		li.Context = f.ctx
	}
	if li.TokenSpends == nil {
		li.TokenSpends = f.spends
	}
	if li.LastSay == "" {
		li.LastSay = f.say
	}
	// For the four hook-less TUI kinds this poll may be the first (and for a session nobody
	// opens in the Console, the ONLY) place that sees the turn end, so record WHEN it ended —
	// and nothing else, notification included (turn_end_poll.go, docs/log/89 §89.3). It runs
	// before LastTurnEndAt is read below so the very poll that observes the end also reports it.
	if alive {
		recordPolledTurnEnd(m, li.State)
	}
	turnEnd := status.LatestTurnEndExact(session.UUID(m.Dir, m.Name))
	turnEndReason := turnEnd.Reason
	if !queueTurnFailureCounts(m) {
		turnEndReason = ""
	}
	settleTypedInput(m) // after the state above: an input it showed has its start by now
	turnStartAt, turnRanFromAt := status.LastTurnStartTimes(session.UUID(m.Dir, m.Name))
	s := session.Session{
		Route: m.Route.Clone(), LaunchRoute: m.LaunchRoute.Clone(),
		Name: m.Name, Tmux: session.TmuxName(m.Name), Dir: m.Dir, Subdir: m.Subdir, Kind: m.Kind, Driver: m.Driver,
		Repo: m.Repo, Space: spaceWireOf(m, alive), SpaceFromRoot: enteredRootJudges(m, alive), Place: m.Place.Clone(), WorkingCopyID: gitx.WorkingCopyID(m.Dir), Title: m.Title, TitleSetBy: m.TitleSetBy,
		SSM:           session.SSMTargetOf(m),
		PlanReviewers: planReviewersOrEmpty(m.PlanReviewers),
		Display:       session.Display(m), Color: m.Color, Label: m.Label,
		Started: started, CreatedAt: m.CreatedAt, Branch: m.Branch,
		RemoteUrl: li.RemoteURL, State: li.State, Alive: alive, Resumable: li.Resumable,
		BackgroundBusy: li.BackgroundBusy, BackgroundBusyReason: li.BackgroundBusyReason,
		Context: li.Context, LastSay: li.LastSay, TokenSpends: li.TokenSpends,
		LastAnswerAt: f.answerAt, LastAnswerModel: f.answerModel, SelectedModel: selectedModelOf(m),
		Locked: m.Locked, Archived: m.Archived, ChildStarts: startsCounted(m),
		KeepAwakeUntil: m.KeepAwakeUntil, StopAfterTurnAt: stopArmVisible(m),
		SpendCapUSD: m.SpendCapUSD, SpendCapHitAt: m.SpendCapHitAt,
		LastTurnEndAt: turnEnd.At, LastTurnEndReason: turnEndReason,
		TurnEndReadAt: polled.turnEndReadAt(li.State, turnEnd),
		// A queue run's hand-back is dropped when a turn of its tree started after the call
		// (ADR 0137, addendum 2026-11-19, part B).
		LastTurnStartAt: turnStartAt, LastTurnRanFromAt: turnRanFromAt,
		// The list's own reason for an idle that is not a turn end (status.InputNotDelivered).
		InputNotDelivered: alive && status.InputNotDelivered(session.UUID(m.Dir, m.Name)),
		// Origin / OriginSession ride the wire so a caller outside this process can answer
		// "is this one of MY children" without reading metas off disk (ADR 0073): the MCP
		// server's steering gate and per-parent budget, and the Console's mirror attribution
		// for a spawned session's first turn.
		Origin: session.OriginOf(m), OriginSession: m.OriginSession, ScheduleID: m.ScheduleID, QueueCategoryID: m.QueueCategoryID,
		ProjectID: m.ProjectID, ProjectPrompt: projectPromptWire(m), Coordinator: wiredCoordinator(m),
		RepositorySession: m.RepositorySessionOf != "" && m.RepositorySessionOf == m.ProjectID,
		WorkerOf:          workerOf(m),

		ConversationUnsaved: conversationUnsaved(m),
		MayMerge:            mayMergeNow(m),
		Studio:              m.Studio, InitialPromptState: promptStateWire(m), InitialPromptReason: m.InitialPromptReason,
		InitialPromptDetail: m.InitialPromptDetail, Moving: m.Moving, MovedTo: m.MovedTo, Retired: m.RetiredAt != "", QueueDelivery: m.QueueDelivery,
		// An outstanding handoff proposal is work this session has already described and
		// handed on, and it is the row's only trace: the card lives in the mirror and nothing
		// notifies. Read for stopped rows as well — a folded session with an unlaunched
		// handoff is the one nobody reopens.
		HandoffPending: handoffPending(m.Name),
		Links:          session.LinksOf(m),
	}
	// What this session has generated (ADR 0080 decision 8). Read for stopped rows too: the
	// images outlive the session by up to 30 days and the gallery reads them through the file
	// API, which only needs the Agent to be up.
	s.GeneratedImages, s.GeneratedImagesPath = generatedImages(m)
	// A claude whose limit-aborted turn has been cleaned up (the menu dismisses itself, and a
	// per-model limit never raises one) leaves its pane back at the waiting prompt, so
	// everything up to here reads idle = waiting for input. That is indistinguishable from a
	// normal finish even though the session is only waiting for the reset, so while an episode
	// is open it names itself as waiting for the limit to lift (docs/log/47 §4-9). The check
	// sits here rather than in WireLive because package main owns the episode; DriveState (the
	// chat / mirror chip) needs the same reinterpretation.
	//
	// codex managed arrives here ALREADY named limited by its own WireLive (the app-server's
	// turn error is the evidence, and it needs no episode file), so what this adds for it is
	// the booked instant — without it the chip could only say "waiting for the limit" with no
	// time, which is what it did before the booking existed (§4-12).
	if alive && (s.State == "idle" || s.State == agents.StateLimited) {
		if state, at, waiting := limitOverIdle(m, time.Now()); waiting {
			s.State = state
			s.RateLimitResumeAt = at
		}
	}
	if !alive {
		s.StoppedLimit, s.RateLimitResumeAt = stoppedAtLimit(m, turnEnd, time.Now())
	}
	if turnEnd.Limit && !refusedRunOver(m, turnEnd.At, time.Now()) {
		// The queue closes a run on one row with this reason (control-plane memoCloseFailed), a
		// stopped one even while it names its limit. A run refused by a usage limit is over only once
		// nothing will wake it. Asked after the limit states above: each of them restarts the count.
		s.LastTurnEndReason = ""
	}
	fillWakers(&s, m)
	s.PendingPeers = pendingPeers
	fillQueueTurn(&s, m)
	fillStateSince(&s, m, realSinceProbes)
	fillBackgroundSince(&s, time.Now())
	if alive {
		if li.UsageLimitWait {
			// The live footer confirms a wait even when the pane is unchanged for hours.
			s.ProgressAt = time.Now().Format(time.RFC3339)
		} else {
			fillProgress(&s, m, realProgressProbes)
		}
	}
	// When the login in force was written. Sent for a stopped session too: the mirror of a
	// session that died on an expired login is exactly where the reader goes to see whether
	// re-authenticating took (docs/log/47 §4-11). Costs one stat, and the credential parse
	// behind it is already cached on that stat for the state check above.
	if ownCredential(m) {
		// An API-key session does not run on the OAuth login, so that login's moment says
		// nothing about whether ITS credential was repaired: no moment is named.
	} else if NormalizeKind(m.Kind) == session.KindClaude {
		if at := claude.AuthOKAt(); !at.IsZero() {
			s.AuthOkAt = at.Format(time.RFC3339)
		}
	} else if t, ok := authRecovererOf(m.Kind); ok && t.CredentialsWrittenAt != nil {
		if at := t.CredentialsWrittenAt(); !at.IsZero() {
			s.AuthOkAt = at.Format(time.RFC3339)
		}
	}
	if t, ok := AgentOf(m.Kind).(agents.TerminalForkAtter); ok && m.DriverKind() != session.DriverManaged {
		s.ForkAtTerminal = t.ForkAtOnTerminal(m)
	}
	// For a stopped session, surface WHY it ended (crash / OOM) if the pane recorder
	// captured a cause. A clean quit (exited) or a deliberate stop (empty reason) leaves
	// the fields unset so the row shows the plain stopped chip.
	if !alive {
		s.StoppedAt = m.StoppedAt
		if e, ok := status.ReadExit(m.Name); ok && e.Reason != "" && e.Reason != "exited" && e.Reason != "stopped" {
			s.ExitReason = e.Reason
			s.ExitCode = e.Code
			s.ExitSignal = e.Signal
		}
		// The dialog that was still waiting for an answer when the session was folded away
		// (docs/log/75). Never shown on a live row: there State (question / plan / permission)
		// already describes the modal that is up right now, and showing the carried one
		// alongside it reads as "something I already answered is still pending".
		if c, ok := status.ReadCarried(session.UUID(m.Dir, m.Name)); ok {
			s.Carried = c.Kind
		}
	} else if c, ok := status.ReadCarried(session.UUID(m.Dir, m.Name)); ok {
		// Not shown as Carried (see above), but a person still has to answer it: a message
		// queue's run reads this to stay open on a session that was started again unanswered.
		s.CarriedLive = c.Kind
	}
	return s
}

// queueTurnFailureCounts reports whether a failed turn of m is an outcome the queue acts on: a
// queue-delivered Terminal session of a kind that opts in (LiveStateTraits.QueueTurnFailure). A
// Managed driver records its own outcome (RecordTurnOutcome), so a poll never reads one for it.
// The list's reason and the notification's turn-failed id must agree on this, or the same turn is
// closed under one identity and notified under another.
func queueTurnFailureCounts(m session.Meta) bool {
	return m.QueueDelivery != "" && m.DriverKind() != session.DriverManaged && liveStateTraits(m.Kind).QueueTurnFailure
}

// lastTurnEndAt reads the moment this session's newest turn ENDED off the status store, or
// "" when the store does not claim one (docs/log/89).
//
// The status store is the right source rather than a convenient one: a time appears there ONLY
// through an actual end of turn — claude's Stop hook, the codex/opencode hooks, MarkTurnEnd for
// the managed drivers, and the polls that observe the four hook-less TUIs finish (agy / copilot
// / cursor / kiro — DriveState notifies, this listing merely records: turn_end_poll.go) — and
// deliberately NOT through the idles that mean "we do not know" (the SessionStart reset, a
// driver that lost its handle). docs/log/51 needs exactly that distinction to decide whether a
// report may go out, and a parent polling a child needs the same one to decide whether its task
// is done.
//
// The other two candidates were weighed and are worse HERE. The transcript's last assistant
// turn is durable but silent on three kinds (agy / cursor / kiro record no timestamp on an
// assistant turn) and costs a whole transcript parse per row on a list endpoint. The meta
// records creation and stopping, never a turn.
//
// Note what the bit's own lifecycle implies: a new turn overwrites the status with plain
// "working", so this is empty for a session that is mid-turn, and a restart clears it. Empty
// therefore means "nothing here ended a turn since it last started", never "it never
// finished".
func lastTurnEndAt(m session.Meta) string {
	at, _ := status.LatestTurnEnd(session.UUID(m.Dir, m.Name))
	return at
}

// remoteSessionURL (deriving the claude.ai Remote Control URL) lives in
// internal/agents/claude as claude.RemoteSessionURL.

// dirInfo is a working copy's current branch + worktree flag, cached per dir.
type dirInfo struct {
	branch   string
	worktree bool
}

// annotateSessions enriches each session from its working copy: Worktree (is it a
// linked worktree) and BranchDrift/CurrentBranch (was it switched off its start
// branch). info resolves a dir once and is cached, so N sessions sharing a working
// copy cost a single git call. Drift needs a recorded start branch; worktree does not.
// Split from the git/tmux plumbing so it is unit-testable.
func annotateSessions(sessions []session.Session, info func(string) dirInfo) {
	cache := map[string]dirInfo{}
	for i := range sessions {
		s := &sessions[i]
		if s.Dir == "" {
			continue
		}
		v, ok := cache[s.Dir]
		if !ok {
			v = info(s.Dir)
			cache[s.Dir] = v
		}
		s.Worktree = v.worktree
		if s.Branch != "" && v.branch != "" && v.branch != s.Branch {
			s.BranchDrift = true
			s.CurrentBranch = v.branch
		}
	}
}

// sessionLabelFor builds the claude --name for a session. When the user supplied a
// title it's "[AF:{name}] {title}"; otherwise it falls back to the auto default
// "[AF:{name}] {repo} @MMDD-HHMM" where {repo} is the working dir's basename and the
// time is the workspace's local time (the entrypoint exports TZ from the per-user
// timezone setting, default JST). The tag identifies Agent-Fleet-launched sessions in
// the claude.ai Remote Control picker; the session name inside it is what keeps two
// sessions with the SAME title apart — see internal/session/label.go for why that
// matters (claude's own cross-session channel addresses sessions by this string, and
// a duplicate title silently misdelivers). Computed at create/recreate and stored in
// the meta so relaunch keeps the same name.
func sessionLabelFor(dir, title, name string) string {
	tag := session.LabelPrefix(name)
	if title != "" {
		return tag + title
	}
	return fmt.Sprintf("%s%s @%s", tag, filepath.Base(dir), time.Now().Format("0102-1504"))
}

// SessionTitleMaxRunes is THE limit for a session's display title, in runes. Every
// layer that can end up as a session title must use this one — a proposal stored under
// a laxer cap (the handoff card once allowed 512 bytes) is accepted, shown and edited
// fine, and only fails at the launch that finally hands it to POST /sessions. The
// Console mirrors this value in console/src/lib/sessionTitle.ts.
const SessionTitleMaxRunes = 80

// CleanTitle trims and validates a user-supplied display title. It rejects control
// characters (which would corrupt the tmux title / claude --name) and caps the length.
// An empty title is valid (the session uses the auto default label). Returns ok=false
// only for an over-long or control-laden title.
func CleanTitle(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len([]rune(s)) > SessionTitleMaxRunes {
		return "", false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return s, true
}

// forkTitle derives a fork's display title from its source: the source's own title
// when set, else its stripped label (the auto "{repo} @time"), suffixed " (fork)".
func forkTitle(src session.Meta) string {
	base := src.Title
	if base == "" {
		base = session.StripLabel(src.Label)
	}
	return strings.TrimSpace(base + " (fork)")
}

// shellQuote lives in internal/session as session.ShellQuote.

// watchWakers is the engine's answer to "what does this session hold that could start it?", with
// who holds it, read in one go. Replaceable by tests that must not build the Agent's engine.
var watchWakers = func(name string) (watch.WakersSnapshot, bool) {
	return watchEngine().WakersSnapshot(name)
}

// fillWakers sets what would start the session again, on live and stopped rows alike (ADR 0137
// §6). Nothing is sent when it holds nothing; when the engine's state could not be read the row
// says so instead, because a zero it is not sure of would let the Control Plane close a
// delivery whose session a watch can still wake.
func fillWakers(s *session.Session, m session.Meta) {
	snap, ok := watchWakers(m.Name)
	switch {
	case !ok:
		s.WakersUnknown = true
	case snap.Watches > 0 || snap.Timers > 0 || snap.Listed > 0:
		s.Wakers = &session.Wakers{Watches: snap.Watches, Timers: snap.Timers, Listed: snap.Listed}
		for _, h := range snap.Holders {
			s.Wakers.Holders = append(s.Wakers.Holders, session.WakerHolder(h))
		}
	}
}

// fillQueueTurn sets how a queue delivery's first turn ended (ADR 0137 §7). The ledger is
// settled once (status.FirstTurn) and survives a stop and a restart. A delivery whose prompt
// never went in, or whose delivery nothing confirmed (unknown after a restart), has no first turn,
// whatever the ledger says.
func fillQueueTurn(s *session.Session, m session.Meta) {
	if m.QueueDelivery == "" || m.InitialPromptState != session.InitialPromptDelivered {
		return
	}
	t, ok := status.ReadFirstTurn(session.UUID(m.Dir, m.Name))
	if !ok {
		return
	}
	s.QueueTurn = &session.QueueTurn{Outcome: t.Outcome, Ms: t.Ms, EndedAt: t.EndedAt}
}
