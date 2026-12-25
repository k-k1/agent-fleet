package muse

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp/msptest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// recordStarts answers every turn/start as a started turn whose id is its commandId (the host's
// rule for fresh turns) and hands the params to the test.
func recordStarts(host *msptest.Host) chan msp.TurnStartParams {
	starts := make(chan msp.TurnStartParams, 8)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var p msp.TurnStartParams
		json.Unmarshal(m.Params, &p)
		starts <- p
		return msp.TurnStartResult{Disposition: msp.TurnStartDispositionStarted, StartedNewTurn: true, TurnID: p.CommandID}, nil
	})
	return starts
}

func nextStart(t *testing.T, starts chan msp.TurnStartParams) msp.TurnStartParams {
	t.Helper()
	select {
	case p := <-starts:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("no turn/start arrived")
		return msp.TurnStartParams{}
	}
}

func noStart(t *testing.T, starts chan msp.TurnStartParams, why string) {
	t.Helper()
	select {
	case p := <-starts:
		t.Fatalf("%s: %q started", why, *p.Input[0].Text)
	case <-time.After(200 * time.Millisecond):
	}
}

// runTurn sends in, and reports the resulting turn started the way the host does.
func runTurn(t *testing.T, h *threadHandle, host *msptest.Host, starts chan msp.TurnStartParams, prompt string) string {
	t.Helper()
	if err := h.Send(agents.TurnInput{Prompt: prompt}); err != nil {
		t.Fatal(err)
	}
	p := nextStart(t, starts)
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{CommandID: p.CommandID, TurnID: p.CommandID, SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	return p.CommandID
}

// The host reports idle BEFORE turn/completed (measured on 1.4.0). Idle must not release the
// queue: the next turn would start ahead of the completion that ends this one, and a send in
// between would jump the queue.
func TestIdleBeforeCompletedKeepsTheQueueInOrder(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	t1 := runTurn(t, h, host, starts, "first")
	if err := h.Send(agents.TurnInput{Prompt: "second"}); err != nil {
		t.Fatal(err)
	}

	host.Notify(msp.NotificationSessionStatusChanged, msp.SessionStatusChangedParams{SessionID: h.sid, Status: msp.SessionStatusIdle})
	waitEvent(t, h, agents.TurnCompleted)
	noStart(t, starts, "idle released the queue before turn/completed")
	if err := h.Send(agents.TurnInput{Prompt: "third"}); err != nil {
		t.Fatal(err)
	}
	noStart(t, starts, "a send between idle and turn/completed started at once")

	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: t1, SessionID: h.sid, Terminal: msp.TurnTerminalCompleted})
	if got := *nextStart(t, starts).Input[0].Text; got != "second" {
		t.Fatalf("drained %q first, want second", got)
	}
}

// An idle with no turn/completed behind it still releases the queue, after the grace.
func TestIdleWithoutCompletionReleasesTheQueue(t *testing.T) {
	grace := idleSettleGrace
	idleSettleGrace = 50 * time.Millisecond
	t.Cleanup(func() { idleSettleGrace = grace })
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	runTurn(t, h, host, starts, "first")
	if err := h.Send(agents.TurnInput{Prompt: "second"}); err != nil {
		t.Fatal(err)
	}

	host.Notify(msp.NotificationSessionStatusChanged, msp.SessionStatusChangedParams{SessionID: h.sid, Status: msp.SessionStatusIdle})
	if got := *nextStart(t, starts).Input[0].Text; got != "second" {
		t.Fatalf("drained %q, want second", got)
	}
}

// A late turn/completed for a turn settleIdle already closed must not end the turn that
// replaced it.
func TestLateCompletionDoesNotEndTheNextTurn(t *testing.T) {
	grace := idleSettleGrace
	idleSettleGrace = 50 * time.Millisecond
	t.Cleanup(func() { idleSettleGrace = grace })
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	t1 := runTurn(t, h, host, starts, "first")
	if err := h.Send(agents.TurnInput{Prompt: "second"}); err != nil {
		t.Fatal(err)
	}
	host.Notify(msp.NotificationSessionStatusChanged, msp.SessionStatusChangedParams{SessionID: h.sid, Status: msp.SessionStatusIdle})
	second := nextStart(t, starts)
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{CommandID: second.CommandID, TurnID: second.CommandID, SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)

	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: t1, SessionID: h.sid, Terminal: msp.TurnTerminalCompleted})
	time.Sleep(100 * time.Millisecond)
	h.mu.Lock()
	running, turnID := h.running, h.turnID
	h.mu.Unlock()
	if !running || turnID != second.CommandID {
		t.Fatalf("after a stale completion running=%v turnID=%q, want the second turn still running", running, turnID)
	}
}

// A host that dies with input queued keeps it for the respawn, and a send after the respawn
// goes behind it rather than ahead.
func TestHostLossKeepsTheQueueForTheRespawn(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	runTurn(t, h, host, starts, "first")
	if err := h.Send(agents.TurnInput{Prompt: "second"}); err != nil {
		t.Fatal(err)
	}
	cl := h.cl
	host.Close()
	h.hostLost(cl)
	waitEvent(t, h, agents.TurnAborted)

	// What spawn does once the new host is up.
	host2, cl2 := msptest.New(t, msp.Handler{OnNotification: h.onNotify, OnRequest: h.onRequest})
	starts2 := recordStarts(host2)
	h.mu.Lock()
	h.cl, h.alive = cl2, true
	h.mu.Unlock()
	if err := h.Send(agents.TurnInput{Prompt: "third"}); err != nil {
		t.Fatal(err)
	}
	if got := *nextStart(t, starts2).Input[0].Text; got != "second" {
		t.Fatalf("after the respawn %q started first, want second", got)
	}
	noStart(t, starts2, "the newer send started alongside the older one")
}

// spawn drains the queue a lost host left behind without waiting for a send.
func TestPumpAfterRespawnStartsTheLeftoverQueue(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	runTurn(t, h, host, starts, "first")
	if err := h.Send(agents.TurnInput{Prompt: "second"}); err != nil {
		t.Fatal(err)
	}
	cl := h.cl
	host.Close()
	h.hostLost(cl)

	host2, cl2 := msptest.New(t, msp.Handler{OnNotification: h.onNotify, OnRequest: h.onRequest})
	starts2 := recordStarts(host2)
	h.mu.Lock()
	h.cl, h.alive = cl2, true
	h.mu.Unlock()
	h.pump()
	if got := *nextStart(t, starts2).Input[0].Text; got != "second" {
		t.Fatalf("drained %q, want second", got)
	}
}

// A queued turn the host refuses is surfaced as a failed turn and the queue moves on; it is
// not dropped with only a log line.
func TestRefusedQueuedTurnFailsVisiblyAndTheQueueMovesOn(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := make(chan string, 8)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var p msp.TurnStartParams
		json.Unmarshal(m.Params, &p)
		starts <- *p.Input[0].Text
		if *p.Input[0].Text == "refused" {
			return nil, &msp.Error{Code: -32602, Message: "invalid params"}
		}
		return msp.TurnStartResult{Disposition: msp.TurnStartDispositionStarted, TurnID: p.CommandID}, nil
	})
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-1", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	for _, p := range []string{"refused", "after"} {
		if err := h.Send(agents.TurnInput{Prompt: p}); err != nil {
			t.Fatal(err)
		}
	}
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: "t-1", SessionID: h.sid, Terminal: msp.TurnTerminalCompleted})
	waitEvent(t, h, agents.TurnFailed)
	for _, want := range []string{"refused", "after"} {
		select {
		case got := <-starts:
			if got != want {
				t.Fatalf("started %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%q never reached the host", want)
		}
	}
}

func TestPumpRecoversLostStartAck(t *testing.T) {
	for _, tc := range []struct {
		outcome      string
		restarted    bool
		acknowledged bool
		timedOut     bool
	}{
		{outcome: "recorded"}, {outcome: "terminal"}, {outcome: "read terminal"},
		{outcome: "live item"}, {outcome: "live start"}, {outcome: "live terminal"},
		{outcome: "absent"}, {outcome: "partial"}, {outcome: "read failed"},
		{outcome: "recorded", restarted: true}, {outcome: "absent", restarted: true},
		{outcome: "recorded", acknowledged: true}, {outcome: "absent", acknowledged: true},
		{outcome: "partial", acknowledged: true}, {outcome: "partial discard all", acknowledged: true},
		{outcome: "recorded", acknowledged: true, restarted: true}, {outcome: "absent", timedOut: true},
	} {
		name := tc.outcome
		if tc.acknowledged {
			name += " after ACK"
		}
		if tc.timedOut {
			name += " after live timeout"
		}
		if tc.restarted {
			name += " after restart"
		}
		t.Run(name, func(t *testing.T) {
			var h *threadHandle
			var first msp.TurnStartParams
			if tc.timedOut {
				var host *msptest.Host
				h, host, first = timeoutPumpAck(t)
				host.Close()
				h.hostLost(h.cl)
			} else {
				var disconnect func()
				h, first, disconnect = blockPumpAck(t, false, tc.acknowledged, !tc.acknowledged)
				disconnect()
			}
			outcome := tc.outcome
			if tc.restarted {
				h = &threadHandle{name: h.name, slotSid: h.slotSid, events: make(chan agents.Event, 64)}
			}

			host2, cl2 := msptest.New(t, msp.Handler{OnNotification: h.onNotify, OnRequest: h.onRequest})
			starts := recordStarts(host2)
			item := textItem("user-item", msp.ItemKindUserMessage, "second", 1)
			otherID := msp.NewCommandID()
			item.CommandID = &otherID // The same prompt under another command is not proof.
			var last *msp.LastTurn
			history := msp.SessionHistory{Mode: msp.HistoryModeInline, Items: []msp.Item{item}}
			switch outcome {
			case "recorded":
				item.CommandID = &first.CommandID
				history.Items = []msp.Item{item}
			case "terminal":
				last = &msp.LastTurn{TurnID: first.CommandID, Terminal: msp.TurnTerminalFailed}
			case "read terminal":
				history = msp.SessionHistory{Mode: msp.HistoryModeNone}
				host2.Handle(msp.MethodSessionRead, func(msptest.Message) (any, *msp.Error) {
					return msp.SessionReadResult{
						History:  msp.SessionHistory{Mode: msp.HistoryModeInline},
						LastTurn: &msp.LastTurn{TurnID: first.CommandID, Terminal: msp.TurnTerminalFailed},
					}, nil
				})
			case "partial", "partial discard all":
				history = msp.SessionHistory{Mode: msp.HistoryModeAnchoredSnapshot, Snapshot: &msp.ViewSnapshot{}}
			case "read failed":
				history = msp.SessionHistory{Mode: msp.HistoryModeNone}
				host2.Handle(msp.MethodSessionRead, func(msptest.Message) (any, *msp.Error) {
					return nil, &msp.Error{Code: -32603, Message: "history unavailable"}
				})
			}
			host2.Handle(msp.MethodSessionResume, func(msptest.Message) (any, *msp.Error) {
				switch outcome {
				case "live item":
					item.CommandID = &first.CommandID
					host2.Notify(msp.NotificationItemStarted, msp.ItemStartedParams{Item: item})
				case "live start":
					host2.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{
						SessionID: first.SessionID, CommandID: first.CommandID, TurnID: first.CommandID,
					})
				case "live terminal":
					host2.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{
						SessionID: first.SessionID, TurnID: first.CommandID, Terminal: msp.TurnTerminalCompleted,
					})
				}
				return msp.SessionResumeResult{
					Session: msp.Session{SessionID: first.SessionID}, History: history, LastTurn: last,
				}, nil
			})
			h.mu.Lock()
			h.cl = cl2
			h.mu.Unlock()
			if err := h.openSession(cl2, agents.ThreadSettings{}); err != nil {
				t.Fatal(err)
			}
			h.mu.Lock()
			h.alive = true
			h.mu.Unlock()
			if tc.restarted {
				if err := h.Send(memberInput("third", "cm-after-restart")); err != nil {
					t.Fatal(err)
				}
			}
			if outcome == "live start" {
				completed(t, h, host2, first.CommandID, msp.TurnTerminalCompleted, agents.TurnCompleted)
			}
			h.pump()

			if outcome == "partial discard all" {
				noStart(t, starts, "inconclusive history released the queue")
				stop, err := h.Interrupt(agents.InterruptOpts{DiscardQueue: true})
				if err != nil || stop.Discard == nil || stop.Discard.Reason != agents.DiscardUnconfirmed ||
					len(stop.Discard.Items) != 2 || stop.Discard.Items[0].Text != "second" || stop.Discard.Items[1].Text != "third" {
					t.Fatalf("stop = %+v, %v, want a warning on the combined discard in queue order", stop, err)
				}
				return
			}
			if outcome == "partial" || outcome == "read failed" {
				noStart(t, starts, "inconclusive history released the queue")
				h.mu.Lock()
				head := h.tq().Head()
				h.mu.Unlock()
				if head == nil || head.In.Prompt != "second" {
					t.Fatalf("head = %+v, want the original input held", head)
				}
				stop, err := h.Interrupt(agents.InterruptOpts{})
				if err != nil || stop.Discard == nil || stop.Discard.Reason != agents.DiscardUnconfirmed ||
					len(stop.Discard.Items) != 1 || stop.Discard.Items[0].Text != "second" {
					t.Fatalf("stop = %+v, %v, want the unconfirmed input kept for review", stop, err)
				}
			}
			if outcome == "absent" {
				retry := nextStart(t, starts)
				if *retry.Input[0].Text != "second" || retry.CommandID != first.CommandID {
					t.Fatalf("retry = %+v, want second with its original command ID %s", retry, first.CommandID)
				}
				completed(t, h, host2, retry.CommandID, msp.TurnTerminalCompleted, agents.TurnCompleted)
			}
			if next := nextStart(t, starts); *next.Input[0].Text != "third" || next.CommandID == first.CommandID {
				t.Fatalf("next start = %+v, want third under its own command ID", next)
			}
			if agents.HeldWaiting(h.name, "cm-second") {
				t.Fatal("a settled command still has a spool file")
			}
		})
	}
}

// A turn/started received before the ACK was lost already proves receipt.
func TestPumpDoesNotReplayAnObservedStartAfterDisconnect(t *testing.T) {
	h, _ := losePumpAck(t, true)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.unconfirmed != nil || h.tq().Head() != nil || h.tq().Len() != 1 || h.tq().Texts()[0] != "third" {
		t.Fatalf("queue = %q, want only the unsent input", h.tq().Texts())
	}
}

func losePumpAck(t *testing.T, observed bool) (*threadHandle, msp.TurnStartParams) {
	t.Helper()
	h, first, disconnect := blockPumpAck(t, observed, false, true)
	disconnect()
	return h, first
}

func blockPumpAck(t *testing.T, observed, acknowledge, loseHostFirst bool) (*threadHandle, msp.TurnStartParams, func()) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{name: "muse-ack-test"}
	host := newTestHandle(t, h)
	writeSession(h.slotSid, museSession{ID: h.sid, Path: "/tmp/muse.jsonl"})
	disconnected := make(chan struct{})
	closeHost := sync.OnceFunc(func() { close(disconnected) })
	host.Handle(msp.MethodTurnStart, func(msptest.Message) (any, *msp.Error) {
		<-disconnected
		if acknowledge {
			return msp.TurnStartResult{Disposition: msp.TurnStartDispositionStarted}, nil
		}
		host.Close()
		return nil, nil
	})
	t.Cleanup(closeHost)
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-1", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	running := status.LastTurnStart(h.slotSid)
	for _, in := range []agents.TurnInput{
		{Prompt: "second", ClientMessageID: "cm-second", Origin: agents.Origin{Kind: agents.OriginOperator}, Instr: "instr-second"},
		memberInput("third", "cm-third"),
	} {
		if err := h.Send(in); err != nil {
			t.Fatal(err)
		}
	}
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: "t-1", SessionID: h.sid, Terminal: msp.TurnTerminalCompleted})
	msg := host.WaitForMethod(msp.MethodTurnStart)
	var first msp.TurnStartParams
	if err := json.Unmarshal(msg.Params, &first); err != nil {
		t.Fatal(err)
	}
	// The turn/start on the wire does not mean t-1's end is recorded: a pump left over from
	// Send can send it while finishTurn is still writing. The event follows that write.
	waitEvent(t, h, agents.TurnCompleted)
	// Compared with t-1's own start: a start recorded for the input still out, ahead of t-1's
	// end, leaves the record idle and only shows here.
	if got := status.LastTurnStart(h.slotSid); running == "" || got != running {
		t.Fatalf("a turn/start that is only out moved the turn start from %q to %q", running, got)
	}
	if observed {
		started(t, h, host, first)
	}
	h.mu.Lock()
	done, cl := h.startDone, h.cl
	h.mu.Unlock()
	if loseHostFirst {
		h.hostLost(cl)
	}
	disconnect := func() {
		t.Helper()
		closeHost()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("pump did not settle the lost ACK")
		}
		if !loseHostFirst {
			host.Close()
			h.hostLost(cl)
		}
	}
	return h, first, disconnect
}

func TestPumpKeepsQueueWhenHostLossWinsAckRace(t *testing.T) {
	h, first, deliverAck := blockPumpAck(t, false, true, true)
	deliverAck()
	h.mu.Lock()
	defer h.mu.Unlock()
	left := h.tq().Texts()
	if h.unconfirmed == nil || h.unconfirmed.CommandID != first.CommandID || h.starting != "" || h.tq().Head() == nil || len(left) != 2 ||
		left[0] != "second" || left[1] != "third" {
		t.Fatalf("queue = %v, pending = %+v, want the acknowledged input held at the head", left, h.unconfirmed)
	}
}

func TestPumpHoldsLiveStartAfterAckTimeout(t *testing.T) {
	for _, outcome := range []string{"late start", "late terminal", "terminal during foreign turn", "stop before late start", "stop then disconnect"} {
		t.Run(outcome, func(t *testing.T) {
			h, host, first := timeoutPumpAck(t)
			starts := recordStarts(host)
			acceptInterrupts(host)
			if outcome == "stop before late start" || outcome == "stop then disconnect" {
				if res, err := h.Interrupt(agents.InterruptOpts{}); err != nil || res.Stop != agents.StopFirst || res.Discard != nil {
					t.Fatalf("stop = %+v, %v, want a stop pending on the unconfirmed command", res, err)
				}
			}
			// Unrelated notifications cannot prove receipt or release the timed-out start.
			host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{SessionID: h.sid, TurnID: "foreign"})
			waitEvent(t, h, agents.TurnRunning)
			if outcome == "terminal during foreign turn" {
				h.finishTurn(msp.TurnCompletedParams{SessionID: h.sid, TurnID: first.CommandID, Terminal: msp.TurnTerminalCompleted})
				h.mu.Lock()
				running, turnID, pending := h.running, h.turnID, h.unconfirmed
				h.mu.Unlock()
				if !running || turnID != "foreign" || pending != nil {
					t.Fatalf("turn = %q, running = %t, pending = %+v, want only the foreign turn to continue", turnID, running, pending)
				}
			}
			noStart(t, starts, "the queue advanced while the foreign turn was running")
			completed(t, h, host, "foreign", msp.TurnTerminalCompleted, agents.TurnCompleted)
			if outcome == "terminal during foreign turn" {
				next := nextStart(t, starts)
				if *next.Input[0].Text != "third" {
					t.Fatalf("next = %+v, want third after the foreign turn finished", next)
				}
				completed(t, h, host, next.CommandID, msp.TurnTerminalCompleted, agents.TurnCompleted)
				return
			}
			noStart(t, starts, "the queue overtook a start whose ACK timed out")
			if len(host.Received()) != 1 {
				t.Fatalf("requests = %+v, want only the timed-out start", host.Received())
			}
			if outcome == "stop then disconnect" {
				host.Close()
				h.hostLost(h.cl)
				h.mu.Lock()
				discards, left := h.tq().Discards(), h.tq().Texts()
				h.mu.Unlock()
				if len(discards) != 1 || discards[0].Reason != agents.DiscardUnconfirmed ||
					len(discards[0].Items) != 1 || discards[0].Items[0].Text != "second" ||
					len(left) != 1 || left[0] != "third" {
					t.Fatalf("discards = %+v, queue = %q, want the stopped input retained for review", discards, left)
				}
				return
			}
			switch outcome {
			case "late start":
				started(t, h, host, first)
				noStart(t, starts, "the queue advanced before the confirmed turn completed")
			case "stop before late start":
				host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{SessionID: h.sid, CommandID: first.CommandID, TurnID: first.CommandID})
				waitEvent(t, h, agents.TurnInterrupting)
				var interrupt msp.TurnInterruptParams
				if err := json.Unmarshal(host.WaitForMethod(msp.MethodTurnInterrupt).Params, &interrupt); err != nil || str(interrupt.TurnID) != first.CommandID {
					t.Fatalf("interrupt = %+v, %v, want the late turn", interrupt, err)
				}
			}
			completed(t, h, host, first.CommandID, msp.TurnTerminalCompleted, agents.TurnCompleted)
			next := nextStart(t, starts)
			if *next.Input[0].Text != "third" || next.CommandID == first.CommandID || agents.HeldWaiting(h.name, "cm-second") {
				t.Fatalf("next = %+v, want third after the timed-out command is settled", next)
			}
			completed(t, h, host, next.CommandID, msp.TurnTerminalCompleted, agents.TurnCompleted)
		})
	}
}

func timeoutPumpAck(t *testing.T) (*threadHandle, *msptest.Host, msp.TurnStartParams) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{name: "muse-timeout-test", startAckTimeout: 50 * time.Millisecond}
	host := newTestHandle(t, h)
	writeSession(h.slotSid, museSession{ID: h.sid, Path: "/tmp/muse.jsonl"})
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{SessionID: h.sid, TurnID: "first"})
	waitEvent(t, h, agents.TurnRunning)
	for _, in := range []agents.TurnInput{memberInput("second", "cm-second"), memberInput("third", "cm-third")} {
		if err := h.Send(in); err != nil {
			t.Fatal(err)
		}
	}
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: "first", SessionID: h.sid, Terminal: msp.TurnTerminalCompleted})
	var first msp.TurnStartParams
	if err := json.Unmarshal(waitSent(t, host, isMethod(msp.MethodTurnStart)).Params, &first); err != nil {
		t.Fatal(err)
	}
	// In either order: a pump left over from Send can time out before first's end is announced.
	want := map[agents.TurnState]bool{agents.TurnCompleted: true, agents.TurnFailed: true}
	for deadline := time.After(5 * time.Second); len(want) > 0; {
		select {
		case ev := <-h.events:
			delete(want, ev.TurnState)
		case <-deadline:
			t.Fatalf("no event with state %v arrived", want)
		}
	}
	h.mu.Lock()
	pending, head := h.unconfirmed, h.tq().Head()
	h.mu.Unlock()
	if pending == nil || pending.CommandID != first.CommandID || head == nil || head.In.Prompt != "second" || !h.Alive() {
		t.Fatalf("pending = %+v, head = %+v, want the timed-out command at the live head", pending, head)
	}
	return h, host, first
}

func TestPumpKeepsLiveUnconfirmedStartOnTeardown(t *testing.T) {
	h, host, first := timeoutPumpAck(t)
	if err := h.interruptAll(); err != nil {
		t.Fatal(err)
	}
	host.Close()
	h.hostLost(h.cl)
	restarted := &threadHandle{name: h.name}
	start := restarted.tq().RestoreUnconfirmedStart()
	if start == nil || start.CommandID != first.CommandID || restarted.tq().Head().In.Prompt != "second" {
		t.Fatalf("restored = %+v, want the original command after teardown", start)
	}
}

func TestSpawnKeepsUnconfirmedStartAcrossAgentRestart(t *testing.T) {
	h, first, disconnect := blockPumpAck(t, false, false, true)
	marker := filepath.Join(t.TempDir(), "spawned")
	fake := filepath.Join(t.TempDir(), "fake-muse")
	script := fmt.Sprintf(`#!/bin/sh
touch %q
IFS= read -r request || exit 1
printf '%%s\n' '{"jsonrpc":"2.0","id":1,"result":{}}'
IFS= read -r initialized || exit 1
IFS= read -r resume || exit 1
printf '%%s\n' '{"jsonrpc":"2.0","id":2,"result":{"session":{"sessionId":%q},"history":{"mode":"anchoredSnapshot","snapshot":{}}}}'
while IFS= read -r request; do
  exit 2
done
`, marker, first.SessionID)
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_MUSE_BIN", fake)
	h.dir = t.TempDir()
	removeHost := func(h *threadHandle) {
		if stop := h.Down(); stop != nil {
			stop()
		}
	}
	errs := make(chan error, 1)
	go func() { errs <- h.spawn(agents.ThreadSettings{}) }()
	defer func() {
		disconnect()
		removeHost(h)
	}()
	// The old client has been declared dead but the caller still awaits its connection verdict.
	select {
	case err := <-errs:
		t.Fatalf("spawn returned before the old call settled: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("replacement process started before the old ACK settled: %v", err)
	}
	disconnect()
	select {
	case err := <-errs:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replacement host did not start")
	}
	waitEvent(t, h, agents.TurnFailed)
	removeHost(h)
	if !agents.HeldWaiting(h.name, "cm-second") {
		t.Fatal("the operator input did not survive shutdown")
	}

	restarted := &threadHandle{name: h.name, slotSid: h.slotSid, dir: h.dir, events: make(chan agents.Event, 64)}
	if err := restarted.spawn(agents.ThreadSettings{}); err != nil {
		t.Fatal(err)
	}
	defer removeHost(restarted)
	waitEvent(t, restarted, agents.TurnFailed)
	agents.DeliverHeld(restarted.name, restarted)
	restarted.mu.Lock()
	pending, head, queued := restarted.unconfirmed, restarted.tq().Head(), restarted.tq().Len()
	restarted.mu.Unlock()
	if pending == nil || pending.CommandID != first.CommandID || pending.SessionID != first.SessionID ||
		head == nil || head.In.Prompt != "second" || head.In.Instr != "instr-second" || queued != 0 {
		t.Fatalf("restored %v, %v, queued %d, want the original committed operator input", pending, head, queued)
	}
	var dropped agents.HeldDrop
	previous := agents.OnHeldDropped
	agents.OnHeldDropped = func(d agents.HeldDrop) { dropped = d }
	t.Cleanup(func() { agents.OnHeldDropped = previous })
	stop, err := restarted.Interrupt(agents.InterruptOpts{})
	if err != nil || stop.Discard == nil || dropped.Instr != "instr-second" ||
		dropped.Reason != agents.DropDeliveryUnconfirmed || agents.HeldWaiting(restarted.name, "cm-second") {
		t.Fatalf("stop = %+v, %v, drop = %+v, want the operator's unconfirmed delivery reported", stop, err, dropped)
	}
}

// A stop that arrives while the input's turn/start is in flight has no turn to interrupt yet;
// it lands on the turn as soon as the host reports it started, exactly once however many times
// it was pressed in the gap.
func TestStopInTheStartGapInterruptsTheTurnOnArrival(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	acceptInterrupts(host)
	if err := h.Send(memberInput("in flight", "cm-flight")); err != nil {
		t.Fatal(err)
	}
	p := nextStart(t, starts)
	for i := 0; i < 2; i++ {
		res, err := h.Interrupt(agents.InterruptOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if res.Stop != agents.StopFirst {
			t.Fatalf("stop %d = %s, want first", i+1, res.Stop)
		}
	}
	if n := interrupts(host); n != 0 {
		t.Fatalf("%d turn/interrupt sent before the turn existed", n)
	}
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{CommandID: p.CommandID, TurnID: p.CommandID, SessionID: h.sid})
	m := waitSent(t, host, isMethod(msp.MethodTurnInterrupt))
	var ip msp.TurnInterruptParams
	json.Unmarshal(m.Params, &ip)
	if ip.TurnID == nil || *ip.TurnID != p.CommandID {
		t.Fatalf("turn/interrupt targeted %v, want %s", ip.TurnID, p.CommandID)
	}
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: p.CommandID, SessionID: h.sid, Terminal: msp.TurnTerminalCancelled})
	waitEvent(t, h, agents.TurnCancelled)
	time.Sleep(100 * time.Millisecond)
	if n := interrupts(host); n != 1 {
		t.Fatalf("%d turn/interrupt sent, want exactly 1", n)
	}
}

// Input in flight while no other turn runs is the turn being stopped (ADR 0105 decision 1),
// whoever sent it: a peer message is stopped like the member's own.
func TestStopInTheStartGapStopsPeerInputToo(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	acceptInterrupts(host)
	if err := h.Send(peerInput("from a peer", "cm-peer")); err != nil {
		t.Fatal(err)
	}
	p := nextStart(t, starts)
	if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
		t.Fatal(err)
	}
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{CommandID: p.CommandID, TurnID: p.CommandID, SessionID: h.sid})
	waitSent(t, host, isMethod(msp.MethodTurnInterrupt))
}
