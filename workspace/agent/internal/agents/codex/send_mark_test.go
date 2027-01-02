package codex

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// underWay begins a change and ends it with the test at the latest: one left open by a failed test
// would hold every later draft back.
func underWay(t *testing.T, change func() func()) (done func()) {
	done = sync.OnceFunc(change())
	t.Cleanup(done)
	return done
}

type draftStub struct {
	lapsed   atomic.Bool
	asked    atomic.Int32
	reported atomic.Int32
}

func stubDraft(t *testing.T) *draftStub {
	d := &draftStub{}
	wasHolds, wasNot := agents.DraftHolds, agents.OnInputNotTaken
	t.Cleanup(func() { agents.DraftHolds, agents.OnInputNotTaken = wasHolds, wasNot })
	agents.DraftHolds = func(string, string) bool { d.asked.Add(1); return !d.lapsed.Load() }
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
			done := underWay(t, sendgen.Basis)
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
			done := underWay(t, change)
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
	d := stubDraft(t)
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-mark-order")
	registerCodexTestHandle(t, h)
	done := underWay(t, sendgen.Basis)
	if err := h.Send(draftedInput()); err != nil {
		t.Fatal(err)
	}
	waitPumpExit(t, h)
	judged := d.asked.Load()
	if err := h.Send(memberInput("after it", "af_after")); err != nil {
		t.Fatal(err)
	}
	waitPumpExit(t, h)
	// The pump leaves the waiting input alone: judging it again can wait on the store under h.mu.
	if n := d.asked.Load(); n != judged {
		t.Fatalf("the waiting input was judged %d more times", n-judged)
	}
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

// A stop that lands as the unwritten input is put back finds either the turn still committed or the
// input already queued with nothing running: never a running turn with the input behind it.
func TestAStopWhileTheInputIsPutBackStopsIt(t *testing.T) {
	d := stubDraft(t)
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-mark-stop")
	registerCodexTestHandle(t, h)
	cl.wmu.Lock()
	if err := h.Send(draftedInput()); err != nil {
		t.Fatal(err)
	}
	waitAtTheWriter(t, cl)
	// Persist waits for this lock, which keeps putBack inside for a moment.
	path := filepath.Join(paths.AgentStateDir(), "session-status", ".locks", h.slotSid+".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	done := underWay(t, sendgen.Basis)
	defer done()
	cl.wmu.Unlock()
	time.Sleep(100 * time.Millisecond)
	if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
		t.Fatal(err)
	}
	waitPumpExit(t, h)
	h.mu.Lock()
	queued, discards := h.tq().Len(), len(h.tq().Discards())
	h.mu.Unlock()
	if queued != 0 || discards != 1 || mock.callCount("turn/start") != 0 || d.reported.Load() != 1 {
		t.Fatalf("%d queued, %d discards, %d sends, reported %d", queued, discards, mock.callCount("turn/start"), d.reported.Load())
	}
}

// A shutdown's Abort ends the wait: a change stored while it waits for other sessions starts no turn.
func TestAbortEndsTheWaitForAChange(t *testing.T) {
	stubDraft(t)
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-mark-abort")
	registerCodexTestHandle(t, h)
	done := underWay(t, sendgen.Basis)
	if err := h.Send(draftedInput()); err != nil {
		t.Fatal(err)
	}
	waitPumpExit(t, h)
	h.Abort()
	done()
	time.Sleep(100 * time.Millisecond)
	waitPumpExit(t, h)
	if n := mock.callCount("turn/start"); n != 0 {
		t.Fatalf("turn/start was sent %d times", n)
	}
}

// With the waiting head removed or stopped, what is behind it goes on while the change is still
// under way.
func TestWhatIsBehindAWaitingInputGoesOnWhenItLeaves(t *testing.T) {
	for _, what := range []string{"removed", "stopped"} {
		t.Run(what, func(t *testing.T) {
			stubDraft(t)
			mock, cl := newMockCodexServer(t)
			h := newCodexTestHandle(t, cl, "codex-mark-leaves")
			registerCodexTestHandle(t, h)
			defer sendgen.Basis()()
			if err := h.Send(draftedInput()); err != nil {
				t.Fatal(err)
			}
			waitPumpExit(t, h)
			if err := h.Send(memberInput("after it", "af_after")); err != nil {
				t.Fatal(err)
			}
			waitPumpExit(t, h)
			var err error
			if what == "removed" {
				_, err = h.RemoveQueued("af_draft")
			} else {
				_, err = h.Interrupt(agents.InterruptOpts{})
			}
			if err != nil {
				t.Fatal(err)
			}
			waitCodexCalls(t, mock, "turn/start", 1)
			waitCodexState(t, h, agents.TurnRunning)
			completeTurn(t, mock, h, 1)
			waitPumpDone(t, h)
		})
	}
}

// An input that fails its mark at the writer goes back at once: the project's block is not settled
// again for it first, which would hold the lease through however long the server takes.
func TestAStaleInputDoesNotSettleTheProjectBlockFirst(t *testing.T) {
	stubDraft(t)
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "sblock-mark")
	registerCodexTestHandle(t, h)
	withProjectBlock(t, func(string) (string, error) { return "[block]", nil })
	startLong(t, mock, h)
	completeTurn(t, mock, h, 1)
	waitPumpDone(t, h)
	injected := mock.callCount("thread/inject_items")
	cl.wmu.Lock()
	if err := h.Send(draftedInput()); err != nil {
		t.Fatal(err)
	}
	waitAtTheWriter(t, cl)
	done := underWay(t, sendgen.Basis)
	h.project.compacted()
	cl.wmu.Unlock()
	waitPumpExit(t, h)
	if n := mock.callCount("thread/inject_items"); n != injected {
		t.Fatalf("the block was put in %d more times for an input that did not go out", n-injected)
	}
	done()
	waitCodexCalls(t, mock, "turn/start", 2)
	waitCodexState(t, h, agents.TurnRunning)
	completeTurn(t, mock, h, 2)
	waitPumpDone(t, h)
}

// A pause's drop can take the waiting input's file before the member removes it: Remove then
// answers ErrNotQueued, and what is behind still goes on.
func TestRemovingADroppedWaitingInputLetsTheRestGo(t *testing.T) {
	stubDraft(t)
	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-mark-dropped")
	registerCodexTestHandle(t, h)
	underWay(t, agents.ChangeHold)
	if err := h.Send(agents.TurnInput{Prompt: "scheduled", ClientMessageID: "af_sched", Origin: agents.Origin{Kind: agents.OriginSchedule}}); err != nil {
		t.Fatal(err)
	}
	waitPumpExit(t, h)
	agents.DropHeld(h.name, agents.DropPaused)
	if err := h.Send(memberInput("after it", "af_after")); err != nil {
		t.Fatal(err)
	}
	waitPumpExit(t, h)
	if _, err := h.RemoveQueued("af_sched"); !errors.Is(err, agents.ErrNotQueued) {
		t.Fatalf("remove = %v", err)
	}
	waitCodexCalls(t, mock, "turn/start", 1)
	waitCodexState(t, h, agents.TurnRunning)
	completeTurn(t, mock, h, 1)
	waitPumpDone(t, h)
}

// An input that waited and is removed leaves nothing to show as queued.
func TestRemovingTheOnlyWaitingInputLandsTheHandle(t *testing.T) {
	stubDraft(t)
	_, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-mark-lands")
	registerCodexTestHandle(t, h)
	underWay(t, sendgen.Basis)
	if err := h.Send(draftedInput()); err != nil {
		t.Fatal(err)
	}
	waitPumpExit(t, h)
	if _, err := h.RemoveQueued("af_draft"); err != nil {
		t.Fatal(err)
	}
	waitCodexState(t, h, agents.TurnCancelled)
}
