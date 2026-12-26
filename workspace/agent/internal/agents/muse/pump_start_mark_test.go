package muse

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp/msptest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// A queued turn whose turn/started never arrives and that ends right after the turn before it has
// a start and an end of its own: without the start the end reads as a repeat of the one before
// (status.sameSecondEnd), and a read pinned to it drops the second turn.
func TestQueuedTurnWithoutStartedNoticeHasItsOwnEnd(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	runs := make(chan agents.TurnRun, 4)
	agents.SetTurnEndRecorder(func(_ string, _ time.Time, _ string, run agents.TurnRun) { runs <- run })
	t.Cleanup(func() { agents.SetTurnEndRecorder(nil) })
	t1 := runTurn(t, h, host, starts, "first")
	in := memberInput("second", "cm-second")
	in.Instr = "instr-second"
	if err := h.Send(in); err != nil {
		t.Fatal(err)
	}
	// Both ends in one wall-clock second, whatever the moment the test runs at.
	if left := time.Second - time.Duration(time.Now().Nanosecond()); left < 500*time.Millisecond {
		time.Sleep(left)
	}
	completed(t, h, host, t1, msp.TurnTerminalCompleted, agents.TurnCompleted)
	first, _ := status.LatestTurnEnd(h.slotSid)
	if run := <-runs; run.Instr != "" {
		t.Fatalf("the first end is attributed to %q", run.Instr)
	}
	p := nextStart(t, starts)
	h.mu.Lock()
	sent := h.startingAt
	h.mu.Unlock()
	during := time.Now() // a hand-back the turn asks for now must not lie before its own start
	time.Sleep(5 * time.Millisecond)
	completed(t, h, host, p.CommandID, msp.TurnTerminalCompleted, agents.TurnCompleted)
	start := status.LastTurnStart(h.slotSid)
	second, _ := status.LatestTurnEnd(h.slotSid)
	if run := <-runs; run.Instr != "instr-second" {
		t.Fatalf("the second end is attributed to %q, not to its own input", run.Instr)
	}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// The start is when the second input went out, or the first end when that is later: a pump
	// left over from Send can send it before that end is recorded.
	want := at(first)
	if sent.After(want) {
		want = sent
	}
	if !at(start).Equal(want) || !at(start).Before(at(second)) {
		t.Fatalf("first end %s, second start %s (sent %s), second end %s", first, start, sent.Format(time.RFC3339Nano), second)
	}
	if at(start).After(during) {
		t.Fatalf("the start %s lies after what the turn did at %s", start, during)
	}
}

// A turn that was reported started keeps that start: its end records none.
func TestEndKeepsTheReportedStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	id := runTurn(t, h, host, starts, "first")
	start := status.LastTurnStart(h.slotSid)
	completed(t, h, host, id, msp.TurnTerminalCompleted, agents.TurnCompleted)
	if got := status.LastTurnStart(h.slotSid); start == "" || got != start {
		t.Fatalf("start moved from %q to %q", start, got)
	}
}

// An input the host may never have had records no turn start: a queue run handed back before it
// would read as gone on with, and its message be dropped.
func TestLostStartRecordsNoTurnStart(t *testing.T) {
	h, _, disconnect := blockPumpAck(t, false, false, false)
	before, _ := status.Read(h.slotSid)
	start := status.LastTurnStart(h.slotSid)
	disconnect()
	if got := status.LastTurnStart(h.slotSid); start == "" || got != start {
		t.Fatalf("turn start moved from %q to %q", start, got)
	}
	if before.State == "working" {
		t.Fatalf("a start that is only out reads %q", before.State)
	}
}

// The end of a turn the host started by itself is not the start of the input that waits behind it.
func TestAnotherTurnsEndDoesNotStartTheWaitingInput(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{}
	host := newTestHandle(t, h)
	host.Handle(msp.MethodTurnStart, func(msptest.Message) (any, *msp.Error) {
		return msp.TurnStartResult{Disposition: msp.TurnStartDispositionQueued}, nil
	})
	if err := h.Send(memberInput("waits", "cm-waits")); err != nil {
		t.Fatal(err)
	}
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "foreign", CommandID: "foreign", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	start := status.LastTurnStart(h.slotSid)
	completed(t, h, host, "foreign", msp.TurnTerminalCompleted, agents.TurnCompleted)
	if got := status.LastTurnStart(h.slotSid); start == "" || got != start {
		t.Fatalf("turn start moved from %q to %q", start, got)
	}
}

// An input held behind a turn the host started by itself went out before that turn ended, but ran
// only after it: its late start lies no earlier than that end.
func TestLateStartLiesAfterTheTurnItWaitedBehind(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := make(chan string, 1)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var p msp.TurnStartParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			t.Error(err)
		}
		starts <- p.CommandID
		return msp.TurnStartResult{Disposition: msp.TurnStartDispositionQueued}, nil
	})
	if err := h.Send(memberInput("waits", "cm-waits")); err != nil {
		t.Fatal(err)
	}
	id := <-starts
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "foreign", CommandID: "foreign", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	completed(t, h, host, "foreign", msp.TurnTerminalCompleted, agents.TurnCompleted)
	end, _ := status.LatestTurnEnd(h.slotSid)
	completed(t, h, host, id, msp.TurnTerminalCompleted, agents.TurnCompleted)
	ended, err1 := time.Parse(time.RFC3339Nano, end)
	start, err2 := time.Parse(time.RFC3339Nano, status.LastTurnStart(h.slotSid))
	if err1 != nil || err2 != nil || start.Before(ended) {
		t.Fatalf("start %v (%v) lies before the end %v (%v) of the turn ahead of it", start, err2, ended, err1)
	}
}

// The end of the turn ahead is stamped when the Agent reads it. A reader that is behind stamps it
// after the waiting turn already ran. The late start stays at that end, which a pinned answer read
// compares it with, and the turn's own first record goes with it for the hand-back check.
func TestLateStartKeepsWhatTheTurnAlreadyDid(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := make(chan string, 1)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var p msp.TurnStartParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			t.Error(err)
		}
		starts <- p.CommandID
		return msp.TurnStartResult{Disposition: msp.TurnStartDispositionQueued}, nil
	})
	if err := h.Send(memberInput("waits", "cm-waits")); err != nil {
		t.Fatal(err)
	}
	id := <-starts
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "foreign", CommandID: "foreign", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	// The host's clock: the waiting turn ran, and asked for its hand-back, before the Agent
	// got to the end of the turn ahead.
	stamp := func() *string {
		time.Sleep(2 * time.Millisecond)
		s := time.Now().UTC().Format(time.RFC3339Nano)
		return &s
	}
	queuedAt := stamp() // a queued input's record, written while the turn ahead still ran
	aheadAt := stamp()
	ran := stamp()
	handBack := time.Now().Add(time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	completed(t, h, host, "foreign", msp.TurnTerminalCompleted, agents.TurnCompleted)
	foreign := "foreign"
	for _, it := range []msp.Item{
		{ItemID: "u", Kind: msp.ItemKindUserMessage, TurnID: &id, RecordedAt: queuedAt},
		{ItemID: "f", Kind: msp.ItemKindAgentMessage, TurnID: &foreign, RecordedAt: aheadAt},
		{ItemID: "call", Kind: msp.ItemKindToolCall, TurnID: &id, RecordedAt: ran},
		{ItemID: "reply", Kind: msp.ItemKindAgentMessage, TurnID: &id, RecordedAt: stamp()},
	} {
		it.Status, it.Revision = msp.ItemStatusCompleted, 1
		host.Notify(msp.NotificationItemCompleted, msp.ItemCompletedParams{SessionID: h.sid, Item: it})
	}
	completed(t, h, host, id, msp.TurnTerminalCompleted, agents.TurnCompleted)
	at, ranFrom := status.LastTurnStartTimes(h.slotSid)
	start, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		t.Fatal(err)
	}
	end, _ := status.LatestTurnEnd(h.slotSid)
	if !start.After(handBack) {
		t.Fatalf("start %v lies before the hand-back %v: a read pinned to the end ahead (%s) would take this answer for that run's", start, handBack, end)
	}
	if ranFrom == "" {
		t.Fatal("no record time for the hand-back check")
	}
	got, err := time.Parse(time.RFC3339Nano, ranFrom)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := time.Parse(time.RFC3339Nano, *ran); !got.Equal(want) {
		t.Fatalf("ranFrom = %v, want the first record of the turn %v (a user message and another turn's aside)", got, want)
	}
}

// The turn's first items can carry no time until after it asked for its hand-back. The length the
// host gives the turn then says when it began, unless that lies before the input went out.
func TestLateStartWithUntimedFirstItems(t *testing.T) {
	const ago = -10 * time.Minute // far apart, so that a slow host moves nothing past anything else
	for name, tc := range map[string]struct {
		ran     time.Duration // the length told at the end, 0 for none
		timed   bool          // the turn's first item carries its time
		overdue bool          // the hand-back still reads as overtaken
	}{
		"length told":                       {ran: 9 * time.Minute},
		"no length":                         {overdue: true},
		"longer than the input was out":     {ran: 20 * time.Minute, overdue: true},
		"length from after the first item":  {ran: time.Minute, timed: true},
		"too long, but the first item told": {ran: 20 * time.Minute, timed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			h := &threadHandle{}
			host := newTestHandle(t, h)
			starts := make(chan string, 1)
			host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
				var p msp.TurnStartParams
				if err := json.Unmarshal(m.Params, &p); err != nil {
					t.Error(err)
				}
				starts <- p.CommandID
				return msp.TurnStartResult{Disposition: msp.TurnStartDispositionQueued}, nil
			})
			if err := h.Send(memberInput("waits", "cm-waits")); err != nil {
				t.Fatal(err)
			}
			id := <-starts
			now := time.Now()
			sent, handBack := now.Add(ago), now.Add(ago/2)
			h.mu.Lock()
			h.startingAt = sent
			h.mu.Unlock()
			host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "foreign", CommandID: "foreign", SessionID: h.sid})
			waitEvent(t, h, agents.TurnRunning)
			// Read only now, long after it ended: the hand-back lies before this end.
			completed(t, h, host, "foreign", msp.TurnTerminalCompleted, agents.TurnCompleted)
			at := func(d time.Duration) *string { s := now.Add(d).UTC().Format(time.RFC3339Nano); return &s }
			first := msp.Item{ItemID: "call", Kind: msp.ItemKindToolCall, TurnID: &id}
			if tc.timed {
				first.RecordedAt = at(ago + 2*time.Minute)
			}
			for _, it := range []msp.Item{first, {ItemID: "reply", Kind: msp.ItemKindAgentMessage, TurnID: &id, RecordedAt: at(ago / 4)}} {
				it.Status, it.Revision = msp.ItemStatusCompleted, 1
				host.Notify(msp.NotificationItemCompleted, msp.ItemCompletedParams{SessionID: h.sid, Item: it})
			}
			end := msp.TurnCompletedParams{TurnID: id, SessionID: h.sid, Terminal: msp.TurnTerminalCompleted}
			if tc.ran > 0 {
				ms := tc.ran.Milliseconds()
				end.DurationMs = &ms
			}
			host.Notify(msp.NotificationTurnCompleted, end)
			waitEvent(t, h, agents.TurnCompleted)
			start, ranFrom := status.LastTurnStartTimes(h.slotSid)
			if s, err := time.Parse(time.RFC3339Nano, start); err != nil || !s.After(handBack) {
				t.Fatalf("control: the start %v (%v) lies before the hand-back %v", start, err, handBack)
			}
			got, err := time.Parse(time.RFC3339Nano, ranFrom)
			if err != nil {
				t.Fatal(err)
			}
			if got.Before(sent) {
				t.Fatalf("ranFrom %v lies before the input went out at %v", got, sent)
			}
			if got.After(handBack) != tc.overdue {
				t.Fatalf("ranFrom %v, hand-back %v: overtaken=%v, want %v", got, handBack, !tc.overdue, tc.overdue)
			}
		})
	}
}
