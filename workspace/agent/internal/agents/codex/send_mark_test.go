package codex

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

type draftStub struct {
	lapsed   atomic.Bool
	reported atomic.Int32
}

func stubDraft(t *testing.T) *draftStub {
	d := &draftStub{}
	wasHolds, wasNot := agents.DraftHolds, agents.OnInputNotTaken
	t.Cleanup(func() { agents.DraftHolds, agents.OnInputNotTaken = wasHolds, wasNot })
	agents.DraftHolds = func(string, string) bool { return !d.lapsed.Load() }
	agents.OnInputNotTaken = func(_, _ string, never bool) {
		if never {
			d.reported.Add(1)
		}
	}
	return d
}

func draftedInput() agents.TurnInput {
	return agents.TurnInput{Prompt: "do it", ClientMessageID: "af_draft", Origin: agents.Origin{Kind: agents.OriginMember},
		OwnTurn: true, Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}
}

func waitPumpExit(t *testing.T, h *threadHandle) {
	t.Helper()
	for deadline := time.Now().Add(waitBackstop); ; time.Sleep(time.Millisecond) {
		h.mu.Lock()
		busy := h.pumping || h.running || h.tq().Head() != nil
		h.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the pump still holds the input")
		}
	}
}

// What changes while turn/start waits for the connection's other writers is judged again.
func TestTheDraftIsJudgedAgainAtTheWriter(t *testing.T) {
	for _, what := range []string{"lapsed", "still holds", "lapsed and stopped", "lapsed and detached"} {
		t.Run(what, func(t *testing.T) {
			d := stubDraft(t)
			mock, cl := newMockCodexServer(t)
			h := newCodexTestHandle(t, cl, "codex-mark-writer")
			registerCodexTestHandle(t, h)
			cl.wmu.Lock()
			if err := h.Send(draftedInput()); err != nil {
				t.Fatal(err)
			}
			waitAtTheWriter(t, cl)
			done := sendgen.Basis()
			d.lapsed.Store(what != "still holds")
			done()
			dropped := make(chan struct{})
			switch what {
			case "lapsed and stopped":
				close(dropped)
				if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
					t.Fatal(err)
				}
			case "lapsed and detached":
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
			default:
				close(dropped)
			}
			cl.wmu.Unlock()
			<-dropped
			want := 0
			if what == "still holds" {
				want = 1
				waitCodexState(t, h, agents.TurnRunning)
				completeTurn(t, mock, h, 1)
			}
			waitPumpDone(t, h)
			if n := mock.callCount("turn/start"); n != want {
				t.Fatalf("turn/start was sent %d times", n)
			}
			h.mu.Lock()
			discards := len(h.tq().Discards())
			h.mu.Unlock()
			if stopped := what == "lapsed and stopped"; (discards == 1) != stopped {
				t.Errorf("%d discards", discards)
			}
			if (d.reported.Load() == 1) != (want == 0) {
				t.Errorf("reported %d times", d.reported.Load())
			}
		})
	}
}

// While a change is being stored the input waits in the queue, where a stop reaches it, and goes
// out once, or not at all, when the change is through.
func TestAnInputWaitsForAChangeUnderWay(t *testing.T) {
	for _, what := range []string{"then sent", "then lapsed", "stopped", "removed", "paused input stopped"} {
		t.Run(what, func(t *testing.T) {
			d := stubDraft(t)
			mock, cl := newMockCodexServer(t)
			h := newCodexTestHandle(t, cl, "codex-mark-wait")
			registerCodexTestHandle(t, h)
			in, change := draftedInput(), sendgen.Basis
			if what == "paused input stopped" {
				in = agents.TurnInput{Prompt: "do it", ClientMessageID: "af_draft", Origin: agents.Origin{Kind: agents.OriginOperator}}
				change = agents.ChangeHold
			}
			done := change()
			if err := h.Send(in); err != nil {
				t.Fatal(err)
			}
			waitPumpExit(t, h)
			h.mu.Lock()
			items := h.tq().Items()
			h.mu.Unlock()
			if len(items) != 1 || items[0].State != agents.EntryQueued || mock.callCount("turn/start") != 0 {
				t.Fatalf("queue %+v, %d sends", items, mock.callCount("turn/start"))
			}
			want := 0
			switch what {
			case "then sent":
				want = 1
			case "then lapsed":
				d.lapsed.Store(true)
			case "removed":
				if _, err := h.RemoveQueued("af_draft"); err != nil {
					t.Fatal(err)
				}
			default:
				if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
					t.Fatal(err)
				}
			}
			done()
			if want == 1 {
				waitCodexState(t, h, agents.TurnRunning)
				completeTurn(t, mock, h, 1)
			}
			waitPumpDone(t, h)
			if n := mock.callCount("turn/start"); n != want {
				t.Fatalf("turn/start was sent %d times", n)
			}
		})
	}
}

// The member's own input without a draft is judged from nothing: a change under way delays nothing.
func TestAMembersInputIsNotMarked(t *testing.T) {
	stubDraft(t)
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-mark-member")
	registerCodexTestHandle(t, h)
	defer agents.ChangeHold()()
	defer sendgen.Basis()()
	defer sendgen.Decide()()
	cl.wmu.Lock()
	if err := h.Send(memberInput("do it", "af_member")); err != nil {
		t.Fatal(err)
	}
	waitAtTheWriter(t, cl)
	sendgen.Write()()
	cl.wmu.Unlock()
	waitCodexState(t, h, agents.TurnRunning)
	completeTurn(t, mock, h, 1)
	waitPumpDone(t, h)
	if n := mock.callCount("turn/start"); n != 1 {
		t.Fatalf("turn/start was sent %d times", n)
	}
}

// A member's input accepted behind one that waits goes after it, not ahead of it, and neither is
// sent twice.
func TestALaterInputKeepsItsPlaceBehindOneThatWaits(t *testing.T) {
	stubDraft(t)
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-mark-order")
	registerCodexTestHandle(t, h)
	done := sendgen.Basis()
	if err := h.Send(draftedInput()); err != nil {
		t.Fatal(err)
	}
	waitPumpExit(t, h)
	if err := h.Send(memberInput("after it", "af_after")); err != nil {
		t.Fatal(err)
	}
	waitPumpExit(t, h)
	h.mu.Lock()
	items := h.tq().Items()
	h.mu.Unlock()
	if len(items) != 2 || items[0].ID != "af_draft" || items[1].ID != "af_after" || mock.callCount("turn/start") != 0 {
		t.Fatalf("queue %+v, %d sends", items, mock.callCount("turn/start"))
	}
	done()
	for n := 1; n <= 2; n++ {
		waitCodexCalls(t, mock, "turn/start", n)
		waitCodexState(t, h, agents.TurnRunning)
		completeTurn(t, mock, h, n)
	}
	waitPumpDone(t, h)
	if n := mock.callCount("turn/start"); n != 2 {
		t.Fatalf("turn/start was sent %d times", n)
	}
}
