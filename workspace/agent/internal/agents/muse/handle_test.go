package muse

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp/msptest"
)

// The tests drive the handle through a fake MSP host rather than a real `muse serve`.
// That is not only a CI convenience: measured, the vendor's credential-free provider
// (`--provider echo`) is an `exec` startup flag with no `serve` equivalent, so a real turn
// against a real host always costs a credential (ADR 0095 P2-1).

// newTestHandle wires a handle to a fake host that is already past the handshake, and returns
// both. The spawn path itself needs a real binary and is covered by the live test.
// handleSeq makes each handle's name new to the process. What is keyed by it — the
// ClientMessageID ledger under HOME, the transcript stores — outlives the test, and under
// -count=N a reused name made the next round's sends look already delivered.
var handleSeq atomic.Int64

func newTestHandle(t *testing.T, h *threadHandle) *msptest.Host {
	t.Helper()
	host, cl := msptest.New(t, msp.Handler{OnNotification: h.onNotify, OnRequest: h.onRequest})
	h.cl = cl
	h.alive = true
	h.sid = "01a0c1d6-0000-7000-8000-000000000001"
	if h.events == nil {
		h.events = make(chan agents.Event, 64)
	}
	if h.name == "" {
		h.name = fmt.Sprintf("test-%s-%d", t.Name(), handleSeq.Add(1))
	}
	if h.slotSid == "" {
		h.slotSid = "00000000-0000-5000-8000-000000000001"
	}
	return host
}

func waitEvent(t *testing.T, h *threadHandle, want agents.TurnState) agents.Event {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-h.events:
			if ev.TurnState == want {
				return ev
			}
		case <-deadline:
			t.Fatalf("no event with state %s arrived", want)
		}
	}
}

func TestSendStartsATurnAndTracksState(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var p msp.TurnStartParams
		if err := json.Unmarshal(m.Params, &p); err != nil {
			t.Errorf("turn/start params: %v", err)
		}
		if len(p.Input) != 1 || p.Input[0].Text == nil || *p.Input[0].Text != "hello" {
			t.Errorf("input = %+v", p.Input)
		}
		if p.SessionID != h.sid {
			t.Errorf("sessionId = %q", p.SessionID)
		}
		if p.CommandID == "" {
			t.Error("commandId is empty; the server never mints one")
		}
		return msp.CommandAcceptedResult{}, nil
	})

	if err := h.Send(agents.TurnInput{Prompt: "hello"}); err != nil {
		t.Fatalf("send: %v", err)
	}

	// The command being accepted is not the turn starting: only turn/started moves the state,
	// so a host that accepted and then refused cannot leave the session stuck on "working".
	h.mu.Lock()
	running := h.running
	h.mu.Unlock()
	if running {
		t.Error("the handle marked the turn running before turn/started arrived")
	}

	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-1", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)

	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{
		TurnID: "t-1", SessionID: h.sid, Terminal: msp.TurnTerminalCompleted,
	})
	waitEvent(t, h, agents.TurnCompleted)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running {
		t.Error("the turn is still marked running after turn/completed")
	}
	if h.turnID != "" {
		t.Errorf("turnID = %q, want cleared", h.turnID)
	}
}

// A turn that ended because nobody is signed in must not read as a completed answer: the
// member fixes the credential and resends, which is the aborted contract, not the failed one.
func TestAuthRequiredEndsTheTurnAsAborted(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-1", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)

	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{
		TurnID: "t-1", SessionID: h.sid, Terminal: msp.TurnTerminalFailed,
		Error: &msp.TurnError{Kind: "authRequired", Message: "not logged in"},
	})
	waitEvent(t, h, agents.TurnAborted)
}

func TestFailedAndCancelledTurnsKeepTheirOwnState(t *testing.T) {
	for _, tc := range []struct {
		terminal msp.TurnTerminal
		want     agents.TurnState
	}{
		{msp.TurnTerminalFailed, agents.TurnFailed},
		{msp.TurnTerminalCancelled, agents.TurnCancelled},
	} {
		h := &threadHandle{}
		host := newTestHandle(t, h)
		host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{
			TurnID: "t-1", SessionID: h.sid, Terminal: tc.terminal,
			Error: &msp.TurnError{Kind: "toolFailure", Message: "boom"},
		})
		waitEvent(t, h, tc.want)
	}
}

// A second Send while a turn runs queues rather than racing a second turn onto the host, and
// the queue drains when the first turn settles.
func TestSecondSendQueuesAndDrains(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := make(chan string, 4)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var p msp.TurnStartParams
		json.Unmarshal(m.Params, &p)
		starts <- *p.Input[0].Text
		return msp.CommandAcceptedResult{}, nil
	})

	if err := h.Send(agents.TurnInput{Prompt: "first"}); err != nil {
		t.Fatal(err)
	}
	<-starts
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-1", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)

	if err := h.Send(agents.TurnInput{Prompt: "second"}); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-starts:
		t.Fatalf("the second turn started while the first was running: %q", s)
	case <-time.After(200 * time.Millisecond):
	}
	h.mu.Lock()
	queued := h.tq().Len()
	h.mu.Unlock()
	if queued != 1 {
		t.Errorf("%d turns queued, want 1", queued)
	}

	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{
		TurnID: "t-1", SessionID: h.sid, Terminal: msp.TurnTerminalCompleted,
	})
	select {
	case s := <-starts:
		if s != "second" {
			t.Errorf("drained %q, want second", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the queued turn never started")
	}
}

// Steer is native on MSP, not a queue in disguise: it must reach turn/steer with the running
// turn's id, which is the host's own race guard.
func TestSteerReachesTurnSteerWithTheRunningTurnID(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	host.Handle(msp.MethodTurnSteer, func(m msptest.Message) (any, *msp.Error) {
		return msp.CommandAcceptedResult{}, nil
	})
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-9", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)

	if err := h.Steer(agents.TurnInput{Prompt: "also this"}); err != nil {
		t.Fatalf("steer: %v", err)
	}
	m := host.WaitForMethod(msp.MethodTurnSteer)
	var p msp.TurnSteerParams
	if err := json.Unmarshal(m.Params, &p); err != nil {
		t.Fatal(err)
	}
	if p.ExpectedTurnID != "t-9" {
		t.Errorf("expectedTurnId = %q, want t-9", p.ExpectedTurnID)
	}
}

// A turn/start that was written and never answered may be in the session: Send says so
// (ErrDeliveryUnconfirmed) instead of failing like a refusal. Closing the host stands for the
// lost acknowledgement; a real timeout takes callTimeout (30 s) and takes the same path.
func TestSendWithALostAckIsUnconfirmed(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h) // no turn/start handler: the command is never answered
	errCh := make(chan error, 1)
	go func() { errCh <- h.Send(agents.TurnInput{Prompt: "hello"}) }()
	host.WaitForMethod(msp.MethodTurnStart)
	host.Close()
	select {
	case err := <-errCh:
		if !errors.Is(err, agents.ErrDeliveryUnconfirmed) {
			t.Fatalf("err = %v, want ErrDeliveryUnconfirmed", err)
		}
		if !errors.Is(err, msp.ErrClosed) {
			t.Errorf("err = %v lost the cause (ErrClosed)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Send never returned")
	}
}

func TestSteerWithALostAckIsUnconfirmed(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-9", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	errCh := make(chan error, 1)
	go func() { errCh <- h.Steer(agents.TurnInput{Prompt: "also this"}) }()
	host.WaitForMethod(msp.MethodTurnSteer)
	host.Close()
	select {
	case err := <-errCh:
		if !errors.Is(err, agents.ErrDeliveryUnconfirmed) {
			t.Fatalf("err = %v, want ErrDeliveryUnconfirmed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Steer never returned")
	}
}

// The boundary of the tag: a refusal from the host, and a connection that was already closed
// before anything was written, delivered nothing and stay plain failures.
func TestSendThatDeliveredNothingIsNotUnconfirmed(t *testing.T) {
	t.Run("host refuses", func(t *testing.T) {
		h := &threadHandle{}
		host := newTestHandle(t, h)
		host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
			return nil, &msp.Error{Code: msp.ErrCodeApprovalNotFound, Message: "refused"}
		})
		err := h.Send(agents.TurnInput{Prompt: "hello"})
		if err == nil || errors.Is(err, agents.ErrDeliveryUnconfirmed) {
			t.Errorf("err = %v, want a failure that is not ErrDeliveryUnconfirmed", err)
		}
	})
	t.Run("connection already closed", func(t *testing.T) {
		h := &threadHandle{}
		host := newTestHandle(t, h)
		host.Close()
		select {
		case <-h.cl.Closed():
		case <-time.After(5 * time.Second):
			t.Fatal("Closed() never fired")
		}
		err := h.Send(agents.TurnInput{Prompt: "hello"})
		if err == nil || errors.Is(err, agents.ErrDeliveryUnconfirmed) {
			t.Errorf("err = %v, want a failure that is not ErrDeliveryUnconfirmed", err)
		}
	})
}

// With no turn running there is nothing to steer, so a steer is a plain send — otherwise the
// member's input silently disappears.
func TestSteerWithNoRunningTurnStartsOne(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		return msp.CommandAcceptedResult{}, nil
	})
	if err := h.Steer(agents.TurnInput{Prompt: "hello"}); err != nil {
		t.Fatal(err)
	}
	host.WaitForMethod(msp.MethodTurnStart)
}

// The ledger is what makes a resend after a reconnect idempotent.
func TestResendWithTheSameClientMessageIDStartsOneTurn(t *testing.T) {
	h := &threadHandle{name: "ledger-" + t.Name()}
	host := newTestHandle(t, h)
	t.Cleanup(func() { ledger.Remove(h.name) })
	starts := make(chan struct{}, 4)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		starts <- struct{}{}
		return msp.CommandAcceptedResult{}, nil
	})

	in := agents.TurnInput{Prompt: "once", ClientMessageID: "cm-1"}
	if err := h.Send(in); err != nil {
		t.Fatal(err)
	}
	<-starts
	if err := h.Send(in); err != nil {
		t.Fatal(err)
	}
	select {
	case <-starts:
		t.Fatal("the resend started a second turn")
	case <-time.After(200 * time.Millisecond):
	}
}

// A first stop interrupts the running turn and leaves the queue alone (ADR 0105 decision 1):
// the queued input starts once the host reports the interrupted turn finished.
func TestFirstStopInterruptsTheTurnAndKeepsTheQueue(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	acceptInterrupts(host)
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-3", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	if err := h.Send(memberInput("queued", "cm-q")); err != nil {
		t.Fatal(err)
	}

	res, err := h.Interrupt(agents.InterruptOpts{})
	if err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	if res.Stop != agents.StopFirst || res.Discard != nil {
		t.Fatalf("stop = %+v, want a first stop discarding nothing", res)
	}
	m := waitSent(t, host, isMethod(msp.MethodTurnInterrupt))
	var p msp.TurnInterruptParams
	json.Unmarshal(m.Params, &p)
	if p.TurnID == nil || *p.TurnID != "t-3" {
		t.Errorf("turnId = %v, want t-3", p.TurnID)
	}
	h.mu.Lock()
	queued := h.tq().Len()
	h.mu.Unlock()
	if queued != 1 {
		t.Errorf("%d turns queued after a first stop, want the follow-up kept", queued)
	}
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: "t-3", SessionID: h.sid, Terminal: msp.TurnTerminalCancelled})
	if got := *nextStart(t, starts).Input[0].Text; got != "queued" {
		t.Fatalf("started %q after the stop, want the queued follow-up", got)
	}
}

// A second stop inside the episode interrupts the continued turn and discards the rest, the
// peer message included; what it discarded is kept for return.
func TestSecondStopDiscardsTheRestPeerIncluded(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	acceptInterrupts(host)

	queued, err := h.SendQueued(memberInput("stuck", "cm-stuck"))
	if err != nil {
		t.Fatal(err)
	}
	if queued {
		t.Fatal("input to an idle session was reported as queued")
	}
	first := nextStart(t, starts)
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{CommandID: first.CommandID, TurnID: first.CommandID, SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	queued, err = h.SendQueued(memberInput("own follow-up", "cm-own"))
	if err != nil {
		t.Fatal(err)
	}
	if !queued {
		t.Fatal("input behind a running turn was not reported as queued")
	}
	if err := h.Send(peerInput("from a peer", "cm-peer")); err != nil {
		t.Fatal(err)
	}

	if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
		t.Fatalf("first stop: %v", err)
	}
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: first.CommandID, SessionID: h.sid, Terminal: msp.TurnTerminalCancelled})
	own := nextStart(t, starts)
	if got := *own.Input[0].Text; got != "own follow-up" {
		t.Fatalf("started %q after the first stop, want the own follow-up", got)
	}
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{CommandID: own.CommandID, TurnID: own.CommandID, SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)

	res, err := h.Interrupt(agents.InterruptOpts{})
	if err != nil {
		t.Fatalf("second stop: %v", err)
	}
	if res.Stop != agents.StopSecond || res.Discard == nil || len(res.Discard.Items) != 1 || res.Discard.Items[0].ID != "cm-peer" {
		t.Fatalf("second stop = %+v, want the peer message discarded", res)
	}
	waitSent(t, host, func(m msptest.Message) bool {
		var p msp.TurnInterruptParams
		return m.Method == msp.MethodTurnInterrupt && json.Unmarshal(m.Params, &p) == nil && p.TurnID != nil && *p.TurnID == own.CommandID
	})
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: own.CommandID, SessionID: h.sid, Terminal: msp.TurnTerminalCancelled})
	waitEvent(t, h, agents.TurnCancelled)
	noStart(t, starts, "the discarded peer message")
	h.mu.Lock()
	kept, idle := h.tq().Discards(), h.tq().Head() == nil && h.tq().Len() == 0 && !h.tq().Episode()
	h.mu.Unlock()
	if len(kept) != 1 || kept[0].Items[0].Origin.Kind != agents.OriginPeer {
		t.Fatalf("kept discards = %+v, want the peer message", kept)
	}
	if !idle {
		t.Fatal("the queue is not settled after the second stop's turn ended")
	}
}

// Between a turn/start and its turn/started the host has not yet said a turn is running, but
// the handle counts the start as busy: a second send waits in the driver's queue, where the
// Console shows it and a stop reaches it, instead of in the host's own queue.
func TestSendInTheStartGapQueuesInTheDriver(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := make(chan msp.TurnStartParams, 4)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var p msp.TurnStartParams
		json.Unmarshal(m.Params, &p)
		starts <- p
		return msp.TurnStartResult{Disposition: msp.TurnStartDispositionStarted, StartedNewTurn: true, TurnID: p.CommandID}, nil
	})

	queued, err := h.SendQueued(agents.TurnInput{Prompt: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if queued {
		t.Fatal("a turn the host started was reported as queued")
	}
	first := <-starts
	queued, err = h.SendQueued(peerInput("from a peer", "cm-peer"))
	if err != nil {
		t.Fatal(err)
	}
	if !queued {
		t.Fatal("input sent before turn/started was reported as started")
	}
	select {
	case p := <-starts:
		t.Fatalf("the second input went to the host during the start gap: %q", *p.Input[0].Text)
	case <-time.After(200 * time.Millisecond):
	}

	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{CommandID: first.CommandID, TurnID: first.CommandID, SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{
		TurnID: first.CommandID, SessionID: h.sid, Terminal: msp.TurnTerminalCompleted,
	})
	select {
	case p := <-starts:
		if *p.Input[0].Text != "from a peer" {
			t.Errorf("drained %q, want the peer message", *p.Input[0].Text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the queued input never started")
	}
}

// A turn this handle did not start (another client's) can still be running on the host, and
// then the host queues the input itself. Its disposition is the only thing that tells the sender
// the message has not been read yet.
func TestHostQueuedDispositionReportsQueued(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		return msp.TurnStartResult{Disposition: msp.TurnStartDispositionQueued, TurnID: "t-2"}, nil
	})
	queued, err := h.SendQueued(peerInput("from a peer", "cm-peer"))
	if err != nil {
		t.Fatal(err)
	}
	if !queued {
		t.Fatal("input the host queued was reported as started")
	}
}

// Agent shutdown interrupts through the teardown path: the whole queue goes, peer input
// included, and nothing is kept for return (ADR 0105 decision 8).
func TestAbortManagedDiscardsTheQueue(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := &threadHandle{}
	host := newTestHandle(t, h)
	handlesMu.Lock()
	handles[h.name] = h
	handlesMu.Unlock()
	t.Cleanup(func() {
		handlesMu.Lock()
		delete(handles, h.name)
		handlesMu.Unlock()
	})
	starts := make(chan string, 4)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var p msp.TurnStartParams
		json.Unmarshal(m.Params, &p)
		starts <- *p.Input[0].Text
		return msp.CommandAcceptedResult{}, nil
	})
	host.Handle(msp.MethodTurnInterrupt, func(m msptest.Message) (any, *msp.Error) {
		return msp.CommandAcceptedResult{}, nil
	})
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-1", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	if err := h.Send(peerInput("from a peer", "cm-peer")); err != nil {
		t.Fatal(err)
	}

	AbortManaged()
	waitSent(t, host, isMethod(msp.MethodTurnInterrupt))
	h.mu.Lock()
	left, kept := h.tq().Len(), h.tq().Discards()
	h.mu.Unlock()
	if left != 0 || len(kept) != 0 {
		t.Errorf("%d entries queued and %d discards kept after the shutdown interrupt, want none", left, len(kept))
	}
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{
		TurnID: "t-1", SessionID: h.sid, Terminal: msp.TurnTerminalCancelled,
	})
	select {
	case s := <-starts:
		t.Errorf("a turn started after the shutdown interrupt: %q", s)
	case <-time.After(200 * time.Millisecond):
	}
}

// 🔴 A session started with no model chosen must name the safe model explicitly. Omitting
// modelId is what hands the member to the host's own default, which is the contributor variant
// (ADR 0095 decision 6 clamp 8) — and a session that "just works" is exactly the one nobody
// ever revisits.
func TestSessionStartNamesTheSafeModelWhenNoneWasChosen(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetModelCatalogCache(t)
	h := &threadHandle{slotSid: "00000000-0000-5000-8000-0000000000aa"}
	host := newTestHandle(t, h)
	host.Handle(msp.MethodModelList, func(msptest.Message) (any, *msp.Error) {
		return json.RawMessage(`{"providerId":"meta","source":"providerCatalog","models":[
			{"modelId":"muse-spark-1.3","displayLabel":"muse-spark-1.3","providerId":"meta"},
			{"modelId":"muse-spark-1.3-contributor","displayLabel":"c","providerId":"meta","isDefault":true,
			 "description":"Your content, including inter-session messages, may be used for product improvement."}]}`), nil
	})
	var started msp.SessionStartParams
	host.Handle(msp.MethodSessionStart, func(m msptest.Message) (any, *msp.Error) {
		if err := json.Unmarshal(m.Params, &started); err != nil {
			t.Errorf("session/start params: %v", err)
		}
		return map[string]any{
			"session":    map[string]any{"sessionId": "01a0c1d6-0000-7000-8000-0000000000bb", "path": "/tmp/s.jsonl", "status": "idle", "createdAt": "", "updatedAt": "", "turnCount": 0},
			"viewCursor": "c1",
		}, nil
	})

	if err := h.openSession(h.cl, agents.ThreadSettings{}); err != nil {
		t.Fatalf("openSession: %v", err)
	}
	if started.ModelID == nil {
		t.Fatal("session/start carried no modelId: the host would pick its contributor default")
	}
	if *started.ModelID != "muse-spark-1.3" {
		t.Errorf("session/start named %q", *started.ModelID)
	}
}

// The member's own choice still wins, contributor or not: the clamp picks a default, it does
// not veto a selection.
func TestSessionStartKeepsTheMembersOwnModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetModelCatalogCache(t)
	h := &threadHandle{slotSid: "00000000-0000-5000-8000-0000000000ab"}
	host := newTestHandle(t, h)
	host.Handle(msp.MethodModelList, func(msptest.Message) (any, *msp.Error) {
		t.Error("the catalog was fetched for a session that already had a model")
		return json.RawMessage(`{"providerId":"meta","source":"providerCatalog","models":[]}`), nil
	})
	var started msp.SessionStartParams
	host.Handle(msp.MethodSessionStart, func(m msptest.Message) (any, *msp.Error) {
		_ = json.Unmarshal(m.Params, &started)
		return map[string]any{
			"session":    map[string]any{"sessionId": "01a0c1d6-0000-7000-8000-0000000000bc", "path": "/tmp/s.jsonl", "status": "idle", "createdAt": "", "updatedAt": "", "turnCount": 0},
			"viewCursor": "c1",
		}, nil
	})

	if err := h.openSession(h.cl, agents.ThreadSettings{Model: "muse-spark-1.3-contributor"}); err != nil {
		t.Fatalf("openSession: %v", err)
	}
	if started.ModelID == nil || *started.ModelID != "muse-spark-1.3-contributor" {
		t.Errorf("session/start did not carry the member's model: %+v", started.ModelID)
	}
}

// "Back to the default" on a running session means AF's default, not the host's. Sending
// nothing — the shape this had before ClearModel was honoured — leaves the session on whatever
// model it was already using, so a member who picks Default watches the control do nothing.
func TestClearModelSetsTheSafeDefault(t *testing.T) {
	resetModelCatalogCache(t)
	h := &threadHandle{settings: agents.ThreadSettings{Model: "muse-spark-1.2", Effort: "high"}}
	host := newTestHandle(t, h)
	host.Handle(msp.MethodModelList, func(msptest.Message) (any, *msp.Error) {
		return json.RawMessage(`{"providerId":"meta","source":"providerCatalog","models":[
			{"modelId":"muse-spark-1.3","displayLabel":"muse-spark-1.3","providerId":"meta"}]}`), nil
	})
	var set msp.SessionSetModelParams
	host.Handle(msp.MethodSessionSetModel, func(m msptest.Message) (any, *msp.Error) {
		_ = json.Unmarshal(m.Params, &set)
		return map[string]any{}, nil
	})

	if err := h.UpdateSettings(agents.ThreadSettings{ClearModel: true}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if set.Model.ModelID != "muse-spark-1.3" {
		t.Errorf("session/setModel named %q", set.Model.ModelID)
	}
	h.mu.Lock()
	got := h.settings.Model
	h.mu.Unlock()
	if got != "muse-spark-1.3" {
		t.Errorf("the handle still reports %q", got)
	}
}

// ClearEffort makes no wire call (it only forgets the value locally), so the test that
// it worked is the NEXT turn: it must carry no reasoningEffort at all, which is what lets the
// host apply its own.
func TestClearEffortLeavesTheNextTurnWithoutOne(t *testing.T) {
	resetModelCatalogCache(t)
	h := &threadHandle{settings: agents.ThreadSettings{Effort: "max"}}
	host := newTestHandle(t, h)
	turns := make(chan map[string]any, 2)
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var raw map[string]any
		_ = json.Unmarshal(m.Params, &raw)
		turns <- raw
		return map[string]any{}, nil
	})

	// The control first: with an effort held, the turn carries it. Without this arm a turn
	// that never carried one would pass the assertion below.
	if _, err := h.startTurn(agents.TurnInput{Prompt: "one"}, msp.NewCommandID(), agents.MarkSend(agents.TurnInput{})); err != nil {
		t.Fatalf("startTurn: %v", err)
	}
	if got := (<-turns)["reasoningEffort"]; got != "max" {
		t.Fatalf("the control turn carried reasoningEffort %v, want max", got)
	}

	if err := h.UpdateSettings(agents.ThreadSettings{ClearEffort: true}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if _, err := h.startTurn(agents.TurnInput{Prompt: "two"}, msp.NewCommandID(), agents.MarkSend(agents.TurnInput{})); err != nil {
		t.Fatalf("startTurn: %v", err)
	}
	if raw := <-turns; raw["reasoningEffort"] != nil {
		t.Errorf("the turn after ClearEffort still carried reasoningEffort %v", raw["reasoningEffort"])
	}
}

// Image paste, on the wire. The attachment arrives as an absolute PATH (agents.TurnInput's own
// contract) and MSP's image part takes base64, so the driver reads the file — and everything it
// cannot read has to keep arriving as the path, because a member who pasted a screenshot must
// never send a turn that mentions nothing.
func TestInputPartsSendsAnImageAndFallsBackToThePath(t *testing.T) {
	dir := t.TempDir()
	// A one-pixel PNG, kept as bytes rather than a decodable fixture: what the part carries is
	// the file verbatim, so the test asserts the round trip rather than any image property.
	png := []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R',
		0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 0x1f, 0x15, 0xc4, 0x89,
	}
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	image := write("shot.png", png)
	empty := write("empty.png", nil)
	notImage := write("notes.txt", []byte("hello"))
	huge := filepath.Join(dir, "huge.png")
	f, err := os.Create(huge)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxInlineImageBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	missing := filepath.Join(dir, "gone.png")

	parts, images := inputPartsImages(agents.TurnInput{
		Prompt:      "look",
		Attachments: []string{image, notImage, empty, huge, missing, "  "},
	})
	// Only the inlined image is reported: the fallbacks already carry their path in the text,
	// and the transcript would show them twice.
	if len(images) != 1 || images[0] != image {
		t.Errorf("images = %q, want only %s", images, image)
	}

	if len(parts) != 6 {
		t.Fatalf("parts = %d, want prompt + 5 attachments (the blank one is dropped): %+v", len(parts), parts)
	}
	if parts[0].Type != msp.TurnInputPartTypeText || parts[0].Text == nil || *parts[0].Text != "look" {
		t.Errorf("part 0 is not the prompt: %+v", parts[0])
	}

	img := parts[1]
	if img.Type != msp.TurnInputPartTypeImage {
		t.Fatalf("the png did not become an image part: %+v", img)
	}
	if img.MediaType == nil || *img.MediaType != "image/png" {
		t.Errorf("mediaType = %v, want image/png (it is REQUIRED on an image part)", img.MediaType)
	}
	if img.Base64Data == nil {
		t.Fatal("an image part with no base64Data is invalidParams on the wire")
	}
	got, err := base64.StdEncoding.DecodeString(*img.Base64Data)
	if err != nil || !bytes.Equal(got, png) {
		t.Errorf("the payload is not the file's bytes (err %v, %d bytes)", err, len(got))
	}

	// Everything the driver refuses to inline keeps the path, in order.
	for i, want := range []string{notImage, empty, huge, missing} {
		p := parts[2+i]
		if p.Type != msp.TurnInputPartTypeText || p.Text == nil || *p.Text != want {
			t.Errorf("attachment %s did not fall back to its path: %+v", want, p)
		}
	}
}

// The media type is a fixed map on purpose: `mime.TypeByExtension` reads a file the container
// may not have, and an empty or surprising mediaType costs the whole turn rather than the
// attachment. The set is exactly what the paste endpoint accepts.
func TestImageMediaTypeCoversWhatThePasteEndpointAccepts(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"a.png", "image/png"},
		{"a.PNG", "image/png"},
		{"a.jpg", "image/jpeg"},
		{"a.jpeg", "image/jpeg"},
		{"a.gif", "image/gif"},
		{"a.webp", "image/webp"},
		{"a.bmp", ""}, // accepted by neither endpoint; the path route handles it
		{"a.pdf", ""}, // a real attachment type, and deliberately not an image part
		{"noext", ""},
	} {
		got, ok := imageMediaType(tc.name)
		if tc.want == "" {
			if ok {
				t.Errorf("imageMediaType(%q) = %q, want no match", tc.name, got)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Errorf("imageMediaType(%q) = %q/%v, want %q", tc.name, got, ok, tc.want)
		}
	}
}

// The host's userMessage carries no path for an image, so the driver has to remember which
// paths went out under which commandId — on turn/start and on turn/steer alike — and stamp them
// on the item when it comes back. Without this the mirror has nothing to load a thumbnail from.
func TestSentImagesAreStampedOnTheirUserMessage(t *testing.T) {
	newStore(t)
	dir := t.TempDir()
	shot := filepath.Join(dir, "paste-1.png")
	if err := os.WriteFile(shot, []byte{0x89, 'P', 'N', 'G'}, 0o644); err != nil {
		t.Fatal(err)
	}
	h := &threadHandle{}
	host := newTestHandle(t, h)
	starts := recordStarts(host)
	host.Handle(msp.MethodTurnSteer, func(m msptest.Message) (any, *msp.Error) {
		return msp.CommandAcceptedResult{}, nil
	})

	if err := h.Send(agents.TurnInput{Prompt: "look", Attachments: []string{shot}}); err != nil {
		t.Fatal(err)
	}
	start := nextStart(t, starts)
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{CommandID: start.CommandID, TurnID: start.CommandID, SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	if err := h.Steer(agents.TurnInput{Prompt: "and this", Attachments: []string{shot}}); err != nil {
		t.Fatal(err)
	}
	var steer msp.TurnSteerParams
	if err := json.Unmarshal(host.WaitForMethod(msp.MethodTurnSteer).Params, &steer); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ id, cmd string }{{"u-start", start.CommandID}, {"u-steer", steer.CommandID}} {
		first := item(msp.ItemKindUserMessage, tc.id, 1)
		first.Text, first.CommandID = sp("look[Image #1]"), sp(tc.cmd)
		h.onItem(first)
		again := first // a later revision of the same item arrives without a fresh stamp
		again.Revision = 2
		h.onItem(again)
	}
	other := item(msp.ItemKindUserMessage, "u-other", 1)
	other.CommandID = sp("someone-else")
	h.onItem(other)

	_, meta, err := openStore(h.slotSid).itemsWithMeta()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"u-start", "u-steer"} {
		if got := meta[id].images; len(got) != 1 || got[0] != shot {
			t.Errorf("%s: images = %q, want [%s]", id, got, shot)
		}
	}
	if got := meta["u-other"].images; got != nil {
		t.Errorf("an unrelated user message got images %q", got)
	}
	if len(h.sentImages) != 0 {
		t.Errorf("sentImages still holds %v after both messages arrived", h.sentImages)
	}
}

// A send that never becomes a userMessage — a refused turn/start, a refused turn/steer, a host
// that died — must not leave its images behind in sentImages: the handle lives as long as the
// session, and nothing else would ever collect them.
func TestSentImagesAreDroppedWhenNoUserMessageCanFollow(t *testing.T) {
	newStore(t)
	shot := filepath.Join(t.TempDir(), "paste-1.png")
	if err := os.WriteFile(shot, []byte{0x89, 'P', 'N', 'G'}, 0o644); err != nil {
		t.Fatal(err)
	}
	pending := func(h *threadHandle) int {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.sentImages)
	}
	settled := func(h *threadHandle, why string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for pending(h) != 0 {
			if time.Now().After(deadline) {
				t.Fatalf("%s: sentImages still holds %d entries", why, pending(h))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	refuse := func(m msptest.Message) (any, *msp.Error) {
		return nil, &msp.Error{Code: -32602, Message: "invalid params"}
	}

	h := &threadHandle{}
	host := newTestHandle(t, h)
	host.Handle(msp.MethodTurnStart, refuse)
	_ = h.Send(agents.TurnInput{Prompt: "look", Attachments: []string{shot}})
	host.WaitForMethod(msp.MethodTurnStart)
	settled(h, "refused turn/start")

	h2 := &threadHandle{}
	host2 := newTestHandle(t, h2)
	host2.Handle(msp.MethodTurnSteer, refuse)
	host2.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "t-1", SessionID: h2.sid})
	waitEvent(t, h2, agents.TurnRunning)
	if err := h2.Steer(agents.TurnInput{Prompt: "and this", Attachments: []string{shot}}); err == nil {
		t.Fatal("the refused steer reported success")
	}
	settled(h2, "refused turn/steer")

	h3 := &threadHandle{}
	newTestHandle(t, h3)
	h3.noteImages("in-flight", []string{shot})
	h3.hostLost(h3.cl)
	settled(h3, "host lost")
}

// The two kinds muse 1.4.20 added must decode and read as an actionable failure; an older
// host's kinds and a message-only failure keep their text untouched.
func TestTurnFailureTextForTheNewErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  msp.TurnError
		want string
	}{
		{"contextOverflow", msp.TurnError{Kind: msp.TurnErrorKindContextOverflow, Message: "too long"}, "Compact it"},
		{"reasoningReplayRefused", msp.TurnError{Kind: msp.TurnErrorKindReasoningReplayRefused, Message: "refused"}, "switch model"},
		{"blank message", msp.TurnError{Kind: msp.TurnErrorKindContextOverflow}, "context window"},
	} {
		if got := turnFailureText(&tc.err); !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q lacks %q", tc.name, got, tc.want)
		}
	}
	if got := turnFailureText(&msp.TurnError{Kind: "toolFailure", Message: "boom"}); got != "boom" {
		t.Errorf("other kinds must keep their message, got %q", got)
	}
}
