package agy

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/sendmarktest"
)

var markRuns atomic.Int64

func TestSendMark(t *testing.T) {
	sendmarktest.Run(t, func(t *testing.T) sendmarktest.Runtime {
		// A short valid session name: a held input gets a file only under one.
		f := newFakeStreamNamed(t, fmt.Sprintf("agy-mark-%d", markRuns.Add(1)))
		h := f.h
		var mu sync.Mutex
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
			Sent:    func() []string { return f.lines("turn ") },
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
			Detach: func() { h.Detach() },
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
