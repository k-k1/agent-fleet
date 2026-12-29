package codex

import (
	"encoding/json"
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
	t.Cleanup(func() { agents.OnInputTaken = prev })
	had := func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(got, "codex-taken/"+id)
	}
	m, h := startAsking(t, "codex-taken")
	m.complete("completed")
	waitCodexState(t, h, agents.TurnCompleted)
	m.mu.Lock()
	m.failNextStart = json.RawMessage(`{"code":-32000,"message":"usage limit"}`)
	m.mu.Unlock()
	member := agents.TurnInput{Prompt: "refused", ClientMessageID: "m1", Origin: agents.Origin{Kind: agents.OriginMember}}
	if err := h.Send(member); err != nil {
		t.Fatal(err)
	}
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
	if had("m1") {
		t.Error("the refused input was reported as taken")
	}
}
