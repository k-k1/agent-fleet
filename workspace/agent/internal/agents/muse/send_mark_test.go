package muse

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/sendmarktest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp/msptest"
)

func TestSendMark(t *testing.T) {
	sendmarktest.Run(t, func(t *testing.T) sendmarktest.Runtime {
		// A held file needs a session name without the subtest's slashes.
		h := &threadHandle{name: fmt.Sprintf("mark-%d", handleSeq.Add(1))}
		host := newTestHandle(t, h)
		registerHandle(t, h.name, h)
		var mu sync.Mutex
		var sent []string
		var turns int
		host.Handle(msp.MethodTurnStart, func(m msptest.Message) (any, *msp.Error) {
			var p msp.TurnStartParams
			if err := json.Unmarshal(m.Params, &p); err != nil {
				t.Errorf("turn/start params: %v", err)
				return nil, nil
			}
			mu.Lock()
			sent = append(sent, *p.Input[0].Text)
			turns++
			turn := "t-" + p.CommandID
			mu.Unlock()
			go func() {
				time.Sleep(10 * time.Millisecond) // after the answer
				host.Notify(msp.NotificationTurnStarted, msp.TurnStartedParams{TurnID: turn, SessionID: h.sid, CommandID: p.CommandID})
				host.Notify(msp.NotificationTurnCompleted, msp.TurnCompletedParams{
					TurnID: turn, SessionID: h.sid, Terminal: msp.TurnTerminalCompleted,
				})
			}()
			return msp.CommandAcceptedResult{}, nil
		})
		host.Handle(msp.MethodTurnInterrupt, func(msptest.Message) (any, *msp.Error) {
			return msp.CommandAcceptedResult{}, nil
		})
		var atWrite func()
		h.beforeWrite = func() {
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
			Name:    h.name,
			AtWrite: func(fn func()) { mu.Lock(); atWrite = fn; mu.Unlock() },
			Sent: func() []string {
				mu.Lock()
				defer mu.Unlock()
				return append([]string(nil), sent...)
			},
			Idle: func() bool {
				h.mu.Lock()
				defer h.mu.Unlock()
				return !h.running && h.startDone == nil && h.tq().Head() == nil
			},
			Queued: func() (int, int) {
				h.mu.Lock()
				defer h.mu.Unlock()
				return h.tq().Len(), len(h.tq().Discards())
			},
			Detach: func() { DropHandle(h.name) },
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
			Down: func() { h.Down()() },
		}
	})
}
