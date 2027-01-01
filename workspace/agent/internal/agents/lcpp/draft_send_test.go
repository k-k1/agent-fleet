package lcpp

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/draftlapsetest"
)

// A draft can lapse after the queue judged it and before the write: nothing is sent then, and the
// input ends as refused.
func TestADraftThatLapsesBeforeTheWriteIsNotSent(t *testing.T) {
	h, c, _ := startHandle(t, "lcpp-draft-lapsed")
	in, refused := draftlapsetest.Input(t, "cm_draft")
	mustSend(t, h, in)
	for deadline := time.Now().Add(10 * time.Second); !refused(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the input was not reported as never sent")
		}
	}
	expectNoStart(t, h, c)
}
