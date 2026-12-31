// Package codex is the vertical slice for the codex CLI kind (docs/log/23 remaining item 1,
// Wave E): the Agent implementation, launch command assembly, rollout JSONL transcript
// reading, the auth/usage Connections handlers and rtk block application.
//
// Behaviour, wire format and on-disk state must stay byte-identical to what package main
// produced.
package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// sids maps our deterministic slot sid to codex's own session id: written by the
// session-status hook (RememberSid — codex has no --session-id flag to pin), read
// for `codex resume <id>`.
var sids = agents.NewSidStore("codex-sid")

// compacting is keyed by Codex's native thread id and fed by app-server
// contextCompaction item lifecycle events (see package main/codex_appserver.go).
var compacting sync.Map

func SetCompacting(threadID string, active bool) {
	if threadID == "" {
		return
	}
	if active {
		compacting.Store(threadID, true)
	} else {
		compacting.Delete(threadID)
	}
}

func ClearCompacting() { compacting.Range(func(k, _ any) bool { compacting.Delete(k); return true }) }

func IsCompactingThread(threadID string) bool {
	_, ok := compacting.Load(threadID)
	return ok
}

func isCompacting(m session.Meta) bool {
	slot := session.UUID(m.Dir, m.Name)
	if IsCompactingThread(sids.Read(slot)) {
		return true
	}
	// Managed sessions are fed by the driver's contextCompaction events above; a Terminal
	// session's thread never reaches an app-server, so only its hooks can say.
	return m.DriverKind() != session.DriverManaged && terminalCompacting(slot)
}

// compactMarks holds, per slot sid, the turn id of a Terminal session's open PreCompact.
// The hook runs in its own process, so the mark has to be on disk for the Agent to see it.
var compactMarks = agents.NewSidStore("codex-compacting")

// unknownCompactTurn marks a PreCompact whose payload named no turn: only the hooks and a
// relaunch can close it then.
const unknownCompactTurn = "-"

// MarkCompacting records a Terminal session's PreCompact (active, with the turn_id its
// payload carries) or PostCompact hook. Called from the session-status hook entrypoint in
// package sessionx.
func MarkCompacting(slotSid, turnID string, active bool) {
	switch {
	case !active:
		compactMarks.Remove(slotSid)
	case turnID == "":
		compactMarks.Write(slotSid, unknownCompactTurn)
	default:
		compactMarks.Write(slotSid, turnID)
	}
}

// terminalCompacting reports whether a PreCompact mark is still open. PostCompact removes
// it, but an Esc during the compaction fires neither PostCompact nor Stop (measured on codex
// 0.160.0); the rollout's turn_aborted for the mark's turn is then the only end.
func terminalCompacting(slot string) bool {
	turn := compactMarks.Read(slot)
	if turn == "" {
		return false
	}
	if turn == unknownCompactTurn {
		return true
	}
	ended := false
	withRollout(rolloutPath(sids.Read(slot)), slot, func(p *rolloutParser) {
		_, ended = p.endedTurns[turn]
	})
	return !ended
}

// RememberSid records the slot sid → codex session id mapping. Called from the
// session-status hook entrypoint in package main when codex's hook JSON carries
// its own session_id.
//
// It also drops the remembered rollout path for codexID, but only in the calling process: the
// session-status hook runs in its own short-lived process, so there it clears an empty memo and
// does not reach the resident Agent's. The Agent's own caller (the managed driver) passes a new
// thread id. A newer rollout for a known id is therefore picked up by rolloutMemoTTL, not here.
func RememberSid(slotSid, codexID string) {
	sids.Write(slotSid, codexID)
	rolloutPaths.forget(codexID)
}

// New returns the codex Agent implementation for the kind registry.
func New() agents.Agent { return agentImpl{} }

// agentImpl is the Agent implementation for the codex kind.
type agentImpl struct{}

func (agentImpl) Kind() string { return session.KindCodex }

// CanCoordinate implements agents.Coordinating: the app-server takes the block, a terminal has no
// way in that was measured.
func (agentImpl) CanCoordinate(driver string) bool { return driver == session.DriverManaged }

// CanTranscript lights up the Console chat mirror for codex; its turns come from the
// rollout JSONL via Transcript() (readTranscript), windowed by the generic /messages
// handler. CanFork: the conversation forks via `codex fork <id>` (ForkSource /
// BuildLaunch). No label (codex has no --name). CanForkAt: the fork can also be pinned to
// a past turn via `thread/fork`'s lastTurnId (docs/log/55) — app-server only, so the handler
// refuses a point fork for a CLI-route session (`codex fork <id>` has no such argument).
func (agentImpl) Caps() agents.Caps {
	return agents.Caps{CanTranscript: true, CanFork: true, CanForkAt: true, ManagedDefault: true, MCPClient: agents.TriYes}
}

// ForkSource resolves this session's codex conversation id as the fork source —
// the hook-captured per-slot id, provided its rollout actually exists on disk.
func (agentImpl) ForkSource(m session.Meta) (string, error) {
	id := sids.Read(session.UUID(m.Dir, m.Name))
	if id == "" || rolloutPath(id) == "" {
		return "", agents.ErrNoConversationToFork
	}
	return id, nil
}

// ResolveForkAt translates a mirror anchor into codex's lastTurnId.
//
// This is the one kind where the anchor is NOT what gets sent. The Console's meaning is
// exclusive ("branch before this turn"); `thread/fork`'s lastTurnId is **inclusive**
// ("fork through this turn"), so the answer is the turn BEFORE the anchor. Passing the
// anchor itself would carry the very prompt the user wanted to retake — and the branch
// would look correct in the mirror, just one exchange too long.
//
// Branching before the FIRST turn has no representable lastTurnId: an empty value means
// "the whole conversation" to codex, which is the opposite. Refuse instead of sending it.
func (agentImpl) ResolveForkAt(m session.Meta, at agents.ForkPoint) (string, error) {
	anchor := at.Anchor
	if anchor == "" {
		return "", agents.ErrNoForkPoint
	}
	// Only the app-server takes a fork point; `codex fork <id>` has no such argument.
	if m.DriverKind() != session.DriverManaged {
		return "", fmt.Errorf("%w: codex の発言時点からの分岐は managed のセッションでのみ利用できます / forking codex at a past message works only for a managed session",
			agents.ErrForkAtRoute)
	}
	slot := session.UUID(m.Dir, m.Name)
	id := sids.Read(slot)
	path := rolloutPath(id)
	if id == "" || path == "" {
		return "", agents.ErrNoConversationToFork
	}
	var ids []string
	var complete bool
	_, fresh := withRolloutFresh(path, slot, func(p *rolloutParser) {
		prefix, ok := p.inherited(slot)
		complete = ok
		ids = slices.Concat(prefix.turnIDs, p.turnIDs)
	})
	unreadable := errors.New("codex の会話ログを読めません / cannot read the codex conversation log")
	if !fresh {
		return "", unreadable
	}
	// turn_context can repeat a task_started ID even after a settings change.
	seen := make(map[string]bool)
	var previous string
	for _, tid := range ids {
		if seen[tid] {
			continue
		}
		seen[tid] = true
		if tid != anchor {
			previous = tid
			continue
		}
		// The inclusive case is straightforward here: lastTurnId is inclusive, so passing the
		// turn itself keeps that exchange. Only the exclusive side needs the shift back by one.
		if at.Include {
			return tid, nil
		}
		if previous == "" {
			// With a missing prefix only the predecessor of the first local
			// turn is unknown. Never guess it or send an empty lastTurnId.
			if !complete {
				return "", unreadable
			}
			return "", errors.New("最初のやり取りからは分岐できません（新しいセッションを作ってください） / cannot fork from the first exchange (create a new session instead)")
		}
		return previous, nil
	}
	if !complete {
		return "", unreadable
	}
	return "", agents.ErrForkPointNotFound
}

func (agentImpl) Transcript(m session.Meta) (agents.TranscriptData, bool) {
	return readTranscript(m)
}

// PendingModal hands the modal that is waiting on a human to the carry-over, just before
// the session is folded (docs/log/75 P5).
//
// For codex the only such wait is `request_user_input` (a question). Tool approval never
// reaches a human: under managed, appclient.go auto-answers the app-server's
// `item/permissions/requestApproval`, and the TUI route launches in bypass mode so no
// approval prompt appears at all. So permission is never returned (docs/log/75 §75.7 P5).
//
// Where the pending state lives differs between TUI (an unanswered function_call at the
// tail of the rollout) and managed (the handle's Interaction), but readTranscript folds
// both into Pending via managedEnrich, so reading that one field is enough.
func (a agentImpl) PendingModal(m session.Meta) (agents.PendingModal, bool) {
	td, _ := a.Transcript(m)
	if len(td.Pending) == 0 {
		return agents.PendingModal{}, false
	}
	return agents.PendingModal{Kind: "question", Questions: td.Pending, ID: td.PendingID}, true
}

func (agentImpl) BuildLaunch(m session.Meta, _ agents.LaunchOpts) (agents.LaunchPlan, error) {
	// codex resumes (or starts) in its real project dir; refuse if it's gone.
	if !session.DirExists(m.Dir) {
		return agents.LaunchPlan{}, agents.DirGoneErr(m.Dir)
	}
	// Pre-accept codex's per-dir trust gate so a freshly cloned repo doesn't stall at
	// the "Do you trust this directory?" prompt (the bypass flags don't cover it). The
	// thread runs in CWD(), and a trusted parent does not cover a chosen subdirectory
	// (measured 0.157.1 outside a git repo: the prompt still appeared), so both are listed.
	// codex matches trust against the resolved path (measured 0.158.0: launched through a
	// symlink it named the target and asked again), so the target is listed too.
	for _, d := range []string{m.Dir, m.CWD()} {
		ensureFolderTrusted(d)
		if real, err := filepath.EvalSymlinks(d); err == nil && real != d {
			ensureFolderTrusted(real)
		}
	}
	// Auth is codex's own ~/.codex/auth.json (codex login, written via the Connections
	// flow), so no token is injected. State + per-slot resume are wired purely through
	// codex hooks injected on the command line (-c), keyed by our deterministic slot
	// sid — see buildProgram.
	cxSid := session.UUID(m.Dir, m.Name)
	// First launch of a forked slot: no own captured session yet — fork the source
	// conversation (`codex fork <id>`). The injected hooks record the fork's own id
	// on the first prompt, so later launches resume it and ForkFrom is ignored.
	forkFrom := ""
	if sids.Read(cxSid) == "" {
		forkFrom = m.ForkFrom
	}
	// `codex fork <id>` takes no fork point — only the app-server's thread/fork does
	// (docs/log/55 §55.5). Refuse rather than launch a CLI fork that would quietly copy the
	// WHOLE conversation when the user asked for a point. The handler gates on managed
	// first; this is the second line.
	if forkFrom != "" && m.ForkAt != "" {
		return agents.LaunchPlan{}, agents.ErrForkAtManagedOnly
	}
	resumeID := sids.Read(cxSid)
	// A thread the shared app-server still holds (a managed session just stopped) locks the
	// direct TUI out until the daemon unloads it; release.go explains the refusal.
	if threadHeld(resumeID) {
		return agents.LaunchPlan{}, ErrThreadReleasing
	}
	if resumeID == "" && forkFrom == "" {
		if err := prepareFreshLaunch(); err != nil {
			return agents.LaunchPlan{}, err
		}
	}
	// A pane killed mid-compaction left its PreCompact mark open, and a resumed rollout
	// records no end for that turn: drop it, or the fresh pane reads compacting until its
	// first prompt.
	compactMarks.Remove(cxSid)
	return agents.LaunchPlan{Program: buildProgram(m.Model, m.Effort, cxSid, resumeID, forkFrom), Cwd: m.CWD()}, nil
}

func (agentImpl) WireLive(m session.Meta, alive bool) agents.LiveInfo {
	// State comes from codex's -c-injected status hooks keyed by our sid (the status
	// store; no idle-heal). Resumable unless the working dir is gone.
	// Under managed (docs/log/27 P3) there are no hooks; instead the driver writes the turn
	// boundaries (turn/started, turn/completed notifications) to the same status store, so
	// the reading side is almost entirely shared.
	li := agents.LiveInfo{Resumable: true}
	if alive {
		sid := session.UUID(m.Dir, m.Name)
		st, hasStatus := status.Read(sid)
		li.State = "idle"
		if hasStatus {
			li.State = st.State
		}
		// A missed Stop hook (an Esc interrupt never fires one) otherwise leaves Codex
		// "working" until the next prompt: the badge says in progress and the reaper
		// counts the session busy. (Managed is event-driven and should not need this, but
		// shares it as a harmless safety net.)
		if li.State == "working" && MissedTurnEnd(m) {
			li.State = "idle"
		}
		if isCompacting(m) {
			li.State = "compacting"
		}
		// A turn that died on the login (Managed and Terminal alike): sending again reproduces
		// the failure until auth.json is rewritten, so the row says "re-authenticate" instead
		// of idle. Clears by itself the moment the credentials are rewritten.
		if li.State == "idle" && (agentImpl{}).AuthTraits().Blocked(m) {
			li.State = agents.StateAuth
		}
		if m.DriverKind() == session.DriverManaged {
			// Under managed the handle's Interaction is authoritative for questions (it
			// recovers through redelivery of the server request, §12.3) — more accurate
			// and cheaper than probing the rollout tail.
			if h := handleFor(m.Name); h != nil && h.hasQuestion() {
				// An async question does not hold the turn: the row goes on counting as work, or
				// idle stop takes it for a wait on the member and ends the turn in the middle.
				li.BackgroundBusy = h.asyncQuestionID() != "" && (li.State == "working" || li.State == "compacting")
				li.State = "question"
			}
			// A managed session whose turn failed on a usage limit looks like it is waiting
			// for input, but resending gets the same result, so show "limited" instead.
			// StateLimited rather than blocked (claude's limit menu, which stalls until a
			// human picks in the pane) because codex has no menu to dismiss and the window
			// simply reopens with time — the next action to suggest differs. turnError is
			// cleared when the next turn starts, so this never sticks forever.
			if li.State == "idle" && IsRateLimited(m.Name) {
				li.State = agents.StateLimited
			}
			// A command an earlier turn left running is work behind the idle prompt. Managed
			// only: it is the app-server connection that can ask (background.go).
			if li.State == "idle" {
				li.BackgroundBusy, li.BackgroundBusyReason = agentImpl{}.BackgroundWork(m)
			}
		} else if li.State == "working" || li.State == "idle" {
			// The hooks report only working/idle — a request_user_input dialog keeps
			// the turn "working" forever, and an async question waits while the turn runs and
			// after it ended. Probe the rollout tail so the sessions list shows a pending
			// question (and notifies) like claude. A stored "idle" outranks a dialog, which
			// cannot outlast its turn.
			if id, async, _ := pendingQuestion(m); id != "" && (async || li.State == "working") {
				// The question does not hold the turn: the row must go on counting as work, or
				// idle stop takes it for a wait on the member and ends it in the middle.
				li.BackgroundBusy = async && li.State == "working"
				li.State = "question"
			}
		}
	} else if !session.DirExists(m.Dir) {
		li.Resumable = false
	}
	return li
}

// BackgroundWork is the agents.BackgroundReporter read: a background terminal on a managed
// session's thread (background.go). A Terminal session has no app-server connection to ask.
func (agentImpl) BackgroundWork(m session.Meta) (bool, string) {
	if m.DriverKind() != session.DriverManaged {
		return false, ""
	}
	return BackgroundWork(m.Name)
}

// MissedTurnEnd reports whether the status store says "working" for a turn the rollout
// already records as ended (rolloutCompletedAfter). The sessions-list badge (WireLive) and
// the chat chip (sessionx.DriveState) both read it, so the two cannot disagree about an
// interrupted turn. It only answers: the stored state is left for the next hook to replace.
func MissedTurnEnd(m session.Meta) bool {
	st, ok := status.Read(session.UUID(m.Dir, m.Name))
	if !ok || st.State != "working" {
		return false
	}
	workingSince, _ := time.Parse(time.RFC3339, st.TS)
	return rolloutCompletedAfter(m, workingSince)
}

// StopContinued reports whether the turn whose Stop wrote the end-of-turn marker (at marker)
// is still running because another Stop hook blocked that stop (#1600).
//
// codex runs a Stop event's handlers concurrently and only then decides (codex-rs
// hooks/src/engine/dispatcher.rs, FuturesUnordered), so our hook writes idle before it can
// know a sibling answered `decision:"block"`. On a block codex records the hook's prompt and
// `continue`s the same turn loop (core/src/session/turn.rs); task_complete is written only
// when the task finishes after the last Stop. So a rollout whose newest lifecycle event is
// task_started is a turn the marker did not end. A normal Stop's task_complete lands
// milliseconds after our hook, so a sweep in between costs one tick, not a report.
//
// It reads a bounded tail (rolloutTailLifecycle), not the shared parse: this runs on the
// report reconciler's synchronous sweep, and a cold withRollout parses the whole rollout
// (measured 3.9 s for 147 MB in rolloutcache.go) to answer one field.
//
// No rollout, or no lifecycle event in the tail, answers false (the pre-#1600 behaviour):
// holding a finished turn's report on a guess is worse than the early report this prevents.
func StopContinued(m session.Meta, marker time.Time) bool {
	if marker.IsZero() {
		return false
	}
	path := rolloutPath(sids.Read(session.UUID(m.Dir, m.Name)))
	return path != "" && rolloutTailLifecycle(path) == "task_started"
}

// rolloutLifecycleTail bounds rolloutTailLifecycle's read, as PendingQuestionID's tail does.
const rolloutLifecycleTail = 256 << 10

// rolloutTailLifecycle returns the newest task_started / task_complete / turn_aborted event in
// the last rolloutLifecycleTail bytes of path, or "" when the window holds none (one tool
// output can fill it).
func rolloutTailLifecycle(path string) string {
	lines := rolloutTailLines(path)
	for i := len(lines) - 1; i >= 0; i-- {
		var ev struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
			} `json:"payload"`
		}
		if json.Unmarshal(lines[i], &ev) != nil || ev.Type != "event_msg" {
			continue
		}
		switch ev.Payload.Type {
		case "task_started", "task_complete", "turn_aborted":
			return ev.Payload.Type
		}
	}
	return ""
}

// rolloutTailLines is the complete lines of the last rolloutLifecycleTail bytes of path; nil
// when it cannot be read.
func rolloutTailLines(path string) [][]byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	off := int64(0)
	if fi, err := f.Stat(); err == nil && fi.Size() > rolloutLifecycleTail {
		off = fi.Size() - rolloutLifecycleTail
	}
	b := make([]byte, rolloutLifecycleTail)
	n, _ := f.ReadAt(b, off)
	lines := bytes.Split(b[:n], []byte("\n"))
	if off > 0 && len(lines) > 0 {
		lines = lines[1:] // the first line of a mid-file read is likely partial
	}
	return lines
}

func (agentImpl) ClearResume(sid string) {
	sids.Remove(sid)
	compactMarks.Remove(sid)
	askMarks.Remove(sid)
}

// IsRateLimited reports whether a managed codex session's last turn failed with a
// usage-limit error. The shared live-state helper in package main uses this to
// surface "limited" in the sessions list, and the usage-limit watch (docs/log/47 §4-12) uses
// the same answer to decide whether to book the resume — one source, so the row and the
// booking can never disagree.
func IsRateLimited(name string) bool {
	h := handleFor(name)
	if h == nil {
		return false
	}
	ce := h.turnError()
	return ce != nil && ce.label == "usageLimitExceeded"
}

// IsRateLimitedMeta is IsRateLimited that survives the handle: a Managed session that was
// stopped, or whose Agent restarted, has no in-memory turn error, so the rollout's newest
// turn-ending record answers instead (rolloutUsageLimited, a memoized tail read - no full
// parse). A handle that holds an error is authoritative either way.
func IsRateLimitedMeta(m session.Meta) bool {
	if h := handleFor(m.Name); h != nil {
		if ce := h.turnError(); ce != nil {
			return ce.label == "usageLimitExceeded"
		}
		// This process already attempted a turn (runTurn cleared the error and stamped the
		// start): a nil error is then the truth. The rollout may still end on the OLD failed
		// task_complete when turn/start is slow or times out before codex writes task_started,
		// and falling back would resurrect that failure and re-book on it.
		h.mu.Lock()
		tried := !h.turnStartedAt.IsZero()
		h.mu.Unlock()
		if tried {
			return false
		}
	}
	path := rolloutPath(sids.Read(session.UUID(m.Dir, m.Name)))
	return path != "" && rolloutUsageLimited(path)
}
