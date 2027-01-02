// Package status is the per-sid file store for a session's live state
// (working/idle/question/…) and its pending payloads (question, plan, permission,
// streaming text, last tool). The claude hooks, the opencode plugin and the codex hooks
// (wired in internal/sessionx/session_status.go) write it; the sessions list and /messages
// read it. The on-disk layout (~/.local/state/agent-fleet/… — ADR 0087 decision 4 moved it
// there from ~/.config, which is an EFS mount on ecs-ec2) and the JSON tags must stay
// byte-identical (docs/log/23 remaining item 1 Wave A).
package status

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/resources"
)

type SessionStatus struct {
	// turnStart marks a write made by a driver that started a turn itself (PersistTurnStart); it is
	// never stored.
	turnStart        bool
	startKey         string
	startConfirmed   bool
	startAt          time.Time // when the turn of a turnStart write began, zero for now
	startRanFrom     time.Time // when a turn recorded late first showed on the host, zero when not known
	input            bool      // a working write for a prompt just sent, against an answer or a key press
	managedCompleted bool
	leaves           string // EndedTurn.Question
	endTurn          string // EndedTurn.Turn
	State            string `json:"state"` // "working" | "idle"
	TS               string `json:"ts"`    // RFC3339
	// TurnEnd marks an idle that was written by a turn's ACTUAL end (Stop hook /
	// MarkTurnEnd completed|failed|aborted) — as opposed to an idle written because we
	// do NOT know what is going on: the SessionStart reset, or a managed driver that
	// lost its runtime handle mid-turn (TurnUnknown). The state string alone collapses
	// "it ended" and "we do not know" into the same "idle", and the level-based decision
	// (the docs/log/51 reconciler) would then read unknown as complete. This is the one
	// bit that puts the evidence on the positive side: an idle without the flag counts as
	// unknown and the report waits for the next real end-of-turn (a miss costs a delay, a
	// wrong answer costs a misdelivered report).
	TurnEnd bool `json:"turnEnd,omitempty"`
	// TurnEndAt is WHEN this turn ended (RFC3339 with nanoseconds, so it can double as the
	// completion key: two turns ending in one second must not share a notification id) — the source of the listing's
	// lastTurnEndAt (docs/log/89 §89.3). Set by PersistTurnEnd alongside TurnEnd, so it
	// carries exactly that bit's evidence, and it is a field of its own because the value
	// can be OBSERVED EARLIER than it is settled: on the four hook-less TUI kinds a poll of
	// the sessions list sees the end first (observedEnds below), and PersistTurnEnd adopts
	// that earlier observation rather than restamping. Both writes describe the same end, and
	// a timestamp that moved forward would read, to a parent polling its children, as a
	// SECOND turn having finished.
	TurnEndAt string `json:"turnEndAt,omitempty"`
	// TurnEndReason is WHY this turn ended (TurnEndReasonFailed / TurnEndReasonAborted), set
	// by the SAME write that sets TurnEnd. Before this field existed the fact (idle+TurnEnd)
	// was persisted here but the reason travelled only as an in-process hint over an async
	// goroutine (agents.notify) to the docs/log/51 reconciler — two different persistence
	// levels for one event. A reconciler tick landing between the two writes settled on
	// marker-idle with no hint yet and reported a failed turn as a plain completion (measured
	// by delaying the goroutine past two reconciler ticks). Keeping the reason on the level
	// closes that window: whichever write order a tick sees, the reason is already there or
	// the turn has not ended yet. Empty means a clean end, and also an old record written
	// before this field existed — both must read as "no reason", not a crash or a false alarm.
	TurnEndReason string `json:"turnEndReason,omitempty"`
	// TurnEndExact says the end is known to be this turn's own: the driver or hook that ran the
	// turn told it, or a poll read it off a source that places it after the turn's input
	// (sessionx.idleEndsThisTurn). False for an end a poll took on elapsed time alone, which can be
	// the previous turn's idle. Read it through LatestTurnEndExact.
	TurnEndExact bool `json:"turnEndExact,omitempty"`
	// TurnEndLimit qualifies TurnEndReasonFailed: a usage limit refused the turn (TurnEndSeen.Limit).
	// It is in the record, beside the reason, so that no reader can get the one without the other.
	TurnEndLimit bool `json:"turnEndLimit,omitempty"`
	// Rev names THIS write of the record. Every write gets a fresh random one (persistLocked), so
	// it is the identity a poll's observation can be pinned to: an observation of the end of
	// the turn this record describes stops counting the moment anything writes a new record
	// (the next turn's working, a settle, a heal) — see ObservedTurnEnd.
	//
	// It is a nonce and not a counter or a timestamp on purpose. A counter would have to be
	// incremented, i.e. read-modify-written, which is exactly what this store cannot do
	// safely (ObservedTurnEnd). TS cannot serve either: it is RFC3339, so two writes in the
	// same second are indistinguishable, and the writers here are two routes reaching the
	// same turn boundary milliseconds apart.
	Rev string `json:"rev,omitempty"`
	// PromptID is the claude prompt_id of the turn this write belongs to: the working a
	// UserPromptSubmit / PostToolUse hook wrote opens it, the Stop hook's idle closes it
	// (TurnEnd). It is the turn ledger the pane reverse-heal consults (claude.PaneMayReopen):
	// a turn the Stop hook closed must not be reopened by the spinner claude keeps drawing
	// while that hook runs. Empty on a record written by an older agent, by a heal, or by a
	// kind without hooks — all of which read as "no ledger", i.e. the pane decides. A write
	// inside a running turn that names no prompt keeps the turn's (keepTurnPrompt). Codex's
	// prompt hook records its turn_id here; its Stop records none, so the claude-only ledger
	// never reads a codex end.
	PromptID string `json:"promptId,omitempty"`
	// InputNotDelivered marks an idle written because the input of the turn that stood "working"
	// never reached the kind's source within its window (PersistInputNotDelivered). It is NOT a
	// turn end: TurnEnd stays false, so no end is stamped, no idle watch version exists and no
	// completion is told. It is a flag on the record, not a state, so every reader of State keeps
	// working; a late input flips it back (ReopenDelivered).
	InputNotDelivered bool `json:"inputNotDelivered,omitempty"`
}

// ExitInfo records WHY a session's agent process terminated, so the sessions list can
// tell a normal quit apart from a crash or an OOM kill. Written by the pane exit
// recorder (`workspace-agent record-exit`, wired by startSessionTmux) once the agent
// CLI exits; keyed by session NAME (not sid) since that's what the pane wrapper carries.
// It is a SEPARATE per-session file from Meta on purpose — record-exit and the API
// handlers both write session state, and Meta is a single JSON blob they'd clobber;
// a dedicated store sidesteps that race (same reasoning as SessionStatus above).
//
// At launch startSessionTmux writes a baseline row (Reason=="" , OOMBase=current
// container oom_kill) which doubles as clearing any prior death record — so a resumed
// session starts clean. record-exit then overwrites it with the interpreted Reason.
type ExitInfo struct {
	Reason  string `json:"reason,omitempty"`  // exited|crashed|killed|oom|stopped ; "" = running/baseline
	Code    int    `json:"code,omitempty"`    // raw pane wait status ($?); 128+N on a signal kill
	Signal  int    `json:"signal,omitempty"`  // N when Code>=128 (SIGKILL=9 → Code 137), else 0
	At      string `json:"at,omitempty"`      // RFC3339, when the exit was recorded
	OOMBase uint64 `json:"oomBase,omitempty"` // container oom_kill counter captured at session start
}

// Per-sid file stores (internal/fstore). pending-question holds the raw tool_input
// payload; last-tool shares pending-perm's dir under a different extension. exitFiles
// is keyed by session NAME (see ExitInfo), the others by sid.
var (
	statusFiles      = fstore.JSON[SessionStatus](paths.AgentStateDir, "session-status", ".json")
	exitFiles        = fstore.JSON[ExitInfo](paths.AgentStateDir, "session-exit", ".json")
	pendingQuestions = fstore.Raw(paths.AgentStateDir, "pending-question", ".json")
	pendingPlans     = fstore.Strings(paths.AgentStateDir, "pending-plan", ".md")
	// Beside the plan it is about: where the one cannot be written, neither can the other.
	planKeyFiles = fstore.JSON[PlanKeys](paths.AgentStateDir, "pending-plan", ".keys")
	lastPlanIDs  = fstore.Strings(paths.AgentStateDir, "pending-plan", ".last")
	planFiles    = fstore.Strings(paths.AgentStateDir, "plan-file", ".txt")
	pendingPerms = fstore.Strings(paths.AgentStateDir, "pending-perm", ".txt")
	lastTools    = fstore.Strings(paths.AgentStateDir, "pending-perm", ".tool")
	// publishedTools is the last-tool record a permission prompt last published (PublishPermissionPrompt).
	publishedTools = fstore.Strings(paths.AgentStateDir, "pending-perm", ".published")
	// callLogs is the calls log (NoteCallStart).
	callLogs         = fstore.Strings(paths.AgentStateDir, "pending-perm", ".calls")
	pendingTexts     = fstore.Strings(paths.AgentStateDir, "pending-text", ".txt")
	carriedFiles     = fstore.JSON[Carried](paths.AgentStateDir, "carried-interaction", ".json")
	restoreNoteFiles = fstore.JSON[RestoreNotes](paths.AgentStateDir, "transcript-restore-notes", ".json")
	// observedEnds holds the end of turn a POLL saw, apart from the status record so that
	// recording it can never overwrite one — see ObservedTurnEnd for why that separation is
	// load-bearing rather than tidy.
	observedEnds = fstore.JSON[observedEnd](paths.AgentStateDir, "session-turn-end", ".json")
	// turnMarks holds where a hook-less kind's state source stood when the turn the status record
	// describes began (TurnMarkOf). A store of its own, Rev-tagged, for the reason observedEnds is.
	turnMarks = fstore.JSON[turnMark](paths.AgentStateDir, "session-turn-mark", ".json")
	// completionKeys stores the stable answer-ready deduplication key for the current turn-end.
	// Written by PersistTurnEndReason (idempotent — first write wins) and cleared by Persist
	// when state is "working" (new turn starts). Deliberately NOT cleared by Remove so the key
	// survives pane-heal wipes (HealIdle → status.Remove) that occur between the two idle hook
	// firings that cause Discord bridge message duplicates (docs/log/XXX).
	completionKeys = fstore.Strings(paths.AgentStateDir, "completion-key", ".txt")
)

// observedEnd is an end of turn a poll saw, tagged with the SessionStatus.Rev of the record
// that was in force when it saw it. The tag is what makes it expire (ObservedTurnEnd).
type observedEnd struct {
	Rev     string `json:"rev"`
	At      string `json:"at"` // RFC3339
	Reason  string `json:"reason,omitempty"`
	Failure string `json:"failure,omitempty"`
	Limit   bool   `json:"limit,omitempty"` // TurnEndSeen.Limit
	Exact   bool   `json:"exact,omitempty"` // SessionStatus.TurnEndExact
}

// turnMark is a source position tagged with the SessionStatus.Rev of the working write it was
// taken for. The tag retires it on the next status write, like observedEnd.
type turnMark struct {
	Rev  string `json:"rev"`
	Mark string `json:"mark"`
}

// PersistExit / ReadExit / RemoveExit manage the per-session exit record (keyed by
// session name). PersistExit is called both at launch (baseline) and at exit (result).
func PersistExit(name string, e ExitInfo)   { _ = exitFiles.Write(name, e) }
func ReadExit(name string) (ExitInfo, bool) { return exitFiles.Read(name) }
func RemoveExit(name string)                { exitFiles.Remove(name) }

// OOMKillCount reads the cumulative oom_kill counter from the container's own cgroup v2
// memory.events. The implementation lives in internal/resources, which reads memory and
// CPU from the same cgroup as well (docs/log/63 §63.9) — one reader of the cgroup rather
// than two. This is a thin delegation kept for its callers (the drivers, record_exit, the
// supervisor).
func OOMKillCount() (uint64, bool) { return resources.OOMKillCount() }

// ExitReasonFor interprets a wait status into a cause the Console can show. It is shared
// because the pane wrapper (tui) and the daemon supervisor (managed, docs/log/27 §10.2-2)
// have to write the same reason enum:
//   - 0                       → exited  (normal quit)
//   - SIGKILL(9) + OOM        → oom     (memory cgroup / host OOM killer)
//   - SIGKILL(9) no OOM       → killed  (a SIGKILL from something other than an OOM)
//   - SIGHUP/INT/TERM(1/2/15) → stopped (graceful signals: quit, shutdown, a kill leak)
//   - other signal            → crashed (SIGSEGV/ABRT/… = an application fault)
//   - other non-zero (<128)   → crashed (the CLI itself exited non-zero)
func ExitReasonFor(code, sig int, oom bool) string {
	if code == 0 {
		return "exited"
	}
	if sig == 9 {
		if oom {
			return "oom"
		}
		return "killed"
	}
	switch sig {
	case 1, 2, 15: // SIGHUP, SIGINT, SIGTERM
		return "stopped"
	}
	return "crashed"
}

// ExitReasonAfterStop is ExitReasonFor for a child we asked to stop (SIGTERM, EOF). A CLI that
// handles the signal itself exits normally with a status of its own choosing (cursor's node
// exits 143), which ExitReasonFor reads as a crash. Our own stop request is the evidence that
// such a non-signalled non-zero exit is the stop; a death by signal (SIGKILL after the grace
// period, SIGSEGV) still goes through ExitReasonFor, and an exit nobody asked for must not use
// this, or a CLI that exits 143 on its own would be hidden.
func ExitReasonAfterStop(code, sig int, oom, askedStop bool) string {
	if askedStop && sig == 0 && code != 0 {
		return "stopped"
	}
	return ExitReasonFor(code, sig, oom)
}

// Persist writes {state, ts} keyed by sid. Errors are logged (not
// swallowed): a failed write leaves the Console's working / answered badge silently
// stale, so a log line is the only breadcrumb the write ever failed.
func Persist(sid, state string) { PersistRev(sid, state) }

// PersistRev is Persist that returns the Rev of the record it wrote, so a caller can later
// take back exactly that write (PersistIf) and never one a hook made since.
func PersistRev(sid, state string) string {
	return persistDroppingKey(sid, SessionStatus{State: state})
}

// PersistInput is PersistRev(sid, "working") for a prompt that was just sent. Unlike a key press or
// an answer inside a turn, it starts a turn once the one the record describes is known to be over
// (noteTurnStart).
func PersistInput(sid string) string {
	return persistDroppingKey(sid, SessionStatus{State: "working", input: true})
}

// persistDroppingKey writes the record and, for a "working" one, drops the previous turn's
// completion key (a new turn started; the next end mints a fresh one), both under the
// per-session lock like PersistTurnEndFor's key and record: a removal after the unlock could
// delete the key a turn end written in between and leave that end without one.
func persistDroppingKey(sid string, s SessionStatus) string {
	unlock, _ := lockSid(sid) // a lock timeout still writes: the hook's record is authoritative, only the heal (PersistIf) gives way
	defer unlock()
	rev := persistLocked(sid, s)
	if s.State == "working" {
		RemoveCompletionKey(sid)
	}
	return rev
}

// PersistOpen is Persist for a CLI prompt hook that confirms a turn started.
func PersistOpen(sid, state, promptID string) {
	persistDroppingKey(sid, SessionStatus{State: state, PromptID: promptID, startConfirmed: true})
}

// PersistHeartbeat keeps the hook's prompt identity without confirming a fresh turn.
func PersistHeartbeat(sid, state, promptID string) {
	persistDroppingKey(sid, SessionStatus{State: state, PromptID: promptID})
}

// TurnEndReasonFailed / TurnEndReasonAborted are the qualifiers PersistTurnEndReason
// accepts (see SessionStatus.TurnEndReason). Their values are the wire contract with
// chatx.ReportReasonTurnFailed / ReportReasonTurnAborted, which alias these constants
// instead of defining their own — status sits below chatx (chatx imports status, not the
// other way around), so this is the one place the literal is allowed to live.
const (
	TurnEndReasonFailed  = "turn-failed"
	TurnEndReasonAborted = "turn-aborted"
)

// PersistTurnEnd is Persist for a write that IS a turn's end (the Stop hook's idle,
// MarkTurnEnd's completed/failed/aborted). This is the only entry point that sets
// TurnEnd: a write that only records "the current state" and a write that claims "the
// turn ended" stay separate. It is PersistTurnEndReason with no reason (a clean end).
//
// An end a poll already observed is adopted rather than restamped (see TurnEndAt). Reading
// the observation is a read of a DIFFERENT store: this still writes a COMPLETE record, blind,
// which is what keeps concurrent writers harmless here (see observedEnds).
func PersistTurnEnd(sid, state string) { PersistTurnEndReason(sid, state, "") }

// PersistTurnEndReason is PersistTurnEnd carrying WHY the turn ended (see
// SessionStatus.TurnEndReason). The fact and the reason MUST be set in this one write —
// splitting them, so that a caller persists the end now and reports the reason later over a
// separate channel, is exactly the bug this function exists to rule out.
func PersistTurnEndReason(sid, state, reason string) {
	PersistTurnEndFor(sid, state, reason, "")
}

// PersistTurnEndFor is PersistTurnEndReason that also closes turn promptID in the ledger
// (SessionStatus.PromptID). An empty promptID writes no ledger entry.
func PersistTurnEndFor(sid, state, reason, promptID string) {
	PersistEndedTurn(sid, state, EndedTurn{Reason: reason, PromptID: promptID})
}

// SettlePolledTurnEnd is PersistTurnEnd for an end a poll inferred for the working revision rev.
// exact is what that poll could tell (SessionStatus.TurnEndExact); an earlier observation of the
// same revision counts too. The revision is checked under the lock the end is written with: an
// input that came in after the poll read its source must not be settled with the end of the turn
// before it. It reports whether it wrote; only then may the caller notify. After a lock timeout
// the next poll settles it.
func SettlePolledTurnEnd(sid, rev string, exact bool) bool {
	now := time.Now()
	unlock, locked := lockSid(sid)
	defer unlock()
	if !locked {
		return false
	}
	st, ok := Read(sid)
	if !ok || rev == "" || st.State != "working" || st.Rev != rev {
		return false
	}
	observed := observedTurnEnd(sid, rev)
	at := observed.At
	if at == "" {
		at = sameSecondEnd(sid, now)
	}
	// A write that failed (a full disk) leaves the record working: it is settled, and notified, by a
	// later poll instead. The key counts too: an end settled without one is raised under an id nothing
	// else for the same end agrees on.
	if WriteCompletionKey(sid, at) != nil {
		return false
	}
	_, err := persistChecked(sid, SessionStatus{State: "idle", TurnEnd: true, TurnEndAt: at, TurnEndExact: exact || observed.Exact})
	return err == nil
}

// PersistManagedTurnCompleted records a driver's positive completion event. Other idle writes
// include inferred poll results and cancellations whose wire reason is also empty.
func PersistManagedTurnCompleted(sid string) {
	PersistEndedTurn(sid, "idle", EndedTurn{ManagedCompleted: true})
}

// EndedTurn is what the caller of PersistEndedTurn knows of the turn.
type EndedTurn struct {
	Reason   string // PersistTurnEndReason
	PromptID string // PersistTurnEndFor
	// ManagedCompleted: PersistManagedTurnCompleted.
	ManagedCompleted bool
	// Question is the id of a question that still waits although the turn ended (FirstWork).
	Question string
	// Turn is the native id of the turn that ended, "" when the caller has none.
	Turn string
}

// PersistEndedTurn writes an end its caller was told of (a hook, or the driver that ran the turn), so
// it is always exact; an end a poll inferred goes through SettlePolledTurnEnd.
func PersistEndedTurn(sid, state string, end EndedTurn) {
	cur, _ := Read(sid)
	observed := observedTurnEnd(sid, cur.Rev)
	// Taken here, before any wait for the lock: a duplicate Stop that reached this point in the
	// same second as the end it repeats must compare against that second even if the lock only
	// comes free in the next one.
	now := time.Now()
	// The key goes first, and in the same critical section: the record is what a reconciler sweep
	// settles a scheduled run on, and it stores what the late hook for this end must raise under
	// this key. A key written after the record leaves a window where the sweep finds none, stores
	// nothing, and the hook then broadcasts a result the schedule routed (measured by delaying the
	// second write). Outside the lock, a heal's "working" write would remove the key in between
	// and the closed turn would be left without one.
	unlock, _ := lockSid(sid) // a lock timeout still writes: the hook's record is authoritative, only the heal (PersistIf) gives way
	defer unlock()
	at := observed.At
	if at == "" {
		at = sameSecondEnd(sid, now)
	}
	// Idempotent — first write wins; survives status.Remove. A failed write (logged) does not hold
	// this end back: nobody reports it a second time.
	_ = WriteCompletionKey(sid, at)
	persistLocked(sid, SessionStatus{
		State: state, TurnEnd: true, TurnEndAt: at, TurnEndReason: end.Reason, TurnEndExact: true, PromptID: end.PromptID,
		managedCompleted: end.ManagedCompleted, leaves: end.Question, endTurn: end.Turn,
	})
}

// sameSecondEnd is the stamp for a turn end nobody observed first: now with nanoseconds, except
// that a Stop repeated for an end already recorded within the same wall-clock second keeps that
// end's stamp. Whole-second stamps made such a repeat write an identical TurnEndAt, and a
// watcher or the stalled-tree signature reads a changed one as another turn ending. An end that
// comes later, even with no working write between (a rejected queued input), still stamps afresh.
// Must run under the session lock so the record it reads is the one the caller then replaces.
func sameSecondEnd(sid string, now time.Time) string {
	prior := ""
	if st, ok := Read(sid); ok && st.TurnEnd {
		prior = st.TurnEndAt
	}
	if prior == "" {
		prior, _ = completionKeys.Read(sid) // survives status.Remove
	}
	if t, err := time.Parse(time.RFC3339Nano, prior); err == nil && t.Unix() == now.Unix() {
		return prior
	}
	return now.Format(time.RFC3339Nano)
}

// WriteCompletionKey sets the answer-ready dedup key for the current turn-end.
// Idempotent: if a key is already present the existing one is kept, so the first value
// always wins even when status.Remove is called between two PersistTurnEndReason calls.
// An error means the turn end has no key; a caller that can settle the end later must not settle
// it now.
func WriteCompletionKey(sid, key string) error {
	if _, ok := completionKeys.Read(sid); ok {
		return nil
	}
	err := completionKeys.Write(sid, key)
	if err != nil {
		log.Printf("session-status: write %s: %v", completionKeys.Path(sid), err)
	}
	return err
}

// ReadCompletionKey reads the answer-ready dedup key set by WriteCompletionKey.
func ReadCompletionKey(sid string) (string, bool) { return completionKeys.Read(sid) }

// RemoveCompletionKey clears the answer-ready dedup key.
func RemoveCompletionKey(sid string) { completionKeys.Remove(sid) }

// TurnEndUnrecorded reports whether sid has a turn in flight whose end has not been observed
// yet, i.e. whether reading the live state could record anything at all. It is the CHEAP half
// of RecordTurnEnd's guard, meant to be checked BEFORE the live-state source it would take to
// answer "has it ended?" — that source is a SQLite query for agy and a 128KB tail scan for
// copilot/cursor, on a list route polled for every session in the workspace.
func TurnEndUnrecorded(sid string) bool {
	st, ok := Read(sid)
	return ok && st.State == "working" && ObservedTurnEnd(sid) == ""
}

// RecordTurnEnd stamps WHEN a poll observed the running turn end. It writes ONLY its own
// store: the status record — State, TurnEnd, TS — is not touched, so this is invisible to
// every consumer of the state machine (the notification gate in sessionx.DriveState, the
// docs/log/51 reconciler, the pending sweep). That is what makes recording an end safe from a
// route that must not have side effects (docs/log/89 §89.3).
//
// Its guard is deliberately NOT the notification gate's: recording consumes nothing, so the
// end of that same turn is still notified exactly once by whichever route observes it next.
// The guard's other half keeps a list polled every few seconds from rewriting the file: one
// write per turn.
func RecordTurnEnd(sid string) {
	st, _ := Read(sid)
	RecordTurnEndFailure(sid, st.Rev, "")
}

// RecordTurnEndFailure pins the end and its outcome to the revision the caller
// examined before reading the CLI. A newer input must not inherit the outcome.
func RecordTurnEndFailure(sid, rev, failure string) {
	RecordTurnEndSeen(sid, rev, TurnEndSeen{Failure: failure})
}

// TurnEndSeen is what a poll could tell about a turn end.
type TurnEndSeen struct {
	Failure string // why the turn failed, "" when it did not or nothing says so
	// Limit: the failure is a usage limit refusing the turn, which waiting clears. The end is a
	// failed turn like any other, but a queue run is not over with it, so the ledger of its first
	// turn takes no failure from it.
	Limit bool
	Exact bool // the end is known to be this turn's (SessionStatus.TurnEndExact)
}

// RecordTurnEndSeen is RecordTurnEndFailure with everything the poll could tell. An end already
// recorded keeps its time, and becomes exact when a later read can tell.
func RecordTurnEndSeen(sid, rev string, seen TurnEndSeen) {
	unlock, locked := lockSid(sid)
	defer unlock()
	if !locked {
		return
	}
	st, ok := Read(sid)
	if !ok || st.State != "working" || rev == "" || st.Rev != rev {
		return
	}
	rec := observedTurnEnd(sid, rev)
	if rec.At != "" && (seen.Failure == "" || rec.Reason != "") && (!seen.Exact || rec.Exact) {
		return
	}
	now := time.Now()
	if rec.At == "" {
		rec.Rev, rec.At = rev, now.Format(time.RFC3339Nano)
	}
	if seen.Failure != "" && rec.Reason == "" {
		rec.Reason, rec.Failure, rec.Limit = TurnEndReasonFailed, seen.Failure, seen.Limit
	}
	rec.Exact = rec.Exact || seen.Exact
	if err := observedEnds.Write(sid, rec); err != nil {
		return
	}
	reason := rec.Reason
	if rec.Limit {
		reason = ""
	}
	noteObservedFirstTurnEnd(sid, rev, rec.At, reason)
}

// TurnEndAtLimit is TurnEndRead.Limit for a caller that runs after the end was settled and holds
// only its time (a notifier): the record may describe a newer turn by then. The time names the
// end: every one is stamped to the nanosecond, and settling keeps the stamp.
func TurnEndAtLimit(sid, at string) bool {
	if at == "" {
		return false
	}
	if end := LatestTurnEndExact(sid); end.At == at {
		return end.Limit
	}
	rec, ok := observedEnds.Read(sid)
	return ok && rec.At == at && rec.Limit
}

// ObservedTurnEnd returns the end a poll observed for the turn the status record is CURRENTLY
// describing, or "" when there is none.
//
// Why the observation lives outside SessionStatus: two independent writers reach the end of the
// same turn — a sessions-list poll and the notification route, which is a SEPARATE PROCESS on
// the hook route (`workspace-agent session-status`, main.go) — and fstore.Write is a plain
// os.WriteFile with no lock, no atomic rename and no CAS. Blind writes of complete records
// survive that (last writer wins, and every writer's record is self-consistent); a
// read-modify-write does not, and one here measurably destroyed the notification route's write
// in 143 of 300 attempts, putting the state back to working and dropping TurnEnd.
//
// Nothing clears this store, and nothing needs to: an observation names the SessionStatus.Rev
// it was taken against, and every write of the status record mints a new one — so the next
// turn's working, a settle or a heal retires it on the spot.
//
// Identity, deliberately, and NOT which file is newer. That was the first rule here and it was
// wrong: it holds only where the filesystem's mtime resolution is finer than the gap between
// the two writes, and those two writes are milliseconds apart by construction (both are
// triggered by the same working→idle transition). On a coarse-resolution filesystem they land
// in one tick, the observation is discarded every time, and the end of a turn is reported one
// poll late forever — measured as a CI failure, reproduced by truncating both mtimes to the
// second.
func ObservedTurnEnd(sid string) string {
	st, _ := Read(sid)
	return observedTurnEnd(sid, st.Rev).At
}

func observedTurnEnd(sid, rev string) observedEnd {
	rec, ok := observedEnds.Read(sid)
	if !ok || rev == "" || rev != rec.Rev {
		return observedEnd{}
	}
	return rec
}

// SettleObservedFailure lets only one notifier consume a failed working
// revision. It also keeps the evidence if rereading the CLI is unavailable.
func SettleObservedFailure(sid, rev string) (at, failure string) {
	unlock, locked := lockSid(sid)
	defer unlock()
	if !locked {
		return "", ""
	}
	st, ok := Read(sid)
	if !ok || st.State != "working" || st.Rev != rev {
		return "", ""
	}
	rec := observedTurnEnd(sid, rev)
	if rec.Reason != TurnEndReasonFailed || rec.At == "" {
		return "", ""
	}
	// Either one not written, the failure is told by a later poll, as in SettlePolledTurnEnd.
	if WriteCompletionKey(sid, rec.At) != nil {
		return "", ""
	}
	if _, err := persistChecked(sid, SessionStatus{State: "idle", TurnEnd: true, TurnEndAt: rec.At, TurnEndReason: rec.Reason, TurnEndLimit: rec.Limit, TurnEndExact: rec.Exact}); err != nil {
		return "", ""
	}
	return rec.At, rec.Failure
}

// LatestTurnEnd reads the timestamp and outcome of the same turn revision.
func LatestTurnEnd(sid string) (at, reason string) {
	end := LatestTurnEndExact(sid)
	return end.At, end.Reason
}

// TurnEndRead is the end of the turn the status record describes, all fields of one revision.
type TurnEndRead struct {
	Rev        string // the record's, whether or not an end is known
	At, Reason string // "" when no end is known
	Exact      bool   // SessionStatus.TurnEndExact
	Limit      bool   // SessionStatus.TurnEndLimit
}

// LatestTurnEndExact is LatestTurnEnd with the revision it was read at and whether the end is
// known to be that turn's.
func LatestTurnEndExact(sid string) TurnEndRead {
	st, ok := Read(sid)
	switch {
	case !ok:
		return TurnEndRead{}
	case st.TurnEnd:
		return TurnEndRead{Rev: st.Rev, At: st.TurnEndAt, Reason: st.TurnEndReason, Exact: st.TurnEndExact, Limit: st.TurnEndLimit}
	case st.State != "working":
		return TurnEndRead{Rev: st.Rev}
	}
	rec := observedTurnEnd(sid, st.Rev)
	return TurnEndRead{Rev: st.Rev, At: rec.At, Reason: rec.Reason, Exact: rec.Exact, Limit: rec.Limit}
}

// RecordTurnMark stores the source position mark for the turn that the working write rev opened.
// It touches only its own store, so it cannot disturb a concurrent status write, and it writes
// under the sid's status lock only while rev is still the current record: a slow writer of an
// older turn finds a newer Rev and gives way instead of overwriting the newer turn's mark.
func RecordTurnMark(sid, rev, mark string) {
	if rev == "" || mark == "" {
		return
	}
	unlock, ok := lockSid(sid)
	defer unlock()
	if !ok {
		return
	}
	if st, has := Read(sid); !has || st.Rev != rev {
		return
	}
	_ = turnMarks.Write(sid, turnMark{Rev: rev, Mark: mark})
}

// TurnMarkOf returns the mark of the turn the status record is CURRENTLY describing, ok=false
// when none was recorded for it (the record was rewritten since, the mark could not be read, or
// the Agent never saw this turn start). It survives an Agent restart: the store is on disk.
func TurnMarkOf(sid string) (string, bool) {
	rec, ok := turnMarks.Read(sid)
	if !ok || rec.Rev == "" || rec.Mark == "" {
		return "", false
	}
	st, ok := Read(sid)
	if !ok || st.Rev != rec.Rev {
		return "", false
	}
	return rec.Mark, true
}

func persistLocked(sid string, s SessionStatus) string {
	rev, _ := persistChecked(sid, s)
	return rev
}

// persistChecked is persistLocked for a caller that acts on whether the record was written.
func persistChecked(sid string, s SessionStatus) (rev string, err error) {
	s = keepTurnPrompt(sid, s)
	s.TS = time.Now().Format(time.RFC3339)
	s.Rev = newRev()
	noteFirstTurnWrite(sid, s)
	noteTurnStart(sid, s)
	return s.Rev, write(sid, s)
}

// keepTurnPrompt gives a write inside a running turn that names no prompt (a sender's optimistic
// working, a dialog, a subagent's hook) the prompt id of the turn the record names, under the
// lock its caller holds. Without it the next prompt's id is compared with nothing: a turn
// interrupted without a Stop (codex on Esc) then reads as running on, the next turn records no
// start, and its end is taken for the old one's (status.PersistWorkingSince, #6452). An idle (an
// end included) and a driver's own turn start are left as they are, and an idle passes nothing on.
func keepTurnPrompt(sid string, s SessionStatus) SessionStatus {
	if s.PromptID != "" || s.turnStart || !inTurn(s.State) {
		return s
	}
	if prev, ok := Read(sid); ok && inTurn(prev.State) {
		s.PromptID = prev.PromptID
	}
	return s
}

func inTurn(state string) bool { return state == "working" || ModalState(state) }

// newRev mints the identity of one write of the record (see SessionStatus.Rev). Not crypto:
// it only has to differ from the previous write's value, including one made by another
// process (the session-status hook), which is why it is random rather than derived from a
// clock or a per-process counter.
func newRev() string { return strconv.FormatUint(rand.Uint64(), 36) }

func write(sid string, s SessionStatus) error {
	err := statusFiles.Write(sid, s)
	if err != nil {
		log.Printf("session-status: write %s: %v", statusFiles.Path(sid), err)
	}
	return err
}

func Read(sid string) (SessionStatus, bool) { return statusFiles.Read(sid) }

// Load is Read for a caller that must tell "no state" from a state that cannot be read.
func Load(sid string) (SessionStatus, bool, error) { return statusFiles.Load(sid) }

// StateAt is when that state was written (the mtime, as for a payload's capture time).
// The pending sweep (sessionx's sweepSettledPending) uses it to spot a modal state
// written before the settlement: deleting only the payload and leaving the state behind
// makes the session refuse input with no card left to decide.
func StateAt(sid string) (time.Time, bool) { return statusFiles.ModTime(sid) }

// ModalState reports whether state CLAIMS a modal is on screen. applyPendingPayloads (the
// only writer) always writes these states together with the matching payload, so "a modal
// state with no payload" means leftovers from a modal that has already been settled.
func ModalState(state string) bool {
	return state == "question" || state == "plan" || state == "permission"
}

func Remove(sid string) {
	unlock, locked := lockSid(sid)
	defer unlock()
	// Before the record goes, and without the lock too: stopped between the two, what is left
	// must never read as the absence an earlier start was saved over.
	endAbsence(sid)
	statusFiles.Remove(sid)
	voidOpenFirstTurn(sid)
	// Unlinking the lock file without holding it would let a second holder lock a fresh
	// inode alongside the first; on timeout the file stays until the next Remove.
	if locked {
		_ = os.Remove(lockPath(sid))
	}
	observedEnds.Remove(sid)
	turnMarks.Remove(sid)
	RemovePendingQuestion(sid)
	RemovePendingPlan(sid)
	planKeyFiles.Remove(sid)
	lastPlanIDs.Remove(sid)
	RemovePendingPermission(sid)
	lastTools.Remove(sid)
	publishedTools.Remove(sid)
	callLogs.Remove(sid)
	planFiles.Remove(sid)
}

// LiveState reads the status file written by the agent's hooks/plugin,
// defaulting a live session with no recorded event to idle (sitting at the prompt).
func LiveState(sid string) string {
	state := "idle"
	if st, ok := Read(sid); ok {
		state = st.State
	}
	return state
}

// LiveStateKnown is LiveState for a reader that must not take a failed read for idle: known is
// false when the status file exists but cannot be read, and the state is then empty. A missing
// file is still the idle default (a live session nothing has written about yet).
func LiveStateKnown(sid string) (state string, known bool) {
	st, found, err := statusFiles.Load(sid)
	if err != nil {
		return "", false
	}
	if !found {
		return "idle", true
	}
	return st.State, true
}

// sourceWarmup bounds how long a stored "working" may stand in for a hook-less kind's own
// state source: long enough to cover launch and a first prompt before that source exists
// (seconds, measured), short enough that a working nothing will ever clear cannot hold the
// workspace awake or hide the session from idle-stop.
const sourceWarmup = 2 * time.Minute

// RecentlyWorking reports whether the stored state is "working" and was written within
// sourceWarmup. It is the list's fallback for the hook-less kinds while their own source has no
// opinion yet; unlike LiveState it never answers idle without evidence.
func RecentlyWorking(sid string) bool {
	st, ok := Read(sid)
	if !ok || st.State != "working" {
		return false
	}
	at, ok := StateAt(sid)
	return ok && time.Since(at) < sourceWarmup
}

// EffectiveModal resolves what the claude TUI is ACTUALLY showing, which the raw
// status state can lie about. AskUserQuestion / ExitPlanMode fire their OWN
// permission_prompt Notification between the tool's PreToolUse and its PostToolUse, so
// the stored state flips to "permission" while the terminal still shows the question
// menu / the plan approval dialog. applyPendingPayloads (package main) deliberately
// KEEPS the captured payload through that state, which makes the payload — not the
// state — the truth.
//
// EVERY reader has to apply this, display included. Judging by the raw state made
// /plan-respond answer no_plan for a plan that was plainly pending, and badged a session
// sitting on an AskUserQuestion as "awaiting permission" — the card on screen is a
// question while the chip alone claims a permission prompt.
//
// "working" is a second lying state, for the same reason. PostToolUse(*) is a heartbeat
// that rewrites working for every completed tool (claude/hooks.go), and a background
// sub-agent's or Workflow's tools ring it under the PARENT's session_id (measured). So
// while a question modal is up and background work is running, the state alone turns into
// working. Without catching it here the list and the chip both claim "in progress",
// promptBlocker's guard comes off, and free text is silently swallowed by the modal
// (reported as "I cannot answer an AskUserQuestion raised during a background run").
//
// Every other state passes through, so callers can still switch on it as before. Only the
// claude/codex hook route writes these payloads, so no other kind can hit the override.
func EffectiveModal(sid, state string) string {
	if state != "permission" && state != "working" {
		return state
	}
	// A question outranks a plan (surfacePendingPayloads shows the question card first,
	// and its keys must reach the question menu).
	if raw, ok := ReadPendingQuestion(sid); ok && len(raw) > 0 {
		return "question"
	}
	if plan, ok := ReadPendingPlan(sid); ok && plan != "" {
		return "plan"
	}
	return state
}

// last-tool: the tool about to run, recorded by the permtool PreToolUse hook and read
// when a permission prompt fires, to give the permission block a concrete subject.
func WriteLastTool(sid, detail string) {
	if detail == "" {
		return
	}
	_ = lastTools.Write(sid, detail)
}

func ReadLastTool(sid string) (string, bool) {
	d, _, ok := ReadLastToolCommand(sid)
	return d, ok
}
func RemoveLastTool(sid string) { lastTools.Remove(sid) }

// The one-line detail cannot carry a Bash command's newlines or anything past its first line
// or 100 runes, so the whole command rides in the same record after this separator (#3521).
// One record, one atomic write: detail and command always come from the same hook, and the
// prompt token (the pending file's mtime) is the generation of both. A NUL cannot occur in
// either part (it cannot be passed in a command line or a hook JSON string used here).
const recordSep = "\x00"

// A third part, after a second separator, is the call's tool_use id (#3725). Records without
// it (written before the id was kept, or by a hook that had none) read as id "".
func splitCall(v string) (detail, command, toolUseID string) {
	detail, rest, _ := strings.Cut(v, recordSep)
	command, rest, _ = strings.Cut(rest, recordSep)
	toolUseID, _, _ = strings.Cut(rest, recordSep)
	return detail, command, toolUseID
}

// A pending payload has a fourth part: the Rev of the "permission" record its hook wrote just
// before it. The two are separate files, and their times cannot pair them: hooks of two prompts
// can interleave, or write within one tick of the file clock.
func joinPrompt(detail, command, toolUseID, rev string) string {
	if rev == "" {
		return joinCall(detail, command, toolUseID)
	}
	return strings.Join([]string{detail, command, toolUseID, rev}, recordSep)
}

// PermissionPrompt is the pending permission payload as one read of its file found it. Its parts
// read one by one could be of two prompts.
type PermissionPrompt struct {
	// ToolUseID is the last PreToolUse's, which may be a parallel sibling of the call that asked;
	// "" when none is known.
	ToolUseID string
	Rev       string // the record its hook wrote; "" from an older Agent's hook
	At        time.Time
}

// ReadPermissionPrompt reads the pending permission prompt's identity.
func ReadPermissionPrompt(sid string) (PermissionPrompt, bool) {
	v, at, ok := pendingPerms.ReadAt(sid)
	if !ok {
		return PermissionPrompt{}, false
	}
	p := PermissionPrompt{At: at}
	_, _, p.ToolUseID = splitCall(v)
	if parts := strings.SplitN(v, recordSep, 4); len(parts) == 4 {
		p.Rev = parts[3]
	}
	return p, true
}

func joinCall(detail, command, toolUseID string) string {
	switch {
	case toolUseID != "":
		return detail + recordSep + command + recordSep + toolUseID
	case command != "":
		return detail + recordSep + command
	}
	return detail
}

// WriteLastToolCommand records the tool about to run with its whole Bash command.
func WriteLastToolCommand(sid, detail, command string) { WriteLastToolCall(sid, detail, command, "") }

// WriteLastToolCall is WriteLastToolCommand plus the call's tool_use id, which lets a sweep
// find the call's tool_result in the transcript once the prompt it raised is gone.
func WriteLastToolCall(sid, detail, command, toolUseID string) {
	if detail == "" {
		return
	}
	_ = lastTools.Write(sid, joinCall(detail, command, toolUseID))
}

// ReadLastToolCommand is ReadLastTool plus the command recorded with it ("" when none).
func ReadLastToolCommand(sid string) (detail, command string, ok bool) {
	detail, command, _, ok = ReadLastToolCall(sid)
	return detail, command, ok
}

// ReadLastToolCall is ReadLastToolCommand plus the call's tool_use id ("" when none was kept).
func ReadLastToolCall(sid string) (detail, command, toolUseID string, ok bool) {
	v, ok := lastTools.Read(sid)
	if !ok {
		return "", "", "", false
	}
	detail, command, toolUseID = splitCall(v)
	return detail, command, toolUseID, true
}

// The calls log (pending-perm/<sid>.calls) lists the tracked tool calls that started and ended
// in the current turn, one line each: "+<tool_use_id>\t<unix nanos>" from the permtool PreToolUse
// hook and "-<tool_use_id>" from PostToolUse. The single last-tool slot cannot say which
// call a dialog belongs to: a sibling's PreToolUse can overwrite the slot before the dialog's own
// Notification publishes it, and the payload then names the sibling. Lines are appended with one
// O_APPEND write each, so concurrent hooks never lose each other's lines.

// NoteCallStart records that a tracked call reached PreToolUse. An unknown id is recorded as "?",
// which never matches a payload and so keeps the answer path from vouching for any call.
func NoteCallStart(sid, toolUseID string) { appendCall(sid, "+", toolUseID) }

// NoteCallEnd records that a call finished (PostToolUse). Ends of untracked calls are harmless.
func NoteCallEnd(sid, toolUseID string) {
	if toolUseID != "" {
		appendCall(sid, "-", toolUseID)
	}
}

func appendCall(sid, sign, id string) {
	if id == "" || strings.ContainsAny(id, "\n\r\t") {
		id = "?"
	}
	record := sign + id
	if sign == "+" {
		record += "\t" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	path := callLogs.Path(sid)
	if err := os.MkdirAll(callLogs.Dir(), 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(record + "\n")
	_ = f.Close()
}

// ResetCalls forgets the turn's calls at the turn's end. A denial fires no PostToolUse, and a
// result in the transcript of a completed turn need not be reconciled with current calls.
func ResetCalls(sid string) { callLogs.Remove(sid) }

// ToolCallStart is a logged PreToolUse. StartedAt is zero for a legacy entry without a timestamp.
type ToolCallStart struct {
	ID        string
	StartedAt time.Time
}

// ToolCallLog holds the in-flight starts and the revision of the entire log, including calls
// that both started and ended between two reads.
type ToolCallLog struct {
	InFlight []ToolCallStart
	Revision [sha256.Size]byte
}

// ReadToolCallLog reports starts with no matching end hook, in log order ("?" for an unknown
// id). A missing log is no calls; any other read failure is an error.
func ReadToolCallLog(sid string) (ToolCallLog, error) {
	b, err := os.ReadFile(callLogs.Path(sid))
	if errors.Is(err, fs.ErrNotExist) {
		return ToolCallLog{}, nil
	}
	if err != nil {
		return ToolCallLog{}, err
	}
	ended := map[string]bool{}
	lines := strings.Split(string(b), "\n")
	for _, ln := range lines {
		if id, ok := strings.CutPrefix(ln, "-"); ok {
			ended[id] = true
		}
	}
	var out []ToolCallStart
	for _, ln := range lines {
		start, ok := strings.CutPrefix(ln, "+")
		if !ok {
			continue
		}
		id, stamp, _ := strings.Cut(start, "\t")
		if id == "" {
			id = "?"
		}
		if id != "?" && ended[id] {
			continue
		}
		call := ToolCallStart{ID: id}
		if ns, err := strconv.ParseInt(stamp, 10, 64); err == nil && ns > 0 {
			call.StartedAt = time.Unix(0, ns)
		}
		out = append(out, call)
	}
	return ToolCallLog{InFlight: out, Revision: sha256.Sum256(b)}, nil
}

// PublishPermissionPrompt turns the call the last permtool hook recorded into the pending
// payload (message is the fallback when none was recorded).
//
// The record itself is not removed: the published record is remembered (publishedTools) instead,
// so a later prompt from a tool with no permtool hook does not inherit it, and only once the
// payload was written. Which call a dialog belongs to is not decided from this record at all
// (see the calls log). rev is the "permission" record this prompt's hook wrote.
func PublishPermissionPrompt(sid, message, rev string) {
	raw, ok := lastTools.Read(sid)
	if ok {
		if prev, done := publishedTools.Read(sid); done && prev == raw {
			ok = false
		}
	}
	command, toolUseID := "", ""
	if ok {
		if d, c, id := splitCall(raw); d != "" {
			message, command, toolUseID = d, c, id
		}
	}
	if message == "" {
		message = "Claude needs your permission"
	}
	if err := pendingPerms.Write(sid, joinPrompt(message, command, toolUseID, rev)); err != nil || !ok {
		return
	}
	_ = publishedTools.Write(sid, raw)
}

// WritePendingPermissionCommand publishes the payload together with the command it stands for.
func WritePendingPermissionCommand(sid, message, command string) {
	WritePendingPermissionCall(sid, message, command, "")
}

// WritePendingPermissionCall is WritePendingPermissionCommand plus the tool_use id of the call
// the prompt is believed to be for. It pairs the payload with the record as it stands.
func WritePendingPermissionCall(sid, message, command, toolUseID string) {
	st, _ := Read(sid)
	_ = pendingPerms.Write(sid, joinPrompt(message, command, toolUseID, st.Rev))
}

// readPendingPermissionAt is ReadPendingPermission with the time that prompt was put.
func readPendingPermissionAt(sid string) (detail string, at time.Time, ok bool) {
	v, at, ok := pendingPerms.ReadAt(sid)
	detail, _, _ = splitCall(v)
	return detail, at, ok
}

// ReadPendingPermissionCommand is ReadPendingPermission plus the command stored with it.
func ReadPendingPermissionCommand(sid string) (detail, command string, ok bool) {
	detail, command, _, ok = ReadPendingPermissionCall(sid)
	return detail, command, ok
}

// ReadPendingPermissionCall reads the displayed target and tool ID from the same record.
func ReadPendingPermissionCall(sid string) (detail, command, id string, ok bool) {
	v, ok := pendingPerms.Read(sid)
	if !ok {
		return "", "", "", false
	}
	detail, command, id = splitCall(v)
	return detail, command, id, true
}

// A pending AskUserQuestion (the tool_input.questions array), kept only while the
// session is in the question state so the Console can render and answer it.
func WritePendingQuestion(sid string, questions json.RawMessage) {
	WritePendingQuestionCall(sid, questions, "")
}

// pendingQuestion is the stored record: the form and the id of the call that asked are one write, so
// neither can be of another asking. An older Agent stored the form alone, which is a JSON array.
type pendingQuestion struct {
	ID        string          `json:"id"`
	Questions json.RawMessage `json:"questions"`
}

// WritePendingQuestionCall is WritePendingQuestion with the tool_use id of the asking call: a hook
// that runs twice for one call writes one id. Without it each write is an asking of its own.
func WritePendingQuestionCall(sid string, questions json.RawMessage, toolUseID string) {
	id := "call:" + toolUseID
	if toolUseID == "" {
		id = "rev:" + newRev()
	}
	b, err := json.Marshal(pendingQuestion{ID: id, Questions: questions})
	if err != nil {
		b = questions
	}
	_ = pendingQuestions.Write(sid, b)
}

func ReadPendingQuestion(sid string) (json.RawMessage, bool) {
	q, _, ok := PendingQuestionCall(sid)
	return q, ok
}

func RemovePendingQuestion(sid string) { pendingQuestions.Remove(sid) }

// PendingQuestionAt / PendingPlanAt: when the payload was captured, i.e. the moment the
// modal appeared. One captured before a settlement recorded in the transcript may be that
// modal's own settlement, so it can be judged "already dismissed" — the only evidence the
// pending sweep (package main's sweepSettledPending) has.
func PendingQuestionAt(sid string) (time.Time, bool)   { return pendingQuestions.ModTime(sid) }
func PendingPlanAt(sid string) (time.Time, bool)       { return pendingPlans.ModTime(sid) }
func PendingPermissionAt(sid string) (time.Time, bool) { return pendingPerms.ModTime(sid) }

// PendingQuestionCall is ReadPendingQuestion with the id of this one asking, both from one read of
// the record; "" for a record an older Agent wrote.
func PendingQuestionCall(sid string) (questions json.RawMessage, id string, ok bool) {
	b, ok := pendingQuestions.Read(sid)
	if !ok {
		return nil, "", false
	}
	var rec pendingQuestion
	if json.Unmarshal(b, &rec) != nil || rec.ID == "" {
		return json.RawMessage(b), "", true
	}
	return rec.Questions, rec.ID, true
}

// pending-text: the assistant's streaming text for the in-flight turn, accumulated from
// the MessageDisplay hook. Kept only long enough for a pending AskUserQuestion to show
// the prose that preceded it (the turn's text lands in the transcript only after the
// question is answered). Reset each turn — see applyPendingPayloads (package main).
//
// pendingTextCap bounds the buffer: the prose before a question is small, so a runaway
// stream shouldn't grow an unbounded file (it's reset every turn regardless).
const pendingTextCap = 16 << 10

func AppendPendingText(sid, delta string) {
	if delta == "" {
		return
	}
	if err := os.MkdirAll(pendingTexts.Dir(), 0o700); err != nil {
		return
	}
	path := pendingTexts.Path(sid)
	if fi, err := os.Stat(path); err == nil && fi.Size() >= pendingTextCap {
		return // already at the cap; drop further chunks
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(delta)
}

func ReadPendingText(sid string) (string, bool) { return pendingTexts.Read(sid) }
func RemovePendingText(sid string)              { pendingTexts.Remove(sid) }

// A pending ExitPlanMode plan (the tool_input.plan markdown), kept only while the
// session waits for plan approval so the Console can show it / open it in a pane.
func WritePendingPlan(sid, plan string) { WritePendingPlanCall(sid, plan, "") }
func ReadPendingPlan(sid string) (string, bool) {
	v, ok := pendingPlans.Read(sid)
	plan, _ := splitPlan(v)
	return plan, ok
}
func RemovePendingPlan(sid string) { pendingPlans.Remove(sid) }

// WritePendingPlanCall is WritePendingPlan plus the tool_use id of the ExitPlanMode call, which
// becomes the presentation's id (PendingPlanID); without one the write makes an id up. Plan and id
// are one record and one atomic write, so neither can be read with another presentation's half.
//
// A write that fails drops an earlier presentation's record: its plan is no longer the one on
// screen, and a chat button posted for it would decide the new one.
func WritePendingPlanCall(sid, plan, toolUseID string) {
	id := "call:" + toolUseID
	if toolUseID == "" {
		id = "rev:" + newRev()
	}
	fresh := PendingPlanID(sid) != id
	_ = lastPlanIDs.Write(sid, id)
	if err := pendingPlans.Write(sid, plan+planIDMark+id); fresh {
		if err != nil {
			RemovePendingPlan(sid)
		}
		// About another presentation, and one that became unreadable must not outlive it.
		planKeyFiles.Remove(sid)
	}
}

// planIDMark joins the plan and its id. A record an older Agent wrote is the plan alone, which may
// hold any bytes a hook can send, so the mark is one no plan text runs into by accident.
const planIDMark = "\x00agent-fleet-plan-id\x00"

// splitPlan undoes WritePendingPlanCall's join; id is "" for an older Agent's record.
func splitPlan(v string) (plan, id string) {
	if i := strings.LastIndex(v, planIDMark); i >= 0 {
		return v[:i], v[i+len(planIDMark):]
	}
	return v, ""
}

// PendingPlanID names the presentation of the pending plan, "" when none is pending or it cannot
// be read. Another presentation has another id, whatever its text and time; a hook run twice for
// one call keeps it.
func PendingPlanID(sid string) string {
	id, _ := LoadPendingPlanID(sid)
	return id
}

// LoadPendingPlanID is PendingPlanID for a caller that must tell "none pending" (no error) from a
// record that cannot be read.
func LoadPendingPlanID(sid string) (string, error) {
	_, id, _, err := loadPendingPlanCall(sid)
	return id, err
}

// ReadPendingPlanCall is ReadPendingPlan and PendingPlanID from one read of the record, so the id
// cannot name another presentation than the text: what the Console shows on its plan card and the
// id its decision names. id is "" when it cannot be read.
func ReadPendingPlanCall(sid string) (plan, id string, ok bool) {
	plan, id, ok, _ = loadPendingPlanCall(sid)
	return plan, id, ok
}

func loadPendingPlanCall(sid string) (plan, id string, found bool, err error) {
	v, ok, err := pendingPlans.Load(sid)
	if !ok {
		return "", "", false, err
	}
	if plan, id = splitPlan(v); id != "" {
		return plan, id, true, nil
	}
	at, ok := pendingPlans.ModTime(sid)
	if !ok {
		return plan, "", true, errors.New("the pending plan has no readable time")
	}
	return plan, "at:" + strconv.FormatInt(at.UnixNano(), 36), true, nil
}

// LastPlanID is the presentation id of the last plan the session's hook wrote, "" when none was or
// the record cannot be read. It outlives the pending record and is written by the hook's own process,
// so it names the plan whose dialog may still be up when that record is missing: a hook runs once
// per call, so no later presentation shares the id.
func LastPlanID(sid string) string {
	id, _ := lastPlanIDs.Read(sid)
	return id
}

// PlanKeys names the presentation (PendingPlanID) a key was last typed for by a chat button, the one
// by the Console (sessionx's planKeys), and the one a key that closes the dialog (Enter, a text step,
// Escape, a stop, /plan-respond) was last typed for from anywhere but the chat.
type PlanKeys struct {
	Chat    string `json:"chat,omitempty"`
	Console string `json:"console,omitempty"`
	Decided string `json:"decided,omitempty"`
}

func WritePlanKeys(sid string, k PlanKeys) error { return planKeyFiles.Write(sid, k) }

// LoadPlanKeys returns the zero value for a session without a record, and an error for a record that
// cannot be read.
func LoadPlanKeys(sid string) (PlanKeys, error) {
	k, _, err := planKeyFiles.Load(sid)
	return k, err
}

// PendingPayloadPresent reports whether a pending question, plan or permission file may exist for
// sid: only a file the file system says does not exist counts as absent. A caller about to delete
// them (Remove) must not take a payload it failed to read, or even to stat, for no payload.
func PendingPayloadPresent(sid string) bool {
	for _, p := range []string{pendingQuestions.Path(sid), pendingPlans.Path(sid), pendingPerms.Path(sid)} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// The plan file claude is writing this session's plan into
// ($CLAUDE_CONFIG_DIR/plans/<slug>.md). Recorded from the Write/Edit PreToolUse hook,
// which is the only place the path appears while the plan is still pending: the
// tool_result that spells it out arrives only after approval, and the file name is a
// random slug in a directory shared by every session in the container — so guessing by
// mtime would hand out another session's plan.
//
// Unlike the pending payload this OUTLIVES the approval: claude rewrites the same path
// when it revises the plan, so one record per session stays correct across rounds. It is
// dropped only with the rest of the session's state (Remove).
func WritePlanFile(sid, path string)         { _ = planFiles.Write(sid, path) }
func ReadPlanFile(sid string) (string, bool) { return planFiles.Read(sid) }

// A pending tool-permission prompt (the Notification message), kept while the session
// is blocked awaiting an allow/deny decision so the Console can approve it inline.
func WritePendingPermission(sid, message string) { _ = pendingPerms.Write(sid, message) }
func ReadPendingPermission(sid string) (string, bool) {
	d, _, ok := ReadPendingPermissionCommand(sid)
	return d, ok
}
func RemovePendingPermission(sid string) { pendingPerms.Remove(sid) }
