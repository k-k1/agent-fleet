package agy

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/draftlapsetest"
)

// A draft can lapse after the queue judged it and before the write: nothing is sent then, and the
// input ends as refused.
func TestADraftThatLapsesBeforeTheWriteIsNotSent(t *testing.T) {
	f := newFakeStream(t)
	in, refused := draftlapsetest.Input(t, "cm_draft")
	if err := f.h.Send(in); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); !refused(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the input was not reported as never sent")
		}
	}
	// The next input reaching the child shows that the pipe was read past the refused one's place.
	if err := f.h.Send(agents.TurnInput{Prompt: "next", Origin: agents.Origin{Kind: agents.OriginMember}}); err != nil {
		t.Fatal(err)
	}
	f.waitRead(t, "next")
	if got := f.lines("turn "); len(got) != 1 {
		t.Errorf("the child read %v", got)
	}
}
