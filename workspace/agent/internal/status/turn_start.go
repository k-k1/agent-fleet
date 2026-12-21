package status

// The latest turn start of every session (ADR 0137, addendum 2026-11-19, part B). A queue run's
// session may hand its message back (defer_queue_item); the Control Plane drops that request when
// a turn of the run's session tree started after the call, because a run that went on to work
// must not be handed back and done twice. The status record cannot answer: a stop deletes it, and
// a turn that started after the call and ended before a stop would then read as none. So the
// start is kept in a file of its own, written under the per-sid lock by the same rule the
// first-turn ledger counts starts by, and removed only when its session is gone.

import (
	"log"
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
	// What the start was saved over when the status record had no Rev to name: OverNone for no
	// record at all (a Stop deleted it) with OverGen, the removal generation then (noteRemoval);
	// OverBare for a record written before Rev existed.
	OverNone bool   `json:"overNone,omitempty"`
	OverGen  string `json:"overGen,omitempty"`
	OverBare bool   `json:"overBare,omitempty"`
}

// removalGens holds, per session, the generation of the status record's deletions: a nonce that
// status.Remove replaces before it deletes the record. A start saved over no record keeps the
// nonce, so the same nonce later means that no deletion happened in between. A store of its own,
// next to the start file and under the same directory, because Remove and the writers of the
// start file do not exclude one another when the per-sid lock times out, and a read-modify-write
// of the start file from Remove could then undo a confirmation or a completion.
var removalGens = fstore.Strings(paths.AgentStateDir, "session-turn-start", ".gen")

var turnStarts = fstore.JSON[TurnStart](paths.AgentStateDir, "session-turn-start", ".json")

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
		prev, had, prevErr := Load(sid)
		newPrompt := s.PromptID != "" && prev.PromptID != "" && s.PromptID != prev.PromptID
		if newPrompt && hasCur && cur.PromptID == s.PromptID {
			// Its start is the latest one already: the status write after it failed, and the
			// record still names the turn before. The file only rules a start out here; an older
			// id in it never stands for the current turn.
			newPrompt = false
		}
		if retriedStart(sid, cur, hasCur, prev, had, prevErr, s.PromptID) {
			// The same failed write seen from a plain idle, from no record or from a record with
			// no Rev: the record is still what this prompt's start was saved over, so no Stop or
			// reset has written or deleted it since. A hook that
			// confirms the start still confirms it: the earlier one only saved it.
			if s.startConfirmed && cur.StartKey == "" {
				confirmTurnStart(sid, cur)
			}
			return
		}
		if had && !(prev.State == "idle" && !prev.InputNotDelivered) && !newPrompt {
			// The hook can arrive after the optimistic working write for this same turn.
			if s.startConfirmed && hasCur && cur.StartKey == "" && prev.State == "working" {
				confirmTurnStart(sid, cur)
			}
			return
		}
	}
	cur.At, cur.PromptID, cur.StartKey = time.Now().Format(time.RFC3339Nano), s.PromptID, s.startKey
	cur.OverRev, cur.OverNone, cur.OverGen, cur.OverBare = "", false, "", false
	switch prev, ok, err := Load(sid); {
	case err != nil:
		// A record that cannot be read now is not "no record": nothing is ruled out later.
	case !ok:
		if gen, saved := removalGen(sid); saved {
			cur.OverNone, cur.OverGen = true, gen
		}
	case prev.Rev == "":
		cur.OverBare = true
	default:
		cur.OverRev = prev.Rev
	}
	if s.startConfirmed {
		cur.ConfirmedAt, cur.ConfirmedStartAt = cur.At, cur.At
	}
	_ = turnStarts.Write(sid, cur)
}

// retriedStart reports that a working write naming promptID repeats a start that was saved but
// whose status write failed. The start file remembers what the record was when the start was saved
// over it: its Rev (OverRev), no record (OverNone, with the removal generation then) or a record
// with no Rev (OverBare). The same record now means that nothing has written or deleted it since,
// so no Stop or reset established the idle after the start, and the same prompt cannot be starting
// again. Every write gives the record a fresh Rev, so a real idle after the start never matches,
// and every deletion changes the generation, which is what tells no record then from no record
// now. A record that cannot be read (prevErr) is neither: nothing is ruled out. A file from
// before these fields carries none of them and rules nothing out.
func retriedStart(sid string, cur TurnStart, hasCur bool, prev SessionStatus, had bool, prevErr error, promptID string) bool {
	if !hasCur || promptID == "" || cur.PromptID != promptID || prevErr != nil {
		return false
	}
	switch {
	case !had:
		gen, ok := removalGens.Read(sid)
		return cur.OverNone && cur.OverGen != "" && ok && gen == cur.OverGen
	case prev.Rev == "":
		return cur.OverBare
	default:
		return cur.OverRev != "" && cur.OverRev == prev.Rev
	}
}

// removalGen is the removal generation of sid's status record, minted when none was kept. saved is
// false when it cannot be kept: the start then rules nothing out.
func removalGen(sid string) (gen string, saved bool) {
	if gen, ok := removalGens.Read(sid); ok && gen != "" {
		return gen, true
	}
	gen = newRev()
	if removalGens.Write(sid, gen) != nil {
		return "", false
	}
	return gen, true
}

// bumpRemovalGen replaces sid's removal generation, or drops it when a new one cannot be written (a
// missing generation never equals the one a start kept). It reports whether the old one is gone.
func bumpRemovalGen(sid string) bool {
	if removalGens.Write(sid, newRev()) == nil {
		return true
	}
	return removalGens.Delete(sid) == nil
}

// afterRemovalBump is a test seam: it runs in Remove between the generation change and the
// deletion, where a stalled Remove lets another writer in once the lock wait is over.
var afterRemovalBump func()

// removeRecord deletes sid's status record, called by Remove with the per-sid lock held (or timed
// out). The generation changes before the deletion, so a deletion that goes through never leaves
// the old one behind, and again after it, so that a start saved in between (by a writer whose lock
// wait ran out) is not taken for one saved over the record that is now gone. When the old
// generation cannot be given up the record stays, as it does when its unlink fails: Remove is
// best-effort, and a record left over is the safe side of it.
func removeRecord(sid string) {
	if !bumpRemovalGen(sid) {
		log.Printf("session-status: keep %s: its removal generation could not be changed", statusFiles.Path(sid))
		return
	}
	if afterRemovalBump != nil {
		afterRemovalBump()
	}
	statusFiles.Remove(sid)
	bumpRemovalGen(sid)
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
	removalGens.Remove(sid)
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
	seen := map[string]bool{}
	for _, e := range entries {
		// The start file and the removal generation (a Remove of a session whose start was never
		// saved leaves the latter alone) go together.
		sid, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			sid, ok = strings.CutSuffix(e.Name(), ".gen")
		}
		if e.IsDir() || !ok || live[sid] || seen[sid] {
			continue
		}
		seen[sid] = true
		unlock, locked := lockSid(sid)
		if !locked {
			continue // not serialised with a status write: the next start retries
		}
		// Looked at again under the lock: a start written since the listing is young.
		// The start file's age rules when there is one; the generation of a Remove, which a
		// start file written long ago must not wait for, only when it stands alone.
		info, err := os.Stat(turnStarts.Path(sid))
		if err != nil {
			info, err = os.Stat(removalGens.Path(sid))
		}
		if err == nil && now.Sub(info.ModTime()) > minAge {
			turnStarts.Remove(sid)
			removalGens.Remove(sid)
			n++
		}
		unlock()
	}
	return n
}
