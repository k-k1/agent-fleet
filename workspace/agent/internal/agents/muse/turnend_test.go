package muse

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp/msptest"
)

// inTurn is the item with the host turn it belongs to.
func inTurn(it msp.Item, turn string) msp.Item {
	it.TurnID = &turn
	return it
}

func ended(turn string, terminal msp.TurnTerminal) msp.Item { return turnEndItem(turn, terminal) }

// A phase-less message is judged by its own turn's recorded terminal, not by the session's
// status now.
func TestLastAnswerOfUsesTheTurnsOwnTerminal(t *testing.T) {
	const (
		t0 = "2026-11-30T09:00:00Z"
		t1 = "2026-11-30T10:00:00Z"
		t2 = "2026-11-30T10:05:00Z"
	)
	prev := []msp.Item{
		inTurn(userMsg("u0"), "t0"), inTurn(agentMsg("a0", "previous answer", "", t0), "t0"), ended("t0", msp.TurnTerminalCompleted),
	}
	with := func(rest ...msp.Item) []msp.Item { return append(append([]msp.Item(nil), prev...), rest...) }

	tests := []struct {
		name     string
		items    []msp.Item
		inFlight bool
		say, at  string
	}{
		{
			name:  "cancel-only terminal after a phase-less message keeps the previous answer",
			items: with(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("p1", "looking into it", "", t1), "t1"), ended("t1", msp.TurnTerminalCancelled)),
			say:   "previous answer", at: t0,
		},
		{
			name:  "a failed terminal after a phase-less message keeps the previous answer",
			items: with(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("p1", "looking into it", "", t1), "t1"), ended("t1", msp.TurnTerminalFailed)),
			say:   "previous answer", at: t0,
		},
		{
			name:  "an unknown terminal is not proof of an answer",
			items: with(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("p1", "looking into it", "", t1), "t1"), ended("t1", "interrupted")),
			say:   "previous answer", at: t0,
		},
		{
			name:  "the same message with no terminal on record falls back to the idle status",
			items: with(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("p1", "looking into it", "", t1), "t1")),
			say:   "looking into it", at: t1,
		},
		{
			name:  "a completed terminal proves the answer",
			items: with(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "all done", "", t1), "t1"), ended("t1", msp.TurnTerminalCompleted)),
			say:   "all done", at: t1,
		},
		{
			// The next turn started on the resumed session before its user message reached the
			// store: the answer already shown stays, instead of falling back to the one before.
			name:     "an answered legacy turn is kept while the next turn starts",
			items:    with(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "all done", "", t1), "t1"), ended("t1", msp.TurnTerminalCompleted)),
			inFlight: true, say: "all done", at: t1,
		},
		{
			name: "and stays while the next turn's own progress arrives",
			items: with(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "all done", "", t1), "t1"), ended("t1", msp.TurnTerminalCompleted),
				inTurn(agentMsg("p2", "starting on it", "", t2), "t2")),
			inFlight: true, say: "all done", at: t1,
		},
		{
			name: "a completed terminal does not rescue a message followed by a tool call",
			items: with(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "checking", "", t1), "t1"),
				inTurn(answerToolItem("tool1"), "t1"), ended("t1", msp.TurnTerminalCompleted)),
			say: "previous answer", at: t0,
		},
		{
			name: "the later completed message of the turn wins",
			items: with(inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "checking", "", t1), "t1"),
				inTurn(agentMsg("a2", "all done", "", t2), "t2"), ended("t1", msp.TurnTerminalCompleted), ended("t2", msp.TurnTerminalCompleted)),
			say: "all done", at: t2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := lastAnswerOf(tc.items, nil, tc.inFlight)
			if got.Say != tc.say || got.At != tc.at {
				t.Errorf("answer = %q at %q, want %q at %q", got.Say, got.At, tc.say, tc.at)
			}
		})
	}
}

// The record is bookkeeping: it never reaches the mirror, and it is not a turn of its own for a
// fork's boundary.
func TestTurnEndRecordIsInvisible(t *testing.T) {
	s := newStore(t)
	for _, it := range []msp.Item{
		inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "hi", "", ""), "t1"), ended("t1", msp.TurnTerminalCompleted),
		ended("t2", msp.TurnTerminalCancelled), // a turn cancelled before it wrote an item
	} {
		if err := s.Append(it); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.Items()
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range turnsFromItems(items) {
		for _, p := range tr.Parts {
			if p.Kind != "text" {
				t.Errorf("turn %q rendered a %q part: the record must not show", tr.Role, p.Kind)
			}
		}
	}
	if got := turnOrder(items); len(got) != 1 || got[0] != "t1" {
		t.Errorf("turnOrder = %v, want [t1]", got)
	}
}

// finishTurn records how the turn ended, for every terminal and even for a completion of a turn
// the handle no longer tracks; a replay folds into the one record.
func TestFinishTurnRecordsTheTerminal(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal msp.TurnTerminal
		want     msp.ItemStatus
	}{
		{"completed", msp.TurnTerminalCompleted, msp.ItemStatusCompleted},
		{"cancelled", msp.TurnTerminalCancelled, msp.ItemStatusCancelled},
		{"failed", msp.TurnTerminalFailed, msp.ItemStatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			h := &threadHandle{running: true, turnID: "t-new"}
			newTestHandle(t, h)
			registerHandle(t, h.name, h)
			h.finishTurn(msp.TurnCompletedParams{TurnID: "t-old", Terminal: tc.terminal})
			h.finishTurn(msp.TurnCompletedParams{TurnID: "t-old", Terminal: tc.terminal}) // replay
			items, err := openStore(h.slotSid).Items()
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 1 || items[0].Kind != itemKindTurnEnd || items[0].ItemID != "turnEnd:t-old" || items[0].Status != tc.want {
				t.Fatalf("items = %+v, want one turnEnd:t-old with status %q", items, tc.want)
			}
		})
	}
}

// A turn that ended while AF was not watching is restated by session/resume as lastTurn, and
// that is recorded once.
func TestResumeRecordsTheLastTurnsTerminal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{slotSid: "00000000-0000-5000-8000-0000000000d1"}
	host := newTestHandle(t, h)
	registerHandle(t, h.name, h)
	writeSession(h.slotSid, museSession{ID: "01a0c1d6-0000-7000-8000-0000000000d2", Path: "/tmp/old.jsonl"})
	sess := map[string]any{"sessionId": "01a0c1d6-0000-7000-8000-0000000000d2", "path": "/tmp/s.jsonl", "status": "idle", "createdAt": "", "updatedAt": "", "turnCount": 1}
	host.Handle(msp.MethodSessionResume, func(msptest.Message) (any, *msp.Error) {
		return map[string]any{"session": sess, "history": map[string]any{"mode": "inline", "items": []any{}},
			"pendingRequests": []any{}, "viewCursor": "c1", "lastTurn": map[string]any{"turnId": "t-9", "terminal": "cancelled"}}, nil
	})
	for range 2 { // a second resume adds nothing
		if err := h.openSession(h.cl, agents.ThreadSettings{Model: "muse-spark-1.3"}); err != nil {
			t.Fatalf("openSession: %v", err)
		}
	}
	items, err := openStore(h.slotSid).Items()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ItemID != "turnEnd:t-9" || items[0].Status != msp.ItemStatusCancelled {
		t.Fatalf("items = %+v, want one cancelled turnEnd:t-9", items)
	}
}
