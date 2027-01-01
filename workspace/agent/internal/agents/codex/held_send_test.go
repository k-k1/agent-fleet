package codex

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// A pause that comes after the pump committed the turn and before turn/start is written: the input
// is not sent, is kept, and goes out once when the project goes on.
func TestAPauseBeforeTurnStartHoldsTheTurn(t *testing.T) {
	for _, what := range []string{"paused", "halted by the pause", "stopped by the member"} {
		t.Run(what, func(t *testing.T) {
			var paused atomic.Bool
			prev := agents.HeldBack
			t.Cleanup(func() { agents.HeldBack = prev })
			agents.HeldBack = func(string, time.Time) bool { return paused.Load() }

			mock, cl := newMockCodexServer(t)
			h := newCodexTestHandle(t, cl, "codex-paused-before-send")
			registerCodexTestHandle(t, h)
			cl.wmu.Lock() // turn/start waits behind the connection's other writers
			in := agents.TurnInput{Prompt: "do it", ClientMessageID: "af_held", Origin: agents.Origin{Kind: agents.OriginOperator}}
			if err := h.Send(in); err != nil {
				t.Fatal(err)
			}
			waitAtTheWriter(t, cl)
			done := agents.ChangeHold()
			paused.Store(true)
			done()
			dropped := make(chan struct{})
			switch what {
			case "halted by the pause":
				go func() { defer close(dropped); DropHandle(h.name) }()
				for deadline := time.Now().Add(waitBackstop); ; time.Sleep(time.Millisecond) {
					h.mu.Lock()
					ok := h.dropped
					h.mu.Unlock()
					if ok {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("the handle was not dropped")
					}
				}
			case "stopped by the member":
				close(dropped)
				if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
					t.Fatal(err)
				}
			default:
				close(dropped)
			}
			cl.wmu.Unlock()
			<-dropped
			waitPumpDone(t, h)
			if n := mock.callCount("turn/start"); n != 0 {
				t.Fatalf("turn/start was sent %d times during a pause", n)
			}
			if what == "stopped by the member" {
				h.mu.Lock()
				discards := len(h.tq().Discards())
				h.mu.Unlock()
				if agents.HeldBackWaiting(h.name) || discards != 1 {
					t.Errorf("waiting %v, %d discards", agents.HeldBackWaiting(h.name), discards)
				}
				return
			}
			// The file is what survives an Agent restart.
			if !agents.HeldBackWaiting(h.name) {
				t.Fatal("the input is gone")
			}
			next := h
			if what == "halted by the pause" {
				next = newCodexTestHandleWithoutLedgerReset(t, cl, h.name)
				registerCodexTestHandle(t, next)
			}
			paused.Store(false)
			agents.DeliverHeld(next.name, next)
			agents.DeliverHeld(next.name, next)
			waitCodexCalls(t, mock, "turn/start", 1)
			waitCodexState(t, next, agents.TurnRunning)
			next.mu.Lock()
			queued := len(next.tq().Items())
			next.mu.Unlock()
			if n := mock.callCount("turn/start"); n != 1 || queued > 1 || agents.HeldBackWaiting(next.name) {
				t.Errorf("sent %d times, %d entries, waiting %v", n, queued, agents.HeldBackWaiting(next.name))
			}
		})
	}
}
