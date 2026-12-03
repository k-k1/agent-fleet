package muse

import (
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
