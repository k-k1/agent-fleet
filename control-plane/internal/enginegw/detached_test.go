package enginegw

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ecs"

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

// heldECS holds the service read until released, whatever the caller's context says.
type heldECS struct {
	*enginetest.ECS
	entered chan struct{}
	release chan struct{}
}

func (f heldECS) DescribeServices(ctx context.Context, in *ecs.DescribeServicesInput,
	opts ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	close(f.entered)
	<-f.release
	return f.ECS.DescribeServices(ctx, in, opts...)
}

// awaitEntered fails unless the goroutine under test reaches its hold.
func awaitEntered(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("control: the goroutine never reached the hold")
	}
}

// assertCounted fails unless wg.Wait blocks while the held goroutine runs and returns once it
// is released. Call it in a synctest bubble: synctest.Wait returns only after the waiting
// goroutine has blocked or finished, so the verdict does not depend on the load on the host.
func assertCounted(t *testing.T, wg *sync.WaitGroup, release func()) {
	t.Helper()
	waited := make(chan struct{})
	go func() { wg.Wait(); close(waited) }()
	synctest.Wait()
	select {
	case <-waited:
		t.Error("Wait returned while the goroutine was still running")
	default:
	}
	release()
	<-waited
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
			synctest.Test(t, func(t *testing.T) {
				st := heldHourStore{entered: make(chan struct{}), release: make(chan struct{})}
				release := sync.OnceFunc(func() { close(st.release) })
				defer release()
				g := Gateway{Store: st, Detached: &sync.WaitGroup{}}
				start(g)
				awaitEntered(t, st.entered)
				assertCounted(t, g.Detached, release)
			})
		})
	}

	// The wake-and-dial goroutine outlives the handler when the client hangs up.
	t.Run("dial", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			api := heldECS{ECS: &enginetest.ECS{Desired: 1, Running: 1},
				entered: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(api.release) })
			defer release()
			// A URL that does not parse: the health probe fails without a socket, which a
			// bubble cannot wait on.
			llm := enginetest.NewEngine(t, "http://[", api)
			g := Gateway{Detached: &sync.WaitGroup{}}

			ctx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/engine/llm/v1/chat/completions",
				strings.NewReader("{}"))
			r.SetPathValue("path", "chat/completions")
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				g.streamed(httptest.NewRecorder(), r, llm, engine.SessionClaims{Key: "llm"},
					enginetest.Membership(), []byte(`{"stream":true}`))
			}()
			awaitEntered(t, api.entered)
			hangUp()
			// Bounded: the heartbeat ticker keeps fake time moving, so a handler that ignored
			// the hang-up would never deadlock the bubble.
			select {
			case <-returned:
			case <-time.After(5 * time.Second):
				t.Fatal("control: the handler did not return after the client hung up")
			}
			assertCounted(t, g.Detached, release)
		})
	})
}
