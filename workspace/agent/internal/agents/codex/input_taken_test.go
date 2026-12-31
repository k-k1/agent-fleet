package codex

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// An input codex refuses leaves nothing in the thread, so it never counts as taken.
func TestOnlyAnAnsweredStartIsTaken(t *testing.T) {
	var mu sync.Mutex
	var got []string
	prev := agents.OnInputTaken
	agents.OnInputTaken = func(name, id string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, name+"/"+id)
	}
	prevNot := agents.OnInputNotTaken
	agents.OnInputNotTaken = func(name, id string, unsent bool) {
		if unsent {
			agents.OnInputTaken(name, "refused:"+id)
		}
	}
	t.Cleanup(func() { agents.OnInputTaken, agents.OnInputNotTaken = prev, prevNot })
	had := func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(got, "codex-taken/"+id)
	}
	m, h := startAsking(t, "codex-taken")
	m.complete("completed")
	waitCodexState(t, h, agents.TurnCompleted)
	m.mu.Lock()
	m.failNextStart = json.RawMessage(`{"code":-32000,"message":"a turn is already active"}`)
	hold := make(chan struct{})
	m.holdStart = hold
	m.mu.Unlock()
	member := agents.TurnInput{Prompt: "refused", ClientMessageID: "m1", Origin: agents.Origin{Kind: agents.OriginMember}}
	if err := h.Send(member); err != nil {
		t.Fatal(err)
	}
	waitCodexCalls(t, m, "turn/start", 2)
	// Another turn of the thread starts while the answer is out.
	m.notify("turn/started", map[string]any{"threadId": "thr_test", "turn": map[string]any{"id": "turn_other"}})
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		seen := h.turnID == "turn_other"
		h.mu.Unlock()
		if seen {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the other turn's start was not read")
		}
	}
	m.mu.Lock()
	m.holdStart = nil
	m.mu.Unlock()
	close(hold)
	waitCodexState(t, h, agents.TurnFailed)
	member.Prompt, member.ClientMessageID = "taken", "m2"
	if err := h.Send(member); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); !had("m2"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the answered input was not reported: %v", got)
		}
	}
	if !had("refused:m1") || had("refused:m2") {
		t.Errorf("refusals reported: %v", got)
	}
	if had("m1") {
		t.Error("the refused input was reported as taken")
	}
}

// A steer that got no clear answer falls back to the queue. The runtime can have the input, so a
// stop that drops the queued copy does not make it unsent.
func TestADroppedFallbackOfAnUnclearSteer(t *testing.T) {
	for _, vague := range []bool{false, true} {
		var mu sync.Mutex
		got := map[string]bool{}
		prev := agents.OnInputNotTaken
		agents.OnInputNotTaken = func(_, id string, unsent bool) {
			mu.Lock()
			defer mu.Unlock()
			got[id] = unsent
		}
		t.Cleanup(func() { agents.OnInputNotTaken = prev })
		m, h := startAsking(t, fmt.Sprint("codex-vague-", vague))
		m.mu.Lock()
		m.failNextSteer, m.vagueSteer = true, vague
		m.mu.Unlock()
		if err := h.Steer(agents.TurnInput{Prompt: "task", ClientMessageID: "p1", Origin: agents.Origin{Kind: agents.OriginMember}}); err != nil {
			t.Fatal(err)
		}
		DropHandle(h.name)
		mu.Lock()
		if unsent, told := got["p1"]; !told || unsent == vague {
			t.Errorf("vague answer %v: told %v, unsent %v", vague, told, unsent)
		}
		mu.Unlock()
	}
}
