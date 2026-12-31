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

// An input that asks for a turn of its own is not steered past an async question, and a stop that
// drops it from the queue says so.
func TestAnInputForItsOwnTurnIsNotSteered(t *testing.T) {
	var mu sync.Mutex
	got := map[string]bool{}
	prev := agents.OnInputNotTaken
	agents.OnInputNotTaken = func(_, id string, unsent bool) {
		mu.Lock()
		defer mu.Unlock()
		got[id] = unsent
	}
	t.Cleanup(func() { agents.OnInputNotTaken = prev })
	m, h := startAsking(t, "codex-own-turn")
	held, err := h.SendQueued(agents.TurnInput{Prompt: "task", ClientMessageID: "p1", OwnTurn: true, Origin: agents.Origin{Kind: agents.OriginMember}})
	if err != nil || !held || m.callCount("turn/steer") != 0 {
		t.Errorf("held %v, %v, %d steers", held, err, m.callCount("turn/steer"))
	}
	DropHandle(h.name)
	mu.Lock()
	defer mu.Unlock()
	if !got["p1"] {
		t.Errorf("the dropped input was not reported unsent: %v", got)
	}
}

// The running turn can sleep until its question is answered, so an input that waits for that turn to
// end leaves the question up. With nothing running it is written instead of an answer.
func TestAnInputForItsOwnTurnLeavesTheRunningTurnsQuestion(t *testing.T) {
	own := agents.TurnInput{Prompt: "task", ClientMessageID: "p1", OwnTurn: true, Origin: agents.Origin{Kind: agents.OriginMember}}
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprint("answered ", answered), func(t *testing.T) {
			m, h := startAsking(t, fmt.Sprint("codex-own-turn-asked-", answered))
			if err := h.Send(own); err != nil {
				t.Fatal(err)
			}
			waitQuestion(t, h, "call_1")
			if answered {
				if err := h.Respond(pick("call_1", 1)); err != nil {
					t.Fatalf("the question can no longer be answered: %v", err)
				}
				if n := m.callCount("turn/steer"); n != 1 {
					t.Errorf("%d answers reached the running turn, want 1", n)
				}
			}
			if n := m.callCount("turn/start"); n != 1 {
				t.Errorf("%d turns started before the running one ended, want 1", n)
			}
			m.complete("completed")
			waitCodexCalls(t, m, "turn/start", 2)
			if raw, _ := m.lastCall("turn/start"); inputText(t, raw) != "task" {
				t.Errorf("the next turn got %q", inputText(t, raw))
			}
		})
	}

	m, h := startAsking(t, "codex-own-turn-idle")
	m.complete("completed")
	for deadline := time.Now().Add(waitBackstop); ; time.Sleep(2 * time.Millisecond) {
		h.mu.Lock()
		running := h.running
		h.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the turn did not end")
		}
	}
	waitQuestion(t, h, "call_1")
	if err := h.Send(own); err != nil {
		t.Fatal(err)
	}
	waitQuestion(t, h, "")
	waitCodexCalls(t, m, "turn/start", 2)
}
