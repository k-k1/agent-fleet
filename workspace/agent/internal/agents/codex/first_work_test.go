package codex

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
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
	for name, pumped := range map[string]bool{"pumped": true, "taken over": false} {
		t.Run("a turn without a recorded start, "+name, func(t *testing.T) {
			m, h := begin(t, "codex-work-nostart", true)
			answer(t, h)
			waitCodexCalls(t, m, "turn/start", 2)
			waitCodexState(t, h, agents.TurnRunning)
			waitQuestion(t, h, "")
			status.NoteIdleQuestion(h.slotSid, "call_1")
			if !pumped {
				h.mu.Lock()
				h.turnEnd = nil
				h.mu.Unlock()
			}
			m.complete("completed")
			waitWork(t, h, workEnded, "nothing waits any more")
		})
	}
	t.Run("the member's own words taken back", func(t *testing.T) {
		_, h := begin(t, "codex-work-unqueue", true)
		h.mu.Lock()
		h.pumping = true // held, as for a move
		h.mu.Unlock()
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
