package status

// The latest turn start of every session (ADR 0137, addendum 2026-11-19, part B). A queue run's
// session may hand its message back (defer_queue_item); the Control Plane drops that request when
// a turn of the run's session tree started after the call, because a run that went on to work
// must not be handed back and done twice. The status record cannot answer: a stop deletes it, and
// a turn that started after the call and ended before a stop would then read as none. So the
// start is kept in a file of its own, written under the per-sid lock by the same rule the
// first-turn ledger counts starts by, and removed only when its session is gone.

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// TurnStart is when a session's latest turn started, by this host's clock, with what told that
// turn apart: the prompt id of the write and the input a driver marked it for.
//
// OverRev, OverAbsence and OverTS name what the status store held when the start was saved, in the
// same write; at most one is set. The status write that follows, a Stop and a deletion all change
// what they name, so whether that write went through is read off the store (retriedStart) and is
// never written back here: a second write could fail with the first, or put back an older start.
type TurnStart struct {
	At       string `json:"at"`
	PromptID string `json:"promptId,omitempty"`
	// RanFrom is set on a start recorded late, when the host's own record of the turn is earlier
	// than At. Only the hand-back check reads it: At stays no earlier than the recorded end of the
	// turn ahead, so that a read pinned to that end never takes this turn's answer for its own.
	RanFrom string `json:"ranFrom,omitempty"`
	// OverRev is the Rev of the record that was there.
	OverRev string `json:"overRev,omitempty"`
	// OverAbsence is the id of the absence when no record was there (nameAbsence).
	OverAbsence string `json:"overAbsence,omitempty"`
	// OverTS is the TS of a record written before Rev existed.
	OverTS   string `json:"overTs,omitempty"`
	StartKey string `json:"startKey,omitempty"`
	// PrevAt is the At of the start this one replaced, whose outcome may still be on its way.
	PrevAt string `json:"prevAt,omitempty"`
	// The latest confirmation and completion known when this start was saved: its own when the
	// write that saved it confirmed it, else an earlier start's. What is learnt later goes to
	// turnConfirms and turnCompletions; read both through lastConfirmed and lastCompleted. An older
	// Agent reads and writes only these, so after a rollback it lacks at most what was learnt since
	// the latest start.
	ConfirmedAt      string `json:"confirmedAt,omitempty"`
	ConfirmedStartAt string `json:"confirmedStartAt,omitempty"`
	CompletedStartAt string `json:"completedStartAt,omitempty"`
}

// turnStarts is written only by a start, never to add something to one: a writer that gave up on
// the per-sid lock may have saved a newer start since the read, and writing back what was read
// would replace it.
var turnStarts = fstore.JSON[TurnStart](paths.AgentStateDir, "session-turn-start", ".json")

// The outcome of a start, learnt after it was saved: when it was confirmed, and that its managed
// turn completed (the value is the start's At). There is one file per start (outcomeKey), so a
// writer that stalled, with or without the lock, replaces neither a start nor another start's
// outcome.
var (
	turnConfirms    = fstore.Strings(paths.AgentStateDir, "session-turn-outcome", ".confirmed")
	turnCompletions = fstore.Strings(paths.AgentStateDir, "session-turn-outcome", ".completed")
)

const outcomeSep = "@"

func outcomeKey(sid, startAt string) string { return sid + outcomeSep + startAt }

// beforeOutcome runs between the read of a start and the write of its outcome; tests stall it.
var beforeOutcome = func() {}

// lastConfirmed is the latest confirmation known to cur, and the start it is for. The outcome of
// the start before cur counts as well: it can land after cur was saved.
func lastConfirmed(sid string, cur TurnStart) (startAt, at string) {
	if at, ok := readOutcome(turnConfirms, sid, cur.At); ok {
		return cur.At, at
	}
	if cur.ConfirmedStartAt != cur.At {
		if at, ok := readOutcome(turnConfirms, sid, cur.PrevAt); ok {
			return cur.PrevAt, at
		}
	}
	return cur.ConfirmedStartAt, cur.ConfirmedAt
}

// lastCompleted is the latest start known to cur whose managed turn completed.
func lastCompleted(sid string, cur TurnStart) string {
	if _, ok := readOutcome(turnCompletions, sid, cur.At); ok {
		return cur.At
	}
	if _, ok := readOutcome(turnCompletions, sid, cur.PrevAt); ok {
		return cur.PrevAt
	}
	return cur.CompletedStartAt
}

func readOutcome(store fstore.Store[string], sid, startAt string) (string, bool) {
	if startAt == "" {
		return "", false
	}
	return store.Read(outcomeKey(sid, startAt))
}

// noteTurnStart is called by persistLocked, with the per-sid lock held and before the new record
// replaces the old one. A working write is a start when a driver marked it as one, when no record
// was there (a stop deleted it), when the record was a plain idle, or when it carries another
// prompt id than the record (the end of the turn before was never written). A heartbeat and the
// answer to a question or a permission are the same turn, and so is a driver's second mark of the
// same input (at send, and again on the CLI's own start): moving the time then would drop a
// hand-back made in between. A start whose status write failed is not counted again by the retry,
// from a plain idle, from no record or from a record with no Rev as well as from a turn before
// (retriedStart).
func noteTurnStart(sid string, s SessionStatus) {
	if s.managedCompleted {
		cur, ok := turnStarts.Read(sid)
		if !ok || cur.At == "" || lastCompleted(sid, cur) == cur.At {
			return
		}
		if confirmed, _ := lastConfirmed(sid, cur); confirmed == cur.At {
			beforeOutcome()
			_ = turnCompletions.Write(outcomeKey(sid, cur.At), cur.At)
		}
		return
	}
	if s.State != "working" {
		return
	}
	cur, hasCur := turnStarts.Read(sid)
	if s.turnStart && s.startKey != "" && hasCur && s.startKey == cur.StartKey {
		if s.startConfirmed {
			confirmTurnStart(sid, cur)
		}
		return
	}
	prev, had, err := Load(sid)
	if !s.turnStart {
		newPrompt := s.PromptID != "" && prev.PromptID != "" && s.PromptID != prev.PromptID
		if newPrompt && hasCur && cur.PromptID == s.PromptID {
			// Its start is the latest one already: the status write after it failed, and the
			// record still names the turn before. The file only rules a start out here; an older
			// id in it never stands for the current turn.
			newPrompt = false
		}
		if hasCur && err == nil && retriedStart(sid, cur, prev, had, s.PromptID) {
			// The same failed write seen from a plain idle, from no record or from a record with
			// no Rev: the store is as the start found it, so no Stop or reset has come since. A
			// hook that confirms the start still confirms it: the earlier one only saved it.
			if s.startConfirmed && cur.StartKey == "" {
				confirmTurnStart(sid, cur)
			}
			return
		}
		// A poll that may only record an end leaves the record working (RecordTurnEndSeen). Once that
		// turn is known to be over, the next prompt is a turn of its own. Only a prompt: an Enter on an
		// empty composer writes working too and starts nothing.
		over := s.input && had && prev.State == "working" && observedTurnEnd(sid, prev.Rev).Exact
		if had && !(prev.State == "idle" && !prev.InputNotDelivered) && !newPrompt && !over {
			// The hook can arrive after the optimistic working write for this same turn.
			if s.startConfirmed && hasCur && cur.StartKey == "" && prev.State == "working" {
				confirmTurnStart(sid, cur)
			}
			return
		}
	}
	settled := cur.PrevAt
	cur.ConfirmedStartAt, cur.ConfirmedAt = lastConfirmed(sid, cur)
	cur.CompletedStartAt = lastCompleted(sid, cur)
	cur.PrevAt = cur.At
	at := s.startAt
	if at.IsZero() {
		at = time.Now()
	}
	cur.At, cur.PromptID, cur.StartKey = at.Format(time.RFC3339Nano), s.PromptID, s.startKey
	cur.RanFrom = ""
	if !s.startRanFrom.IsZero() && s.startRanFrom.Before(at) {
		cur.RanFrom = s.startRanFrom.Format(time.RFC3339Nano)
	}
	cur.OverRev, cur.OverAbsence, cur.OverTS = "", "", ""
	switch {
	case err != nil:
		// Unreadable is not absent: naming nothing rules nothing out.
	case !had:
		if s.PromptID != "" { // without a prompt id there is no retry to recognise
			cur.OverAbsence = nameAbsence(sid)
		}
	case prev.Rev != "":
		cur.OverRev = prev.Rev
	default:
		cur.OverTS = prev.TS
	}
	if s.startConfirmed {
		cur.ConfirmedAt, cur.ConfirmedStartAt = cur.At, cur.At
		inputStarted(cur.StartKey)
	}
	if turnStarts.Write(sid, cur) == nil && settled != "" {
		// Nothing reads the outcome of the start before the one just replaced any more.
		turnConfirms.Remove(outcomeKey(sid, settled))
		turnCompletions.Remove(outcomeKey(sid, settled))
	}
}

// NoteTypedTurnStart records the start of a turn a person typed into the terminal at at, once the
// CLI's own records show its input. It writes the start alone: the status record keeps what the
// kind's own source says, as nothing would end a "working" written here. A start recorded at or
// after at is that turn's or a later one's, and stays. false means nothing could be told or written.
func NoteTypedTurnStart(sid string, at time.Time) bool {
	unlock, locked := lockSid(sid)
	defer unlock()
	if !locked {
		return false
	}
	recorded := func() bool {
		cur, ok := turnStarts.Read(sid)
		if !ok {
			return false
		}
		start, err := time.Parse(time.RFC3339Nano, cur.At)
		return err == nil && !start.Before(at)
	}
	if !recorded() {
		noteTurnStart(sid, SessionStatus{State: "working", turnStart: true, startAt: at})
	}
	return recorded()
}

// retriedStart reports that a working write naming promptID repeats the start cur, whose status
// write failed: the store still holds exactly what that start was saved over. Any write gives the
// record a fresh Rev, and Remove (a stop, a heal) ends the absence it was saved over even when it
// finds no record to delete, so a start after either is a start again. In doubt it answers false:
// a start counted twice only drops a hand-back, one not counted has the work done twice. A start
// file that names nothing (an older Agent's, or an unreadable store) therefore rules nothing out.
func retriedStart(sid string, cur TurnStart, prev SessionStatus, had bool, promptID string) bool {
	if promptID == "" || cur.PromptID != promptID {
		return false
	}
	switch {
	case !had:
		return cur.OverAbsence != "" && cur.OverAbsence == absenceID(sid)
	case prev.Rev != "":
		return cur.OverRev == prev.Rev
	default:
		return cur.OverTS != "" && cur.OverTS == prev.TS
	}
}

// ConfirmTurnStart promotes the driver's latest starting record when the runtime accepts that input.
// A late response must match the input key, and cannot confirm a later turn.
func ConfirmTurnStart(sid, key string) {
	if key == "" {
		return
	}
	unlock, locked := lockSid(sid)
	defer unlock()
	if !locked {
		return
	}
	if cur, ok := turnStarts.Read(sid); ok && cur.StartKey == key {
		confirmTurnStart(sid, cur)
	}
}

// OnInputStarted is told the ClientMessageID of an input whose turn a runtime confirmed, which an
// accepted input is not yet: a queue can drop it and a runtime can refuse it. It can be told twice.
// Set once at boot. It runs under the sid's lock, so it must not block or read the status.
var OnInputStarted func(key string)

func inputStarted(key string) {
	if f := OnInputStarted; f != nil && key != "" {
		f(key)
	}
}

func confirmTurnStart(sid string, cur TurnStart) {
	inputStarted(cur.StartKey)
	if confirmed, _ := lastConfirmed(sid, cur); cur.At == "" || confirmed == cur.At {
		return
	}
	beforeOutcome()
	_ = turnConfirms.Write(outcomeKey(sid, cur.At), time.Now().Format(time.RFC3339Nano))
}

// LastConfirmedTurnStart is when the CLI or driver confirmed a new turn, including after a stop.
func LastConfirmedTurnStart(sid string) string {
	t, _ := turnStarts.Read(sid)
	_, at := lastConfirmed(sid, t)
	return at
}

// LastCompletedTurnStart is the start of the latest managed turn that completed successfully.
func LastCompletedTurnStart(sid string) string {
	t, _ := turnStarts.Read(sid)
	return lastCompleted(sid, t)
}

// RemoveTurnStart forgets sid's turn start and every outcome; deleting the session does. An outcome
// that lands after it names a start that is gone, so nothing reads it, and the sweep removes it.
func RemoveTurnStart(sid string) {
	unlock, _ := lockSid(sid)
	defer unlock()
	turnStarts.Remove(sid)
	entries, _ := os.ReadDir(turnConfirms.Dir())
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), sid+outcomeSep) {
			_ = os.Remove(filepath.Join(turnConfirms.Dir(), e.Name()))
		}
	}
}

// LastTurnStart is when sid's latest turn started (RFC 3339), "" when none was seen.
func LastTurnStart(sid string) string {
	t, ok := turnStarts.Read(sid)
	if !ok {
		return ""
	}
	return t.At
}

// LastTurnStartTimes is LastTurnStart with the start's RanFrom, both from one read.
func LastTurnStartTimes(sid string) (at, ranFrom string) {
	t, ok := turnStarts.Read(sid)
	if !ok {
		return "", ""
	}
	return t.At, t.RanFrom
}

// SweepOrphanTurnStarts removes the turn starts no session claims any more: a sid not in live (the
// sids of every session meta on disk) whose file is older than minAge, the bound that keeps a
// create in flight safe (see SweepOrphanFirstTurns). It returns how many it removed. The outcomes
// go by the same rule, each on its own: an older Agent's removal of a start leaves them behind.
func SweepOrphanTurnStarts(live map[string]bool, minAge time.Duration, now time.Time) int {
	sweepOrphanOutcomes(live, minAge, now)
	entries, err := os.ReadDir(turnStarts.Dir())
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
			continue // not serialised with a status write: the next start retries
		}
		// Looked at again under the lock: a start written since the listing is young.
		if info, err := os.Stat(turnStarts.Path(sid)); err == nil && now.Sub(info.ModTime()) > minAge {
			turnStarts.Remove(sid)
			n++
		}
		unlock()
	}
	return n
}

func sweepOrphanOutcomes(live map[string]bool, minAge time.Duration, now time.Time) {
	entries, err := os.ReadDir(turnConfirms.Dir())
	if err != nil {
		return
	}
	for _, e := range entries {
		sid, _, ok := strings.Cut(e.Name(), outcomeSep)
		if e.IsDir() || !ok || live[sid] {
			continue
		}
		// No lock: an outcome is written once for its start, so one this old is not being written.
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > minAge {
			_ = os.Remove(filepath.Join(turnConfirms.Dir(), e.Name()))
		}
	}
}
