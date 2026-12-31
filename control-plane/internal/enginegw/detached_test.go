package enginegw

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// heldHourStore holds the hourly attribution write until released. Every other method is
// unimplemented.
type heldHourStore struct {
	store.Store
	entered chan struct{}
	release chan struct{}
}

func (s heldHourStore) AddEngineMembershipHour(context.Context, string, string, string, string,
	store.EngineMembershipHourCounters) error {
	close(s.entered)
	<-s.release
	return nil
}

// assertCounted fails unless wg.Wait blocks while the held goroutine runs and returns once it
// is released.
func assertCounted(t *testing.T, wg *sync.WaitGroup, entered <-chan struct{}, release func()) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("control: the goroutine never reached the hold")
	}
	waited := make(chan struct{})
	go func() { wg.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Error("Wait returned while the goroutine was still running")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait never returned")
	}
}

// Detached is what lets a caller close the Store safely, so every goroutine a request leaves
// behind has to be counted in it.
func TestDetachedCountsEveryGoroutine(t *testing.T) {
	// The image role: it writes no ledger row, so the hourly write is its only Store call.
	eng := &enginerun.State{Def: engine.Def{Key: "image", API: engine.APIImages}}
	for name, start := range map[string]func(Gateway){
		"admission": func(g Gateway) {
			g.noteEngineMembershipRequest(context.Background(), "image", enginetest.Membership())
		},
		"usage": func(g Gateway) {
			g.RecordUsage(context.Background(), eng, engine.SessionClaims{Key: "image"},
				enginetest.Membership(), Usage{}, time.Second, true, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := heldHourStore{entered: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(st.release) })
			defer release()
			g := Gateway{Store: st, Detached: &sync.WaitGroup{}}
			start(g)
			assertCounted(t, g.Detached, st.entered, release)
		})
	}

	// The wake-and-dial goroutine outlives the handler when the client hangs up.
	t.Run("dial", func(t *testing.T) {
		waking := &wakingEngine{}
		waking.refusals.Store(1 << 30)
		up := httptest.NewServer(waking.handler())
		defer up.Close()
		llm := enginetest.NewEngine(t, up.URL, &enginetest.ECS{Desired: 1, Running: 1})
		g := Gateway{Detached: &sync.WaitGroup{}}

		ctx, hangUp := context.WithCancel(context.Background())
		defer hangUp()
		entered, held := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		onEngineWakingSaved = func() {
			close(entered)
			hangUp()
			<-held
		}
		defer func() {
			release()
			g.Detached.Wait()
			onEngineWakingSaved = nil
		}()

		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/engine/llm/v1/chat/completions",
			strings.NewReader("{}"))
		r.SetPathValue("path", "chat/completions")
		g.streamed(httptest.NewRecorder(), r, llm, engine.SessionClaims{Key: "llm"},
			enginetest.Membership(), []byte(`{"stream":true}`))
		assertCounted(t, g.Detached, entered, release)
	})
}
