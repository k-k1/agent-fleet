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
	StartKey         string `json:"startKey,omitempty"`
	ConfirmedAt      string `json:"confirmedAt,omitempty"`
	ConfirmedStartAt string `json:"confirmedStartAt,omitempty"`
	CompletedStartAt string `json:"completedStartAt,omitempty"`
}

var turnStarts = fstore.JSON[TurnStart](paths.AgentStateDir, "session-turn-start", ".json")

// noteTurnStart is called by persistLocked, with the per-sid lock held and before the new record
// replaces the old one. A working write is a start when a driver marked it as one, when no record
// was there (a stop deleted it), when the record was a plain idle, or when it carries another
// prompt id than the turn now open (the end of the turn before was never written). A heartbeat and
// the answer to a question or a permission are the same turn, and so is a driver's second mark of
// the same input (at send, and again on the CLI's own start): moving the time then would drop a
// hand-back made in between.
//
// The open turn's prompt id is the record's, else the one this start was given or later learnt:
// a sender's optimistic working carries none and replaces the hook's, and a prompt id compared
// with nothing would let the next prompt, after an Esc that fired no Stop, read as the same turn.
func noteTurnStart(sid string, s SessionStatus) {
	if s.managedCompleted {
		cur, ok := turnStarts.Read(sid)
		if ok && cur.At != "" && cur.ConfirmedStartAt == cur.At && cur.CompletedStartAt != cur.At {
			cur.CompletedStartAt = cur.At
			_ = turnStarts.Write(sid, cur)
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
	if !s.turnStart {
		prev, had := Read(sid)
		open := prev.PromptID
		if open == "" && hasCur {
			open = cur.PromptID
		}
		newPrompt := s.PromptID != "" && open != "" && s.PromptID != open
		if had && !(prev.State == "idle" && !prev.InputNotDelivered) && !newPrompt {
			// The hook can arrive after the optimistic working write for this same turn.
			if s.startConfirmed && hasCur && cur.StartKey == "" && prev.State == "working" {
				confirmTurnStart(sid, cur)
				cur, _ = turnStarts.Read(sid)
			}
			if hasCur && cur.PromptID == "" && s.PromptID != "" && prev.State == "working" {
				cur.PromptID = s.PromptID
				_ = turnStarts.Write(sid, cur)
			}
			return
		}
	}
	cur.At, cur.PromptID, cur.StartKey = time.Now().Format(time.RFC3339Nano), s.PromptID, s.startKey
	if s.startConfirmed {
		cur.ConfirmedAt, cur.ConfirmedStartAt = cur.At, cur.At
	}
	_ = turnStarts.Write(sid, cur)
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
