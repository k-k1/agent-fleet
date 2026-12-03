package muse

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp/msptest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// An answer that hinges on a state that could not be read is undecided, not idle's answer:
// only a trailing phase-less message with no terminal of its own (and no later user item)
// depends on it.
func TestLastAnswerWithUnknownFlight(t *testing.T) {
	const t1, t2 = "2026-11-30T10:00:00Z", "2026-11-30T10:05:00Z"
	prior := []msp.Item{userMsg("u0"), agentMsg("f0", "previous answer", msp.MessagePhaseFinalAnswer, t1), userMsg("u1")}
	progress := agentMsg("p", "looking into it", "", t2)
	for _, tc := range []struct {
		name      string
		tail      []msp.Item
		fl        flight
		say       string
		undecided bool
	}{
		{"idle: the trailing message is the answer", []msp.Item{progress}, flightIdle, "looking into it", false},
		{"running: it is not yet", []msp.Item{progress}, flightRunning, "previous answer", false},
		{"unknown: neither, the read is undecided", []msp.Item{progress}, flightUnknown, "", true},
		{"unknown, but a later user item closed the turn", []msp.Item{progress, userMsg("u2")}, flightUnknown, "looking into it", false},
		{"unknown, but the turn's own completion proves it", []msp.Item{inTurn(progress, "t1"), ended("t1", msp.TurnTerminalCompleted)}, flightUnknown, "looking into it", false},
		{"unknown, and the turn's cancellation rules it out", []msp.Item{inTurn(progress, "t1"), ended("t1", msp.TurnTerminalCancelled)}, flightUnknown, "previous answer", false},
		{"unknown, a declared final answer needs no state", []msp.Item{agentMsg("f1", "final", msp.MessagePhaseFinalAnswer, t2)}, flightUnknown, "final", false},
		{"unknown, a tool call after the message rules it out anyway", []msp.Item{progress, answerToolItem("t")}, flightUnknown, "previous answer", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := append(append([]msp.Item{}, prior...), tc.tail...)
			got, undecided := lastAnswerWith(items, nil, tc.fl)
			if got.Say != tc.say || undecided != tc.undecided {
				t.Errorf("= %q undecided=%v, want %q undecided=%v", got.Say, undecided, tc.say, tc.undecided)
			}
		})
	}
}

func statusFilePath(sid string) string {
	return filepath.Join(paths.AgentStateDir(), "session-status", sid+".json")
}

// A status file that exists but cannot be read is a failed read of the answer when the answer
// depends on it (the caller keeps the card it had), not an idle session; a missing file is
// still the idle default, and a readable one is believed.
func TestLastAnswerFailsWhenTheStateIsUnreadable(t *testing.T) {
	newStore(t)
	m := metaFor(t, "muse-state-unknown")
	st := openStore(slotSid(m))
	_ = st.Append(userMsg("u0"))
	_ = st.Append(agentMsg("f0", "previous answer", msp.MessagePhaseFinalAnswer, "2026-11-30T09:00:00Z"))
	_ = st.Append(userMsg("u1"))
	_ = st.Append(agentMsg("p", "looking into it", "", "2026-11-30T10:00:00Z"))
	sid := slotSid(m)
	path := statusFilePath(sid)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	if a, ok := (agentImpl{}).LastAnswer(m, true); !ok || a.Say != "looking into it" {
		t.Fatalf("no status file: %q ok=%v, want the idle default", a.Say, ok)
	}
	for name, content := range map[string]string{"garbage": "{not json", "empty": ""} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if a, ok := (agentImpl{}).LastAnswer(m, true); ok {
			t.Errorf("%s status file: ok with %q, want a failed read", name, a.Say)
		}
		// Not alive: the status file is not consulted.
		if a, ok := (agentImpl{}).LastAnswer(m, false); !ok || a.Say != "looking into it" {
			t.Errorf("%s status file, stopped session: %q ok=%v", name, a.Say, ok)
		}
	}
	// The failed read was not cached: once the file is readable the answer follows it.
	if err := os.WriteFile(path, []byte(`{"state":"idle"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if a, ok := (agentImpl{}).LastAnswer(m, true); !ok || a.Say != "looking into it" {
		t.Errorf("readable idle: %q ok=%v", a.Say, ok)
	}
	if err := os.WriteFile(path, []byte(`{"state":"working"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if a, ok := (agentImpl{}).LastAnswer(m, true); !ok || a.Say != "previous answer" {
		t.Errorf("readable working: %q ok=%v", a.Say, ok)
	}
}

// failAppends makes the store's file unwritable (a directory in its place) and returns the
// function that restores it.
func failAppends(t *testing.T, sid string) (restore func()) {
	t.Helper()
	p := openStore(sid).Path()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := p + ".saved"
	if _, err := os.Stat(p); err == nil {
		if err := os.Rename(p, saved); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(saved); err == nil {
			if err := os.Rename(saved, p); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func turnEndOf(t *testing.T, sid, turn string) (msp.ItemStatus, bool) {
	t.Helper()
	items, err := openStore(sid).Items()
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ItemID == "turnEnd:"+turn {
			return it.Status, true
		}
	}
	return "", false
}

// A live item that failed to append leaves the turn's stored messages incomplete, so the
// `completed` terminal that follows must not be recorded as proof; a terminal that rules the
// message out still is.
func TestFailedLiveAppendWithholdsTheCompletedProof(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lost     func(turn string) msp.Item
		terminal msp.TurnTerminal
		want     msp.ItemStatus // "" = no record
	}{
		{"a lost item of the turn", func(turn string) msp.Item { return inTurn(agentMsg("late", "steered reply", "", ""), turn) }, msp.TurnTerminalCompleted, ""},
		{"a lost item that names no turn, while the turn runs", func(string) msp.Item { return agentMsg("late", "steered reply", "", "") }, msp.TurnTerminalCompleted, ""},
		{"a lost item of another turn does not taint this one", func(string) msp.Item { return inTurn(agentMsg("late", "x", "", ""), "t-other") }, msp.TurnTerminalCompleted, msp.ItemStatusCompleted},
		{"cancelled is recorded anyway", func(turn string) msp.Item { return inTurn(agentMsg("late", "x", "", ""), turn) }, msp.TurnTerminalCancelled, msp.ItemStatusCancelled},
		{"failed is recorded anyway", func(turn string) msp.Item { return inTurn(agentMsg("late", "x", "", ""), turn) }, msp.TurnTerminalFailed, msp.ItemStatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			h := &threadHandle{running: true, turnID: "t1"}
			newTestHandle(t, h)
			registerHandle(t, h.name, h)
			h.onItem(inTurn(userMsg("u1"), "t1"))
			restore := failAppends(t, h.slotSid)
			h.onItem(tc.lost("t1"))
			restore()
			h.finishTurn(msp.TurnCompletedParams{TurnID: "t1", Terminal: tc.terminal})
			got, ok := turnEndOf(t, h.slotSid, "t1")
			if tc.want == "" && ok || tc.want != "" && got != tc.want {
				t.Errorf("turnEnd:t1 = %q (recorded %v), want %q", got, ok, tc.want)
			}
		})
	}
}

// The same for an item held during a resume and lost when released, and the withheld
// completion is written once a whole backfill restored what the mirror lost.
func TestWithheldCompletionIsRecordedAfterAWholeBackfill(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{running: true, turnID: "t1"}
	newTestHandle(t, h)
	registerHandle(t, h.name, h)
	h.holdItems()
	h.onItem(inTurn(agentMsg("late", "steered reply", "", ""), "t1"))
	restore := failAppends(t, h.slotSid)
	h.releaseItems()
	restore()
	h.finishTurn(msp.TurnCompletedParams{TurnID: "t1", Terminal: msp.TurnTerminalCompleted})
	if _, ok := turnEndOf(t, h.slotSid, "t1"); ok {
		t.Fatal("the completion of a turn whose item was lost on release was recorded")
	}
	// The backfill brings the lost item back.
	if err := openStore(h.slotSid).appendRecord(record{Item: inTurn(agentMsg("late", "steered reply", "", ""), "t1")}); err != nil {
		t.Fatal(err)
	}
	h.settleLostTurns()
	if got, ok := turnEndOf(t, h.slotSid, "t1"); !ok || got != msp.ItemStatusCompleted {
		t.Errorf("after the whole backfill: turnEnd:t1 = %q (recorded %v), want completed", got, ok)
	}
	// Settled: a later turn is not tainted by the old loss.
	h.finishTurn(msp.TurnCompletedParams{TurnID: "t2", Terminal: msp.TurnTerminalCompleted})
	if got, ok := turnEndOf(t, h.slotSid, "t2"); !ok || got != msp.ItemStatusCompleted {
		t.Errorf("turnEnd:t2 = %q (recorded %v), want completed", got, ok)
	}
}

// End to end: the withheld proof leaves the answer to the fallback rules, which is what a
// store from before terminals gave, and not to a stale `completed`.
func TestAnswerWithoutTheWithheldProofFallsBack(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{running: true, turnID: "t1"}
	newTestHandle(t, h)
	registerHandle(t, h.name, h)
	h.onItem(inTurn(userMsg("u1"), "t1"))
	h.onItem(inTurn(agentMsg("a1", "looking into it", "", "2026-11-30T10:00:00Z"), "t1"))
	restore := failAppends(t, h.slotSid)
	h.onItem(inTurn(agentMsg("a2", "the real answer", "", "2026-11-30T10:01:00Z"), "t1"))
	restore()
	h.finishTurn(msp.TurnCompletedParams{TurnID: "t1", Terminal: msp.TurnTerminalCompleted})
	items, err := openStore(h.slotSid).Items()
	if err != nil {
		t.Fatal(err)
	}
	// Running: the progress message is not taken as the answer on the strength of a terminal.
	if got, _ := lastAnswerWith(items, nil, flightRunning); got.Say != "" {
		t.Errorf("running: %q, want no answer", got.Say)
	}
}

// A resume that backfilled the host's whole history records the completions withheld for what
// the mirror lost; one that could not read the history leaves them withheld.
func TestResumeSettlesWithheldCompletionsOnlyOnAWholeBackfill(t *testing.T) {
	for _, tc := range []struct {
		name      string
		historyOK bool
		want      bool
	}{
		{"whole history", true, true},
		{"history unreadable", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			h := &threadHandle{slotSid: "00000000-0000-5000-8000-0000000000e1"}
			host := newTestHandle(t, h)
			registerHandle(t, h.name, h)
			h.lostTurns = map[string][]itemRef{"t1": nil}
			h.withheld = []string{"t1"}
			writeSession(h.slotSid, museSession{ID: "01a0c1d6-0000-7000-8000-0000000000e2", Path: "/tmp/old.jsonl"})
			sess := map[string]any{"sessionId": "01a0c1d6-0000-7000-8000-0000000000e2", "path": "/tmp/s.jsonl", "status": "idle", "createdAt": "", "updatedAt": "", "turnCount": 1}
			hist := map[string]any{"mode": "inline", "items": []any{}}
			if !tc.historyOK {
				hist = map[string]any{"mode": "none"}
				host.Handle(msp.MethodSessionRead, func(msptest.Message) (any, *msp.Error) {
					return nil, &msp.Error{Code: -32603, Message: "read failed"}
				})
			}
			host.Handle(msp.MethodSessionResume, func(msptest.Message) (any, *msp.Error) {
				return map[string]any{"session": sess, "history": hist, "pendingRequests": []any{}, "viewCursor": "c1"}, nil
			})
			if err := h.openSession(h.cl, agents.ThreadSettings{Model: "muse-spark-1.3"}); err != nil {
				t.Fatalf("openSession: %v", err)
			}
			got, ok := turnEndOf(t, h.slotSid, "t1")
			if ok != tc.want || ok && got != msp.ItemStatusCompleted {
				t.Errorf("turnEnd:t1 = %q (recorded %v), want recorded=%v", got, ok, tc.want)
			}
		})
	}
}

// The completion that is held together with the lost item is judged when it is written, after
// the item failed, not when it arrived.
func TestHeldCompletionSeesALossAtRelease(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{running: true, turnID: "t1"}
	newTestHandle(t, h)
	registerHandle(t, h.name, h)
	h.holdItems()
	// The item names no turn: it belongs to the one running when it is received.
	h.onItem(agentMsg("late", "the real answer", "", ""))
	h.finishTurn(msp.TurnCompletedParams{TurnID: "t1", Terminal: msp.TurnTerminalCompleted})
	// Only the message's own write fails; the terminal's would succeed.
	appendFault = func(r record) error {
		if r.Item.ItemID == "late" {
			return errors.New("injected")
		}
		return nil
	}
	t.Cleanup(func() { appendFault = func(record) error { return nil } })
	// The next turn has begun by the time the queue is released.
	h.mu.Lock()
	h.turnID = "t2"
	h.mu.Unlock()
	h.releaseItems()
	if got, ok := turnEndOf(t, h.slotSid, "t1"); ok {
		t.Fatalf("turnEnd:t1 = %q recorded after the turn's last message failed to write", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.lostTurns["t2"]) != 0 {
		t.Errorf("the lost item was charged to the turn that was running at release: %+v", h.lostTurns)
	}
}

// What the backfill claims to have restored is checked in the folded store: a turn whose lost
// item is still unreadable stays withheld, and the other lost items of a settled turn go.
func TestSettleChecksTheLostItemsAreBack(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{running: true, turnID: "t1"}
	newTestHandle(t, h)
	registerHandle(t, h.name, h)
	lost := inTurn(agentMsg("late", "steered reply", "", ""), "t1")
	h.mu.Lock()
	h.lostTurns = map[string][]itemRef{"t1": {{id: "late", rev: 1}}}
	h.withheld = []string{"t1"}
	h.mu.Unlock()
	h.settleLostTurns()
	if _, ok := turnEndOf(t, h.slotSid, "t1"); ok {
		t.Fatal("the completion was recorded while the lost item is not in the store")
	}
	if err := openStore(h.slotSid).appendRecord(record{Item: lost}); err != nil {
		t.Fatal(err)
	}
	h.settleLostTurns()
	if got, ok := turnEndOf(t, h.slotSid, "t1"); !ok || got != msp.ItemStatusCompleted {
		t.Errorf("turnEnd:t1 = %q (recorded %v), want completed once the item is back", got, ok)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.lostTurns) != 0 || len(h.withheld) != 0 {
		t.Errorf("settled turn left state behind: %+v %v", h.lostTurns, h.withheld)
	}
}

// Which answer a state-dependent store gives is undecided only when idle and running disagree:
// a late answer of an older turn is the case where a candidate dropped by `older` in one state
// is the pick in the other.
func TestUnknownFlightIsUndecidedOnlyWhenTheStatesDisagree(t *testing.T) {
	const t1, t2 = "2026-11-30T10:00:00Z", "2026-11-30T10:05:00Z"
	// user A, user B, phase-less B (no terminal), phase-less A that reached the store late
	// (A completed): idle takes B and the older A is ignored, running takes A.
	items := []msp.Item{
		inTurn(userMsg("uA"), "A"), inTurn(userMsg("uB"), "B"),
		inTurn(agentMsg("b", "B's message", "", t2), "B"),
		inTurn(agentMsg("a", "A's late message", "", t1), "A"),
		ended("A", msp.TurnTerminalCompleted),
	}
	idle := lastAnswerOf(items, nil, false).Say
	running := lastAnswerOf(items, nil, true).Say
	if idle == running {
		t.Fatalf("setup: idle and running agree (%q); the case no longer separates them", idle)
	}
	if got, undecided := lastAnswerWith(items, nil, flightUnknown); !undecided {
		t.Errorf("unknown = %q undecided=false, want undecided while idle=%q and running=%q differ", got.Say, idle, running)
	}
	// A trailing candidate that equals the answer before it changes nothing, whatever the state.
	same := []msp.Item{
		userMsg("u0"), agentMsg("f0", "same text", msp.MessagePhaseFinalAnswer, t1),
		userMsg("u1"), agentMsg("p", "same text", "", t1),
	}
	if got, undecided := lastAnswerWith(same, nil, flightUnknown); undecided || got.Say != "same text" {
		t.Errorf("equal answers: %q undecided=%v, want decided", got.Say, undecided)
	}
}

// The record of a completion is AF's own: when only its write fails, the host's replay of the
// completion writes it again, and a loss outside every turn that no answer depends on does not
// hold the next turn's proof.
func TestTerminalWriteFailureAndIrrelevantLossDoNotWithholdTheProof(t *testing.T) {
	t.Run("the terminal's own write fails once", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		h := &threadHandle{running: true, turnID: "t1"}
		newTestHandle(t, h)
		registerHandle(t, h.name, h)
		h.onItem(inTurn(agentMsg("a1", "answer", "", ""), "t1"))
		fail := true
		appendFault = func(r record) error {
			if fail && r.Item.Kind == itemKindTurnEnd {
				fail = false
				return errors.New("injected")
			}
			return nil
		}
		t.Cleanup(func() { appendFault = func(record) error { return nil } })
		h.finishTurn(msp.TurnCompletedParams{TurnID: "t1", Terminal: msp.TurnTerminalCompleted})
		if _, ok := turnEndOf(t, h.slotSid, "t1"); ok {
			t.Fatal("setup: the first write was meant to fail")
		}
		h.finishTurn(msp.TurnCompletedParams{TurnID: "t1", Terminal: msp.TurnTerminalCompleted}) // replay
		if got, ok := turnEndOf(t, h.slotSid, "t1"); !ok || got != msp.ItemStatusCompleted {
			t.Errorf("after the replay: turnEnd:t1 = %q (recorded %v), want completed", got, ok)
		}
	})
	t.Run("a lost monitor feed outside any turn", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		h := &threadHandle{}
		newTestHandle(t, h)
		registerHandle(t, h.name, h)
		appendFault = func(r record) error {
			if r.Item.Kind == msp.ItemKindMonitorFeed {
				return errors.New("injected")
			}
			return nil
		}
		t.Cleanup(func() { appendFault = func(record) error { return nil } })
		h.onItem(item(msp.ItemKindMonitorFeed, "feed", 1))
		h.mu.Lock()
		h.running, h.turnID = true, "t2"
		h.mu.Unlock()
		h.finishTurn(msp.TurnCompletedParams{TurnID: "t2", Terminal: msp.TurnTerminalCompleted})
		if got, ok := turnEndOf(t, h.slotSid, "t2"); !ok || got != msp.ItemStatusCompleted {
			t.Errorf("turnEnd:t2 = %q (recorded %v), want completed", got, ok)
		}
	})
}

// A resume whose lastTurn is a turn with items still missing must not record its completion
// through recordLastTurn: the whole backfill's success is not proof they came back.
func TestResumeLastTurnDoesNotProveATurnWithMissingItems(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{slotSid: "00000000-0000-5000-8000-0000000000f1"}
	host := newTestHandle(t, h)
	registerHandle(t, h.name, h)
	h.lostTurns = map[string][]itemRef{"t-9": {{id: "ghost", rev: 1}}}
	h.withheld = []string{"t-9"}
	writeSession(h.slotSid, museSession{ID: "01a0c1d6-0000-7000-8000-0000000000f2", Path: "/tmp/old.jsonl"})
	sess := map[string]any{"sessionId": "01a0c1d6-0000-7000-8000-0000000000f2", "path": "/tmp/s.jsonl", "status": "idle", "createdAt": "", "updatedAt": "", "turnCount": 1}
	host.Handle(msp.MethodSessionResume, func(msptest.Message) (any, *msp.Error) {
		return map[string]any{"session": sess, "history": map[string]any{"mode": "inline", "items": []any{}},
			"pendingRequests": []any{}, "viewCursor": "c1",
			"lastTurn": map[string]any{"turnId": "t-9", "terminal": "completed"}}, nil
	})
	if err := h.openSession(h.cl, agents.ThreadSettings{Model: "muse-spark-1.3"}); err != nil {
		t.Fatalf("openSession: %v", err)
	}
	if got, ok := turnEndOf(t, h.slotSid, "t-9"); ok {
		t.Errorf("turnEnd:t-9 = %q recorded while its lost item is not back", got)
	}
}

// A child session's items do not count as a loss, the parent's own delegation record does.
func TestAnswerRelevantMirrorsTheFoldsFilters(t *testing.T) {
	child := item(msp.ItemKindToolCall, "child-call", 1)
	child.SubagentID = sp("child-1")
	deep := item(msp.ItemKindToolCall, "deep-call", 1)
	d := int64(1)
	deep.Depth = &d
	parentDelegation := item(msp.ItemKindSubagent, "d1", 1)
	parentDelegation.SubagentID = sp("child-1")
	grandDelegation := item(msp.ItemKindSubagent, "d2", 1)
	grandDelegation.ParentSubagentID = sp("child-1")
	for name, tc := range map[string]struct {
		it   msp.Item
		want bool
	}{
		"a parent's tool call":            {item(msp.ItemKindToolCall, "c", 1), true},
		"a child's tool call":             {child, false},
		"a deeper tool call":              {deep, false},
		"the parent's delegation record":  {parentDelegation, true},
		"a child's delegation to a child": {grandDelegation, false},
		"a monitor feed":                  {item(msp.ItemKindMonitorFeed, "m", 1), false},
		"AF's own terminal":               {turnEndItem("t1", msp.TurnTerminalCompleted), false},
		"a user message":                  {userMsg("u"), true},
		"a turn error":                    {item(itemKindTurnError, "e", 1), true},
	} {
		if got := answerRelevant(tc.it); got != tc.want {
			t.Errorf("%s: answerRelevant = %v, want %v", name, got, tc.want)
		}
	}
}

// A lost item whose older revision is still in the store is not back: the completion stays
// withheld until the revision the mirror lost can be read.
func TestSettleNeedsTheLostRevision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{running: true, turnID: "t1"}
	newTestHandle(t, h)
	registerHandle(t, h.name, h)
	st := openStore(h.slotSid)
	final := inTurn(agentMsg("late", "answer", msp.MessagePhaseFinalAnswer, ""), "t1")
	if err := st.appendRecord(record{Item: final}); err != nil { // revision 1
		t.Fatal(err)
	}
	h.mu.Lock()
	h.lostTurns = map[string][]itemRef{"t1": {{id: "late", rev: 2}}}
	h.withheld = []string{"t1"}
	h.mu.Unlock()
	h.settleLostTurns()
	if _, ok := turnEndOf(t, h.slotSid, "t1"); ok {
		t.Fatal("the completion was recorded while only revision 1 of the lost item is stored")
	}
	final.Revision = 2
	if err := st.appendRecord(record{Item: final}); err != nil {
		t.Fatal(err)
	}
	h.settleLostTurns()
	if got, ok := turnEndOf(t, h.slotSid, "t1"); !ok || got != msp.ItemStatusCompleted {
		t.Errorf("turnEnd:t1 = %q (recorded %v), want completed once revision 2 is stored", got, ok)
	}
}
