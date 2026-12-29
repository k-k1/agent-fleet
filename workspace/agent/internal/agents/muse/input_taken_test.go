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

// inputsTaken records the inputs the driver says its host has.
func inputsTaken(t *testing.T) (had func(id string) bool) {
	var mu sync.Mutex
	var got []string
	prev := agents.OnInputTaken
	agents.OnInputTaken = func(_, id string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, id)
	}
	t.Cleanup(func() { agents.OnInputTaken = prev })
	return func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(got, id)
	}
}

// A turn/started that names no command is taken for our turn's, but it can be another one's: only
// an answer or a turn that names the input says that the host has it.
func TestAnUnnamedStartIsNoReceipt(t *testing.T) {
	had := inputsTaken(t)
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

// Another client's unnamed turn starts while our start is out, and the host queues ours behind
// it. Our own turn names its command later, and that is the receipt.
func TestAQueuedStartIsReceiptedByItsOwnTurn(t *testing.T) {
	had := inputsTaken(t)
	h := &threadHandle{}
	host := newTestHandle(t, h)
	asked, answer := make(chan string, 1), make(chan struct{})
	host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
		var p msp.TurnStartParams
		json.Unmarshal(m.Params, &p)
		asked <- p.CommandID
		<-answer
		return msp.TurnStartResult{Disposition: msp.TurnStartDispositionQueued, TurnID: p.CommandID}, nil
	})
	sent := make(chan error, 1)
	go func() { sent <- h.Send(memberInput("go", "cm-queued")) }()
	command := <-asked
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: "turn_other", SessionID: h.sid})
	waitEvent(t, h, agents.TurnRunning)
	close(answer)
	<-sent
	if had("cm-queued") {
		t.Error("an input in the host's queue counted as taken")
	}
	host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{TurnID: "turn_other", SessionID: h.sid, Terminal: msp.TurnTerminalCompleted})
	host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{CommandID: command, TurnID: command, SessionID: h.sid})
	for end := time.Now().Add(5 * time.Second); !had("cm-queued"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the turn that names the input gave no receipt")
		}
	}
}

// An older host's answer without a disposition says only that it accepted the command. The history
// read after a reconnect names the input, in its items or, without items, in its last turn.
func TestAnAnswerWithoutDispositionIsNoReceipt(t *testing.T) {
	had := inputsTaken(t)
	for id, reload := range map[string]func(h *threadHandle, command string){
		"cm-items": func(h *threadHandle, command string) {
			h.reconcileQueuedStartLocked(h.sid, []msp.Item{{Kind: msp.ItemKindUserMessage, CommandID: &command}}, false)
		},
		"cm-last": func(h *threadHandle, command string) {
			h.reconcileQueuedStartLocked(h.sid, nil, false, nil, &msp.LastTurn{TurnID: command})
		},
	} {
		h := &threadHandle{}
		host := newTestHandle(t, h)
		command := make(chan string, 1)
		host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
			var p msp.TurnStartParams
			json.Unmarshal(m.Params, &p)
			command <- p.CommandID
			return map[string]string{"status": "accepted"}, nil
		})
		if err := h.Send(memberInput("go", id)); err != nil {
			t.Fatal(err)
		}
		if had(id) {
			t.Errorf("%s: an answer without a disposition counted as a receipt", id)
		}
		h.mu.Lock()
		reload(h, <-command)
		h.mu.Unlock()
		if !had(id) {
			t.Errorf("%s: the history that names the input gave no receipt", id)
		}
	}
}
