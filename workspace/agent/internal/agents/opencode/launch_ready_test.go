package opencode

import (
	"fmt"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// useServe sets the package supervisor's state for the test and puts it back afterwards.
func useServe(t *testing.T, gen int, up, stopping bool) {
	t.Helper()
	supervisor.mu.Lock()
	wasGen, wasUp, wasStopping := supervisor.gen, supervisor.up, supervisor.stopping
	supervisor.gen, supervisor.up, supervisor.stopping = gen, up, stopping
	supervisor.mu.Unlock()
	t.Cleanup(func() {
		supervisor.mu.Lock()
		supervisor.gen, supervisor.up, supervisor.stopping = wasGen, wasUp, wasStopping
		supervisor.mu.Unlock()
	})
}

// useListing makes serve generation gen the live one, records ids as its settled listing (none
// when ids is nil), and keeps the background read from running; it returns how many times that
// read was asked for.
func useListing(t *testing.T, gen int, ids []string) *int {
	t.Helper()
	listingMu.Lock()
	wasListing := lastListing
	lastListing = serveListing{}
	listingMu.Unlock()
	wasRefresh := refreshListingAsync
	asked := new(int)
	refreshListingAsync = func() { *asked++ }
	t.Cleanup(func() {
		refreshListingAsync = wasRefresh
		listingMu.Lock()
		lastListing = wasListing
		listingMu.Unlock()
	})
	useServe(t, gen, true, false)
	if ids != nil {
		noteServeListing(int64(gen), listingStart(), ids)
	}
	return asked
}

// menuOffers answers what Catalog would, for every route, whatever the price table says.
func TestMenuOffersMatchesCatalog(t *testing.T) {
	lists := [][]string{
		nil,
		{"opencode/big-pickle"},
		{"opencode-go/kimi-k3"},
		{"opencode/big-pickle", "opencode-go/kimi-k3"},
		{"mine/llama-4"},
		{"amazon-bedrock/claude"},
		{"amazon-bedrock/claude", "opencode/big-pickle"},
		{"anthropic/claude-sonnet", "opencode/big-pickle"},
	}
	prices := []map[string]bool{nil, {"opencode/big-pickle": true}, {"opencode/other": true}}
	prefs := []string{UsageOff, UsageOwn, UsageFree, UsageGo, UsageZen, "", "hide-zen", "bogus"}
	t.Cleanup(func() {
		modelsMu.Lock()
		freeIDs = nil
		modelsMu.Unlock()
	})
	for _, free := range prices {
		modelsMu.Lock()
		freeIDs = free
		modelsMu.Unlock()
		for _, ids := range lists {
			for _, pref := range prefs {
				want := len(Catalog(ids, pref)) > 0
				if got := menuOffers(ids, pref); got != want {
					t.Errorf("menuOffers(%v, %q) with free %v = %v, Catalog says %v", ids, pref, free, got, want)
				}
			}
		}
	}
}

// launch_ready is reported only while the serve that is live now has a settled listing: a custom
// provider with a model is ready, the custom endpoint alone with no model is not, and an older
// serve's listing, a serve being stopped or a stopped serve says nothing.
func TestStatusLaunchReady(t *testing.T) {
	isolatedHome(t)
	t.Setenv("AF_SECRET_KEY", "")
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "")
	_ = newFakeDaemon(t)
	stubUsagePref(t, UsageOwn)
	useIsolationPolicy(t, approvedCustom())
	storeCustom(t, selfHosted)
	status := func() map[string]any {
		s, err := secrets.Load()
		if err != nil {
			t.Fatal(err)
		}
		return Status(s)
	}
	ready := func(m map[string]any) string {
		v, ok := m["launch_ready"]
		if !ok {
			return "absent"
		}
		return fmt.Sprint(v)
	}

	useListing(t, 7, []string{"mine/llama-4", "opencode/big-pickle"})
	if m := status(); m["connected"] != true || ready(m) != "true" || m["launch_ready_pending"] != nil {
		t.Fatalf("custom provider with a model: connected=%v launch_ready=%s pending=%v, want true/true/absent", m["connected"], ready(m), m["launch_ready_pending"])
	}

	// The custom record alone: the serve may start, but its listing has nothing this route shows.
	useListing(t, 7, []string{"opencode/big-pickle", "amazon-bedrock/claude"})
	if m := status(); m["connected"] != true || ready(m) != "false" {
		t.Fatalf("no model for the route: connected=%v launch_ready=%s, want true/false", m["connected"], ready(m))
	}
	useListing(t, 7, []string{})
	if m := status(); ready(m) != "false" {
		t.Errorf("an empty settled listing: launch_ready=%s, want false", ready(m))
	}

	// A listing of an earlier serve is not this one's: unknown and pending, and a read is asked for.
	asked := useListing(t, 8, nil)
	listingMu.Lock()
	lastListing = serveListing{gen: 7, ok: true}
	listingMu.Unlock()
	if m := status(); ready(m) != "absent" || m["launch_ready_pending"] != true || m["launch_ready_busy"] != nil {
		t.Errorf("listing of an earlier serve: launch_ready=%s pending=%v busy=%v, want absent/true/absent", ready(m), m["launch_ready_pending"], m["launch_ready_busy"])
	}
	// The supervisor busy: no answer, and the reason is not the listing.
	supervisor.mu.Lock()
	m := status()
	supervisor.mu.Unlock()
	if ready(m) != "absent" || m["launch_ready_busy"] != true || m["launch_ready_pending"] != nil {
		t.Errorf("supervisor busy: launch_ready=%s busy=%v pending=%v, want absent/true/absent", ready(m), m["launch_ready_busy"], m["launch_ready_pending"])
	}
	if *asked == 0 {
		t.Error("no current listing, yet no background read was asked for")
	}

	// A serve being stopped or replaced, or a stopped one, says nothing and asks nothing.
	for _, c := range []struct {
		name         string
		up, stopping bool
	}{{"stopping", true, true}, {"down", false, false}} {
		asked = useListing(t, 7, []string{})
		useServe(t, 7, c.up, c.stopping)
		if m := status(); ready(m) != "absent" || m["launch_ready_pending"] != nil {
			t.Errorf("serve %s: launch_ready=%s pending=%v, want absent/absent", c.name, ready(m), m["launch_ready_pending"])
		}
		if *asked != 0 {
			t.Errorf("serve %s: a read was asked for", c.name)
		}
	}

	// Not connected: no second answer either.
	useListing(t, 7, []string{})
	stubUsagePref(t, UsageOff)
	if m := status(); m["connected"] != false || ready(m) != "absent" {
		t.Errorf("off: connected=%v launch_ready=%s, want false/absent", m["connected"], ready(m))
	}
}

// While the supervisor's lock is held (a start, a stop, an Ensure's health check) the answer is
// "busy", at once, apart from a listing being read: Status must not wait on a serve that takes seconds to start, and the Console
// asks again rather than take the gap for a serve that is not there.
func TestLaunchReadinessDoesNotWaitOnTheSupervisor(t *testing.T) {
	useListing(t, 7, []string{"mine/llama-4"})
	supervisor.mu.Lock()
	type answer struct {
		known bool
		wait  readinessWait
	}
	done := make(chan answer, 1)
	go func() {
		_, known, wait := launchReadiness(UsageOwn)
		done <- answer{known, wait}
	}()
	select {
	case a := <-done:
		supervisor.mu.Unlock()
		if a.known || a.wait != waitBusy {
			t.Errorf("supervisor busy: known=%v wait=%q, want false/busy", a.known, a.wait)
		}
	case <-time.After(5 * time.Second):
		supervisor.mu.Unlock()
		t.Fatal("launchReadiness waited on the supervisor's lock")
	}
}

// A listing is recorded only for the serve that is live when it lands: not for an earlier one
// (it cannot replace the live serve's listing either), not for a serve being stopped or stopped.
func TestNoteServeListingOnlyForTheLiveServe(t *testing.T) {
	useListing(t, 6, nil)
	noteServeListing(5, listingStart(), []string{"mine/llama-4"})
	if _, ok := currentListing(6); ok {
		t.Fatal("a listing of serve 5 was taken as serve 6's")
	}
	noteServeListing(6, listingStart(), []string{"mine/llama-4"})
	noteServeListing(5, listingStart(), nil) // serve 5's read, finishing after serve 6's
	if ids, ok := currentListing(6); !ok || len(ids) != 1 {
		t.Fatalf("serve 6's own listing = %v, %v", ids, ok)
	}

	// Generation 0 too: it is also what a read taken while no serve was live carries.
	for _, c := range []struct {
		name         string
		gen          int
		up, stopping bool
	}{{"stopping", 6, true, true}, {"down", 6, false, false}, {"never started", 0, false, false}} {
		useListing(t, c.gen, nil)
		useServe(t, c.gen, c.up, c.stopping)
		noteServeListing(int64(c.gen), listingStart(), []string{"mine/llama-4"})
		if _, ok := currentListing(int64(c.gen)); ok {
			t.Errorf("serve %s: its listing was recorded", c.name)
		}
	}
}

// An account login or logout reloads the serve's catalogue in place (InvalidateModels): the
// recorded listing goes, and a read started before it cannot bring the old one back.
func TestInvalidateModelsDropsTheListing(t *testing.T) {
	useListing(t, 4, []string{})
	epoch := listingStart() // a read in flight
	InvalidateModels()
	if _, ok := currentListing(4); ok {
		t.Fatal("the listing survived InvalidateModels")
	}
	noteServeListing(4, epoch, []string{})
	if _, ok := currentListing(4); ok {
		t.Fatal("a read started before InvalidateModels was recorded")
	}
	noteServeListing(4, listingStart(), []string{"mine/llama-4"})
	if ids, ok := currentListing(4); !ok || len(ids) != 1 {
		t.Fatalf("a read after InvalidateModels = %v, %v", ids, ok)
	}
}

// Models' daemon read records its listing only once the serve has settled: a listing from before
// the configured providers appear would report a model-less serve.
func TestModelsRecordsOnlyASettledListing(t *testing.T) {
	var b bootingServe
	b.start(t)
	useListing(t, 3, nil)
	b.set(`[]`, `[`+bootBuiltin+`]`)
	modelsMu.Lock()
	modelsFromDaemon()
	modelsMu.Unlock()
	if _, ok := currentListing(3); ok {
		t.Fatal("an unsettled listing was recorded")
	}
	b.set(bootPlugins, `[`+bootBuiltin+`,`+bootLogin+`]`)
	modelsMu.Lock()
	modelsFromDaemon()
	modelsMu.Unlock()
	if ids, ok := currentListing(3); !ok || len(ids) != 2 {
		t.Fatalf("settled listing = %v, %v; want both models", ids, ok)
	}

	// The background read records the same way: not before the serve settled, then its listing.
	useListing(t, 3, nil)
	b.set(`[]`, `[`+bootBuiltin+`]`)
	readServeListing()
	if _, ok := currentListing(3); ok {
		t.Fatal("the background read recorded an unsettled listing")
	}
	b.set(bootPlugins, `[`+bootBuiltin+`,`+bootLogin+`]`)
	readServeListing()
	if ids, ok := currentListing(3); !ok || len(ids) != 2 {
		t.Fatalf("background read = %v, %v; want both models", ids, ok)
	}
}

// Status reports connected on the usage it reports beside it, read once: a route saved while the
// answer is built cannot pair one route's name with another route's verdict.
func TestStatusJudgesOnTheUsageItReports(t *testing.T) {
	isolatedHome(t)
	t.Setenv("AF_SECRET_KEY", "")
	_ = newFakeDaemon(t)
	stubUsagePref(t, UsageOff)
	reads := 0
	UsagePref = func() string {
		reads++
		if reads == 1 {
			return UsageOff
		}
		return UsageFree
	}
	m := Status(&secrets.Data{})
	if m["usage"] != UsageOff || m["connected"] != false {
		t.Fatalf("usage=%v connected=%v, want off/false", m["usage"], m["connected"])
	}
}
