package agents

// TurnQueue is the input queue every Managed driver keeps between accept and the runtime, and
// the whole of ADR 0105's stop rules: the stop episode (decision 2), the discard-queue stop and
// the cancellable → committed → received hand-over of the entry the pump has taken (decision 3),
// the kept discards (decision 4) and removal by id (decision 5). The rules live here once so
// seven drivers cannot disagree about what a stop means.
//
// TurnQueue has no lock of its own. Every method must be called with the driver's handle
// mutex held — the one its accept takes — because "under the lock accept takes" is what draws
// the line between a discard and a commit (decision 3). A second lock here would reopen the gap
// between checking a mark and sending that the ADR forbids.
//
// The pump's side of the contract, per entry:
//
//	t := q.Take()               // under the lock; nil = nothing to start
//	... wait behind another client's turn: q.Hold(t, true) / q.Hold(t, false)
//	if !q.Commit(t) { ... }     // last act under the lock before calling the runtime;
//	                            // false = a stop or a removal cancelled it: do not send
//	unlock; send; lock
//	if q.Received(t) { stop }   // the runtime holds it (muse/codex: it named the turn)
//	... the turn runs ...
//	q.Settle(t)                 // the turn has settled, or the start failed
//
// and Interrupt's HeadAction tells the stopping side what to do with that entry. Exactly one
// side delivers a stop to a committed entry: Interrupt sets stop-pending and Received returns
// it, or Interrupt finds the entry already received and answers HeadStopNow.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"
)

// LedgerPoint says when a driver records a ClientMessageID in the MsgLedger. codex, opencode and
// muse record at accept; copilot, cursor, kiro and lcpp at take (a crash that loses the queue
// must not leave the lost input marked as seen). The queue does the recording itself, because
// a driver that recorded first would make Accept read its own new input as a resend.
type LedgerPoint int

const (
	LedgerAtAccept LedgerPoint = iota
	LedgerAtTake
)

// EntryState is where a queued entry stands, as the messages payload shows it (decision 5).
type EntryState string

const (
	// EntryQueued can still be removed or discarded: in the queue, or taken by the pump but
	// not yet committed.
	EntryQueued EntryState = "queued"
	// EntryCommitted is being handed to the runtime. It is shown without actions.
	EntryCommitted EntryState = "committed"
	// EntrySent is held by the runtime behind a turn this driver did not start (muse's
	// host-side queue, disposition "queued"). Shown without actions.
	EntrySent     EntryState = "sent"
	EntrySteering EntryState = "steering"
	// EntryUnconfirmed is a steer whose receipt is unknown. It cannot drain automatically.
	EntryUnconfirmed EntryState = "unconfirmed"
	// EntryDeclined is a refused steer parked until the member restores or removes it.
	EntryDeclined EntryState = "declined"
	// EntryCancelPending is a cancellation recorded in the spool and awaiting cleanup.
	EntryCancelPending EntryState = "cancel_pending"
)

// QueueItem is one queued or discarded input on the wire (messages payload queuedItems and
// discardedInputs[].items, /turn remove's answer).
type QueueItem struct {
	ID          string     `json:"id"`
	Text        string     `json:"text"`
	Attachments []string   `json:"attachments,omitempty"`
	Origin      Origin     `json:"origin"`
	State       EntryState `json:"state,omitempty"` // empty inside a Discard and a removal
	SteerTurnID string     `json:"steerTurnId,omitempty"`
	Reason      string     `json:"reason,omitempty"`
}

// Discard reasons.
const (
	DiscardSecondStop = "second_stop"
	DiscardQueue      = "discard_queue"
	// DiscardFirstStop is the input a first stop stopped before it was sent: the turn being
	// stopped had not reached the runtime yet, so its text would otherwise be nowhere — not in
	// the transcript, not in the queue.
	DiscardFirstStop = "first_stop"
	// DiscardUnconfirmed is a stopped retry whose original delivery could not be determined.
	DiscardUnconfirmed = "delivery_unconfirmed"
	DiscardDeclined    = "delivery_declined"
)

// Discard is what one discarding stop threw away, kept so the member can take it back
// (decision 4). Only input that was still cancellable is in it.
type Discard struct {
	ID     string      `json:"id"`
	At     string      `json:"at"` // RFC 3339
	Reason string      `json:"reason"`
	Items  []QueueItem `json:"items"`
}

// maxDiscards is how many discards a session keeps (decision 4): a sixth drops the oldest.
const maxDiscards = 5

// StopKind is what a stop turned out to be.
type StopKind string

const (
	StopFirst   StopKind = "first"   // the running turn only; the queue continues
	StopSecond  StopKind = "second"  // inside a stop episode: the rest is discarded
	StopDiscard StopKind = "discard" // the explicit discard-queue action (decision 3)
)

// InterruptOpts is the argument of ThreadHandle.Interrupt.
type InterruptOpts struct {
	// DiscardQueue is decision 3's emergency brake: discard everything unsent whatever the
	// episode state.
	DiscardQueue bool
}

// InterruptResult is what ThreadHandle.Interrupt reports, and what /turn interrupt answers.
type InterruptResult struct {
	Stop    StopKind `json:"stop"`
	Discard *Discard `json:"discard"` // nil when nothing cancellable was queued
}

// HeadAction is what a stop does to the entry the pump has taken.
type HeadAction int

const (
	HeadNone HeadAction = iota // nothing taken
	// HeadKept: the entry waits behind another turn (Hold) and a first stop lets it continue.
	HeadKept
	// HeadCancelled: the entry was cancellable. Commit returns false and it never starts.
	HeadCancelled
	// HeadStopPending: the entry is committed. The pump delivers the stop when Received.
	HeadStopPending
	// HeadStopNow: the runtime holds the entry. The caller delivers the stop itself, at once.
	HeadStopNow
)

// InterruptOutcome is Interrupt's answer to the driver.
type InterruptOutcome struct {
	Result     InterruptResult
	Head       HeadAction
	Err        error
	PauseQueue bool // At least one affected input could still be delivered.
}

// ErrAlreadyStarted is Remove's answer for an entry that is committed or already with the
// runtime (/turn remove → 409 already_started).
var ErrAlreadyStarted = errors.New("already started")

// ErrQueueStorage reports that an input could not be removed from durable storage.
var ErrQueueStorage = errors.New("could not remove queued input from storage")

// ErrNotQueued is Remove's answer for an id the queue does not hold (/turn remove → 404
// not_queued).
var ErrNotQueued = errors.New("not queued")

type entryPhase int

const (
	phaseTaken entryPhase = iota
	phaseCommitted
	phaseReceived
)

// Taken is the pump's token for the entry it took. It identifies the entry across the unlocked
// send, so a stale pump (an earlier generation, a cancelled entry) cannot commit or settle the
// entry that replaced it.
type Taken struct {
	In        TurnInput
	phase     entryPhase
	held      bool
	cancelled bool
	parked    bool // a pause came before CommitDurableStart, which let it wait
}

// ID is the entry's id (its ClientMessageID).
func (t *Taken) ID() string { return t.In.ClientMessageID }

// UnconfirmedStart identifies a runtime command that may have received a committed input.
type UnconfirmedStart struct {
	SessionID     string `json:"sessionId"`
	CommandID     string `json:"commandId"`
	HistoryOffset int64  `json:"historyOffset,omitempty"`
	Refusal       string `json:"refusal,omitempty"`
	// CancelReason marks the receipt as ineligible for delivery while the ID
	// ledger and spool removal are still being reconciled.
	CancelReason string `json:"cancelReason,omitempty"`
}

// TurnQueue: see the file comment. The zero value is not usable; use NewTurnQueue.
type TurnQueue struct {
	name       string
	ledger     *MsgLedger
	at         LedgerPoint
	now        func() time.Time
	persistAll bool

	queue         []TurnInput
	steering      string          // one queue entry reserved for a native steer
	steerDeclined map[string]bool // refusals the spool could not persist
	head          *Taken
	stopPending   bool
	// pendingFirst: the pending stop came from a first stop only. It was aimed at the head as
	// the turn being started; if the head turns out to wait behind another turn (Hold), that
	// stop belongs to the running turn instead and the head continues.
	pendingFirst bool
	episode      bool
	discards     []Discard
	// recorded holds the ids Requeue put back after LedgerAtTake's Take had recorded them, so
	// the next Take does not read them as resends and drop them.
	recorded map[string]bool
}

// QueuedTurnGate, when set, is asked before a queued input becomes a turn: false keeps it queued,
// held and not delivered, and the pump stops until new input or a resume starts it again. The
// credential policy uses it (ADR 0138 D12) so input accepted before a tightening is never delivered
// to a runtime the sweep is about to halt. It runs under the driver's handle lock: it must be cheap
// and never block. Set once at boot.
var QueuedTurnGate func(session string) bool

// NewTurnQueue builds the queue of session name. ledger may be nil (no deduplication).
func NewTurnQueue(name string, ledger *MsgLedger, at LedgerPoint) *TurnQueue {
	return &TurnQueue{name: name, ledger: ledger, at: at, now: time.Now}
}

// PersistAllInputs keeps queued member prompts across a runtime or credential stop.
// Call it before accepting input. Commit still claims the file before sending.
func (q *TurnQueue) PersistAllInputs() { q.persistAll = true }

// Accept queues in and returns its id (ClientMessageID, minted when empty). dup reports a
// resend: an id the ledger has seen, or (LedgerAtTake) one still queued or taken. It is not
// queued, and the caller answers it as accepted.
//
// New member input ends the stop episode (decision 2); a resend does not, and neither does
// input of any other origin.
func (q *TurnQueue) Accept(in TurnInput) (id string, dup bool) {
	in.ClientMessageID = NormalizeMsgID(in.ClientMessageID)
	if in.restored {
		return q.acceptRestored(in)
	}
	if q.persistAll && heldCancelPending(q.name, in.ClientMessageID) {
		return in.ClientMessageID, true
	}
	q.adoptHeld()
	switch q.at {
	case LedgerAtAccept:
		if q.ledger != nil && q.ledger.SeenOrRecord(q.name, in.ClientMessageID) {
			return in.ClientMessageID, true
		}
	case LedgerAtTake:
		// Not queued a second time: Take would drop it anyway, but until then it would show
		// twice in Items and in a discard, and the Console would restore the same text twice.
		if q.holds(in.ClientMessageID) || (q.ledger != nil && q.ledger.Seen(q.name, in.ClientMessageID)) {
			return in.ClientMessageID, true
		}
	}
	q.queue = append(q.queue, in)
	NotePrompt(q.name, in.RunAt)
	q.holdInput(&q.queue[len(q.queue)-1])
	q.noteAccepted(in)
	return in.ClientMessageID, false
}

// acceptRestored queues a held input DeliverHeld sends again. The ledger is not asked:
// the id was recorded when the message was first accepted (LedgerAtAccept), or by a Take whose
// commit a crash cut short (LedgerAtTake), and either way the message never reached the
// runtime — its file is the proof. A second delivery is refused here, under the handle lock:
// one already queued or taken, and one whose file is gone because it was committed meanwhile.
func (q *TurnQueue) acceptRestored(in TurnInput) (string, bool) {
	id := in.ClientMessageID
	if q.holds(id) || !heldExists(q.name, id) || q.persistAll && heldCancelPending(q.name, id) {
		return id, true
	}
	q.queue = append(q.queue, in)
	NotePrompt(q.name, in.RunAt)
	if q.at == LedgerAtTake {
		if q.recorded == nil {
			q.recorded = map[string]bool{}
		}
		q.recorded[id] = true
	}
	return id, false
}

// adoptHeld queues the session's held inputs this queue does not hold yet, ahead of the
// input being accepted. DeliverHeld alone cannot promise that order: a send it made can be
// refused (a question pending), and the guard can lift (an answer) before the caller of Resume
// sends, which would then start first while the held message waits on disk for a Resume that
// may never come. Doing it here, under the lock the caller's input is accepted under, ties the
// order to the queue rather than to how long a guard lasts.
func (q *TurnQueue) adoptHeld() {
	for _, hp := range loadHeld(q.name) {
		if hp.Unconfirmed == nil && !hp.steering && !heldBack(q.name, hp) {
			q.acceptRestored(restoredInput(hp))
		}
	}
}

// holdInput writes a newly queued peer, operator or scheduled input through to disk
// (heldpeers.go). Written at accept rather than at teardown, so a crash that runs no teardown
// does not lose it.
func (q *TurnQueue) holdInput(in *TurnInput) {
	if (!q.persistAll && !isHeld(*in)) || in.restored {
		return
	}
	if in.queuedAt.IsZero() {
		in.queuedAt = q.now()
	}
	if q.persistAll {
		in.onDisk = putDurableInput(q.name, *in)
	} else {
		in.onDisk = putHeld(q.name, *in)
	}
}

// releaseInput claims a held input's file once it no longer waits: handed to the runtime,
// discarded by a stop, or removed by id. False: a drop claimed it first (claimHeld), so it was
// reported as not run already and must neither run nor be reported again.
func (q *TurnQueue) releaseInput(in TurnInput) bool {
	if !in.onDisk {
		return true
	}
	return claimHeld(q.name, in.ClientMessageID)
}

type inputCancellation struct {
	removed bool
	marked  bool
	err     error
}

func (c inputCancellation) canDequeue() bool { return c.err == nil || c.marked }

func (out *InterruptOutcome) noteCancellation(c inputCancellation) {
	if c.err != nil {
		out.Err = c.err
		out.PauseQueue = out.PauseQueue || !c.marked
	}
}

// cancelInput separates a durable cancellation from a failure to clean it up.
func (q *TurnQueue) cancelInput(in TurnInput, reason string) inputCancellation {
	forgetRun(q.name, in.RunAt)
	c := q.cancelStored(in, reason)
	if c.removed || c.marked {
		Withdrawn.Add(q.name, in.ClientMessageID)
		NoteInputNotTaken(q.name, in, reason != DropDeliveryUnconfirmed)
	}
	return c
}

func (q *TurnQueue) cancelStored(in TurnInput, reason string) inputCancellation {
	if q.persistAll {
		if !in.onDisk {
			if q.ledger == nil || q.ledger.Record(q.name, in.ClientMessageID) != nil {
				return inputCancellation{err: ErrQueueStorage}
			}
			delete(q.recorded, in.ClientMessageID)
			dropQueued(q.name, in, reason)
			return inputCancellation{removed: true}
		}
		hp, claimed, err := cancelDurableHeld(q.name, in.ClientMessageID, reason, q.ledger, true)
		out := inputCancellation{removed: claimed, marked: hp.cancelPending(), err: err}
		if out.canDequeue() {
			delete(q.recorded, in.ClientMessageID)
		}
		return out
	}
	if in.onDisk {
		claimed, err := takeHeld(q.name, in.ClientMessageID)
		if err != nil {
			return inputCancellation{err: ErrQueueStorage}
		}
		if !claimed {
			q.recordGone(in.ClientMessageID)
			return inputCancellation{}
		}
	}
	q.recordGone(in.ClientMessageID)
	dropQueued(q.name, in, reason)
	return inputCancellation{removed: true}
}

// AcceptRecorded queues input AcceptOutside has already recorded (codex: a native turn/steer
// that failed and falls back to the queue). The episode was already ended for it.
func (q *TurnQueue) AcceptRecorded(in TurnInput) string {
	in.ClientMessageID = NormalizeMsgID(in.ClientMessageID)
	q.queue = append(q.queue, in)
	NotePrompt(q.name, in.RunAt)
	q.holdInput(&q.queue[len(q.queue)-1])
	return in.ClientMessageID
}

// AcceptOutside accepts input the driver delivers without queueing it (codex's native
// turn/steer into the running turn). It does Accept's resend check and ledger recording, so the
// caller does neither: dup = a resend, deliver nothing. New member input ends the episode
// however it is delivered; a resend does not.
func (q *TurnQueue) AcceptOutside(in TurnInput) (id string, dup bool) {
	in.ClientMessageID = NormalizeMsgID(in.ClientMessageID)
	q.adoptHeld()
	if q.holds(in.ClientMessageID) {
		return in.ClientMessageID, true
	}
	// Recorded on either LedgerPoint: the input goes to the runtime now, which is the point
	// LedgerAtTake records at too.
	if q.ledger != nil && q.ledger.SeenOrRecord(q.name, in.ClientMessageID) {
		return in.ClientMessageID, true
	}
	NotePrompt(q.name, in.RunAt)
	q.noteAccepted(in)
	return in.ClientMessageID, false
}

func (q *TurnQueue) noteAccepted(in TurnInput) {
	if in.Origin.IsMember() {
		q.episode = false
	}
}

// holds reports whether id is queued or taken.
func (q *TurnQueue) holds(id string) bool {
	if q.head != nil && q.head.ID() == id {
		return true
	}
	for _, e := range q.queue {
		if e.ClientMessageID == id {
			return true
		}
	}
	return false
}

// Name is the session the queue belongs to.
func (q *TurnQueue) Name() string { return q.name }

// Len is the number of entries waiting in the queue, the taken one excluded.
func (q *TurnQueue) Len() int { return len(q.queue) }

// Head is the entry the pump has taken, or nil.
func (q *TurnQueue) Head() *Taken { return q.head }

// StopPending reports whether a stop awaits delivery to the committed head.
func (q *TurnQueue) StopPending() bool { return q.stopPending }

// Episode reports whether a stop episode is open (the next stop is a second stop).
func (q *TurnQueue) Episode() bool { return q.episode }

// heldBack says that in must not become a turn now (HeldBack). What nobody could resend waits from
// when it was queued; the rest is not kept, so for it only a pause in force counts.
func (q *TurnQueue) heldBack(in TurnInput) bool {
	if in.lapsed() {
		return true
	}
	if in.Origin.IsMember() {
		return false
	}
	at := in.queuedAt
	if !isHeld(in) || at.IsZero() {
		at = q.now()
	}
	if HeldBack(q.name, at) {
		return true
	}
	// Asked last: a pause that comes and is taken up in between is then still seen.
	over, err := q.runOver(in)
	return over || err != nil
}

// HeldBackNow is heldBack for a driver that has waited with an input it reserved. Under the lock.
func (q *TurnQueue) HeldBackNow(in TurnInput) bool { return q.heldBack(in) }

func (q *TurnQueue) runOver(in TurnInput) (bool, error) {
	began := runBegan(in.RunAt, in.queuedAt)
	if !isRun(in.Origin.Kind) || began.IsZero() {
		return false, nil
	}
	return RunOver(q.name, began)
}

// letWait takes in out of the queue. Its file, if it has one, stays for DeliverHeld, unless it is the
// prompt of a run that is over.
func (q *TurnQueue) letWait(in TurnInput) {
	if in.lapsed() {
		q.refuse(in)
		return
	}
	if over, _ := q.runOver(in); over && q.releaseInput(in) {
		in.onDisk = false
		dropQueued(q.name, in, DropPaused)
	}
	delete(q.recorded, in.ClientMessageID)
	q.noteDropped(in)
}

// Take moves the first entry out of the queue as cancellable. nil when the queue is empty or
// an entry is already taken (one at a time). On LedgerAtTake, a resend is recorded and dropped
// here, as the drivers did before.
func (q *TurnQueue) Take() *Taken {
	if q.head != nil || q.steering != "" {
		return nil
	}
	if len(q.queue) > 0 && QueuedTurnGate != nil && !QueuedTurnGate(q.name) {
		return nil
	}
	for len(q.queue) > 0 {
		in := q.queue[0]
		q.queue = q.queue[1:]
		if q.persistAll && heldCancelPending(q.name, in.ClientMessageID) {
			delete(q.recorded, in.ClientMessageID)
			continue
		}
		if q.heldBack(in) {
			q.letWait(in)
			continue
		}
		if q.recorded[in.ClientMessageID] {
			delete(q.recorded, in.ClientMessageID)
			// Recorded either way: a restored entry may never have been taken before, and the
			// ledger must know it once it runs, or a resend under its id would run again.
			if q.ledger != nil {
				q.ledger.SeenOrRecord(q.name, in.ClientMessageID)
			}
		} else if q.at == LedgerAtTake && q.ledger != nil && q.ledger.SeenOrRecord(q.name, in.ClientMessageID) {
			q.releaseInput(in)
			continue
		}
		q.head = &Taken{In: in}
		q.stopPending, q.pendingFirst = false, false
		return q.head
	}
	q.maybeEndEpisode()
	return nil
}

// Hold marks the taken entry as waiting behind a turn this driver did not start (opencode's
// waitIdle, muse's host-side queue). A first stop lets a held entry continue.
//
// redirect reports that a first stop had set stop-pending on t while it looked like the turn
// being started (muse: turn/start sent, its "queued" answer not back yet). t is queued after
// all, so the pending stop is lifted and the caller delivers it to the turn t waits behind
// instead; the stop episode opens, since t is still to run. A pending stop from a second stop or
// a discard stays: t is stopped when it starts.
func (q *TurnQueue) Hold(t *Taken, held bool) (redirect bool) {
	if t != q.head {
		return false
	}
	t.held = held
	if held && q.stopPending && q.pendingFirst {
		q.stopPending, q.pendingFirst = false, false
		q.episode = true
		return true
	}
	return false
}

// Commit is the pump's last act under the lock before it hands t to the runtime. false: a stop
// or a removal cancelled t (or t is stale), a pause came while t waited, or a drop claimed its held file (an archive racing a
// Resume) and reported it as not run; the pump must not send it.
func (q *TurnQueue) Commit(t *Taken) bool {
	if t == nil || t != q.head {
		return false
	}
	held := q.heldBack(t.In)
	if held {
		q.letWait(t.In)
	}
	if held || !q.releaseInput(t.In) {
		q.head, q.stopPending, q.pendingFirst = nil, false, false
		q.maybeEndEpisode()
		return false
	}
	t.phase = phaseCommitted
	t.In.onDisk = false
	return true
}

// CommitKeeping is Commit for a driver that still waits before it writes the input: the held file
// stays until Claim, so a restart or a pause in that wait finds the input. The opening task of a
// spawned session gets a file here for the same reason.
func (q *TurnQueue) CommitKeeping(t *Taken) bool {
	if t == nil || t != q.head {
		return false
	}
	// Before the pause is asked about: one stored since Take must find the file.
	if t.In.Origin.Kind == OriginSpawn && !t.In.onDisk {
		t.In.kept = true
		if t.In.queuedAt.IsZero() {
			t.In.queuedAt = q.now()
		}
		t.In.onDisk = putHeld(q.name, t.In)
	}
	held := q.heldBack(t.In)
	if held {
		q.letWait(t.In)
	}
	if held || t.In.onDisk && !heldExists(q.name, t.ID()) {
		q.head, q.stopPending, q.pendingFirst = nil, false, false
		q.maybeEndEpisode()
		return false
	}
	t.phase = phaseCommitted
	return true
}

// Claim takes the file of a t from CommitKeeping, as the last act before its input is written.
// judge, nil for yes, is asked once nothing is left to wait for; when it says no the file stays.
// gone: a drop reported the input as not run, and it must not be written. It is safe without the
// driver's lock.
func (q *TurnQueue) Claim(t *Taken, judge func() bool) (write, gone bool) {
	if !t.In.onDisk {
		return judge == nil || judge(), false
	}
	return claimHeldIf(q.name, t.ID(), judge)
}

// Unsend takes back a t from CommitKeeping that was never written because it is held back by now.
// It waits as one Commit refused; stopped, a stop of the member's, cancels it instead.
func (q *TurnQueue) Unsend(t *Taken, stopped bool) {
	if t != q.head || t.phase != phaseCommitted {
		return
	}
	q.head, q.stopPending, q.pendingFirst = nil, false, false
	if stopped {
		var out InterruptOutcome
		q.cancelForStop(&out, t.In, DiscardFirstStop)
	} else {
		q.letWait(t.In)
	}
	q.maybeEndEpisode()
}

// SaveUnconfirmedStart keeps a committed input in the spool until its driver can check history.
func (q *TurnQueue) SaveUnconfirmedStart(t *Taken, start *UnconfirmedStart) {
	if t != nil && t == q.head {
		t.In.onDisk = putHeldStart(q.name, t.In, start)
	}
}

// CommitDurableStart changes the queued file into a receipt candidate in one
// rename. A crash must leave either the queued input or its receipt candidate.
func (q *TurnQueue) CommitDurableStart(t *Taken, start *UnconfirmedStart) bool {
	if t == nil || t != q.head || t.phase != phaseTaken || !q.persistAll || !t.In.onDisk {
		return false
	}
	if q.heldBack(t.In) {
		q.letWait(t.In)
		t.parked = true
		q.head, q.stopPending, q.pendingFirst = nil, false, false
		q.maybeEndEpisode()
		return false
	}
	if !replaceHeldStart(q.name, t.In, start) {
		return false
	}
	t.phase = phaseCommitted
	return true
}

// RevertDurableStart makes a receipt candidate of which nothing was written a queued input
// again. t stays the head.
func (q *TurnQueue) RevertDurableStart(t *Taken) {
	if t != nil && t == q.head && t.phase == phaseCommitted && replaceHeldStart(q.name, t.In, nil) {
		t.phase = phaseTaken
	}
}

func (q *TurnQueue) RefuseDurableStart(t *Taken, start *UnconfirmedStart) {
	if t == q.head {
		replaceHeldStart(q.name, t.In, start)
	}
}

// RequeueDurableStart restores the ordinary spool state when no bytes could
// have been written. Once the write begins, only receipt or refusal can do so. cancelled also covers
// an input that a pause holds: it is out of the queue, and what is behind it goes on.
func (q *TurnQueue) RequeueDurableStart(t *Taken) (requeued, cancelled bool, err error) {
	if t == nil {
		return false, false, nil
	}
	if t != q.head {
		return false, t.cancelled || t.parked, nil
	}
	if q.stopPending {
		// No bytes were written. A pending stop must cancel the saved
		// receipt before it can become eligible for delivery again.
		out := q.cancelInput(t.In, DropStopped)
		q.Settle(t)
		return false, out.canDequeue(), out.err
	}
	if t.In.onDisk && !heldExists(q.name, t.ID()) {
		q.Settle(t)
		return false, false, nil
	}
	if t.phase == phaseCommitted && !replaceHeldStart(q.name, t.In, nil) {
		return false, false, ErrQueueStorage
	}
	return q.Requeue(t), false, nil
}

// RestoreUnconfirmedStart restores the interrupted handoff ahead of ordinary held inputs.
func (q *TurnQueue) RestoreUnconfirmedStart() *UnconfirmedStart {
	if q.head != nil {
		return nil
	}
	for _, hp := range loadHeld(q.name) {
		// The same handle may have requeued this input before a second disconnect.
		if hp.Unconfirmed != nil && !hp.cancelPending() && !q.holds(hp.ID) {
			q.head = &Taken{In: restoredInput(hp), phase: phaseCommitted}
			return hp.Unconfirmed
		}
	}
	return nil
}

// ResolveUnconfirmedStart releases the spool copy after there is proof of receipt.
func (q *TurnQueue) ResolveUnconfirmedStart(t *Taken) {
	if t != nil && t == q.head {
		q.releaseInput(t.In)
		t.In.onDisk = false
	}
}

// RetryUnconfirmedStart puts the input back after the original session proves it was absent.
func (q *TurnQueue) RetryUnconfirmedStart(t *Taken) bool {
	if t == nil || t != q.head {
		return false
	}
	if t.In.onDisk && !heldExists(q.name, t.ID()) {
		q.Settle(t)
		return false
	}
	return q.Requeue(t)
}

// DiscardUnconfirmedStart keeps the prompt available after an explicit stop abandons the retry.
// If the stop also discarded other inputs, return a single notice in queue order.
func (q *TurnQueue) DiscardUnconfirmedStart(t *Taken, discard *Discard) (*Discard, error) {
	if t == nil || t != q.head {
		return discard, nil
	}
	out := q.cancelInput(t.In, DropDeliveryUnconfirmed)
	if out.err != nil {
		return discard, out.err
	}
	q.Settle(t)
	if !out.removed {
		return discard, nil
	}
	item := itemOf(t.In, "")
	if discard == nil {
		return q.rememberDiscard(DiscardUnconfirmed, []QueueItem{item}), nil
	}
	discard.Reason = DiscardUnconfirmed
	discard.Items = append([]QueueItem{item}, discard.Items...)
	q.discards[len(q.discards)-1] = *discard
	return discard, nil
}

// Received records that the runtime holds t. It returns true when a stop is pending for t: the
// pump delivers it now, itself (decision 3's hand-over).
func (q *TurnQueue) Received(t *Taken) (deliverStop bool) {
	if t != q.head || t.phase != phaseCommitted {
		return false
	}
	t.phase, t.held = phaseReceived, false
	deliverStop, q.stopPending, q.pendingFirst = q.stopPending, false, false
	return deliverStop
}

// Settle releases t: its turn has settled, or its start failed and no turn was made. The
// episode ends here once the queue is empty.
func (q *TurnQueue) Settle(t *Taken) {
	if t != q.head {
		return
	}
	q.head, q.stopPending, q.pendingFirst = nil, false, false
	q.maybeEndEpisode()
}

// Drop settles t as lost: the runtime never had it, and nothing sends it again. A t that a stop,
// a removal or a teardown took already is left as they recorded it.
func (q *TurnQueue) Drop(t *Taken) {
	if t != q.head {
		return
	}
	q.noteDropped(t.In)
	q.Settle(t)
}

// HeadHeld reports whether the head waits behind another turn (Hold).
func (q *TurnQueue) HeadHeld() bool { return q.head != nil && q.head.held }

// Requeue puts t back at the head of the queue as cancellable: the runtime went away before it
// received t (muse's msp.ErrClosed). A t with a stop pending is not put back — the stop was
// aimed at it — and Requeue reports false; the caller settles it as cancelled.
func (q *TurnQueue) Requeue(t *Taken) bool {
	if t != q.head {
		return false
	}
	q.head = nil
	if q.stopPending {
		q.noteDropped(t.In)
		q.stopPending, q.pendingFirst = false, false
		q.maybeEndEpisode()
		return false
	}
	q.queue = append([]TurnInput{t.In}, q.queue...)
	if (q.persistAll || isHeld(t.In)) && !t.In.onDisk {
		if q.persistAll {
			q.queue[0].onDisk = putDurableInput(q.name, t.In)
		} else {
			q.queue[0].onDisk = putHeld(q.name, t.In) // Commit released it; it waits again
		}
	}
	if q.at == LedgerAtTake {
		if q.recorded == nil {
			q.recorded = map[string]bool{}
		}
		q.recorded[t.ID()] = true
	}
	return true
}

// Interrupt applies a stop to the queue (decisions 1-3). The driver then stops what it has to:
// the head per Head, or — with HeadNone — a turn it is running that did not come from this
// queue (a turn taken over after a restart).
//
// busy says whether any turn is running on the runtime right now, this driver's or another
// client's. With nothing taken and nothing busy, the first queued entry is input whose start is
// in flight — accepted, but the pump has not taken it yet — and a first stop stops it like a
// taken one (decision 1): it is removed and not kept as a discard (HeadCancelled).
func (q *TurnQueue) Interrupt(opts InterruptOpts, busy bool) InterruptOutcome {
	second := opts.DiscardQueue || q.episode
	var out InterruptOutcome
	if !second {
		out.Result.Stop = StopFirst
		h := q.head
		switch {
		case h != nil && h.phase == phaseTaken && !h.held:
			if !q.cancelForStop(&out, h.In, DiscardFirstStop) {
				return out
			}
			out.Head = q.stopHead(false)
		case h == nil && !busy && len(q.queue) > 0 && q.queue[0].ClientMessageID != q.steering:
			if !q.cancelForStop(&out, q.queue[0], DiscardFirstStop) {
				return out
			}
			q.queue = q.queue[1:]
			out.Head = HeadCancelled
		default:
			out.Head = q.stopHead(false)
		}
		q.episode = len(q.queue) > 0 || out.Head == HeadKept
		return out
	}
	out.Result.Stop = StopSecond
	reason := DiscardSecondStop
	if opts.DiscardQueue {
		out.Result.Stop, reason = StopDiscard, DiscardQueue
	}
	var items []QueueItem
	if h := q.head; h != nil && h.phase == phaseTaken {
		c := q.cancelInput(h.In, DropDiscarded)
		out.noteCancellation(c)
		if c.removed {
			items = append(items, itemOf(h.In, ""))
		}
	}
	if !out.PauseQueue {
		out.Head = q.stopHead(true)
	}
	kept := q.queue[:0]
	for _, in := range q.queue {
		if in.ClientMessageID == q.steering {
			kept = append(kept, in)
			continue
		}
		c := q.cancelInput(in, DropDiscarded)
		out.noteCancellation(c)
		if !c.canDequeue() {
			kept = append(kept, in)
		} else if c.removed {
			items = append(items, itemOf(in, ""))
		}
	}
	q.queue = kept
	q.episode = false
	out.Result.Discard = q.rememberDiscard(reason, items)
	return out
}

func (q *TurnQueue) cancelForStop(out *InterruptOutcome, in TurnInput, reason string) bool {
	c := q.cancelInput(in, DropStopped)
	out.noteCancellation(c)
	if c.removed {
		out.Result.Discard = q.rememberDiscard(reason, []QueueItem{itemOf(in, "")})
	}
	return c.canDequeue()
}

// rememberDiscard keeps the last maxDiscards notices for inputs already cancelled.
func (q *TurnQueue) rememberDiscard(reason string, items []QueueItem) *Discard {
	if len(items) == 0 {
		return nil
	}
	d := Discard{ID: mintID("dsc_"), At: q.now().Format(time.RFC3339), Reason: reason, Items: items}
	q.discards = append(q.discards, d)
	if len(q.discards) > maxDiscards {
		q.discards = q.discards[len(q.discards)-maxDiscards:]
	}
	return &d
}

// recordGone marks a discarded or removed id as seen on LedgerAtTake, where Take never got to
// record it. Without it a retry under the same ClientMessageID would run on copilot, cursor,
// kiro and lcpp and be dropped on codex, opencode and muse; now it is dropped everywhere. What
// the member puts back and sends again goes out under a new id.
func (q *TurnQueue) recordGone(id string) {
	delete(q.recorded, id)
	if q.at == LedgerAtTake && q.ledger != nil {
		q.ledger.SeenOrRecord(q.name, id)
	}
}

// stopHead applies a stop to the taken entry. A first stop spares a held entry: it is queued,
// not the turn being stopped (decision 1).
func (q *TurnQueue) stopHead(second bool) HeadAction {
	h := q.head
	switch {
	case h == nil:
		return HeadNone
	case h.held && !second:
		return HeadKept
	case h.phase == phaseTaken:
		h.cancelled = true
		q.head = nil
		return HeadCancelled
	case h.phase == phaseCommitted:
		// A second stop on top of a pending first one makes it a second stop's.
		q.pendingFirst = !second && (!q.stopPending || q.pendingFirst)
		q.stopPending = true
		return HeadStopPending
	default:
		return HeadStopNow
	}
}

// Remove takes the entry id out while it is cancellable (decision 5). It returns the entry, or
// ErrAlreadyStarted once it is committed, or ErrNotQueued. Every queued copy of id goes (a
// LedgerAtTake resend can sit in the queue twice).
func (q *TurnQueue) Remove(id string) (QueueItem, error) {
	if id != "" && id == q.steering {
		return QueueItem{}, ErrAlreadyStarted
	}
	if h := q.head; h != nil && h.ID() == id {
		if h.phase != phaseTaken {
			return QueueItem{}, ErrAlreadyStarted
		}
		c := q.cancelInput(h.In, DropRemoved)
		if !c.canDequeue() {
			return QueueItem{}, c.err
		}
		h.cancelled = true
		q.head = nil
		q.dropQueued(id)
		q.maybeEndEpisode()
		if c.err != nil {
			return QueueItem{}, c.err
		}
		if !c.removed {
			return QueueItem{}, ErrNotQueued
		}
		return itemOf(h.In, ""), nil
	}
	for _, in := range q.queue {
		if in.ClientMessageID == id {
			c := q.cancelInput(in, DropRemoved)
			if !c.canDequeue() {
				return QueueItem{}, c.err
			}
			q.dropQueued(id)
			q.maybeEndEpisode()
			if c.err != nil {
				return QueueItem{}, c.err
			}
			if !c.removed {
				return QueueItem{}, ErrNotQueued
			}
			return itemOf(in, ""), nil
		}
	}
	return QueueItem{}, ErrNotQueued
}

func (q *TurnQueue) dropQueued(id string) {
	kept := q.queue[:0]
	for _, in := range q.queue {
		if in.ClientMessageID != id {
			kept = append(kept, in)
		}
	}
	q.queue = kept
}

// DropAll is teardown (decision 8): everything unsent goes, nothing is kept for return, and
// the episode ends. A committed or received head is left for the driver's own teardown.
// Held inputs (peer, operator, scheduled) keep their files: DeliverHeld hands them to the
// session's next start (#1255, #1257).
func (q *TurnQueue) DropAll() {
	for _, in := range q.queue {
		// A steer under way may already have reached the runtime.
		if in.ClientMessageID != q.steering {
			q.noteDropped(in)
		}
	}
	q.queue = nil
	if h := q.head; h != nil && h.phase == phaseTaken {
		q.noteDropped(h.In)
		q.head = nil
	}
	q.episode = false
}

// noteDropped records in as lost without running. An input with a file waits for the next start;
// the file is looked for as well, since a write reported as failed can have left one.
func (q *TurnQueue) noteDropped(in TurnInput) {
	forgetRun(q.name, in.RunAt)
	if !in.onDisk && !heldExists(q.name, in.ClientMessageID) {
		Withdrawn.Add(q.name, in.ClientMessageID)
		NoteInputNotTaken(q.name, in, true)
	}
}

// DismissDiscard drops a kept discard once the member restored or dismissed it. false when it
// is gone already (another tab, or pushed out by newer discards).
func (q *TurnQueue) DismissDiscard(id string) bool {
	for i, d := range q.discards {
		if d.ID == id {
			q.discards = append(q.discards[:i:i], q.discards[i+1:]...)
			return true
		}
	}
	return false
}

// Discards returns the kept discards, oldest first.
func (q *TurnQueue) Discards() []Discard {
	if len(q.discards) == 0 {
		return nil
	}
	return append([]Discard(nil), q.discards...)
}

// Items is the queue as the messages payload shows it: the taken entry first while it is not
// yet a turn of its own, then the queue in order.
func (q *TurnQueue) Items() []QueueItem {
	var out []QueueItem
	if h := q.head; h != nil {
		switch {
		case h.phase == phaseTaken:
			out = append(out, itemOf(h.In, EntryQueued))
		case h.phase == phaseCommitted && h.held:
			out = append(out, itemOf(h.In, EntrySent))
		case h.phase == phaseCommitted:
			out = append(out, itemOf(h.In, EntryCommitted))
		}
	}
	for _, in := range q.queue {
		state := EntryQueued
		if in.ClientMessageID == q.steering {
			state = EntrySteering
		}
		out = append(out, itemOf(in, state))
	}
	return out
}

// Texts is Items' prompts, for the older queuedPrompts field.
func (q *TurnQueue) Texts() []string {
	var out []string
	for _, it := range q.Items() {
		out = append(out, it.Text)
	}
	return out
}

func (q *TurnQueue) maybeEndEpisode() {
	if len(q.queue) == 0 && q.head == nil {
		q.episode = false
	}
}

func itemOf(in TurnInput, st EntryState) QueueItem {
	return QueueItem{ID: in.ClientMessageID, Text: in.Prompt, Attachments: in.Attachments, Origin: in.Origin, State: st}
}

func mintID(prefix string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}
