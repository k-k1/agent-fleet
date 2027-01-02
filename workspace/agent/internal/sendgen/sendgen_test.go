package sendgen_test

import (
	"context"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// A write that is under way may already be public: no mark stays through it, and none is taken inside
// it.
func TestAWriteUnderWay(t *testing.T) {
	for name, c := range map[string]struct {
		write func() func()
		take  func(context.Context) (sendgen.Mark, error)
	}{
		"a decision, for a read": {sendgen.Decide, sendgen.Decisions},
		"a decision, for a send": {sendgen.Decide, sendgen.All},
		"a write, for a send":    {sendgen.Write, sendgen.All},
	} {
		t.Run(name, func(t *testing.T) {
			before := taken(t, c.take)
			end := c.write()
			if before.Stayed() {
				t.Error("stayed during the write")
			}
			gone, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			if _, err := c.take(gone); err == nil {
				t.Error("a mark was taken inside the write, or the wait outlived its context")
			}
			later := make(chan sendgen.Mark)
			go func() { m, _ := c.take(context.Background()); later <- m }()
			select {
			case <-later:
				t.Fatal("a mark was taken inside the write")
			case <-time.After(50 * time.Millisecond):
			}
			end()
			if m := <-later; !m.Stayed() || before.Stayed() {
				t.Error("after the write")
			}
		})
	}
	m := taken(t, sendgen.Decisions)
	defer sendgen.Write()()
	if !m.Stayed() {
		t.Error("a read beside a read's write")
	}
}

func taken(t *testing.T, take func(context.Context) (sendgen.Mark, error)) sendgen.Mark {
	t.Helper()
	m, err := take(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return m
}
