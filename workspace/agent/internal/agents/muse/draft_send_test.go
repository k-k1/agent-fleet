package muse

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/draftlapsetest"
	"sync/atomic"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp/msptest"
)

// A draft can lapse after the queue judged it and before the write: nothing is sent then, and the
// input ends as refused.
func TestADraftThatLapsesBeforeTheWriteIsNotSent(t *testing.T) {
	h := &threadHandle{}
	host := newTestHandle(t, h)
	var started atomic.Int32
	host.Handle(msp.MethodTurnStart, func(msptest.Message) (any, *msp.Error) {
		started.Add(1)
		return msp.CommandAcceptedResult{}, nil
	})
	in, refused := draftlapsetest.Input(t, "cm_draft")
	if err := h.Send(in); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); !refused(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the input was not reported as never sent")
		}
	}
	if n := started.Load(); n != 0 {
		t.Errorf("the host got %d turn/start", n)
	}
}
