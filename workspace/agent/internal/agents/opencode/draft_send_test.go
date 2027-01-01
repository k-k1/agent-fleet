package opencode

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/draftlapsetest"
)

// A draft can lapse after the queue judged it and before the write: nothing is sent then, and the
// input ends as refused.
func TestADraftThatLapsesBeforeTheWriteIsNotSent(t *testing.T) {
	m, srv := newMockServe(t)
	h := newTestHandle(t, srv)
	in, refused := draftlapsetest.Input(t, "msg_draft")
	if err := h.Send(in); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); !refused(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the input was not reported as never sent")
		}
	}
	waitPumpIdle(t, h)
	m.mu.Lock()
	defer m.mu.Unlock()
	// The request's headers may have gone: no text of it did, which is all serve could run.
	for _, text := range m.turns {
		if text != "" {
			t.Errorf("serve got %q", text)
		}
	}
}

func okOf(_ agents.SendMark, ok bool) bool { return ok }
