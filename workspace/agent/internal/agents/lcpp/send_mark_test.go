package lcpp

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/sendmarktest"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/harness"
)

var markRuns atomic.Int64

// What reaches this kind's runtime is the user record in its store.
func TestSendMark(t *testing.T) {
	testHome(t)
	sendmarktest.Run(t, func(t *testing.T) sendmarktest.Runtime {
		turns := make([]harness.Turn, 8)
		for i := range turns {
			turns[i] = harness.Turn{Content: "done"}
		}
		wireEngine(t, &scriptedClient{turns: turns})
		m := testMeta(t, fmt.Sprintf("lcpp-mark-%d", markRuns.Add(1)))
		handle, err := NewDriver().Resume(m)
		if err != nil {
			t.Fatal(err)
		}
		h := handle.(*threadHandle)
		var mu sync.Mutex
		var atWrite func()
		// Between the mark and the Commit: this kind has no wait after the Commit.
		h.beforeCommit = func() {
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
			Name:    m.Name,
			AtWrite: func(fn func()) { mu.Lock(); atWrite = fn; mu.Unlock() },
			Sent: func() []string {
				recs, _, err := Open(sidFor(m)).Records()
				if err != nil {
					t.Error(err)
				}
				var out []string
				for _, r := range recs {
					if r.Kind == KindUser {
						out = append(out, r.Content)
					}
				}
				return out
			},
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
			Detach: func() { dropAndWait(t, m.Name) },
			Abort:  h.Abort,
		}
	})
}
