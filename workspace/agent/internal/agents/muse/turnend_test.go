package muse

import (
	"os"
	"strings"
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

// A turn that ended while AF was not watching is restated by session/resume as lastTurn. It is
// recorded once: a second resume appends nothing, and the record is written even when the
// host's history could not be read.
func TestResumeRecordsTheLastTurnsTerminal(t *testing.T) {
	for _, tc := range []struct {
		name       string
		terminal   string
		historyOK  bool
		anchored   bool           // the host's history starts at a compaction anchor
		readInline bool           // resume serves none, then session/read serves the whole history
		wantStatus msp.ItemStatus // "" = nothing recorded
	}{
		{"cancelled, history read", "cancelled", true, false, false, msp.ItemStatusCancelled},
		{"cancelled, history unreadable", "cancelled", false, false, false, msp.ItemStatusCancelled},
		{"failed, history unreadable", "failed", false, false, false, msp.ItemStatusFailed},
		{"completed, history read", "completed", true, false, false, msp.ItemStatusCompleted},
		// Whatever the host did after the stored message is unknown, so `completed` is no proof.
		{"completed, history unreadable", "completed", false, false, false, ""},
		// An anchored snapshot omits what came before its anchor, which may be the turn's tail.
		{"completed, anchored snapshot", "completed", true, true, false, ""},
		// session/read completes a resume that served no items; its inline history is whole.
		{"completed, none then inline read", "completed", false, false, true, msp.ItemStatusCompleted},
		{"cancelled, anchored snapshot", "cancelled", true, true, false, msp.ItemStatusCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			h := &threadHandle{slotSid: "00000000-0000-5000-8000-0000000000d1"}
			host := newTestHandle(t, h)
			registerHandle(t, h.name, h)
			writeSession(h.slotSid, museSession{ID: "01a0c1d6-0000-7000-8000-0000000000d2", Path: "/tmp/old.jsonl"})
			sess := map[string]any{"sessionId": "01a0c1d6-0000-7000-8000-0000000000d2", "path": "/tmp/s.jsonl", "status": "idle", "createdAt": "", "updatedAt": "", "turnCount": 1}
			hist := map[string]any{"mode": "inline", "items": []any{}}
			if tc.anchored {
				hist = map[string]any{"mode": "anchoredSnapshot", "snapshot": map[string]any{
					"schemaVersion": 1, "viewCursor": "c1", "state": map[string]any{"items": []any{}}}}
			}
			if !tc.historyOK {
				hist = map[string]any{"mode": "none"}
				host.Handle(msp.MethodSessionRead, func(msptest.Message) (any, *msp.Error) {
					if tc.readInline {
						return map[string]any{"history": map[string]any{"mode": "inline", "items": []any{}},
							"session": sess, "pendingRequests": []any{}, "viewCursor": "c2"}, nil
					}
					return nil, &msp.Error{Code: -32603, Message: "read failed"}
				})
			}
			host.Handle(msp.MethodSessionResume, func(msptest.Message) (any, *msp.Error) {
				return map[string]any{"session": sess, "history": hist, "pendingRequests": []any{}, "viewCursor": "c1",
					"lastTurn": map[string]any{"turnId": "t-9", "terminal": tc.terminal}}, nil
			})
			lines := func() int {
				b, err := os.ReadFile(openStore(h.slotSid).Path())
				if err != nil {
					return 0
				}
				return strings.Count(string(b), "\n")
			}
			resume := func() {
				if err := h.openSession(h.cl, agents.ThreadSettings{Model: "muse-spark-1.3"}); err != nil {
					t.Fatalf("openSession: %v", err)
				}
			}
			resume()
			first := lines()
			resume()
			if got := lines(); got != first {
				t.Errorf("a second resume wrote %d more line(s) to the store", got-first)
			}
			items, err := openStore(h.slotSid).Items()
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantStatus == "" {
				if len(items) != 0 {
					t.Fatalf("items = %+v, want nothing recorded", items)
				}
				return
			}
			if len(items) != 1 || items[0].ItemID != "turnEnd:t-9" || items[0].Status != tc.wantStatus || first != 1 {
				t.Fatalf("items = %+v (lines %d), want one %s turnEnd:t-9 line", items, first, tc.wantStatus)
			}
		})
	}
}

// A turnEnd that reaches the store late, behind the next turn's items, says nothing about where
// the conversation is: a fork keeps the turn's own record and none of the next turn's, and an
// error is placed in its own turn rather than after the record.
func TestLateTurnEndStaysWithItsTurn(t *testing.T) {
	s := newStore(t)
	late := []msp.Item{
		inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "first", "", ""), "t1"),
		inTurn(userMsg("u2"), "t2"), inTurn(agentMsg("a2", "second", "", ""), "t2"),
		ended("t1", msp.TurnTerminalFailed), // t1's terminal, after t2 began
		turnErrorItem(msp.TurnCompletedParams{TurnID: "t1", Error: &msp.TurnError{Kind: "modelError", Message: "boom"}}),
		ended("t2", msp.TurnTerminalCompleted),
	}
	for _, it := range late {
		if err := s.Append(it); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.Items()
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ItemID
	}
	// The error follows t1's last ordinary item, ahead of t2.
	if i, j := indexOf(ids, "turnError:t1"), indexOf(ids, "u2"); i < 0 || j < 0 || i > j {
		t.Errorf("order = %v, want turnError:t1 before u2", ids)
	}

	// The card: t2 completed, and t1's late failure does not take its answer back.
	if got := lastAnswerOf(items, nil, false).Say; got != "second" {
		t.Errorf("card answer = %q, want second", got)
	}

	fork := "sid-" + t.Name() + "-fork"
	if err := s.ForkAt(fork, "t1"); err != nil {
		t.Fatal(err)
	}
	got, err := openStore(fork).Items()
	if err != nil {
		t.Fatal(err)
	}
	gotIDs := make([]string, len(got))
	for i, it := range got {
		gotIDs[i] = it.ItemID
	}
	for _, id := range []string{"u1", "a1", "turnEnd:t1", "turnError:t1"} {
		if indexOf(gotIDs, id) < 0 {
			t.Errorf("fork at t1 lost %s: %v", id, gotIDs)
		}
	}
	for _, id := range []string{"u2", "a2", "turnEnd:t2"} {
		if indexOf(gotIDs, id) >= 0 {
			t.Errorf("fork at t1 kept %s of the next turn: %v", id, gotIDs)
		}
	}
}

func indexOf(ids []string, id string) int {
	for i, v := range ids {
		if v == id {
			return i
		}
	}
	return -1
}

// A recorded completion is judged against the turn's own work only: the next turn's first
// tool call, steered input or error can reach the store before its user message and must not
// take back the answer the last turn gave; an item that names no turn keeps the old rule.
func TestNextTurnsWorkDoesNotTakeBackACompletedAnswer(t *testing.T) {
	const t1 = "2026-11-30T10:00:00Z"
	steer := userMsg("steer")
	steer.Steered = new(bool)
	*steer.Steered = true
	base := []msp.Item{inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "all done", "", t1), "t1"), ended("t1", msp.TurnTerminalCompleted)}
	for _, tc := range []struct {
		name string
		next msp.Item
		want string
	}{
		{"a tool call of the next turn", inTurn(answerToolItem("tool2"), "t2"), "all done"},
		{"steered input of the next turn", inTurn(steer, "t2"), "all done"},
		{"a tool call naming no turn", answerToolItem("tool-x"), ""},
		{"a tool call of the same turn", inTurn(answerToolItem("tool1"), "t1"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := append(append([]msp.Item(nil), base...), tc.next)
			if got := lastAnswerOf(items, nil, true).Say; got != tc.want {
				t.Errorf("answer = %q, want %q", got, tc.want)
			}
		})
	}
}

// Without a recorded completion a message is ended by the next turn's work as it always was,
// and a declared final answer yields only to a later turn that is proven completed.
func TestCrossTurnRules(t *testing.T) {
	const t1 = "2026-11-30T10:00:00Z"
	const t2 = "2026-11-30T10:05:00Z"
	// A store from before terminals were recorded: a phase-less message, then another turn's tool
	// call with no user message between them. Nothing proves the first was an answer.
	old := []msp.Item{inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("a1", "checking", "", t1), "t1"), inTurn(answerToolItem("tool2"), "t2")}
	if got := lastAnswerOf(old, nil, false).Say; got != "" {
		t.Errorf("no terminal on record: answer = %q, want none (as before)", got)
	}
	// t1's declared final answer, then t2 whose user item is missing, answered and completed.
	items := []msp.Item{
		inTurn(userMsg("u1"), "t1"), inTurn(agentMsg("f1", "first final", msp.MessagePhaseFinalAnswer, t1), "t1"), ended("t1", msp.TurnTerminalCompleted),
		inTurn(agentMsg("a2", "second", "", t2), "t2"), ended("t2", msp.TurnTerminalCompleted),
	}
	if got := lastAnswerOf(items, nil, true).Say; got != "second" {
		t.Errorf("a later completed turn: answer = %q, want second", got)
	}
	// Not proven completed: the final answer stands.
	items = items[:4]
	if got := lastAnswerOf(items, nil, false).Say; got != "first final" {
		t.Errorf("a later unproven turn: answer = %q, want first final", got)
	}
}

// A fork keeps a turnEnd with its turn wherever a backfill ordered it.
func TestForkSelectsTurnEndsByTurn(t *testing.T) {
	s := newStore(t)
	for _, it := range []msp.Item{
		inTurn(userMsg("u1"), "t1"), ended("t2", msp.TurnTerminalCancelled), // t2 never wrote an item
		inTurn(agentMsg("a1", "first", "", ""), "t1"), ended("t1", msp.TurnTerminalCompleted),
		inTurn(userMsg("u2"), "t2"),
	} {
		if err := s.Append(it); err != nil {
			t.Fatal(err)
		}
	}
	fork := "sid-" + t.Name() + "-fork"
	if err := s.ForkAt(fork, "t1"); err != nil {
		t.Fatal(err)
	}
	got, _ := openStore(fork).Items()
	for _, it := range got {
		if it.ItemID == "turnEnd:t2" || it.ItemID == "u2" {
			t.Errorf("fork at t1 kept %s", it.ItemID)
		}
	}
	if len(got) != 3 {
		t.Errorf("fork at t1 has %d items, want u1, a1 and the t1 end (plus none of t2's)", len(got))
	}
}

// An answer that reaches the store late does not make its turn the newer one: t1's phase-less
// answer, saved after t2's declared final answer, leaves t2's on the card.
func TestLateOlderAnswerDoesNotOverrideANewerFinal(t *testing.T) {
	const t1, t2 = "2026-11-30T10:00:00Z", "2026-11-30T10:05:00Z"
	// t2's user item is missing, so both turns share one run.
	items := []msp.Item{
		inTurn(userMsg("u1"), "t1"), ended("t1", msp.TurnTerminalCompleted),
		inTurn(agentMsg("f2", "newer final", msp.MessagePhaseFinalAnswer, t2), "t2"), ended("t2", msp.TurnTerminalCompleted),
		inTurn(agentMsg("a1", "late older", "", t1), "t1"), // reached the store last
	}
	if got := lastAnswerOf(items, nil, false).Say; got != "newer final" {
		t.Errorf("answer = %q, want newer final", got)
	}
}

// The same holds across input runs: A completed, B's declared final answer and C's input are
// all stored, and A's phase-less answer reaches the store only while C runs. B stays.
func TestLateOlderAnswerAcrossRunsKeepsTheNewerOne(t *testing.T) {
	const t1, t2 = "2026-11-30T10:00:00Z", "2026-11-30T10:05:00Z"
	items := []msp.Item{
		inTurn(userMsg("u1"), "t1"), ended("t1", msp.TurnTerminalCompleted),
		inTurn(userMsg("u2"), "t2"), inTurn(agentMsg("f2", "newer final", msp.MessagePhaseFinalAnswer, t2), "t2"), ended("t2", msp.TurnTerminalCompleted),
		inTurn(userMsg("u3"), "t3"),
		inTurn(agentMsg("a1", "late older", "", t1), "t1"),
	}
	for _, inFlight := range []bool{true, false} {
		if got := lastAnswerOf(items, nil, inFlight).Say; got != "newer final" {
			t.Errorf("inFlight=%v: answer = %q, want newer final", inFlight, got)
		}
	}
}
