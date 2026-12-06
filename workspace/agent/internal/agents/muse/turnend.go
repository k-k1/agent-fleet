package muse

import (
	"log"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
)

// itemKindTurnEnd is the kind of the store record AF writes itself when the host reports a
// turn's terminal (`turn/completed`, or `lastTurn` on resume). It is bookkeeping, not a wire
// kind: an older host's phase-less message carries no proof it ended its turn, and the
// session's idle status is a poll of "now", not of that turn (a cancelled turn leaves no item
// and a failed status read looks idle too). The record names the turn and how it ended, so the
// answer reader can decide per turn (answer.go). The transcript never renders it.
const itemKindTurnEnd msp.ItemKind = "turnEnd"

// turnEndItem is the store record for a turn that ended with the given terminal. Its id derives
// from the turn id, so a repeated or replayed completion folds into the same record. Only
// `completed` yields a completed record: a failed, a cancelled and any terminal a later host
// adds (the enum is open) are all "not proven to have ended in an answer".
func turnEndItem(turnID string, terminal msp.TurnTerminal) msp.Item {
	st := msp.ItemStatusFailed
	switch terminal {
	case msp.TurnTerminalCompleted:
		st = msp.ItemStatusCompleted
	case msp.TurnTerminalCancelled:
		st = msp.ItemStatusCancelled
	}
	tid, at := turnID, time.Now().UTC().Format(time.RFC3339Nano)
	return msp.Item{
		ItemID: "turnEnd:" + turnID, Kind: itemKindTurnEnd, Revision: 1, Status: st,
		TurnID: &tid, RecordedAt: &at,
	}
}

// recordLastTurn writes the terminal a resume restated (`lastTurn`) when the store lacks it: a
// turn that ended while AF was not watching (the Agent died mid-turn) left no `turn/completed`
// here. Nothing is written for a turn the store already has an end for.
//
// whole says the mirror holds the host's full history. A `completed` terminal proves that the
// turn's last stored message is its answer only when nothing after it is missing, so without it
// that terminal is left unrecorded (the idle-status rule applies, as before); a cancelled or
// failed one rules a message out whatever else is missing, and is always recorded.
func (s *store) recordLastTurn(lt *msp.LastTurn, whole bool) error {
	if lt == nil || lt.TurnID == "" || (lt.Terminal == msp.TurnTerminalCompleted && !whole) {
		return nil
	}
	have, err := s.Items()
	if err != nil {
		return err
	}
	for _, it := range have {
		if it.Kind == itemKindTurnEnd && it.TurnID != nil && *it.TurnID == lt.TurnID {
			return nil
		}
	}
	return s.AppendFrom(turnEndItem(lt.TurnID, lt.Terminal), "")
}

// itemRef names one revision of a stored item.
type itemRef struct {
	id  string
	rev int64
}

// turnOfLocked is the turn an item belongs to: the one it names, else the one the handle is
// running or starting, else none.
func (h *threadHandle) turnOfLocked(it msp.Item) string {
	if t := str(it.TurnID); t != "" {
		return t
	}
	if h.turnID != "" {
		return h.turnID
	}
	return h.starting
}

// noteLostItem remembers that an item of a turn did not reach the mirror. onItem carries on
// after a failed append (the host owns the conversation of record), so the turn's stored items
// may now lack its last message or a steer; a `completed` terminal written afterwards would
// prove the wrong message was the answer.
func (h *threadHandle) noteLostItem(turn string, it msp.Item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noteLostItemLocked(turn, it)
}

func (h *threadHandle) noteLostItemLocked(turn string, it msp.Item) {
	// AF's own terminal record is not a message of the conversation: when its write fails the
	// host's replay of the completion must be able to write it again.
	if !answerRelevant(it) {
		return
	}
	if h.lostTurns == nil {
		h.lostTurns = map[string][]itemRef{}
	}
	h.lostTurns[turn] = append(h.lostTurns[turn], itemRef{id: it.ItemID, rev: it.Revision})
}

// answerRelevant is whether losing this item can change which message the answer reader takes
// (answer.go's fold reads exactly these, and mirrors its two filters). A feed or notice outside
// every turn cannot, and holding the next turn's proof for it would only drop a good answer. A
// child session's items are skipped by the fold, except the parent's own delegation record.
func answerRelevant(it msp.Item) bool {
	switch it.Kind {
	case msp.ItemKindSubagent, msp.ItemKindWorkflow, msp.ItemKindReminderChild:
		return it.ParentSubagentID == nil || *it.ParentSubagentID == ""
	}
	if isSidechain(it) {
		return false
	}
	switch it.Kind {
	case msp.ItemKindUserMessage, msp.ItemKindUserShell, msp.ItemKindAgentMessage, msp.ItemKindToolCall,
		msp.ItemKindWebSearch, itemKindTurnError:
		return true
	}
	return false
}

// completionWithheld says the turn's `completed` terminal is still withheld.
func (h *threadHandle) completionWithheld(lt *msp.LastTurn) bool {
	if lt == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.withheld, lt.TurnID)
}

// withholdCompletionLocked reports whether the record is the `completed` terminal of a turn
// that lost an item, and if so keeps it from being written: that terminal would be taken as
// proof that the turn's last stored message is its answer. Withheld, the reader judges the turn
// as it does when no terminal was recorded (the fallback rules, no worse than before terminals
// existed), until a whole backfill restores the items (settleLostTurns). A cancelled or failed
// terminal rules a message out whatever else is missing and is always recorded. An item that
// belonged to no turn is charged to the first completion after it.
func (h *threadHandle) withholdCompletionLocked(it msp.Item) bool {
	if it.Kind != itemKindTurnEnd || it.Status != msp.ItemStatusCompleted || it.TurnID == nil {
		return false
	}
	turn := *it.TurnID
	if anon := h.lostTurns[""]; len(anon) > 0 {
		h.lostTurns[turn] = append(h.lostTurns[turn], anon...)
		delete(h.lostTurns, "")
	}
	if len(h.lostTurns[turn]) == 0 {
		return false
	}
	h.withheld = append(h.withheld, turn)
	log.Printf("muse: %s: turn %s: not recording its completion, the mirror lost an item of it", h.name, turn)
	return true
}

// settleLostTurns runs once the resume's backfill wrote the host's whole history: the items
// the mirror lost are back, so the completions withheld for them are recorded now. "Back" is
// checked in the folded store, not assumed from the backfill's success: a write that failed
// halfway can leave a line the reader drops. A turn whose items are still missing stays
// withheld for the next whole backfill, as does one whose write fails. It writes to the store
// directly, the live items being held at that point.
func (h *threadHandle) settleLostTurns() {
	st := openStore(h.slotSid)
	have, _, err := st.itemsWithMeta()
	if err != nil {
		log.Printf("muse: %s: transcript turn end: %v", h.name, err)
		return
	}
	rev := make(map[string]int64, len(have))
	for _, it := range have {
		rev[it.ItemID] = it.Revision
	}
	h.mu.Lock()
	pending := h.withheld
	h.withheld = nil
	h.mu.Unlock()
	restored := func(turn string) bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, ref := range h.lostTurns[turn] {
			if r, ok := rev[ref.id]; !ok || r < ref.rev {
				return false
			}
		}
		return true
	}
	for _, turn := range pending {
		if !restored(turn) {
			h.mu.Lock()
			h.withheld = append(h.withheld, turn)
			h.mu.Unlock()
			continue
		}
		if err := st.appendRecord(record{Item: turnEndItem(turn, msp.TurnTerminalCompleted)}); err != nil {
			log.Printf("muse: %s: transcript turn end: %v", h.name, err)
			h.mu.Lock()
			h.withheld = append(h.withheld, turn)
			h.mu.Unlock()
			continue
		}
		h.mu.Lock()
		delete(h.lostTurns, turn)
		h.mu.Unlock()
	}
	// A resume has no turn in flight: what is not waiting for a completion is settled.
	h.mu.Lock()
	for turn := range h.lostTurns {
		if !slices.Contains(h.withheld, turn) {
			delete(h.lostTurns, turn)
		}
	}
	h.mu.Unlock()
}
