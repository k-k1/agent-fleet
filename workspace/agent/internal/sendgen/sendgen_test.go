package sendgen_test

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// A write that is under way may already be public: no mark stays through it, and none is taken inside
// it.
func TestAWriteUnderWay(t *testing.T) {
	for name, c := range map[string]struct {
		write func() func()
		take  func() sendgen.Mark
	}{
		"a decision, for a read": {sendgen.Decide, sendgen.Decisions},
		"a decision, for a send": {sendgen.Decide, sendgen.All},
		"a write, for a send":    {sendgen.Write, sendgen.All},
	} {
		t.Run(name, func(t *testing.T) {
			before := c.take()
			end := c.write()
			if before.Stayed() {
				t.Error("stayed during the write")
			}
			taken := make(chan sendgen.Mark)
			go func() { taken <- c.take() }()
			select {
			case <-taken:
				t.Fatal("a mark was taken inside the write")
			case <-time.After(50 * time.Millisecond):
			}
			end()
			if m := <-taken; !m.Stayed() || before.Stayed() {
				t.Error("after the write")
			}
		})
	}
	m := sendgen.Decisions()
	defer sendgen.Write()()
	if !m.Stayed() {
		t.Error("a read beside a read's write")
	}
}
