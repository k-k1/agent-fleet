package muse

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// A queued turn whose turn/started never arrives and that ends right after the turn before it has
// a start and an end of its own: without the pump's mark the end reads as a repeat of the one
// before (status.sameSecondEnd), and a read pinned to it drops the second turn.
func TestQueuedTurnWithoutStartedNoticeHasItsOwnEnd(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	t1 := runTurn(t, h, host, starts, "first")
	if err := h.Send(memberInput("second", "cm-second")); err != nil {
		t.Fatal(err)
	}
	// Both ends in one wall-clock second, whatever the moment the test runs at.
	if left := time.Second - time.Duration(time.Now().Nanosecond()); left < 500*time.Millisecond {
		time.Sleep(left)
	}
	completed(t, h, host, t1, msp.TurnTerminalCompleted, agents.TurnCompleted)
	first, _ := status.LatestTurnEnd(h.slotSid)
	p := nextStart(t, starts)
	start := status.LastTurnStart(h.slotSid)
	if st, _ := status.Read(h.slotSid); st.State != "working" || first == "" {
		t.Fatalf("the pumped turn is not marked: state %q, first end %q", st.State, first)
	}
	completed(t, h, host, p.CommandID, msp.TurnTerminalCompleted, agents.TurnCompleted)
	second, _ := status.LatestTurnEnd(h.slotSid)
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if !at(first).Before(at(start)) || !at(start).Before(at(second)) {
		t.Fatalf("first end %s, second start %s, second end %s: want them in this order", first, start, second)
	}
}

// turn/started confirms the start the pump marked; it does not move it, or a hand-back made since
// would be dropped.
func TestStartedNoticeKeepsThePumpsStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	t1 := runTurn(t, h, host, starts, "first")
	if err := h.Send(memberInput("second", "cm-second")); err != nil {
		t.Fatal(err)
	}
	completed(t, h, host, t1, msp.TurnTerminalCompleted, agents.TurnCompleted)
	p := nextStart(t, starts)
	marked := status.LastTurnStart(h.slotSid)
	started(t, h, host, p)
	if got := status.LastTurnStart(h.slotSid); got != marked || status.LastConfirmedTurnStart(h.slotSid) == "" {
		t.Fatalf("start moved from %s to %s (confirmed %q)", marked, got, status.LastConfirmedTurnStart(h.slotSid))
	}
}

// A start the lost host never answered is kept for the next host and reports nothing: the mark the
// pump made must not leave the session working.
func TestLostStartDoesNotLeaveTheSessionWorking(t *testing.T) {
	for _, hostFirst := range []bool{false, true} {
		h, _, disconnect := blockPumpAck(t, false, false, hostFirst)
		disconnect()
		deadline := time.Now().Add(5 * time.Second)
		for {
			st, _ := status.Read(h.slotSid)
			if st.State == "idle" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("host lost first=%v: still %q", hostFirst, st.State)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// Taking the mark back leaves a running turn and any status written since alone.
func TestDropStartingMarkGivesWay(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{slotSid: "00000000-0000-5000-8000-0000000000ac"}
	status.PersistTurnStarting(h.slotSid, "cm-1")
	marked, _ := status.Read(h.slotSid)
	h.running = true
	h.dropStartingMark(marked)
	if st, _ := status.Read(h.slotSid); st.State != "working" {
		t.Fatalf("a running turn was set %q", st.State)
	}
	h.running = false
	status.PersistTurnStart(h.slotSid, "cm-2")
	h.dropStartingMark(marked)
	if st, _ := status.Read(h.slotSid); st.State != "working" {
		t.Fatalf("a newer record was set %q", st.State)
	}
	marked, _ = status.Read(h.slotSid)
	h.dropStartingMark(marked)
	if st, _ := status.Read(h.slotSid); st.State != "idle" || st.TurnEnd {
		t.Fatalf("control: %+v, want a plain idle", st)
	}
}
