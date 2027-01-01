package codex

import (
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// The last question about a draft is the one right before turn/start is written: a draft that lapsed
// after the pump committed the turn is not sent.
func TestADraftThatLapsesBeforeTurnStartIsNotSent(t *testing.T) {
	var asked atomic.Int32
	var unsent atomic.Bool
	wasHolds, wasNot := agents.DraftHolds, agents.OnInputNotTaken
	t.Cleanup(func() { agents.DraftHolds, agents.OnInputNotTaken = wasHolds, wasNot })
	agents.DraftHolds = func(string, string) bool { return asked.Add(1) <= 2 } // Take and Commit
	agents.OnInputNotTaken = func(_, id string, never bool) { unsent.Store(never && id == "af_draft") }

	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-draft-lapsed")
	registerCodexTestHandle(t, h)
	in := agents.TurnInput{Prompt: "do it", ClientMessageID: "af_draft", Origin: agents.Origin{Kind: agents.OriginMember},
		OwnTurn: true, Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}
	if err := h.Send(in); err != nil {
		t.Fatal(err)
	}
	waitPumpDone(t, h)
	if n := mock.callCount("turn/start"); n != 0 || !unsent.Load() {
		t.Fatalf("turn/start was sent %d times, reported unsent %v", n, unsent.Load())
	}
}

// The connection's other writers can make turn/start wait after the last judgement, and a record can
// change in that wait.
func TestADraftThatLapsesAtTheWriterIsNotSent(t *testing.T) {
	var lapsed, unsent atomic.Bool
	wasHolds, wasNot := agents.DraftHolds, agents.OnInputNotTaken
	t.Cleanup(func() { agents.DraftHolds, agents.OnInputNotTaken = wasHolds, wasNot })
	agents.DraftHolds = func(string, string) bool { return !lapsed.Load() }
	agents.OnInputNotTaken = func(_, id string, never bool) { unsent.Store(never && id == "af_draft") }

	mock, cl := newMockCodexServer(t)
	h := newCodexTestHandle(t, cl, "codex-draft-at-writer")
	registerCodexTestHandle(t, h)
	cl.wmu.Lock()
	in := agents.TurnInput{Prompt: "do it", ClientMessageID: "af_draft", Origin: agents.Origin{Kind: agents.OriginMember},
		OwnTurn: true, Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}
	if err := h.Send(in); err != nil {
		t.Fatal(err)
	}
	waitAtTheWriter(t, cl)
	done := sendgen.Write()
	lapsed.Store(true)
	done()
	cl.wmu.Unlock()
	waitPumpDone(t, h)
	if n := mock.callCount("turn/start"); n != 0 || !unsent.Load() {
		t.Fatalf("turn/start was sent %d times, reported unsent %v", n, unsent.Load())
	}
}
