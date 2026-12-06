package opencode

import (
	"fmt"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// setServeUp marks the package supervisor up (or down) for the test.
func setServeUp(t *testing.T, up bool) {
	t.Helper()
	supervisor.mu.Lock()
	was := supervisor.up
	supervisor.up = up
	supervisor.mu.Unlock()
	t.Cleanup(func() {
		supervisor.mu.Lock()
		supervisor.up = was
		supervisor.mu.Unlock()
	})
}

// useListing records ids as the settled listing of serve generation gen, and keeps the background
// read from running; it returns how many times that read was asked for.
func useListing(t *testing.T, gen int64, ids []string) *int {
	t.Helper()
	wasGen := genSnap.Load()
	listingMu.Lock()
	wasListing := lastListing
	listingMu.Unlock()
	wasRefresh := refreshListingAsync
	asked := new(int)
	refreshListingAsync = func() { *asked++ }
	t.Cleanup(func() {
		refreshListingAsync = wasRefresh
		genSnap.Store(wasGen)
		listingMu.Lock()
		lastListing = wasListing
		listingMu.Unlock()
	})
	genSnap.Store(gen)
	listingMu.Lock()
	lastListing = serveListing{}
	listingMu.Unlock()
	if ids != nil {
		noteServeListing(gen, ids)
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

// launch_ready is reported only while the serve that is up now has a settled listing: a custom
// provider with a model is ready, the custom endpoint alone with no model is not, and an older
// serve's listing or a stopped serve says nothing.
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

	setServeUp(t, true)
	useListing(t, 7, []string{"mine/llama-4", "opencode/big-pickle"})
	if m := status(); m["connected"] != true || ready(m) != "true" {
		t.Fatalf("custom provider with a model: connected=%v launch_ready=%s, want true/true", m["connected"], ready(m))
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

	// A listing of an earlier serve is not this one's: unknown, and a read is asked for.
	asked := useListing(t, 8, nil)
	listingMu.Lock()
	lastListing = serveListing{gen: 7, ok: true}
	listingMu.Unlock()
	if m := status(); ready(m) != "absent" {
		t.Errorf("listing of an earlier serve: launch_ready=%s, want absent", ready(m))
	}
	if *asked == 0 {
		t.Error("no current listing, yet no background read was asked for")
	}

	// A stopped serve says nothing, and asks nothing of a serve that is not there.
	asked = useListing(t, 7, []string{})
	setServeUp(t, false)
	if m := status(); ready(m) != "absent" {
		t.Errorf("serve down: launch_ready=%s, want absent", ready(m))
	}
	if *asked != 0 {
		t.Error("a read was asked for with no serve up")
	}

	// Not connected: no second answer either.
	setServeUp(t, true)
	stubUsagePref(t, UsageOff)
	if m := status(); m["connected"] != false || ready(m) != "absent" {
		t.Errorf("off: connected=%v launch_ready=%s, want false/absent", m["connected"], ready(m))
	}
}

// A listing read while a newer serve was published is dropped: it can neither answer for that
// serve nor replace the newer serve's own listing when it lands late.
func TestNoteServeListingDropsAnOlderServe(t *testing.T) {
	useListing(t, 5, nil)
	genSnap.Store(6)
	noteServeListing(5, []string{"mine/llama-4"})
	if _, ok := currentListing(); ok {
		t.Fatal("a listing of serve 5 was taken as serve 6's")
	}
	noteServeListing(6, []string{"mine/llama-4"})
	noteServeListing(5, nil) // serve 5's read, finishing after serve 6's
	if ids, ok := currentListing(); !ok || len(ids) != 1 {
		t.Fatalf("serve 6's own listing = %v, %v", ids, ok)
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
	if _, ok := currentListing(); ok {
		t.Fatal("an unsettled listing was recorded")
	}
	b.set(bootPlugins, `[`+bootBuiltin+`,`+bootLogin+`]`)
	modelsMu.Lock()
	modelsFromDaemon()
	modelsMu.Unlock()
	if ids, ok := currentListing(); !ok || len(ids) != 2 {
		t.Fatalf("settled listing = %v, %v; want both models", ids, ok)
	}

	// The background read records the same way: not before the serve settled, then its listing.
	useListing(t, 3, nil)
	b.set(`[]`, `[`+bootBuiltin+`]`)
	readServeListing()
	if _, ok := currentListing(); ok {
		t.Fatal("the background read recorded an unsettled listing")
	}
	b.set(bootPlugins, `[`+bootBuiltin+`,`+bootLogin+`]`)
	readServeListing()
	if ids, ok := currentListing(); !ok || len(ids) != 2 {
		t.Fatalf("background read = %v, %v; want both models", ids, ok)
	}
}
