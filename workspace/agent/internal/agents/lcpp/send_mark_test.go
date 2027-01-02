package lcpp

import (
	"fmt"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/sendmarktest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/harness"
)

var markRuns atomic.Int64

// What reaches this kind's runtime is the user record in its store.
func TestSendMark(t *testing.T) {
	testHome(t)
	sendmarktest.Run(t, func(t *testing.T) sendmarktest.Runtime {
		turns := make([]harness.Turn, 8)
		for i := range turns {
			turns[i] = harness.Turn{Content: "done"}
		}
		wireEngine(t, &scriptedClient{turns: turns})
		m := testMeta(t, fmt.Sprintf("lcpp-mark-%d", markRuns.Add(1)))
		handle, err := NewDriver().Resume(m)
		if err != nil {
			t.Fatal(err)
		}
		h := handle.(*threadHandle)
		var mu sync.Mutex
		var atWrite func()
		// Between the mark and the Commit: this kind has no wait after the Commit.
		h.beforeCommit = func() {
			mu.Lock()
			fn := atWrite
			atWrite = nil
			mu.Unlock()
			if fn != nil {
				fn()
			}
		}
		return sendmarktest.Runtime{
			Handle:  h,
			Name:    m.Name,
			AtWrite: func(fn func()) { mu.Lock(); atWrite = fn; mu.Unlock() },
			Sent: func() []string {
				recs, _, err := Open(sidFor(m)).Records()
				if err != nil {
					t.Error(err)
				}
				var out []string
				for _, r := range recs {
					if r.Kind == KindUser {
						out = append(out, r.Content)
					}
				}
				return out
			},
			Idle: func() bool {
				h.mu.Lock()
				defer h.mu.Unlock()
				return !h.pumping && !h.running
			},
			Queued: func() (int, int) {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.q.Len(), len(h.q.Discards())
			},
			Detach: func() { dropAndWait(t, m.Name) },
			Abort:  h.Abort,
			Discard: func() {
				if _, err := h.Interrupt(agents.InterruptOpts{DiscardQueue: true}); err != nil {
					t.Error(err)
				}
			},
			State: func() agents.TurnState {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.state
			},
		}
	})
}

// A draft that lapses while the record waits for the store's writer is not written.
func TestADraftThatLapsesAtTheStoreWriterIsNotWritten(t *testing.T) {
	testHome(t)
	wireEngine(t, &scriptedClient{turns: []harness.Turn{{Content: "done"}}})
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	var lapsed atomic.Bool
	agents.DraftHolds = func(string, string) bool { return !lapsed.Load() }
	m := testMeta(t, "lcpp-mark-writer")
	handle, err := NewDriver().Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	h.store.mu.Lock()
	if err := h.Send(agents.TurnInput{Prompt: "drafted", Origin: agents.Origin{Kind: agents.OriginMember},
		Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		h.mu.Lock()
		committed := h.cancel != nil
		h.mu.Unlock()
		if committed {
			break
		}
		if time.Now().After(end) {
			t.Fatal("not committed")
		}
	}
	time.Sleep(30 * time.Millisecond) // into the store's lock
	lapsed.Store(true)
	sendgen.Basis()()
	h.store.mu.Unlock()
	waitState(t, h, agents.TurnCancelled)
	recs, _, err := Open(sidFor(m)).Records()
	if err != nil || len(recs) != 0 {
		t.Fatalf("records = %+v, %v", recs, err)
	}
}

// The turn that gave its input back writes nothing of the next one's state on its way out.
func TestTheOldTurnLeavesTheNextOnesStateAlone(t *testing.T) {
	testHome(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	wireEngine(t, &scriptedClient{turns: []harness.Turn{{Content: "done"}}, onSend: func([]harness.Message, []harness.ToolDef) {
		once.Do(func() { close(entered) })
		<-release
	}})
	was := agents.DraftHolds
	t.Cleanup(func() { agents.DraftHolds = was })
	agents.DraftHolds = func(string, string) bool { return true }
	handle, err := NewDriver().Resume(testMeta(t, "lcpp-mark-old"))
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	oldOut, oldGo := make(chan struct{}), make(chan struct{})
	h.afterPutBack = func() { close(oldOut); <-oldGo }
	h.store.mu.Lock()
	if err := h.Send(agents.TurnInput{Prompt: "drafted", Origin: agents.Origin{Kind: agents.OriginMember},
		Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		h.mu.Lock()
		committed := h.cancel != nil
		h.mu.Unlock()
		if committed {
			break
		}
		if time.Now().After(end) {
			t.Fatal("not committed")
		}
	}
	time.Sleep(30 * time.Millisecond) // into the store's lock
	sendgen.Basis()()                 // changed, still holds: back, and sent again at once
	h.store.mu.Unlock()
	<-oldOut
	<-entered
	close(oldGo)
	time.Sleep(50 * time.Millisecond) // the old turn's defers
	h.mu.Lock()
	cancel := h.cancel
	h.mu.Unlock()
	if cancel == nil {
		t.Error("the running turn cannot be stopped")
	}
	close(release)
	waitState(t, h, agents.TurnCompleted)
}
