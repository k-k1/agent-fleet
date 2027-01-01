package codex

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// A pause that comes after the pump committed the turn and before turn/start is written: the input
// is not sent, is kept, and goes out once when the project goes on.
func TestAPauseBeforeTurnStartHoldsTheTurn(t *testing.T) {
	for _, c := range []struct{ what, origin string }{
		{"paused", agents.OriginOperator},
		{"paused", agents.OriginSpawn},
		{"halted by the pause", agents.OriginOperator},
		{"halted by the pause", agents.OriginSpawn},
		{"stopped by the member", agents.OriginOperator},
		{"stopped by the member, then halted", agents.OriginOperator},
		{"stopped by the member, then halted", agents.OriginSpawn},
	} {
		what := c.what
		t.Run(what+" "+c.origin, func(t *testing.T) {
			var paused atomic.Bool
			prev := agents.HeldBack
			t.Cleanup(func() { agents.HeldBack = prev })
			agents.HeldBack = func(string, time.Time) bool { return paused.Load() }

			mock, cl := newMockCodexServer(t)
			h := newCodexTestHandle(t, cl, "codex-paused-before-send")
			registerCodexTestHandle(t, h)
			cl.wmu.Lock() // turn/start waits behind the connection's other writers
			in := agents.TurnInput{Prompt: "do it", ClientMessageID: "af_held", Origin: agents.Origin{Kind: c.origin}}
			if err := h.Send(in); err != nil {
				t.Fatal(err)
			}
			waitAtTheWriter(t, cl)
			// On disk through the wait, so that an Agent that dies here still has it.
			if !heldFileThere(t, h.name) {
				t.Fatal("no file while the turn waits")
			}
			done := agents.ChangeHold()
			paused.Store(true)
			done()
			dropped := make(chan struct{})
			if what == "stopped by the member, then halted" {
				if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
					t.Fatal(err)
				}
			}
			switch what {
			case "halted by the pause", "stopped by the member, then halted":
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
			if strings.HasPrefix(what, "stopped") {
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
			if n := mock.callCount("turn/start"); n != 1 || queued > 1 || heldFileThere(t, next.name) {
				t.Errorf("sent %d times, %d entries, waiting %v", n, queued, agents.HeldBackWaiting(next.name))
			}
		})
	}
}

// What is sent leaves no file, and what a drop took during the wait is not sent.
func TestTheHeldFileGoesWithTheWrite(t *testing.T) {
	for _, what := range []string{"sent", "dropped"} {
		t.Run(what, func(t *testing.T) {
			mock, cl := newMockCodexServer(t)
			h := newCodexTestHandle(t, cl, "codex-claim-"+what)
			registerCodexTestHandle(t, h)
			cl.wmu.Lock()
			if err := h.Send(agents.TurnInput{Prompt: "do it", ClientMessageID: "af_claim", Origin: agents.Origin{Kind: agents.OriginSpawn}}); err != nil {
				t.Fatal(err)
			}
			waitAtTheWriter(t, cl)
			want := 1
			if what == "dropped" {
				want = 0
				agents.DropHeld(h.name, agents.DropArchived)
			}
			cl.wmu.Unlock()
			if want == 1 {
				waitCodexState(t, h, agents.TurnRunning)
				completeTurn(t, mock, h, 1)
			}
			waitPumpDone(t, h)
			if n := mock.callCount("turn/start"); n != want || heldFileThere(t, h.name) {
				t.Errorf("sent %d times, file left %v", n, heldFileThere(t, h.name))
			}
		})
	}
}

// A pause stored between the pump's take and its commit: the opening task has no file yet and is
// kept all the same.
func TestAPauseAtTheCommitKeepsTheOpeningTask(t *testing.T) {
	var asked atomic.Int32
	prev := agents.HeldBack
	t.Cleanup(func() { agents.HeldBack = prev })
	var h *threadHandle
	// Asked under h.mu; the head is taken and not yet committed the first time.
	agents.HeldBack = func(string, time.Time) bool { asked.Add(1); return h.tq().Head() != nil }

	mock, cl := newMockCodexServer(t)
	h = newCodexTestHandle(t, cl, "codex-paused-at-commit")
	registerCodexTestHandle(t, h)
	if err := h.Send(agents.TurnInput{Prompt: "do it", ClientMessageID: "af_open", Origin: agents.Origin{Kind: agents.OriginSpawn}}); err != nil {
		t.Fatal(err)
	}
	waitPumpDone(t, h)
	if n := mock.callCount("turn/start"); n != 0 || asked.Load() == 0 || !heldFileThere(t, h.name) {
		t.Errorf("sent %d times, asked %d times, kept %v", n, asked.Load(), heldFileThere(t, h.name))
	}
}

func heldFileThere(t *testing.T, name string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(os.Getenv("HOME"), func(path string, d fs.DirEntry, err error) error {
		found = found || err == nil && !d.IsDir() && strings.Contains(path, "/"+name+"/") && strings.HasSuffix(path, ".json")
		return nil
	})
	return found
}
