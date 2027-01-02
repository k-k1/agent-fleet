// Package sendmarktest holds the cases every Managed driver owes the write-time mark
// (agents.SendMark), so that each driver runs the same table and a missing case shows. A driver
// supplies the Runtime; the cases are here.
package sendmarktest

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// Handle is what the cases ask of a driver's handle.
type Handle interface {
	Send(agents.TurnInput) error
	Interrupt(agents.InterruptOpts) (agents.InterruptResult, error)
	RemoveQueued(id string) (agents.QueueItem, error)
}

// Runtime is one driver's handle on a fake runtime that answers every turn at once.
type Runtime struct {
	Handle Handle
	// Name is the session's, as the queue knows it.
	Name string
	// AtWrite arms f to run once, after the queue judged the next input and before it is written.
	AtWrite func(f func())
	// Sent are the prompts that reached the runtime, in order.
	Sent func() []string
	// Idle says that no pump and no turn runs.
	Idle func() bool
	// Queued counts the queued inputs and the kept discards.
	Queued func() (queued, discards int)
	// Detach is the stop / archive teardown, Abort the Agent's shutdown.
	Detach, Abort func()
	// Down is the other half of the shutdown, on the drivers that have one.
	Down func()
	// Discard is the stop that discards the queue.
	Discard func()
	// State is what the handle shows.
	State func() agents.TurnState
}

const (
	drafted = "drafted"
	member  = "member's own"
	later   = "after it"
)

// Run runs the cases, each on a Runtime of its own.
func Run(t *testing.T, newRuntime func(t *testing.T) Runtime) {
	cases := []struct {
		name string
		run  func(t *testing.T, r Runtime, s *stubs)
	}{
		{"lapsed at the write", func(t *testing.T, r Runtime, s *stubs) {
			r.AtWrite(func() { s.lapsed.Store(true); sendgen.Basis()() })
			send(t, r, draft())
			settle(t, r, nil, 0, 0)
		}},
		{"changed at the write, still holds", func(t *testing.T, r Runtime, s *stubs) {
			r.AtWrite(func() { sendgen.Basis()() })
			send(t, r, draft())
			settle(t, r, []string{drafted}, 0, 0)
		}},
		{"paused at the write", func(t *testing.T, r Runtime, s *stubs) {
			r.AtWrite(func() { s.paused.Store(true); agents.ChangeHold()() })
			send(t, r, scheduled())
			settle(t, r, nil, 0, 0)
		}},
		{"change under way", func(t *testing.T, r Runtime, s *stubs) {
			done := underWay(t, sendgen.Basis)
			send(t, r, draft())
			settle(t, r, nil, 1, 0)
			done()
			settle(t, r, []string{drafted}, 0, 0)
		}},
		{"stopped at the write", func(t *testing.T, r Runtime, s *stubs) {
			r.AtWrite(func() {
				sendgen.Basis()()
				stop(t, r)
			})
			send(t, r, draft())
			settle(t, r, nil, 0, 1)
		}},
		{"stopped while waiting", func(t *testing.T, r Runtime, s *stubs) {
			done := underWay(t, sendgen.Basis)
			send(t, r, draft())
			settle(t, r, nil, 1, 0)
			stop(t, r)
			done()
			settle(t, r, nil, 0, 1)
		}},
		{"removed while waiting", func(t *testing.T, r Runtime, s *stubs) {
			done := underWay(t, sendgen.Basis)
			send(t, r, draft())
			settle(t, r, nil, 1, 0)
			if _, err := r.Handle.RemoveQueued(draft().ClientMessageID); err != nil {
				t.Fatal(err)
			}
			done()
			settle(t, r, nil, 0, 0)
		}},
		{"queue discarded while waiting", func(t *testing.T, r Runtime, s *stubs) {
			done := agents.ChangeHold()
			send(t, r, peer())
			settle(t, r, nil, 1, 0)
			r.Discard()
			done()
			settle(t, r, nil, 0, 1)
		}},
		{"detached while waiting", func(t *testing.T, r Runtime, s *stubs) {
			done := underWay(t, sendgen.Basis)
			send(t, r, draft())
			settle(t, r, nil, 1, 0)
			r.Detach()
			done()
			r.State = nil // a dropped handle's state is read by nobody
			settle(t, r, nil, 0, 0)
		}},
		{"shut down while waiting", func(t *testing.T, r Runtime, s *stubs) {
			done := underWay(t, sendgen.Basis)
			send(t, r, draft())
			settle(t, r, nil, 1, 0)
			r.Abort()
			done()
			time.Sleep(100 * time.Millisecond)
			if got := r.Sent(); len(got) != 0 {
				t.Fatalf("sent %q", got)
			}
		}},
		{"later input behind a waiting one", func(t *testing.T, r Runtime, s *stubs) {
			done := underWay(t, sendgen.Basis)
			send(t, r, draft())
			settle(t, r, nil, 1, 0)
			judged := s.asked.Load()
			send(t, r, own(later))
			settle(t, r, nil, 2, 0)
			if n := s.asked.Load(); n != judged {
				t.Fatalf("the waiting input was judged %d more times", n-judged)
			}
			done()
			settle(t, r, []string{drafted, later}, 0, 0)
		}},
		{"stop lets the later input go", func(t *testing.T, r Runtime, s *stubs) {
			underWay(t, sendgen.Basis)
			send(t, r, draft())
			settle(t, r, nil, 1, 0)
			send(t, r, own(later))
			stop(t, r)
			settle(t, r, []string{later}, 0, 1)
		}},
		{"removal lets the later input go", func(t *testing.T, r Runtime, s *stubs) {
			underWay(t, sendgen.Basis)
			send(t, r, draft())
			settle(t, r, nil, 1, 0)
			send(t, r, own(later))
			if _, err := r.Handle.RemoveQueued(draft().ClientMessageID); err != nil {
				t.Fatal(err)
			}
			settle(t, r, []string{later}, 0, 0)
		}},
		// A pause's drop can take the waiting input's file before the member removes it.
		{"removal of a dropped head lets the later input go", func(t *testing.T, r Runtime, s *stubs) {
			underWay(t, agents.ChangeHold)
			send(t, r, scheduled())
			settle(t, r, nil, 1, 0)
			agents.DropHeld(r.Name, agents.DropPaused)
			send(t, r, own(later))
			if _, err := r.Handle.RemoveQueued(scheduled().ClientMessageID); !errors.Is(err, agents.ErrNotQueued) {
				t.Fatalf("remove = %v", err)
			}
			settle(t, r, []string{later}, 0, 0)
		}},
		{"the agent goes down at the write", func(t *testing.T, r Runtime, s *stubs) {
			if r.Down == nil {
				t.Skip("no Down")
			}
			r.AtWrite(func() { agents.ChangeHold()(); r.Down() })
			send(t, r, peer())
			settle(t, r, nil, 1, 0)
			// The next start finds it.
			if items := agents.DurableQueueItems(r.Name); len(items) != 1 {
				t.Fatalf("saved = %+v", items)
			}
		}},
		{"member's own input is not marked", func(t *testing.T, r Runtime, s *stubs) {
			underWay(t, sendgen.Basis)
			underWay(t, agents.ChangeHold)
			r.AtWrite(func() { agents.ChangeHold()(); sendgen.Basis()() })
			send(t, r, own(member))
			settle(t, r, []string{member}, 0, 0)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := stub(t)
			c.run(t, newRuntime(t), s)
		})
	}
}

type stubs struct {
	lapsed, paused atomic.Bool
	asked          atomic.Int32
}

func stub(t *testing.T) *stubs {
	s := &stubs{}
	holds, held := agents.DraftHolds, agents.HeldBack
	t.Cleanup(func() { agents.DraftHolds, agents.HeldBack = holds, held })
	agents.DraftHolds = func(string, string) bool { s.asked.Add(1); return !s.lapsed.Load() }
	agents.HeldBack = func(string, time.Time) bool { return s.paused.Load() }
	return s
}

// underWay begins a change and ends it with the test at the latest.
func underWay(t *testing.T, change func() func()) (done func()) {
	done = sync.OnceFunc(change())
	t.Cleanup(done)
	return done
}

func own(prompt string) agents.TurnInput {
	return agents.TurnInput{Prompt: prompt, ClientMessageID: "af_" + prompt[:5], Origin: agents.Origin{Kind: agents.OriginMember}}
}

func draft() agents.TurnInput {
	in := own(drafted)
	in.OwnTurn, in.Draft = true, &agents.DraftRef{Message: "m1", Key: "k1"}
	return in
}

func scheduled() agents.TurnInput {
	return agents.TurnInput{Prompt: drafted, ClientMessageID: "af_sched", Origin: agents.Origin{Kind: agents.OriginSchedule}}
}

func peer() agents.TurnInput {
	return agents.TurnInput{Prompt: drafted, ClientMessageID: "af_peer", Origin: agents.Origin{Kind: agents.OriginPeer, From: "other"}}
}

func send(t *testing.T, r Runtime, in agents.TurnInput) {
	t.Helper()
	if err := r.Handle.Send(in); err != nil {
		t.Fatal(err)
	}
}

func stop(t *testing.T, r Runtime) {
	if _, err := r.Handle.Interrupt(agents.InterruptOpts{}); err != nil {
		t.Error(err)
	}
}

// settle waits for the handle to go idle with exactly these prompts sent and these counts.
func settle(t *testing.T, r Runtime, sent []string, queued, discards int) {
	t.Helper()
	var got []string
	var q, d int
	ok := func() bool {
		if !r.Idle() {
			return false
		}
		got = r.Sent()
		q, d = r.Queued()
		if q == 0 && r.State != nil {
			// Nothing waits and nothing runs: it must not still read as working.
			switch r.State() {
			case agents.TurnQueued, agents.TurnStarting, agents.TurnRunning, agents.TurnInterrupting:
				return false
			}
		}
		return slices.Equal(got, sent) && q == queued && d == discards
	}
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		// Twice, so that a pump about to start is not taken for an idle handle.
		if ok() {
			time.Sleep(30 * time.Millisecond)
			if ok() {
				return
			}
		}
		if time.Now().After(end) {
			state := agents.TurnState("")
			if r.State != nil {
				state = r.State()
			}
			t.Fatalf("sent %q, %d queued, %d discards, idle %v, state %s; want %q, %d, %d", got, q, d, r.Idle(), state, sent, queued, discards)
		}
	}
}
