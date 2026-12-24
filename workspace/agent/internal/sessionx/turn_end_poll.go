package sessionx

// Turn ends that only a POLL can observe (docs/log/89 §89.3).
//
// agy / copilot / cursor / kiro ship no Stop hook, so on the TUI route nothing tells us a turn
// finished: the end has to be READ off the kind's own state source (agy's conversation DB,
// copilot's events.jsonl, cursor's JSONL tail, kiro's TUI string contract) by whoever happens
// to poll. Two routes poll them, and they must do DIFFERENT amounts of work:
//
//   - DriveState (get_session_status / the chat chip / the mirror) — the ONLY place the
//     completion can be turned into a notification and the operator's completion report
//     (docs/log/30 ②). It has always done this and still does, unchanged.
//   - wireSession (GET /sessions — the list the Console hammers and list_child_sessions reads)
//     — records WHEN the turn ended and nothing else. A read route that fires notifications and
//     consumes docs/log/51's report arm is a defect of its own, which is why §89.3 left the
//     listing lagging rather than call MarkTurnEnd here.
//
// The trap this file exists to avoid: "record the end" must NOT be spelled as "persist idle".
// MarkTurnEnd's write (status.PersistTurnEnd) settles the state to idle, and the notification
// gate below is `the persisted state is still working` — so a list poll that persisted idle
// would consume the gate, and the completion notification and report of all four kinds would
// silently stop arriving. status.RecordTurnEnd therefore records the time in a store of its
// own, touching no part of the status record — not even to add a field to it, which as a
// read-modify-write destroyed the notification route's concurrent write outright
// (status.ObservedTurnEnd). The two gates below stay deliberately different:
//
//	notify: the persisted state is "working"                (fires once per turn, unchanged)
//	record: … and this turn's end is not stamped yet        (idempotent, consumes nothing)

import (
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// notifyPolledTurnEnd is the DriveState half: the poll observed state (from the kind's own
// source) says the turn is over, so persist idle AND fire the notification. Gated on the
// persisted state being "working" so repeated polls report once; a duplicate from two
// concurrent polls is absorbed by handleChatReport's disarm. Under managed the driver's runTurn
// already fired it and the persisted state is idle — no double fire.
func notifyPolledTurnEnd(m session.Meta, state string) {
	sid := session.UUID(m.Dir, m.Name)
	st, _ := status.Read(sid)
	if state != "idle" || st.State != "working" || turnEndHeld(m) {
		return
	}
	if _, reason := status.LatestTurnEnd(sid); reason == status.TurnEndReasonFailed {
		agents.MarkObservedTurnFailed(sid, st.Rev)
		return
	}
	ended, exact := idleEndsThisTurn(m, sid)
	if !ended {
		return
	}
	if t := liveStateTraits(m.Kind); t.TurnFailure != nil {
		if mark, ok := status.TurnMarkOf(sid); ok {
			if failure, limit := t.TurnFailure(m, mark); failure != "" {
				status.RecordTurnEndSeen(sid, st.Rev, status.TurnEndSeen{Failure: failure, Limit: limit, Exact: exact})
				agents.MarkObservedTurnFailed(sid, st.Rev)
				return
			}
		}
	}
	agents.MarkPolledTurnCompleted(sid, st.Rev, exact) // gives way to an input that came in since
}

// turnMarkBaseline is where a kind's source stood at some instant; ok=false when it has no
// identity or could not be read.
type turnMarkBaseline struct {
	mark string
	ok   bool
}

// captureTurnMark reads the baseline for a turn about to be delivered to session name. It must
// run BEFORE the input reaches the CLI (a fast turn can end before the working write that
// follows delivery), and is recorded only by the working write that delivery succeeded with.
// Kinds without TurnMark (kiro) and an unreadable source give none: the window applies.
func captureTurnMark(name string) turnMarkBaseline {
	m, ok := session.ReadMeta(name)
	if !ok {
		return turnMarkBaseline{}
	}
	t := liveStateTraits(m.Kind)
	// A mark is read by the polled turn end (EndedAfter) or by the delivery check (InputSeen).
	if t.TurnMark == nil || (t.EndedAfter == nil && t.InputSeen == nil) {
		return turnMarkBaseline{}
	}
	mark, ok := t.TurnMark(m)
	return turnMarkBaseline{mark: mark, ok: ok}
}

// sentDuringInitial holds the sessions another sender typed into while their initial prompt was
// being delivered (captureSenderTurnMark), until that delivery takes note of it.
var sentDuringInitial sync.Map // session name -> struct{}

// captureInitialTurnMark is the mark for a prompt of the initial delivery's route. raised is zero for
// one that is not the initial prompt (a when_ready input): that is another sender.
func captureInitialTurnMark(name string, raised initialRaise) turnMarkBaseline {
	if raised == 0 {
		return captureSenderTurnMark(name)
	}
	return captureTurnMark(name)
}

// captureSenderTurnMark is captureTurnMark for every input but the initial prompt. While the
// initial prompt is being delivered neither of the two may keep a mark: each one's keys can be in
// with no working write yet, so the other's mark could lie before both and take the wrong end.
func captureSenderTurnMark(name string) turnMarkBaseline {
	if m, ok := session.ReadMeta(name); ok && m.InitialPromptState == session.InitialPromptPending && liveStateTraits(m.Kind).PolledTurnEnd {
		sentDuringInitial.Store(name, struct{}{}) // before this sender's keys go in
		return turnMarkBaseline{}
	}
	return captureTurnMark(name)
}

// initialTurnMark is the mark the initial prompt keeps once its keys are in: pre, or none when
// another sender typed meanwhile. A prompt that is not the initial one (raised zero) keeps its own.
func initialTurnMark(name string, raised initialRaise, pre turnMarkBaseline) turnMarkBaseline {
	if raised == 0 {
		return pre
	}
	if _, sent := sentDuringInitial.LoadAndDelete(name); sent {
		return turnMarkBaseline{}
	}
	return pre
}

// idleEndsThisTurn reports whether an idle just read from m's source is the end of the turn the
// status record started, for both routes that record one. With a turn identity (the mark taken
// at the working write and a source that can say where its newest end lies) the answer is exact
// and immediate: an end after the mark counts at once, however quickly the turn ran, and one
// before it never does. Without one (kiro, no mark because the Agent never saw the start, an
// unreadable or rotated source) it is the settle window below. exact says which of the two it was
// (status.SessionStatus.TurnEndExact).
func idleEndsThisTurn(m session.Meta, sid string) (ended, exact bool) {
	t := liveStateTraits(m.Kind)
	if t.EndedAfter != nil {
		if mark, ok := status.TurnMarkOf(sid); ok {
			if after, known := t.EndedAfter(m, mark); known {
				// A readable source that denies this turn's end is believed: no elapsed time turns
				// it into a completion (a long tool run can look idle through a tail read, and
				// a synthesized end would be told, then reused by the real one).
				return after, after
			}
		}
	}
	return !turnJustStarted(sid), false
}

// polledEndSettleDefault is the production value of polledEndSettle. It is a heuristic, not a
// measurement of how long any kind's source lags: a stale idle that outlives it is still taken as
// the new turn's end. It stays short because the same gate delays the completion notification of
// a turn that really ended inside it. Only the fallback now: a kind with a turn identity
// (idleEndsThisTurn) never consults it.
const polledEndSettleDefault = 10 * time.Second

// polledEndSettle is how long after a turn's start (the status record's "working" write) a poll's
// idle is not yet taken as that turn's end, by BOTH routes that record one (the list's stamp and
// DriveState's notification). A hook-less kind's state source can still show the
// PREVIOUS turn's idle for a moment after a new input; stamping it would give the new turn an end
// before it ran, and the real end then finds the turn already stamped (the observation is one per
// status Rev) and keeps the early time, so a watch on the session counts one turn end instead of
// two. A real end inside the window is stamped by a later poll, a few seconds late, which the
// list already tolerates. Measured limit: a stale idle that outlives the window is still stamped.
var polledEndSettle = polledEndSettleDefault

// polledEndNow is the clock of that window, replaceable by tests.
var polledEndNow = time.Now

// turnJustStarted reports whether the status record's working write is younger than the window.
// TS has whole-second resolution, so the window is effectively one second longer at most.
func turnJustStarted(sid string) bool {
	if polledEndSettle <= 0 {
		return false
	}
	st, ok := status.Read(sid)
	if !ok {
		return false
	}
	at, err := time.Parse(time.RFC3339, st.TS)
	return err == nil && polledEndNow().Sub(at) < polledEndSettle
}

// recordPolledTurnEnd is the sessions-list half: stamp when the turn ended, fire nothing.
//
// state is what the kind's WireLive already read, reused so the list does not pay for the same
// source twice. The cheap status-store gate still comes first: with no turn in flight, or with
// this one's end already stamped, there is nothing to learn. An end stamped on elapsed time alone
// is looked at again where the kind has a turn identity: its source may only have been unreadable
// for a moment, and for a session nobody opens this list is the only route that can tell.
func recordPolledTurnEnd(m session.Meta, state string) {
	sid := session.UUID(m.Dir, m.Name)
	st, _ := status.Read(sid)
	if st.State != "working" {
		return
	}
	seen := status.LatestTurnEndExact(sid)
	if seen.At != "" && seen.Exact {
		return
	}
	// Only a PolledTurnEnd kind: WireLive already read the same source DriveState reads. Every
	// other kind has a hook (or a managed driver) that reports its own end of turn, so an idle
	// here is not evidence that a turn ended — for claude it is exactly the "idle we cannot
	// explain" the TurnEnd bit exists to keep out.
	traits := liveStateTraits(m.Kind)
	if !traits.PolledTurnEnd {
		return
	}
	if state != "idle" {
		return
	}
	if seen.At != "" {
		if _, marked := status.TurnMarkOf(sid); !marked || traits.EndedAfter == nil {
			return
		}
	}
	ended, exact := idleEndsThisTurn(m, sid)
	if !ended || (seen.At != "" && !exact) || turnEndHeld(m) {
		return
	}
	end := status.TurnEndSeen{Exact: exact}
	if traits.TurnFailure != nil {
		if mark, ok := status.TurnMarkOf(sid); ok {
			end.Failure, end.Limit = traits.TurnFailure(m, mark)
		}
	}
	status.RecordTurnEndSeen(sid, st.Rev, end)
}

// polledRead is the instant before a PolledTurnEnd kind's source is read for the list, the turn end
// known before it and where the source stood then.
type polledRead struct {
	at   time.Time
	end  status.TurnEndRead
	mark func() (string, bool) // the source's position now; nil when the driver tells the ends
	from string
}

// beginPolledRead must run before the kind's WireLive reads its source.
func beginPolledRead(m session.Meta) polledRead {
	t := liveStateTraits(m.Kind)
	if !t.PolledTurnEnd {
		return polledRead{}
	}
	r := polledRead{end: status.LatestTurnEndExact(session.UUID(m.Dir, m.Name))}
	if !r.end.Exact || r.end.At == "" {
		return polledRead{} // nothing to tell: do not pay for the source's position
	}
	if m.DriverKind() != session.DriverManaged && t.TurnMark != nil {
		from, ok := t.TurnMark(m)
		if !ok {
			return polledRead{}
		}
		r.from, r.mark = from, func() (string, bool) { return t.TurnMark(m) }
	}
	r.at = time.Now() // after both: what they show was written before it
	return r
}

// turnEndReadAt is session.Session.TurnEndReadAt for a row whose source read idle: the instant the
// read began, when the turn's end was known to be exact by then. An end this very read is the first
// to see is told by the next one: the turn's own input may have landed after the read began, and a
// boundary before it would cut the run's answer. The stored end would not do as that boundary: a poll
// stamps it when it first sees an idle, and a turn can go on after it with no new input (agy's
// follow-up to a background command, an idle caught between two model calls), so the run's last
// answer could lie past it. For the same reason the source must not have moved while it was read:
// what it holds was then written before the instant. An end other than the one known when the read
// began, or none, is a record written since, which may be a new input the source did not show yet:
// the read says nothing then. The same end under another revision is only its settling.
func (r polledRead) turnEndReadAt(state string, end status.TurnEndRead) string {
	if state != "idle" || r.at.IsZero() || !end.Exact || end.At != r.end.At {
		return ""
	}
	if r.mark != nil {
		if now, ok := r.mark(); !ok || now != r.from {
			return ""
		}
	}
	return r.at.Format(time.RFC3339Nano)
}

// seenInputRev remembers, per sid, the status Rev whose input was already seen in the source, so
// a long running turn does not re-scan its source from the mark on every list poll.
var seenInputRev sync.Map

// reconcileInputDelivery settles the two ways the stored state of a kind with InputSeen (the
// hook-less ones, and opencode Terminal) can disagree with whether its input arrived, on POSITIVE evidence from the source (never on elapsed time alone):
//
//   - "working" past the kind's InputWindow with a readable source that has no new user line
//     after the turn mark: the input was not taken. The record goes idle, flagged, with no turn
//     end (status.PersistInputNotDelivered).
//   - flagged idle whose input has appeared since: back to working with the same mark, so the
//     real end is counted as a normal turn end. PolledTurnEnd kinds only: another kind's hook
//     reports the late turn itself, and a "working" written here would have no end to clear it.
//
// A source that cannot say (unreadable, rotated, no mark) changes nothing. A turn whose input is
// seen is never touched, however long it runs. Both routes call it before they read the state.
func reconcileInputDelivery(m session.Meta) {
	t := liveStateTraits(m.Kind)
	if t.InputSeen == nil || t.InputWindow <= 0 {
		return
	}
	sid := session.UUID(m.Dir, m.Name)
	st, ok := status.Read(sid)
	if !ok {
		return
	}
	switch {
	case st.State == "working" && !st.InputNotDelivered:
		if v, ok := seenInputRev.Load(sid); ok && v == st.Rev {
			return
		}
		at, err := time.Parse(time.RFC3339, st.TS)
		if err != nil || polledEndNow().Sub(at) < t.InputWindow {
			return
		}
		mark, ok := status.TurnMarkOf(sid)
		if !ok {
			return
		}
		seen, known := t.InputSeen(m, mark)
		switch {
		case !known:
		case seen:
			seenInputRev.Store(sid, st.Rev)
		default:
			status.PersistInputNotDelivered(sid, st.Rev, mark)
		}
	case st.State == "idle" && st.InputNotDelivered && t.PolledTurnEnd:
		mark, ok := status.TurnMarkOf(sid)
		if !ok {
			return
		}
		if seen, known := t.InputSeen(m, mark); known && seen {
			status.ReopenDelivered(sid, st.Rev, mark)
		}
	}
}
