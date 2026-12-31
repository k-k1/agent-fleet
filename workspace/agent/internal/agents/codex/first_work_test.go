package codex

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func waitWork(t *testing.T, h *threadHandle, want func(status.WorkEnd) bool, what string) {
	t.Helper()
	deadline := time.Now().Add(waitBackstop)
	for !want(status.FirstWork(h.slotSid)) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %+v", what, status.FirstWork(h.slotSid))
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func workEnded(w status.WorkEnd) bool  { return w.Ended && !w.Unseen }
func workAsking(w status.WorkEnd) bool { return w.Asking }

// waitSettled waits until the pump is done with the turn.
func waitSettled(t *testing.T, h *threadHandle) {
	t.Helper()
	deadline := time.Now().Add(waitBackstop)
	for h.Busy() {
		if time.Now().After(deadline) {
			t.Fatal("the turn did not settle")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestTheFirstWorkGoesOnThroughAnAsyncQuestion(t *testing.T) {
	// begin is a first instruction whose turn asked and, with ended, completed.
	begin := func(t *testing.T, name string, ended bool) (*mockCodexServer, *threadHandle) {
		t.Helper()
		m, h := startAsking(t, name)
		if ended {
			m.complete("completed")
			waitWork(t, h, workAsking, "the turn left a question")
			waitSettled(t, h)
		}
		return m, h
	}
	answer := func(t *testing.T, h *threadHandle) {
		t.Helper()
		if err := h.Respond(pick("call_1", 1)); err != nil {
			t.Fatal(err)
		}
	}
	still := func(t *testing.T, h *threadHandle, when string) {
		t.Helper()
		if w := status.FirstWork(h.slotSid); !w.Asking {
			t.Errorf("%s: %+v", when, w)
		}
	}

	t.Run("answered", func(t *testing.T) {
		m, h := begin(t, "codex-work-answered", true)
		answer(t, h)
		waitCodexCalls(t, m, "turn/start", 2)
		waitCodexState(t, h, agents.TurnRunning)
		still(t, h, "the answer is being worked on")
		m.complete("completed")
		waitWork(t, h, workEnded, "the answer's turn ended")
	})
	t.Run("answered as the turn ended", func(t *testing.T) {
		m, h := begin(t, "codex-work-race", false)
		m.mu.Lock()
		m.failNextSteer = true
		m.mu.Unlock()
		release, result := holdAnswer(t, m, h)
		m.complete("completed")
		waitWork(t, h, workAsking, "the answer is on its way")
		release()
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		waitCodexCalls(t, m, "turn/start", 2)
		still(t, h, "the refused steer became a turn")
		waitCodexState(t, h, agents.TurnRunning)
		m.complete("completed")
		waitWork(t, h, workEnded, "the answer's turn ended")
	})
	t.Run("the ended turn had taken the answer", func(t *testing.T) {
		m, h := begin(t, "codex-work-late", false)
		release, result := holdAnswer(t, m, h)
		m.complete("completed")
		waitWork(t, h, workAsking, "the answer is on its way")
		waitSettled(t, h)
		release()
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		waitWork(t, h, workEnded, "no turn follows")
	})
	t.Run("the answer was refused", func(t *testing.T) {
		m, h := begin(t, "codex-work-refused", true)
		m.mu.Lock()
		m.failNextStart = json.RawMessage(`{"code":-32000,"message":"usage limit"}`)
		m.mu.Unlock()
		answer(t, h)
		waitCodexState(t, h, agents.TurnFailed)
		waitSettled(t, h)
		still(t, h, "the question is back")
		answer(t, h)
		waitCodexCalls(t, m, "turn/start", 3)
		waitCodexState(t, h, agents.TurnRunning)
		m.complete("completed")
		waitWork(t, h, workEnded, "the answer's turn ended")
	})
	for name, end := range map[string]func(h *threadHandle) error{
		"skipped": func(h *threadHandle) error {
			return h.Respond(agents.InteractionReply{ID: "call_1", Decision: agents.DecisionCancel})
		},
		"a stop after the turn": func(h *threadHandle) error {
			_, err := h.Interrupt(agents.InterruptOpts{})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, h := begin(t, "codex-work-dropped", true)
			if err := end(h); err != nil {
				t.Fatal(err)
			}
			waitWork(t, h, workEnded, "no answer comes")
		})
	}
	t.Run("a turn that failed closes its questions", func(t *testing.T) {
		m, h := begin(t, "codex-work-failed", false)
		m.complete("failed")
		waitWork(t, h, workEnded, "the turn failed")
	})
	t.Run("reconnected", func(t *testing.T) {
		_, h := begin(t, "codex-work-resume", true)
		restore := func(open ...*asyncAsk) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.asks = nil
			h.restoreAsks(h.client, open)
		}
		restore(&asyncAsk{inter: &agents.Interaction{ID: "call_1"}})
		still(t, h, "the thread shows the question")
		status.WritePendingQuestionCall(h.slotSid, json.RawMessage(`[{"question":"Pick a letter"}]`), "call_1")
		status.PromoteCarried(h.slotSid, "stopped")
		restore()
		still(t, h, "the question is answered on the carried card")
		status.RemoveCarried(h.slotSid)
		restore()
		waitWork(t, h, workEnded, "the thread shows none")
	})
	t.Run("another question skipped while the answer is worked on", func(t *testing.T) {
		m, h := begin(t, "codex-work-other", true)
		answer(t, h)
		waitCodexCalls(t, m, "turn/start", 2)
		waitCodexState(t, h, agents.TurnRunning)
		h.noteItem(h.client, "turn_0", wireItem{Type: "agentMessage", ID: "call_0", Delivery: "async", Questions: make([]struct {
			Title   string   `json:"title"`
			Options []string `json:"options"`
		}, 1)})
		if err := h.Respond(agents.InteractionReply{ID: "call_0", Decision: agents.DecisionCancel}); err != nil {
			t.Fatal(err)
		}
		still(t, h, "the answer's turn runs on")
		m.askAsync("call_2")
		waitQuestion(t, h, "call_2")
		m.complete("failed")
		waitWork(t, h, workEnded, "the answer's turn failed")
		waitSettled(t, h)
		if w := status.FirstWork(h.slotSid); w.Outcome != status.TurnEndReasonFailed {
			t.Errorf("the outcome is not the last turn's: %+v", w)
		}
	})
	// The end of a turn whose start was not recorded settles nothing by itself.
	t.Run("a turn without a recorded start", func(t *testing.T) {
		m, h := begin(t, "codex-work-nostart", true)
		answer(t, h)
		waitCodexCalls(t, m, "turn/start", 2)
		waitCodexState(t, h, agents.TurnRunning)
		status.NoteIdleQuestion(h.slotSid, "call_1")
		m.complete("completed")
		waitWork(t, h, workEnded, "nothing waits any more")
	})
	t.Run("a turn taken over without a recorded start", func(t *testing.T) {
		_, h := begin(t, "codex-work-taken", true)
		h.mu.Lock()
		h.asks, h.running, h.turnID = nil, true, "turn_9" // no pump, as after a restart of the Agent
		h.mu.Unlock()
		dispatchNotification(h.client, rpcMsg{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"thr_test","turn":{"id":"turn_9","status":"completed"}}`)})
		waitWork(t, h, workEnded, "nothing waits any more")
	})
	for name, refused := range map[string]bool{"refused": true, "taken": false} {
		t.Run("the member's own words as the turn ends, "+name, func(t *testing.T) {
			m, h := begin(t, "codex-work-words", false)
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			t.Cleanup(release)
			m.mu.Lock()
			m.failNextSteer, m.steerReplyGate = refused, gate
			m.mu.Unlock()
			sent := make(chan error, 1)
			go func() { sent <- h.Steer(memberInput("never mind", "af_nm")) }()
			waitCodexCalls(t, m, "turn/steer", 1)
			m.complete("completed")
			waitWork(t, h, workAsking, "the words are on their way")
			waitSettled(t, h)
			release()
			if err := <-sent; err != nil {
				t.Fatal(err)
			}
			if refused {
				waitCodexCalls(t, m, "turn/start", 2)
				waitCodexState(t, h, agents.TurnRunning)
				still(t, h, "they became a turn")
				m.complete("completed")
			}
			waitWork(t, h, workEnded, "nothing follows")
		})
	}
	t.Run("a stop while the words are on their way", func(t *testing.T) {
		m, h := begin(t, "codex-work-words-out", false)
		gate := make(chan struct{})
		release := sync.OnceFunc(func() { close(gate) })
		t.Cleanup(release)
		m.mu.Lock()
		m.failNextSteer, m.steerReplyGate, m.holdInterrupt = true, gate, true
		m.mu.Unlock()
		sent, stopped := make(chan error, 1), make(chan error, 1)
		go func() { sent <- h.Steer(memberInput("never mind", "af_nm")) }()
		waitCodexCalls(t, m, "turn/steer", 1)
		go func() { _, err := h.Interrupt(agents.InterruptOpts{}); stopped <- err }()
		waitCodexState(t, h, agents.TurnInterrupting)
		m.complete("interrupted")
		waitWork(t, h, workAsking, "the words are on their way")
		release()
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
		waitCodexCalls(t, m, "turn/start", 2)
		still(t, h, "they became a turn")
		waitCodexState(t, h, agents.TurnRunning)
		m.complete("completed")
		waitWork(t, h, workEnded, "their turn ended")
	})
	t.Run("the words were lost with the connection", func(t *testing.T) {
		m, h := begin(t, "codex-work-words-lost", true)
		m.mu.Lock()
		m.failNextStart = json.RawMessage(`{"code":-32000,"message":"gone"}`)
		m.mu.Unlock()
		lease, err := lifegate.Enter(t.Context(), h.name)
		if err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		in := memberInput("never mind", "af_nm")
		h.replaceAsks(in)
		h.tq().Accept(in)
		taken := h.tq().Take()
		h.tq().Commit(taken)
		old := h.gen
		h.gen++ // the new connection is up, and its thread shows neither question nor input
		h.restoreAsks(h.client, nil)
		h.mu.Unlock()
		still(t, h, "the old call has not failed yet")
		h.runTurn(taken, old, lease)
		h.turnSettled(taken, old)
		waitWork(t, h, func(w status.WorkEnd) bool { return w.Ended }, "nothing follows")
	})
	for name, stop := range map[string]func(h *threadHandle) error{
		"a stop": func(h *threadHandle) error {
			_, err := h.Interrupt(agents.InterruptOpts{DiscardQueue: true})
			return err
		},
		"a teardown": (*threadHandle).interruptAll,
	} {
		t.Run("the words were discarded by "+name, func(t *testing.T) {
			m, h := begin(t, "codex-work-words-stop", false)
			m.mu.Lock()
			m.failNextSteer, m.holdInterrupt = true, true
			m.mu.Unlock()
			if err := h.Steer(memberInput("never mind", "af_nm")); err != nil {
				t.Fatal(err)
			}
			if err := stop(h); err != nil {
				t.Fatal(err)
			}
			h.mu.Lock()
			if h.instead != "" {
				t.Error("the discarded words are still waited for")
			}
			h.mu.Unlock()
			m.complete("interrupted")
			waitWork(t, h, func(w status.WorkEnd) bool { return w.Ended }, "nothing follows")
		})
	}
	t.Run("the thread showed the answer before the call failed", func(t *testing.T) {
		m, h := begin(t, "codex-work-shown", false)
		release, result := holdAnswer(t, m, h)
		h.noteItem(h.client, "turn_1", wireItem{Type: "userMessage", Content: []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{{Type: "text", Text: letterB}}})
		m.complete("completed")
		waitWork(t, h, workEnded, "the turn that took the answer ended")
		select {
		case <-result:
			t.Error("it was told only once the call was over")
			return
		default:
		}
		release()
		<-result
	})
	t.Run("the member's own words taken back", func(t *testing.T) {
		_, h := begin(t, "codex-work-unqueue", true)
		deadline := time.Now().Add(waitBackstop)
		for held := false; !held; { // the pump of the first turn has to be gone before it is held, as for a move
			h.mu.Lock()
			if held = !h.pumping; held {
				h.pumping = true
			}
			h.mu.Unlock()
			if time.Now().After(deadline) {
				t.Fatal("the pump did not stop")
			}
			time.Sleep(time.Millisecond)
		}
		t.Cleanup(func() { // no pump holds it: the helper's cleanup would wait for one
			h.mu.Lock()
			h.pumping = false
			h.mu.Unlock()
		})
		if err := h.Send(memberInput("never mind", "af_nm")); err != nil {
			t.Fatal(err)
		}
		still(t, h, "their turn is to come")
		if _, err := h.RemoveQueued("af_nm"); err != nil {
			t.Fatal(err)
		}
		waitWork(t, h, workEnded, "nothing follows")
	})
}
