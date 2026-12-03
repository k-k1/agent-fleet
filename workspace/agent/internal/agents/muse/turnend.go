package muse

import (
	"log"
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

// noteLostItem remembers that an item of a turn did not reach the mirror. onItem carries on
// after a failed append (the host owns the conversation of record), so the turn's stored items
// may now lack its last message or a steer; a `completed` terminal written afterwards would
// prove the wrong message was the answer.
func (h *threadHandle) noteLostItem(it msp.Item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noteLostItemLocked(it)
}

// noteLostItemLocked is noteLostItem under h.mu. An item that names no turn is charged to the
// turn the handle is running, and when there is none to the next terminal ("").
func (h *threadHandle) noteLostItemLocked(it msp.Item) {
	turn := str(it.TurnID)
	if turn == "" {
		turn = h.turnID
	}
	if turn == "" {
		turn = h.starting
	}
	if h.lostTurns == nil {
		h.lostTurns = map[string]struct{}{}
	}
	h.lostTurns[turn] = struct{}{}
}

// recordTurnEnd writes the turn's terminal record, except a `completed` one for a turn that
// lost an item: that terminal would be taken as proof that the turn's last stored message is
// its answer. Withheld, the reader judges the turn as it does when no terminal was recorded
// (the fallback rules, no worse than before terminals existed), until a whole backfill
// restores the items (settleLostTurns). A cancelled or failed terminal rules a message out
// whatever else is missing and is always recorded.
func (h *threadHandle) recordTurnEnd(turnID string, terminal msp.TurnTerminal) {
	if terminal == msp.TurnTerminalCompleted {
		h.mu.Lock()
		_, lost := h.lostTurns[turnID]
		if _, anon := h.lostTurns[""]; anon {
			lost = true
			delete(h.lostTurns, "") // charged to this terminal
			h.lostTurns[turnID] = struct{}{}
		}
		if lost {
			h.withheld = append(h.withheld, turnID)
		}
		h.mu.Unlock()
		if lost {
			log.Printf("muse: %s: turn %s: not recording its completion, the mirror lost an item of it", h.name, turnID)
			return
		}
	}
	h.onItem(turnEndItem(turnID, terminal))
}

// settleLostTurns runs once the resume's backfill wrote the host's whole history: what the
// mirror lost is back, so the completions withheld for it are recorded now. It writes to the
// store directly (the live items are still held at that point) and keeps a completion whose
// write fails for the next whole backfill.
func (h *threadHandle) settleLostTurns() {
	h.mu.Lock()
	pending := h.withheld
	h.withheld, h.lostTurns = nil, nil
	h.mu.Unlock()
	st := openStore(h.slotSid)
	for i, turnID := range pending {
		if err := st.appendRecord(record{Item: turnEndItem(turnID, msp.TurnTerminalCompleted)}); err != nil {
			log.Printf("muse: %s: transcript turn end: %v", h.name, err)
			h.mu.Lock()
			h.withheld = append(h.withheld, pending[i:]...)
			h.mu.Unlock()
			return
		}
	}
}
