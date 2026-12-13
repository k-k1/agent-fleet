package mcpcatalogsrv

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// TestFeaturedShutdownCancelsWorkInFlight: a caller who leaves does not cancel a fetch or a
// Registry read the service started, but Shutdown does, waits for both to end, and nothing new
// starts upstream after it.
func TestFeaturedShutdownCancelsWorkInFlight(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.src.hold = make(chan struct{}) // never released: only a cancellation ends the fetch
	var readCancelled atomic.Bool
	reading := make(chan struct{}, 1)
	rg.f.versions.read = func(ctx context.Context, _, _ string) (mcpcatalog.RegistryServer, error) {
		reading <- struct{}{}
		<-ctx.Done()
		readCancelled.Store(true)
		return mcpcatalog.RegistryServer{}, ctx.Err()
	}

	caller, leave := context.WithCancel(context.Background())
	fetchDone := make(chan struct{})
	go func() {
		defer close(fetchDone)
		_, _ = rg.f.TakeIn(caller)
	}()
	for rg.src.calls.Load() < 1 {
		time.Sleep(time.Millisecond)
	}
	// Run is already going: its first tick waits on the same fetch, then on the daily ticker.
	ranEarly := make(chan struct{})
	go func() { rg.f.Run(context.Background()); close(ranEarly) }()
	viewer, gone := context.WithCancel(context.Background())
	go rg.f.versions.get(viewer, "io.example/a", "1.0.0")
	<-reading

	// The caller and the viewer leave: the fetch and the read go on.
	leave()
	gone()
	time.Sleep(50 * time.Millisecond)
	select {
	case <-fetchDone:
		t.Fatal("a caller leaving cancelled the shared fetch")
	default:
	}
	if readCancelled.Load() {
		t.Fatal("a viewer leaving cancelled the Registry read")
	}

	start := time.Now()
	rg.f.Shutdown(5 * time.Second)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Shutdown waited %s for cancelled work", d)
	}
	// fetchDone is closed by the caller's goroutine just after the fetch's own work ends: a bounded
	// wait, so scheduler order is not what the test checks.
	select {
	case <-fetchDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the fetch still runs after Shutdown")
	}
	if !readCancelled.Load() {
		t.Fatal("the Registry read was not cancelled by Shutdown")
	}
	select {
	case <-ranEarly:
	case <-time.After(2 * time.Second):
		t.Fatal("a running Run did not return on Shutdown")
	}

	// Nothing new starts upstream, and Run returns at once.
	calls := rg.src.calls.Load()
	if fetched, _ := rg.f.fetch(context.Background(), false); fetched || rg.src.calls.Load() != calls {
		t.Fatal("a fetch started after Shutdown")
	}
	if rd := rg.f.versions.get(context.Background(), "io.example/b", "1.0.0"); !rd.failed {
		t.Fatalf("a read started after Shutdown: %+v", rd)
	}
	ran := make(chan struct{})
	go func() { rg.f.Run(context.Background()); close(ran) }()
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after Shutdown")
	}
}

// blockingStore's GetMCPShortlistFetch blocks until its context ends, as a stuck database would.
type blockingStore struct {
	anyLease
	entered chan struct{}
	ended   atomic.Bool
}

func (b *blockingStore) GetMCPShortlistFetch(ctx context.Context) (store.MCPShortlistFetch, bool, error) {
	b.entered <- struct{}{}
	<-ctx.Done()
	b.ended.Store(true)
	return store.MCPShortlistFetch{}, false, ctx.Err()
}

// TestFeaturedShutdownCancelsTheTick: a tick blocked in the store is cancelled by Shutdown, which
// returns only after Run has; the caller's own context still ends Run as before.
func TestFeaturedShutdownCancelsTheTick(t *testing.T) {
	rg := newFeaturedRig(t)
	bs := &blockingStore{anyLease: anyLease{rg.cp.st, rg.now}, entered: make(chan struct{}, 1)}
	f := newFeatured(bs, rg.src, rg.cat.Version, rg.now)
	ran := make(chan struct{})
	go func() { f.Run(context.Background()); close(ran) }()
	<-bs.entered
	f.Shutdown(5 * time.Second)
	if !bs.ended.Load() {
		t.Fatal("Shutdown returned while the store read still ran")
	}
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return on Shutdown")
	}

	// The caller's cancellation, without Shutdown.
	bs2 := &blockingStore{anyLease: anyLease{rg.cp.st, rg.now}, entered: make(chan struct{}, 1)}
	f2 := newFeatured(bs2, rg.src, rg.cat.Version, rg.now)
	ctx, cancel := context.WithCancel(context.Background())
	ran2 := make(chan struct{})
	go func() { f2.Run(ctx); close(ran2) }()
	<-bs2.entered
	cancel()
	select {
	case <-ran2:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return when its caller's context ended")
	}
	f2.Shutdown(time.Second)
}
