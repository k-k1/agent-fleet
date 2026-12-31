package agents

// Notification seam for managed-driver state transitions (docs/log/30).
//
// On the TUI route a hook runs `workspace-agent session-status <state>` and package main's
// runSessionStatusHook does the whole thing in one breath: write the status store, then let
// recordSessionNotification emit the "answer ready" notice and the operator completion
// report (docs/log/30). Managed drivers (§3: codex app-server / opencode serve) have no hook
// and wrote status themselves, so nothing consumed the report arm and a finished turn was
// never reported at all.
//
// Drivers live under internal/agents while recordSessionNotification is in package main,
// which Go cannot import. So main registers the notifier here at startup and drivers do the
// status write and the notification together through MarkTurnStart / MarkTurnEnd. Which
// transition counts as completion, and who is told what, stays in the single implementation
// the hook route already uses (recordSessionNotification) — the driver never carries a
// second copy of that judgement.

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// StateNotifier is the notification half of a session state transition, keyed by sid:
// (previous status, new status, excerpt of the turn's output). package main registers
// recordSessionNotification — the same function the hook route calls.
type StateNotifier func(sid, previous, state, excerpt string)

// TurnEnd is what the notifier must know of the turn that ended, taken with its end: the session
// can start another turn, and end that one too, before the notifier runs.
type TurnEnd struct {
	At       string       // the end's completion key, "" when the caller had none
	Question *Interaction // the question the turn left open without holding on to it (codex)
}

// StateNotifierWithTurnEnd is StateNotifier with the end by value.
type StateNotifierWithTurnEnd func(sid, previous, state, excerpt string, end TurnEnd)

// stateNotifier is registered once at startup (main) but read from driver goroutines
// (codex readLoop / opencode pump), so it goes through atomic.
var stateNotifier atomic.Pointer[StateNotifierWithTurnEnd]

// SetStateNotifier wires the notifier. main calls it before any driver can run
// (reconcile / app-server start); tests use it to observe transitions.
func SetStateNotifier(fn StateNotifier) {
	if fn == nil {
		SetStateNotifierWithTurnEnd(nil)
		return
	}
	SetStateNotifierWithTurnEnd(func(sid, previous, state, excerpt string, _ TurnEnd) { fn(sid, previous, state, excerpt) })
}

func SetStateNotifierWithTurnEnd(fn StateNotifierWithTurnEnd) {
	if fn == nil {
		stateNotifier.Store(nil)
		return
	}
	stateNotifier.Store(&fn)
}

// notify fires the registered notifier off the caller's goroutine. ASYNC on purpose:
// codex's dispatchNotification runs on the one readLoop goroutine shared by every handle
// (appclient.go), and a notification writes the notice file and POSTs /chat/report (HTTP to
// this same process). Called synchronously, one session's report would stall notification
// delivery for every managed codex session. previous/state are already settled synchronously
// by the caller, so the (previous, state) pair survives whatever order the goroutines run in.
func notify(sid, previous, state, excerpt string) {
	notifyWithTurnEnd(sid, previous, state, excerpt, TurnEnd{})
}

func notifyWithTurnEnd(sid, previous, state, excerpt string, end TurnEnd) {
	fn := stateNotifier.Load()
	if fn == nil {
		return
	}
	go (*fn)(sid, previous, state, excerpt, end)
}

// MarkObservedTurnFailed settles a failure already attributed to a polled
// turn, using the same evidence and identity as the session list.
func MarkObservedTurnFailed(sid, rev string) {
	at, failure := status.SettleObservedFailure(sid, rev)
	if at == "" {
		return
	}
	recordTurnEnd(sid, time.Now(), status.TurnEndReasonFailed, runOf(sid))
	notifyWithTurnEnd(sid, "working", StateFailed, failure, TurnEnd{At: at})
}

// TurnRun names the input a turn is running, for attributing how the turn ended (#1560). Known
// is false when the driver started the turn without one in hand (a turn taken over across an
// Agent restart, a host-started turn): the recorder then falls back to timing. Known with an
// empty Instr is a turn no instruction row raised (the member's own input): it ended no run.
type TurnRun struct {
	Known bool
	Instr string // the input's instruction row id (TurnInput.Instr)
}

// TurnEndRecorder is told how a managed turn ended (reason: "" clean, else the persisted
// qualifier), which input that turn was running, and when it ended — all taken here, before
// anything async. The notifier runs later, by which time the next queued turn may have started
// and answered; anything read then could name the wrong run.
type TurnEndRecorder func(sid string, endedAt time.Time, reason string, run TurnRun)

var turnEndRecorder atomic.Pointer[TurnEndRecorder]

// SetTurnEndRecorder wires the recorder (main, at startup; tests). nil unwires it.
func SetTurnEndRecorder(fn TurnEndRecorder) {
	if fn == nil {
		turnEndRecorder.Store(nil)
		return
	}
	turnEndRecorder.Store(&fn)
}

// recordTurnEnd hands the end to the recorder off the caller's goroutine, for notify's reason:
// it reads files, and the caller may be the readLoop every codex session shares.
func recordTurnEnd(sid string, endedAt time.Time, reason string, run TurnRun) {
	fn := turnEndRecorder.Load()
	if fn == nil {
		return
	}
	go (*fn)(sid, endedAt, reason, run)
}

// turnRuns holds, per sid, the input of the turn now running (TurnRun). Written at the start of
// a turn, read at its end; the next start replaces it, which cannot happen before this end.
var turnRuns sync.Map // sid -> TurnRun

// MarkTurnStart records that a managed turn began: status=working (the hook route's
// UserPromptSubmit). A start is never notified — recordSessionNotification ignores working
// as well, but stopping here avoids creating a goroutine for nothing.
func MarkTurnStart(sid string) {
	turnRuns.Store(sid, TurnRun{})
	status.PersistTurnStart(sid, "")
}

// OnInputTaken is told that the runtime of the session name has the input with the
// ClientMessageID id. Set once at boot. It can be told twice, and under a driver's lock, so it
// must not block or call back into a driver.
var OnInputTaken func(name, id string)

// NoteInputTaken is called by a driver once its runtime shows that it has the input. An accepted
// or started one is not there yet: a stop can drop it before it goes out, and the runtime can
// refuse it.
func NoteInputTaken(name string, in TurnInput) {
	if f := OnInputTaken; f != nil && in.ClientMessageID != "" {
		f(name, in.ClientMessageID)
	}
}

// OnInputNotTaken is told that the input with the ClientMessageID id left the queue of the session
// name and its runtime is not known to have it. unsent: it certainly has not, because it refused it
// or the input was dropped before it went out. Set once at boot, under OnInputTaken's rules.
var OnInputNotTaken func(name, id string, unsent bool)

// NoteInputNotTaken is called by a driver or its queue. A call that timed out or lost its connection
// is not unsent, and neither is an input that such a call left MaybeSent.
func NoteInputNotTaken(name string, in TurnInput, unsent bool) {
	if f := OnInputNotTaken; f != nil && in.ClientMessageID != "" {
		f(name, in.ClientMessageID, unsent && !in.MaybeSent)
	}
}

// MarkTurnStartRun is MarkTurnStart for a turn whose input the driver has in hand: the turn's
// end is then attributed to that input's run by identity rather than by timing.
func MarkTurnStartRun(sid string, in TurnInput) {
	MarkTurnStartRunAt(sid, in, time.Time{}, time.Time{})
}

// MarkTurnStartRunAt is MarkTurnStartRun for a start learnt of late (status.PersistTurnStartAt).
func MarkTurnStartRunAt(sid string, in TurnInput, at, ranFrom time.Time) {
	turnRuns.Store(sid, TurnRun{Known: true, Instr: in.Instr})
	status.PersistTurnStartAt(sid, in.ClientMessageID, at, ranFrom)
}

// MarkTurnStartingRun attributes the eventual outcome before the runtime has acknowledged the input.
func MarkTurnStartingRun(sid string, in TurnInput) {
	turnRuns.Store(sid, TurnRun{Known: true, Instr: in.Instr})
	status.PersistTurnStarting(sid, in.ClientMessageID)
}

// runOf is the input the turn of sid that is ending was started with.
func runOf(sid string) TurnRun {
	if v, ok := turnRuns.Load(sid); ok {
		return v.(TurnRun)
	}
	return TurnRun{}
}

// MarkTurnEnd records that a managed turn ended: it writes status=idle (the hook route's
// Stop) and emits the completion notification. idle is always written — without it at the end
// of a turn, the WireLive fallback and anySessionWorking stay stuck on "in progress".
//
// For st == TurnUnknown it writes idle but sends no notification: we only lost sight of the
// runtime, the turn may still be running on the other side, and reporting "the answer is
// complete" would be a lie (recovery is the reconcile in §6; an abnormal process exit belongs
// to record-exit / serve.go).
//
// excerpt is empty for managed drivers (there is no streaming capture equivalent to claude's
// MessageDisplay hook). The operator report carries the bare fact with no body excerpt for
// both TUI and managed (docs/log/30), so it is unused on the report route and only rides in
// the body of the full-text bridge (docs/log/37) on TUI. Operators read the detail with
// get_session_output.
func MarkTurnEnd(sid string, st TurnState) { MarkTurnEndErr(sid, st, "") }

// StateFailed is the transition label MarkTurnEndErr hands the notifier for a turn that
// ended in an error. It is NOT a status value — the status store still gets "idle"
// (the session really is back to waiting for input, and WireLive / anySessionWorking depend
// on that). It exists because "finished" and "finished with an error" were indistinguishable
// to every consumer: a provider-side failure was reported to the operator as a completed
// answer, which is how an exhausted balance looked exactly like a finished turn.
const StateFailed = "failed"

// StateAborted is the transition label for a turn that was CUT OFF before it produced
// an answer but can simply be re-run (a dropped connection, a transient rate limit). Like
// StateFailed it is not a status value — the status store still gets "idle". It is separate
// from StateFailed because the operator's next move differs: a failed turn must not be
// re-sent until its cause is fixed, while an aborted one only needs a nudge to
// continue — which is what makes auto-resume of an interrupted turn safe (docs/log/47).
const StateAborted = "aborted"

// StateBlocked is a LIVE WIRE state — unlike StateFailed / StateAborted above it is not a
// notifier label, and unlike "working" / "idle" it is never persisted to the status store.
// It means: the turn is over, but the CLI has parked the pane on a menu that only a human
// keypress clears (so far only claude's usage-limit menu — tmuxx.AtRateLimitModal).
//
// A third state, neither "finished (idle)" nor "running (working)", exists because folding it
// into either of those two does real damage:
//   - folded into working = the original bug. Self-healing never fires, the session stays "in
//     progress" forever, no notification and no completion report are emitted, and the reaper
//     treats it as busy so the container stays awake (measured: about 16 hours).
//   - folded into idle = worse. It looks like it is waiting for input, so the mirror, the
//     operator and scheduled execution send a prompt, and those characters turn straight into
//     selections in the menu (the same misdelivery class as AgentsViewActive).
//
// It is derived from the pane on every poll and never written to the status store: a menu is
// cleared by a human, and once it is gone the next poll can simply return an ordinary idle —
// no separate channel is needed to learn that it disappeared.
const StateBlocked = "blocked"

// StateAuth is the same kind of live-only wire state as StateBlocked, for the one cause
// that no keypress in the pane can clear: the workspace's claude login has expired
// (docs/log/47 §4-8 — both the refresh and the access credential are past their expiry).
//
// It is kept apart from StateBlocked because the next move to prompt the user for is the
// opposite: a usage limit says "wait", an expired login says "re-authenticate now". Folded
// into the same stopped badge it reads as something waiting will fix — an expired login never
// fixes itself.
//
// It must not be folded into idle for the same reason as StateBlocked, and here the damage
// was worse: it looks like it is waiting for input, so the mirror, the operator and scheduled
// execution send a prompt, the TUI accepts it and not a single turn starts (the send looks
// successful and the mirror is left holding a prompt that never lands — user report
// 2026-08-14).
//
// It is a per-workspace fact (one credential per container), so every claude session claims
// it at once. It is not written to the status store — once re-authenticated the next poll can
// simply return the ordinary state, and no separate channel is needed to learn it disappeared
// (same shape as StateBlocked).
const StateAuth = "auth"

// StateLimited is the third live-only wire state (same shape as StateBlocked / StateAuth):
// a session whose turn was cut off by a usage limit and that can only wait for the reset
// time. No menu is up (claude has already dismissed the account-window menu on its own, and a
// per-model limit never shows a menu at all; on codex managed the turn simply failed with
// usageLimitExceeded), so the pane is back at its ordinary waiting prompt.
//
// It is kept apart from StateBlocked not because it would otherwise look like "waiting for
// input", but because the next move to prompt the user for differs: blocked means "choose in
// the pane (nothing moves until a human clears it)", this one means "wait (it moves by itself
// once the time comes, and resumes automatically if the reservation in docs/log/47 §4-4
// exists)". Folded into idle instead, both the fact that the turn died on a limit and the
// planned resume vanish from the screen, and the list cannot tell it apart from a session
// that finished normally (user report 2026-08-19).
//
// Unlike blocked it does not block sending. The pane accepts characters, and recovering from
// a per-model limit is a `/model` switch or `/usage-credits` — that is, input to that very
// session — so refusing here would close off the only way out (promptBlocker reads the status
// store, so not writing this state gets that behaviour for free).
//
// It is not written to the status store — when the limit lifts and the next turn runs, the
// tail of the transcript changes and the next poll can return the ordinary state (same shape
// as StateBlocked / StateAuth).
const StateLimited = "limited"

// StateSpendLimit is StateLimited's counterpart for the limit that waiting never clears: a
// spend or balance cap (measured 2026-08-20 — "You've hit your org's monthly spend limit ·
// run /usage-credits to raise it, or visit claude.ai/admin-settings/usage").
//
// It arrives as the same 429 / `error:"rate_limit"` and its transcript record is
// indistinguishable, so the wording is the only material there is (claude.LimitSpend). It is
// still a separate state because showing "waiting for the limit to lift" makes the user wait
// for a reset that never comes — it does not lift, and it takes a billing-side move, raising
// the cap or adding credit. No auto-resume is wired up either (it would only hit the same
// 429).
//
// Since the move to prompt is one a human must make now, the chip uses the same warning
// colour as blocked / auth. It is not written to the status store (same shape as StateBlocked
// / StateAuth / StateLimited).
const StateSpendLimit = "spend_limit"

// MarkTurnEndErr is MarkTurnEnd carrying the reason a turn failed. failure is the
// one-line summary the driver built (empty for a clean turn); it rides the notifier's
// excerpt so the operator report can say the turn errored and the chat bridge can post
// the reason. Drivers that don't yet distinguish failures keep calling MarkTurnEnd.
func MarkTurnEndErr(sid string, st TurnState, failure string) {
	markTurnEnd(sid, st, failure, nil, TurnLeft{})
}

// MarkPolledTurnCompleted reports an inferred turn end without recording a driver's completion. rev
// is the working revision the end was read for: when the record moved on since, nothing is written
// and nothing is notified (status.SettlePolledTurnEnd).
func MarkPolledTurnCompleted(sid, rev string, exact bool) {
	markTurnEnd(sid, TurnCompleted, "", func() bool { return status.SettlePolledTurnEnd(sid, rev, exact) }, TurnLeft{})
}

// TurnLeft is what a turn left open as it ended.
type TurnLeft struct {
	// Question is the one the member is told of with the end, nil for none.
	Question *Interaction
	// Waiting is the id of a question that waits on, one whose answer is on its way included. The
	// work goes on in the turn that takes the answer (status.FirstWork).
	Waiting string
}

// MarkTurnEndLeaving is MarkTurnEndErr for a turn that can leave a question open.
func MarkTurnEndLeaving(sid string, st TurnState, failure string, left TurnLeft) {
	markTurnEnd(sid, st, failure, nil, left)
}

// markTurnEnd is MarkTurnEndErr; settle, when set, writes the end instead and says whether it did.
func markTurnEnd(sid string, st TurnState, failure string, settle func() bool, left TurnLeft) {
	previous, _ := status.Read(sid)
	if st == TurnUnknown {
		// We only lost sight of the runtime. idle is written (so nothing sticks on "in
		// progress"), but this is not the end of a turn, so TurnEnd is not raised: if the
		// level-based report reconciler (docs/log/51) counted this idle as evidence of
		// completion, it would report a turn that may still be running as finished.
		status.Persist(sid, "idle")
		return
	}
	// The reason travels in the SAME write as the fact (status.PersistTurnEndReason), not as
	// a side channel to notify()'s goroutine below: that goroutine is deliberately async
	// (see notify's comment) and a docs/log/51 reconciler tick can land between "idle is on
	// disk" and "the goroutine ran", reading a bare idle as a plain completion and losing the
	// qualifier for good (measured: TestManagedTurnFailureReportsAsError, notify() delayed
	// past two reconciler ticks). notify() below still fires — it is what makes the "answer
	// ready" notification and the fast path (the reconciler's hint wakeup) work — but it is no
	// longer the only place the reason is recorded.
	reason := ""
	if st == TurnFailed {
		reason = status.TurnEndReasonFailed
	} else if st == TurnAborted {
		reason = status.TurnEndReasonAborted
	}
	if st == TurnCancelled {
		// Cut short by an interrupt or a stop: not a clean end for the delivery's first turn,
		// though the status record keeps no reason (a resume or a report would act on one).
		status.NoteFirstTurnCancelled(sid)
	}
	switch {
	case settle != nil:
		if !settle() {
			return
		}
	case st == TurnCompleted:
		status.PersistEndedTurn(sid, "idle", status.EndedTurn{ManagedCompleted: true, Question: left.Waiting})
	default:
		status.PersistEndedTurn(sid, "idle", status.EndedTurn{Reason: reason, Question: left.Waiting})
	}
	recordTurnEnd(sid, time.Now(), reason, runOf(sid))
	if st == TurnFailed {
		notify(sid, previous.State, StateFailed, failure)
		return
	}
	if st == TurnAborted {
		notify(sid, previous.State, StateAborted, failure)
		return
	}
	at, _ := status.ReadCompletionKey(sid)
	notifyWithTurnEnd(sid, previous.State, "idle", "", TurnEnd{At: at, Question: left.Question})
}
