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
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// TurnStart is when a session's latest turn started, by this host's clock, with what told that
// turn apart: the prompt id of the write and the input a driver marked it for.
type TurnStart struct {
	At               string `json:"at"`
	PromptID         string `json:"promptId,omitempty"`
	OverRev          string `json:"overRev,omitempty"`
	StartKey         string `json:"startKey,omitempty"`
	ConfirmedAt      string `json:"confirmedAt,omitempty"`
	ConfirmedStartAt string `json:"confirmedStartAt,omitempty"`
	CompletedStartAt string `json:"completedStartAt,omitempty"`
	// Unwritten is set when the status write that followed the saving of this start failed
	// (startUnwritten), and cleared by the next status write that succeeds (startWritten). It is
	// what a retry looks like when the record has no Rev to compare: a start saved over no
	// record, or over a record written before Rev existed. A start whose write went through
	// never has it, so the common path writes the file once, as before.
	Unwritten bool `json:"unwritten,omitempty"`
	// OverAbsent is set when the start was saved with no status record there. With OverRev it
	// says what the record was: absent, present with that Rev, or (neither) present with none.
	OverAbsent bool `json:"overAbsent,omitempty"`
}

var turnStarts = fstore.JSON[TurnStart](paths.AgentStateDir, "session-turn-start", ".json")

// noteTurnStart is called by persistLocked, with the per-sid lock held and before the new record
// replaces the old one. A working write is a start when a driver marked it as one, when no record
// was there (a stop deleted it), when the record was a plain idle, or when it carries another
// prompt id than the record (the end of the turn before was never written). A heartbeat and the
// answer to a question or a permission are the same turn, and so is a driver's second mark of the
// same input (at send, and again on the CLI's own start): moving the time then would drop a
// hand-back made in between. A start whose status write failed is not counted again by the retry,
// from a plain idle, from no record or from a record with no Rev as well as from a turn before
// (retriedStart). It returns the time of the start it saved, "" when it saved none.
func noteTurnStart(sid string, s SessionStatus) string {
	if s.managedCompleted {
		cur, ok := turnStarts.Read(sid)
		if ok && cur.At != "" && cur.ConfirmedStartAt == cur.At && cur.CompletedStartAt != cur.At {
			cur.CompletedStartAt = cur.At
			_ = turnStarts.Write(sid, cur)
		}
		return ""
	}
	if s.State != "working" {
		return ""
	}
	cur, hasCur := turnStarts.Read(sid)
	if s.turnStart && s.startKey != "" && hasCur && s.startKey == cur.StartKey {
		if s.startConfirmed {
			confirmTurnStart(sid, cur)
		}
		return ""
	}
	if !s.turnStart {
		prev, had := Read(sid)
		newPrompt := s.PromptID != "" && prev.PromptID != "" && s.PromptID != prev.PromptID
		if newPrompt && hasCur && cur.PromptID == s.PromptID {
			// Its start is the latest one already: the status write after it failed, and the
			// record still names the turn before. The file only rules a start out here; an older
			// id in it never stands for the current turn.
			newPrompt = false
		}
		if retriedStart(cur, hasCur, prev, had, s.PromptID) {
			// The same failed write seen from a plain idle, from no record or from a record with
			// no Rev: no status write has succeeded since the start was saved, so no Stop or reset
			// has written the record since. A hook that
			// confirms the start still confirms it: the earlier one only saved it.
			if s.startConfirmed && cur.StartKey == "" {
				confirmTurnStart(sid, cur)
			}
			return ""
		}
		if had && !(prev.State == "idle" && !prev.InputNotDelivered) && !newPrompt {
			// The hook can arrive after the optimistic working write for this same turn.
			if s.startConfirmed && hasCur && cur.StartKey == "" && prev.State == "working" {
				confirmTurnStart(sid, cur)
			}
			return ""
		}
	}
	cur.At, cur.PromptID, cur.StartKey = time.Now().Format(time.RFC3339Nano), s.PromptID, s.startKey
	cur.OverRev, cur.Unwritten, cur.OverAbsent = "", false, false
	if prev, ok := Read(sid); ok {
		cur.OverRev = prev.Rev
	} else {
		cur.OverAbsent = true
	}
	if s.startConfirmed {
		cur.ConfirmedAt, cur.ConfirmedStartAt = cur.At, cur.At
	}
	_ = turnStarts.Write(sid, cur)
	return cur.At
}

// retriedStart reports that a working write naming promptID repeats a start that was saved but
// whose status write failed. A start saved over a record with a Rev (OverRev) is a retry while
// the record still carries that Rev: any write gives the record a fresh Rev, and a deletion
// leaves none, so a real idle after the start, a Stop's included, never matches. A start saved
// over no record, or over one with no Rev, has no Rev to compare: it is a retry when its status
// write failed (Unwritten) and the record is still what it was, absent or present, since a
// status write that went through clears Unwritten and a Stop that deleted the record changes
// what is there. It does not see a Stop that found nothing to delete after a failed start; the
// prompt id would have to come again as well. A start file from before OverAbsent and Unwritten
// carries neither and rules nothing out over such a record.
func retriedStart(cur TurnStart, hasCur bool, prev SessionStatus, had bool, promptID string) bool {
	if !hasCur || promptID == "" || cur.PromptID != promptID {
		return false
	}
	if cur.OverRev != "" {
		return cur.OverRev == prev.Rev
	}
	return cur.Unwritten && cur.OverAbsent == !had
}

// startUnwritten is called by persistLocked when the status write that followed noteTurnStart's
// saving of the start made at failed, under the same lock: a retry of that prompt is not a new
// start. It marks that start only, never a later one.
func startUnwritten(sid, at string) {
	if cur, ok := turnStarts.Read(sid); ok && cur.At == at && !cur.Unwritten {
		cur.Unwritten = true
		_ = turnStarts.Write(sid, cur)
	}
}

// startWritten is called by persistLocked after a status write succeeded: any write, a retry's or
// a Stop's, settles a start that was left unwritten. Nothing is written when none was.
func startWritten(sid string) {
	if cur, ok := turnStarts.Read(sid); ok && cur.Unwritten {
		cur.Unwritten = false
		_ = turnStarts.Write(sid, cur)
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

func confirmTurnStart(sid string, cur TurnStart) {
	if cur.ConfirmedStartAt != cur.At {
		cur.ConfirmedAt, cur.ConfirmedStartAt = time.Now().Format(time.RFC3339Nano), cur.At
		_ = turnStarts.Write(sid, cur)
	}
}

// LastConfirmedTurnStart is when the CLI or driver confirmed a new turn, including after a stop.
func LastConfirmedTurnStart(sid string) string {
	t, _ := turnStarts.Read(sid)
	return t.ConfirmedAt
}

// LastCompletedTurnStart is the start of the latest managed turn that completed successfully.
func LastCompletedTurnStart(sid string) string {
	t, _ := turnStarts.Read(sid)
	return t.CompletedStartAt
}

// RemoveTurnStart forgets sid's turn start; deleting the session does.
func RemoveTurnStart(sid string) {
	unlock, _ := lockSid(sid)
	defer unlock()
	turnStarts.Remove(sid)
}

// LastTurnStart is when sid's latest turn started (RFC 3339), "" when none was seen.
func LastTurnStart(sid string) string {
	t, ok := turnStarts.Read(sid)
	if !ok {
		return ""
	}
	return t.At
}

// SweepOrphanTurnStarts removes the turn starts no session claims any more: a sid not in live (the
// sids of every session meta on disk) whose file is older than minAge, the bound that keeps a
// create in flight safe (see SweepOrphanFirstTurns). It returns how many it removed.
func SweepOrphanTurnStarts(live map[string]bool, minAge time.Duration, now time.Time) int {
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
