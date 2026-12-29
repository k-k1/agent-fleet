package status

// The first turn of a queue delivery (ADR 0137 §7). The Control Plane's circuit breaker needs to
// know how the turn that the delivery's prompt started ended, and how long it ran. The status
// record cannot answer: it describes the latest turn, and a stop deletes it.
//
// So a delivery's session gets a ledger of its own, armed before the prompt is delivered and
// settled by the first end of turn that follows exactly one start. It lives in its own file, is
// written once, and is never removed by a stop or an Agent restart.
//
// The rule that matters is the negative one: a later turn's end must never be read as the first
// turn's. The ledger therefore counts turn starts as the status writers see them (under the same
// per-sid lock). An end settles it only when exactly one start came before it. A second start
// first (the first end was missed: the status was deleted by a stop, a heal, an Agent that was
// not running) voids the ledger for good, and so does an end with no start behind it.

import (
	"os"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// TurnOutcomeClean is the outcome of a turn that ended without a failure qualifier. Together
// with TurnEndReasonFailed and TurnEndReasonAborted it is the vocabulary a scheduled run records
// (chatx.writeRunOutcome), and the delivery's first turn uses the same words.
const TurnOutcomeClean = "clean"

// FirstTurn is the ledger of one delivery's first turn.
type FirstTurn struct {
	// ArmedAt is when the ledger was armed, before the prompt was delivered.
	ArmedAt string `json:"armedAt"`
	// NoReason marks a kind that records no reason for a turn end (the hook-less TUI kinds): its
	// outcome stays empty however the end was seen.
	NoReason bool `json:"noReason,omitempty"`
	// Delivering: the prompt's delivery began (MarkFirstTurnDelivering). A turn that starts
	// before it is somebody else's, and voids the ledger.
	Delivering bool `json:"delivering,omitempty"`
	// FirstPrompt is the prompt id of the first turn when the kind has one (claude, codex hooks).
	FirstPrompt string `json:"firstPrompt,omitempty"`
	// DeliveryID is the ClientMessageID of the delivery's own input: only the driver's start of
	// that input confirms the create's optimistic working write.
	DeliveryID string `json:"deliveryID,omitempty"`
	// LastKey identifies the input the last explicit (driver) start was for; Optimistic says the
	// start counted so far came from the create's optimistic working write, which the driver's own
	// start then confirms instead of counting again.
	LastKey    string `json:"lastKey,omitempty"`
	Optimistic bool   `json:"optimistic,omitempty"`
	// Starts counts the turn starts seen since ArmedAt; StartAt is the first one's time.
	Starts  int    `json:"starts,omitempty"`
	StartAt string `json:"startAt,omitempty"`
	// Interrupted: the open turn was cut short on purpose (a driver's cancelled end, set by
	// NoteFirstTurnCancelled), so the end that settles it next is aborted, not clean.
	Interrupted bool `json:"interrupted,omitempty"`
	// Void: the end the Agent saw cannot be shown to be the first turn's; the ledger stays
	// empty for good.
	Void bool `json:"void,omitempty"`
	// ObservedRev ties a polled end to the working record that produced it.
	ObservedRev string `json:"observedRev,omitempty"`
	// Done: the first turn ended. Its outcome can be refined by the same observation.
	Done    bool   `json:"done,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	EndedAt string `json:"endedAt,omitempty"`
	Ms      int64  `json:"ms,omitempty"`
	// What follows a first turn that ended with a question open (first_work.go). The fields above
	// stay the first turn's own.
	Question  string `json:"question,omitempty"`  // the question left open, "" once nothing is followed
	Answering bool   `json:"answering,omitempty"` // a turn started since the question was left
	Unseen    bool   `json:"unseen,omitempty"`    // that turn's end, or the question's, went unseen
	LastEnd   string `json:"lastEnd,omitempty"`   // the end of the last turn that took an answer
	LastWay   string `json:"lastWay,omitempty"`   // and its outcome
	// The native ids of the turn that asked and of the one that took the answer, where the kind's
	// hooks tell them.
	AskedTurn  string `json:"askedTurn,omitempty"`
	AnswerTurn string `json:"answerTurn,omitempty"`
}

var firstTurns = fstore.JSON[FirstTurn](paths.AgentStateDir, "session-first-turn", ".json")

// ArmFirstTurn starts the ledger for sid, replacing any older one: it is called by the create
// of a delivery's session, and a name and directory that are used again are a new session.
func ArmFirstTurn(sid string, noReason bool) {
	unlock, _ := lockSid(sid)
	defer unlock()
	_ = firstTurns.Write(sid, FirstTurn{ArmedAt: time.Now().Format(time.RFC3339Nano), NoReason: noReason})
}

// MarkFirstTurnDelivering records that the delivery's prompt is about to be sent. A turn already
// seen is not the prompt's, so it voids the ledger instead.
func MarkFirstTurnDelivering(sid, deliveryID string) {
	unlock, _ := lockSid(sid)
	defer unlock()
	t, ok := firstTurns.Read(sid)
	if !ok || t.Done || t.Void {
		return
	}
	if t.Starts > 0 {
		t.Void = true
	} else {
		t.Delivering = true
		t.DeliveryID = deliveryID
	}
	_ = firstTurns.Write(sid, t)
}

// UnmarkFirstTurnDelivering takes MarkFirstTurnDelivering back for a prompt that turned out not
// to have been submitted: a turn starting from now on is somebody else's.
func UnmarkFirstTurnDelivering(sid string) {
	unlock, _ := lockSid(sid)
	defer unlock()
	t, ok := firstTurns.Read(sid)
	if !ok || t.Done || t.Void || t.Starts > 0 {
		return
	}
	t.Delivering, t.DeliveryID = false, ""
	_ = firstTurns.Write(sid, t)
}

// voidOpenFirstTurn is called with the per-sid lock held when the status record is deleted (a
// stop, a heal): a turn still open is one whose end may now go unseen. A settled ledger stays.
func voidOpenFirstTurn(sid string) {
	for _, ledger := range turnLedgers {
		t, ok := ledger.Read(sid)
		switch {
		case ok && !t.Done && !t.Void && t.Starts > 0:
			t.Void = true
		case ok && t.Question != "":
			t.Question, t.Unseen = "", true
		default:
			continue
		}
		_ = ledger.Write(sid, t)
	}
}

// NoteFirstTurnCancelled is called by a driver that is about to record a cancelled turn end (a
// stop the person asked for, an interrupt): the turn did not end cleanly, so the end the ledger
// is about to see settles as aborted. It writes only the open ledger, never the status record,
// whose end reason drives resumes and reports and stays as it was.
func NoteFirstTurnCancelled(sid string) {
	unlock, _ := lockSid(sid)
	defer unlock()
	t, ok := firstTurns.Read(sid)
	if !ok || t.Void || t.Starts != 1 || t.Done && !t.Answering {
		return
	}
	t.Interrupted = true
	_ = firstTurns.Write(sid, t)
}

// SettleFirstTurnInterrupted closes the open first turn as aborted for a Terminal session whose
// turn was interrupted at the prompt: Esc fires no Stop hook, so no end is ever written, and the
// heal that follows deletes the record (which voids an open ledger). at is when the CLI wrote
// the interruption into its transcript. It settles only a ledger with exactly one start, and
// only when the interruption is not older than that start: an earlier turn's interruption must
// never be read as this one's end.
func SettleFirstTurnInterrupted(sid string, at time.Time) {
	unlock, _ := lockSid(sid)
	defer unlock()
	for _, ledger := range turnLedgers {
		t, ok := ledger.Read(sid)
		if !ok || t.Done || t.Void || t.Starts != 1 || at.IsZero() {
			continue
		}
		if start, err := time.Parse(time.RFC3339Nano, t.StartAt); err != nil || at.Before(start) {
			continue
		}
		settleFirstTurn(&t, at.Format(time.RFC3339Nano), TurnEndReasonAborted)
		_ = ledger.Write(sid, t)
	}
}

// ReadFirstTurn returns the settled first turn of sid; ok is false until it has ended, and for
// good when it was voided.
func ReadFirstTurn(sid string) (FirstTurn, bool) {
	t, ok := firstTurns.Read(sid)
	if !ok || !t.Done || t.Void {
		return FirstTurn{}, false
	}
	return t, true
}

// FirstTurnRunning reports whether sid is in the turn that delivers its first prompt.
func FirstTurnRunning(sid string) bool {
	t, ok := firstTurns.Read(sid)
	return ok && t.Delivering && t.Starts == 1 && !t.Done && !t.Void
}

// FirstTurnOver reports whether that turn can no longer be running or come: it ended, another turn
// was seen, or the ledger is gone with its session.
func FirstTurnOver(sid string) bool {
	t, ok := firstTurns.Read(sid)
	return !ok || t.Done || t.Void
}

// RemoveFirstTurn forgets sid's ledgers, the one of its latest notice included; only deleting the
// session does.
func RemoveFirstTurn(sid string) {
	for _, ledger := range turnLedgers {
		ledger.Remove(sid)
	}
}

// SweepOrphanFirstTurns removes the ledgers of creates that left no session: a ledger whose sid
// is not in live (the sids of every session meta on disk) and that was armed more than minAge
// before now. It returns how many it removed.
//
// The age is what keeps a create in flight safe: a ledger is armed before its meta is
// published, so "no meta" alone cannot tell an orphan from a create that has not got that far.
// minAge must be far above the longest create. A ledger whose ArmedAt does not parse is kept;
// a wrongly removed ledger costs the Control Plane's circuit breaker a delivery it can never
// count again, a kept one costs a few hundred bytes.
func SweepOrphanFirstTurns(live map[string]bool, minAge time.Duration, now time.Time) int {
	n := 0
	for _, ledger := range turnLedgers {
		n += sweepOrphanTurns(ledger, live, minAge, now)
	}
	return n
}

func sweepOrphanTurns(ledger fstore.Store[FirstTurn], live map[string]bool, minAge time.Duration, now time.Time) int {
	entries, err := os.ReadDir(ledger.Dir())
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		sid := strings.TrimSuffix(e.Name(), ".json")
		if live[sid] {
			continue
		}
		unlock, locked := lockSid(sid)
		if !locked {
			// Not serialised with an arm or a status write: keep it, the next start retries.
			continue
		}
		// Read again under the lock: a create that re-armed this sid since the listing has a
		// fresh ArmedAt.
		if t, ok := ledger.Read(sid); ok {
			if at, err := time.Parse(time.RFC3339Nano, t.ArmedAt); err == nil && now.Sub(at) > minAge {
				ledger.Remove(sid)
				n++
			}
		}
		unlock()
	}
	return n
}

// noteFirstTurnWrite is called by persistLocked, with the per-sid lock held and before the new
// record replaces the old one, so it can tell a start (a working write after an idle or no
// record) from a heartbeat or the return from a question.
func noteFirstTurnWrite(sid string, s SessionStatus) {
	for _, ledger := range turnLedgers {
		noteTurnWrite(ledger, sid, s)
	}
}

func noteTurnWrite(ledger fstore.Store[FirstTurn], sid string, s SessionStatus) {
	t, ok := ledger.Read(sid)
	if ok && t.Question != "" {
		followAnswer(ledger, sid, t, s)
		return
	}
	if !ok || t.Done || t.Void {
		return
	}
	switch {
	case s.State == "working":
		// The ledger holds the first turn's own prompt id, so a later turn is told apart even
		// when the record in between was lost or never changed state.
		if t.FirstPrompt != "" && s.PromptID != "" && s.PromptID != t.FirstPrompt {
			t.Void = true
			break
		}
		prev, had := Read(sid)
		if s.turnStart && t.DeliveryID != "" && s.startKey != t.DeliveryID {
			// A driver's start of any input but the delivery's own, the first one included.
			t.Void = true
			break
		}
		if s.turnStart && t.Starts >= 1 {
			if s.startKey != "" && s.startKey == t.LastKey {
				return // the same input started twice (a driver marks it at send and again on the native start)
			}
			if t.Starts == 1 && t.Optimistic && t.DeliveryID != "" && s.startKey == t.DeliveryID {
				// The create's optimistic working write came first; this is the driver's own
				// start of the same turn.
				t.Optimistic, t.LastKey = false, s.startKey
				break
			}
		}
		start := s.turnStart || !had || (prev.State == "idle" && !prev.InputNotDelivered)
		if !start {
			// A heartbeat, the answer to a question or permission, or the input of this same turn
			// turning up after the list had called it undelivered: the same turn.
			if t.FirstPrompt == "" && t.Starts == 1 && s.PromptID != "" {
				t.FirstPrompt = s.PromptID
				break
			}
			return
		}
		t.Starts++
		if s.turnStart {
			t.LastKey, t.Optimistic = s.startKey, false
		} else {
			t.Optimistic = true
		}
		if !t.Delivering {
			t.Void = true // a turn that is not the delivery's prompt's
		}
		switch t.Starts {
		case 1:
			t.StartAt = time.Now().Format(time.RFC3339Nano)
			t.FirstPrompt = s.PromptID
		default:
			t.Void = true
		}
	case s.TurnEnd:
		if t.FirstPrompt != "" && s.PromptID != "" && s.PromptID != t.FirstPrompt {
			t.Void = true // the end of another prompt's turn
			break
		}
		settleFirstTurn(&t, s.TurnEndAt, s.TurnEndReason)
		if t.Done {
			t.Question, t.AskedTurn = s.leaves, s.endTurn
		}
	default:
		return
	}
	_ = ledger.Write(sid, t)
}

// settleFirstTurn closes t with an end at endedAt, or voids it when that end is not provably the
// first turn's.
func settleFirstTurn(t *FirstTurn, endedAt, reason string) {
	if t.Starts != 1 {
		t.Void = true
		return
	}
	end, err := time.Parse(time.RFC3339Nano, endedAt)
	start, err2 := time.Parse(time.RFC3339Nano, t.StartAt)
	if err != nil || err2 != nil {
		t.Void = true
		return
	}
	t.Done, t.EndedAt = true, end.UTC().Format(time.RFC3339)
	t.Ms = max(end.Sub(start).Milliseconds(), 0)
	t.Outcome = t.outcomeOf(reason)
}

func (t FirstTurn) outcomeOf(reason string) string {
	switch {
	case t.NoReason:
		return ""
	case reason == "" && t.Interrupted:
		return TurnEndReasonAborted
	case reason == "":
		return TurnOutcomeClean
	}
	return reason
}

// noteObservedFirstTurnEnd is RecordTurnEnd's half: a poll saw the running turn end, for a kind
// that has no hook to say so. The status record is untouched there, so there is no write to hang
// the settle on. The caller holds the sid lock.
func noteObservedFirstTurnEnd(sid, rev, at, reason string) {
	t, ok := firstTurns.Read(sid)
	if !ok || t.Void {
		return
	}
	if t.Done {
		if t.ObservedRev != "" && t.ObservedRev == rev && reason == TurnEndReasonFailed {
			t.NoReason = false
			t.Outcome = reason
			_ = firstTurns.Write(sid, t)
		}
		return
	}
	t.ObservedRev = rev
	if reason != "" {
		t.NoReason = false
	}
	settleFirstTurn(&t, at, reason)
	_ = firstTurns.Write(sid, t)
}

// PersistTurnStart is the write of a turn the driver started itself (agents.MarkTurnStart*): it is
// a turn start whatever the record said before. A Managed turn's start carries no prompt id and
// the record may still say working from a turn whose end nobody saw (the Agent was not running),
// so the state alone cannot tell this start from a heartbeat.
func PersistTurnStart(sid, key string) {
	PersistTurnStartAt(sid, key, time.Time{}, time.Time{})
}

// PersistTurnStartAt is PersistTurnStart for a turn learnt of late: at is when it began, zero for
// now, and ranFrom when the host first recorded it, zero when not known (TurnStart.RanFrom).
func PersistTurnStartAt(sid, key string, at, ranFrom time.Time) {
	persistDroppingKey(sid, SessionStatus{State: "working", turnStart: true, startKey: key, startConfirmed: true, startAt: at, startRanFrom: ranFrom})
}

// PersistTurnStarting attributes the input to the driver while it waits for the runtime to accept it.
func PersistTurnStarting(sid, key string) {
	persistDroppingKey(sid, SessionStatus{State: "working", turnStart: true, startKey: key})
}

// VoidUnconfirmedFirstTurns is called at Agent start: a ledger whose only start is the create's
// optimistic working write, never confirmed by the driver's start of the delivery's input, may
// belong to an input the previous process lost, and whatever turn comes next is not the delivery's.
func VoidUnconfirmedFirstTurns() int {
	entries, err := os.ReadDir(firstTurns.Dir())
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		sid := strings.TrimSuffix(e.Name(), ".json")
		unlock, _ := lockSid(sid)
		if t, ok := firstTurns.Read(sid); ok && !t.Done && !t.Void && t.Starts == 1 && t.Optimistic {
			t.Void = true
			_ = firstTurns.Write(sid, t)
			n++
		}
		unlock()
	}
	return n
}
