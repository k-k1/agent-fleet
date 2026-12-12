package mcpcatalogsrv

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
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
	select {
	case <-fetchDone:
	default:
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
	if fetched, _ := rg.f.fetch(context.Background()); fetched || rg.src.calls.Load() != calls {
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
