package codex

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func setupQueuedReports(t *testing.T, m *mockCodexServer, cl *appClient) (*threadHandle, []agents.TurnInput) {
	t.Helper()
	h := newCodexTestHandle(t, cl, "steer-parent")
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	registerCodexTestHandle(t, h)
	session.WriteMeta(session.Meta{Name: h.name, Dir: h.dir, Kind: session.KindCodex, Driver: session.DriverManaged})
	startLong(t, m, h)
	var inputs []agents.TurnInput
	for _, from := range []string{"child-a", "child-b"} {
		session.WriteMeta(session.Meta{Name: from, Dir: h.dir, Origin: session.OriginSession, OriginSession: h.name})
		in := agents.TurnInput{
			Prompt: "[agent-fleet:peer from=" + from + " intent=answer reply=none] report",
			Origin: agents.Origin{Kind: agents.OriginPeer, From: from}, ClientMessageID: "af_" + from,
		}
		queued, err := h.SendQueued(in)
		if !queued || err != nil {
			t.Fatalf("SendQueued = %v, %v", queued, err)
		}
		inputs = append(inputs, in)
	}
	m.mu.Lock()
	m.autoComplete = true
	m.mu.Unlock()
	return h, inputs
}

func TestSteerQueuedReportSelectsOneWithoutStartingATurn(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h, reports := setupQueuedReports(t, m, cl)
	first, second := reports[0], reports[1]
	stopFirst := sync.OnceFunc(func() { m.complete("completed") })
	defer func() {
		stopFirst()
		waitPumpDone(t, h)
	}()

	td := agents.TranscriptData{}
	meta, _ := session.ReadMeta(h.name)
	managedEnrich(meta, &td)
	if len(td.QueuedItems) != 2 || td.QueuedItems[1].SteerTurnID != "turn_1" || td.QueuedItems[1].Origin != second.Origin {
		t.Fatalf("queued action = %+v", td.QueuedItems)
	}
	for _, stale := range []string{"turn_0", ""} {
		if ok, err := h.SteerQueuedReport(second.ClientMessageID, stale); ok || !errors.Is(err, agents.ErrQueuedSteerUnavailable) {
			t.Fatalf("stale steer = %v, %v", ok, err)
		}
	}
	if ok, err := h.SteerQueuedReport(second.ClientMessageID, "turn_1"); !ok || err != nil {
		t.Fatalf("steer = %v, %v", ok, err)
	}
	if ok, err := h.SteerQueuedReport(second.ClientMessageID, "turn_1"); ok || !errors.Is(err, agents.ErrNotQueued) {
		t.Fatalf("resend = %v, %v", ok, err)
	}
	var sent struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"expectedTurnId"`
		ClientID string `json:"clientUserMessageId"`
		Input    []struct {
			Text string `json:"text"`
		}
	}
	raw, _ := m.lastCall("turn/steer")
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.ThreadID != h.tid || sent.TurnID != "turn_1" || sent.ClientID != second.ClientMessageID ||
		len(sent.Input) != 1 || sent.Input[0].Text != second.Prompt {
		t.Fatalf("native steer params = %s", raw)
	}
	if got := h.queuedPrompts(); !reflect.DeepEqual(got, []string{first.Prompt}) {
		t.Fatalf("remaining queue = %v", got)
	}
	if got := sentTurns(m); !reflect.DeepEqual(got, []string{"long"}) {
		t.Fatalf("turns before completion = %v", got)
	}
	stopFirst()
	waitPumpDone(t, h)
	if got := sentTurns(m); !reflect.DeepEqual(got, []string{"long", first.Prompt}) || m.callCount("turn/steer") != 1 {
		t.Fatalf("final turns = %v, steer calls = %d", got, m.callCount("turn/steer"))
	}
}

func TestSteerQueuedReportRacesWithCompletion(t *testing.T) {
	for _, outcome := range []string{"accepted", "refused", "unconfirmed"} {
		t.Run(outcome, func(t *testing.T) {
			m, cl := newMockCodexServer(t)
			h, reports := setupQueuedReports(t, m, cl)
			second := reports[1]
			release := make(chan struct{})
			reply := sync.OnceFunc(func() { close(release) })
			defer reply()
			m.mu.Lock()
			m.steerReplyGate = release
			m.failNextSteer = outcome == "refused"
			m.mu.Unlock()

			type result struct {
				accepted bool
				err      error
			}
			done := make(chan result, 1)
			go func() {
				accepted, err := h.SteerQueuedReport(second.ClientMessageID, "turn_1")
				done <- result{accepted, err}
			}()
			waitCodexCalls(t, m, "turn/steer", 1)
			if ok, err := h.SteerQueuedReport(second.ClientMessageID, "turn_1"); ok || !errors.Is(err, agents.ErrQueuedSteerUnavailable) {
				t.Errorf("concurrent steer = %v, %v", ok, err)
			}
			if _, err := h.RemoveQueued(second.ClientMessageID); !errors.Is(err, agents.ErrAlreadyStarted) {
				t.Errorf("concurrent remove = %v", err)
			}
			m.complete("completed")
			waitCodexState(t, h, agents.TurnCompleted)
			if got := m.callCount("turn/start"); got != 1 {
				t.Errorf("queue started before steer was settled: %d starts", got)
			}

			if outcome == "unconfirmed" {
				h.runtimeLost()
				cl.close()
			}
			reply()
			var got result
			select {
			case got = <-done:
			case <-time.After(waitBackstop):
				t.Fatal("steer did not settle")
			}
			if outcome == "unconfirmed" {
				if got.accepted || !errors.Is(got.err, agents.ErrDeliveryUnconfirmed) {
					t.Fatalf("steer = %+v", got)
				}
				// A new handle using the same spool drains the report that was
				// never steered and exposes the uncertain one without replaying it.
				next, newClient := newMockCodexServer(t)
				fresh := newCodexTestHandleWithoutLedgerReset(t, newClient, h.name)
				registerCodexTestHandle(t, fresh)
				next.mu.Lock()
				next.autoComplete = true
				next.mu.Unlock()
				agents.DeliverHeld(h.name, fresh)
				waitPumpDone(t, fresh)
				if got := sentTurns(next); len(got) != 1 || !isAnswerEnvelope(got[0], reports[0].Origin.From) {
					t.Fatalf("replayed turns = %v", got)
				}
				fresh.mu.Lock()
				parked := fresh.tq().ParkedSteers()
				fresh.mu.Unlock()
				if len(parked) != 1 || parked[0].ID != second.ClientMessageID || parked[0].Origin != second.Origin ||
					parked[0].State != agents.EntryUnconfirmed {
					t.Fatalf("unconfirmed = %+v", parked)
				}
				if _, err := fresh.RemoveQueued(second.ClientMessageID); err != nil {
					t.Fatal(err)
				}
				return
			}
			waitPumpDone(t, h)
			want := []string{"long", reports[0].Prompt}
			if outcome == "refused" {
				want = append(want, second.Prompt)
			}
			if got.err != nil || got.accepted != (outcome == "accepted") || !reflect.DeepEqual(sentTurns(m), want) {
				t.Fatalf("steer = %+v, turns = %v, want %v", got, sentTurns(m), want)
			}
		})
	}
}

func TestSteerQueuedReportWithReadOnlySpool(t *testing.T) {
	t.Run("acknowledged", func(t *testing.T) { testSteerWithReadOnlySpool(t, false) })
	t.Run("declined", func(t *testing.T) { testSteerWithReadOnlySpool(t, true) })
}

func testSteerWithReadOnlySpool(t *testing.T, declined bool) {
	t.Helper()
	m, cl := newMockCodexServer(t)
	h, reports := setupQueuedReports(t, m, cl)
	selected := reports[1].ClientMessageID
	complete := sync.OnceFunc(func() { m.complete("completed") })
	defer func() {
		complete()
		waitPumpDone(t, h)
	}()
	gate := make(chan struct{})
	reply := sync.OnceFunc(func() { close(gate) })
	defer reply()
	m.mu.Lock()
	m.steerReplyGate = gate
	m.failNextSteer = declined
	m.mu.Unlock()
	type result struct {
		accepted bool
		err      error
	}
	done := make(chan result, 1)
	go func() {
		accepted, err := h.SteerQueuedReport(selected, "turn_1")
		done <- result{accepted, err}
	}()
	waitCodexCalls(t, m, "turn/steer", 1)

	// Keep the parked file readable while preventing both unlink and rename.
	dir := filepath.Join(paths.AgentStateDir(), "held-peer", h.name)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if f, err := os.CreateTemp(dir, "probe"); err == nil {
		f.Close()
		os.Remove(f.Name())
		t.Skip("the directory mode is not enforced for this user")
	}
	reply()
	wantErr := agents.ErrDeliveryUnconfirmed
	wantState := agents.EntryUnconfirmed
	if declined {
		wantErr = agents.ErrQueuedReportDeclined
		wantState = agents.EntryDeclined
	}
	select {
	case got := <-done:
		if got.accepted || !errors.Is(got.err, wantErr) {
			t.Fatalf("steer = %+v, want %v", got, wantErr)
		}
	case <-time.After(waitBackstop):
		t.Fatal("steer did not settle")
	}

	if declined {
		if err := h.RequeueDeclinedReport(selected); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("manual recovery with read-only spool = %v", err)
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	complete()
	waitPumpDone(t, h)
	if got := sentTurns(m); !reflect.DeepEqual(got, []string{"long", reports[0].Prompt}) {
		t.Fatalf("normal delivery ran %v, want only the other report", got)
	}

	next, newClient := newMockCodexServer(t)
	fresh := newCodexTestHandleWithoutLedgerReset(t, newClient, h.name)
	registerCodexTestHandle(t, fresh)
	next.mu.Lock()
	next.autoComplete = true
	next.mu.Unlock()
	agents.DeliverHeld(h.name, fresh)
	waitPumpDone(t, fresh)
	if got := sentTurns(next); len(got) != 0 {
		t.Fatalf("restart replayed %v", got)
	}
	meta, _ := session.ReadMeta(h.name)
	var td agents.TranscriptData
	managedEnrich(meta, &td)
	if parked := td.QueuedItems; len(parked) != 1 || parked[0].ID != selected ||
		parked[0].State != wantState || parked[0].Origin != reports[1].Origin || parked[0].SteerTurnID != "" {
		t.Fatalf("parked after restart = %+v, want %s", parked, wantState)
	}
	err := fresh.RequeueDeclinedReport(selected)
	if !declined {
		if !errors.Is(err, agents.ErrNotQueued) || next.callCount("turn/start") != 0 {
			t.Fatalf("manual recovery of unconfirmed report = %v, starts = %d", err, next.callCount("turn/start"))
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	waitPumpDone(t, fresh)
	if err := fresh.RequeueDeclinedReport(selected); !errors.Is(err, agents.ErrNotQueued) {
		t.Fatalf("repeated manual recovery = %v", err)
	}
	if got := sentTurns(next); len(got) != 1 || !isAnswerEnvelope(got[0], reports[1].Origin.From) {
		t.Fatalf("recovered turns = %v", got)
	}
}

func TestSteerQueuedReportBlocksQuestionAndOtherPeerInput(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h, reports := setupQueuedReports(t, m, cl)
	defer func() {
		m.complete("completed")
		waitPumpDone(t, h)
	}()
	in := reports[0]
	h.mu.Lock()
	h.inter = &agents.Interaction{}
	h.mu.Unlock()
	ok, err := h.SteerQueuedReport(in.ClientMessageID, "turn_1")
	h.mu.Lock()
	h.inter = nil
	h.mu.Unlock()
	if ok || !errors.Is(err, agents.ErrQuestionPending) {
		t.Fatalf("pending question: %v, %v", ok, err)
	}
	if _, err := h.SendQueued(peerInput("[agent-fleet:peer from=other intent=answer reply=none] other", "af_other")); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.SteerQueuedReport("af_other", "turn_1"); ok || !errors.Is(err, agents.ErrNotChildReport) {
		t.Fatalf("unrelated peer: %v, %v", ok, err)
	}
	if got := m.callCount("turn/steer"); got != 0 {
		t.Fatalf("blocked actions made %d steer calls", got)
	}
}

func TestQueuedInputPreservesInterruptingState(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h, reports := setupQueuedReports(t, m, cl)
	defer func() {
		m.complete("interrupted")
		waitPumpDone(t, h)
	}()
	m.mu.Lock()
	m.holdInterrupt = true
	m.mu.Unlock()
	if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
		t.Fatal(err)
	}
	if queued, err := h.SendQueued(memberInput("after interrupt", "af_after")); !queued || err != nil {
		t.Fatalf("queue while interrupting = %v, %v", queued, err)
	}
	snap, _ := h.Snapshot()
	if snap.TurnState != agents.TurnInterrupting {
		t.Fatalf("state after queueing = %v, want interrupting", snap.TurnState)
	}
	if ok, err := h.SteerQueuedReport(reports[0].ClientMessageID, "turn_1"); ok || !errors.Is(err, agents.ErrQueuedSteerUnavailable) {
		t.Fatalf("steer during interrupt = %v, %v", ok, err)
	}
	if got := sentTurns(m); !reflect.DeepEqual(got, []string{"long"}) {
		t.Fatalf("turns while interrupting = %v", got)
	}
}

func TestNewInputPreservesPendingDecision(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h, reports := setupQueuedReports(t, m, cl)
	defer func() {
		m.complete("completed")
		waitPumpDone(t, h)
	}()
	m.ask()
	waitCodexState(t, h, agents.TurnWaitingInteraction)
	before, _ := h.Snapshot()

	if queued, err := h.SendQueued(memberInput("during decision", "af_during")); queued || !errors.Is(err, agents.ErrQuestionPending) {
		t.Fatalf("queue during decision = %v, %v", queued, err)
	}
	after, _ := h.Snapshot()
	if after.TurnState != agents.TurnWaitingInteraction || before.Interaction == nil ||
		!reflect.DeepEqual(after.Interaction, before.Interaction) {
		t.Fatalf("state or question changed after input: %v, %+v", after.TurnState, after.Interaction)
	}
	if got := h.queuedPrompts(); !reflect.DeepEqual(got, []string{reports[0].Prompt, reports[1].Prompt}) {
		t.Fatalf("queue after refused input = %v", got)
	}
}

// A paused project's held report does not go into the running turn, whether the pause was there before
// or came while the report waited for its way out.
func TestSteerQueuedReportHeldBack(t *testing.T) {
	for looks, want := range []error{agents.ErrQueuedSteerUnavailable, nil} {
		m, cl := newMockCodexServer(t)
		h, reports := setupQueuedReports(t, m, cl)
		var seen atomic.Int32
		prev := agents.HeldBack
		agents.HeldBack = func(string, time.Time) bool { return int(seen.Add(1)) > looks }
		ok, err := h.SteerQueuedReport(reports[0].ClientMessageID, "turn_1")
		if ok || !errors.Is(err, want) || m.callCount("turn/steer") != 0 {
			t.Errorf("after %d looks: %v %v, %d steers", looks, ok, err, m.callCount("turn/steer"))
		}
		if got := h.queuedPrompts(); len(got) != 2 {
			t.Errorf("after %d looks: %q are left", looks, got)
		}
		m.complete("completed")
		waitPumpDone(t, h)
		agents.HeldBack = prev
	}
}

// A pause that comes while the report waits for another writer still stops it.
func TestSteerQueuedReportHeldBackAtTheWriter(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h, reports := setupQueuedReports(t, m, cl)
	var looks atomic.Int32
	var paused atomic.Bool
	prev := agents.HeldBack
	t.Cleanup(func() { agents.HeldBack = prev })
	agents.HeldBack = func(string, time.Time) bool { looks.Add(1); return paused.Load() }
	cl.wmu.Lock()
	done := make(chan error)
	go func() {
		ok, err := h.SteerQueuedReport(reports[0].ClientMessageID, "turn_1")
		if ok {
			err = errors.New("sent")
		}
		done <- err
	}()
	for looks.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // to the writer
	paused.Store(true)
	agents.HoldEpoch.Add(1)
	cl.wmu.Unlock()
	if err := <-done; err != nil || m.callCount("turn/steer") != 0 || len(h.queuedPrompts()) != 2 {
		t.Errorf("%v, %d steers, left %q", err, m.callCount("turn/steer"), h.queuedPrompts())
	}
	m.complete("completed")
	waitPumpDone(t, h)
	agents.HeldBack = prev
}
