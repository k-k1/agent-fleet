package muse

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp/msptest"
)

// A turn/started that names no command is taken for our turn's, but it can be another one's: only
// an answer or a turn that names the input says that the host has it.
func TestAnUnnamedStartIsNoReceipt(t *testing.T) {
	var mu sync.Mutex
	var got []string
	prev := agents.OnInputTaken
	agents.OnInputTaken = func(_, id string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, id)
	}
	t.Cleanup(func() { agents.OnInputTaken = prev })
	had := func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(got, id)
	}
	for _, refused := range []bool{true, false} {
		id := map[bool]string{true: "cm-refused", false: "cm-taken"}[refused]
		h := &threadHandle{}
		host := newTestHandle(t, h)
		asked, answer := make(chan struct{}), make(chan struct{})
		host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
			var p msp.TurnStartParams
			json.Unmarshal(m.Params, &p)
			close(asked)
			<-answer
			if refused {
				return nil, &msp.Error{Code: -32602, Message: "a turn is active"}
			}
			return msp.TurnStartResult{Disposition: msp.TurnStartDispositionStarted, StartedNewTurn: true, TurnID: p.CommandID}, nil
		})
		sent := make(chan error, 1)
		go func() { sent <- h.Send(memberInput("go", id)) }()
		<-asked
		host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "turn_other", SessionID: h.sid})
		waitEvent(t, h, agents.TurnRunning)
		if had(id) {
			t.Errorf("%s: an unnamed start counted as a receipt", id)
		}
		close(answer)
		<-sent
		if refused {
			time.Sleep(20 * time.Millisecond)
			if had(id) {
				t.Error("the refused input was reported as taken")
			}
			continue
		}
		for end := time.Now().Add(5 * time.Second); !had(id); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the answered input was not reported")
			}
		}
	}
}
