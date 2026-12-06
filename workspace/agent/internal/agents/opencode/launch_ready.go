package opencode

import (
	"sync"
	"sync/atomic"
)

// Status's connected answers "may the shared serve start": a stored key, the account, the free
// route, or the approved custom endpoint. None of those says the serve then has a model to run: a
// custom connection whose provider has no model in opencode's configuration, or a key under a name
// no opencode provider reads, passes that gate and leaves the launch menu empty. launch_ready is
// the second answer, read from the running serve's own listing: whether the launch menu this
// route shows offers at least one model. It is reported only while it is known (a settled listing
// of the serve that is up now), so a stopped serve or a new one says nothing rather than repeating
// what an earlier serve answered; its configuration may have changed since.

// serveListing is the model listing of one serve life, read once that serve had settled.
type serveListing struct {
	gen int64
	ids []string
	ok  bool
}

var (
	listingMu   sync.Mutex
	lastListing serveListing
)

// noteServeListing records ids as the settled listing of serve generation gen, unless a newer
// serve was published while it was read.
func noteServeListing(gen int64, ids []string) {
	if genSnap.Load() != gen {
		return
	}
	listingMu.Lock()
	lastListing = serveListing{gen: gen, ids: append([]string(nil), ids...), ok: true}
	listingMu.Unlock()
}

// currentListing returns the recorded listing when it belongs to the serve generation current now.
func currentListing() ([]string, bool) {
	listingMu.Lock()
	l := lastListing
	listingMu.Unlock()
	if !l.ok || l.gen != genSnap.Load() {
		return nil, false
	}
	return l.ids, true
}

// launchReadiness reports whether the launch menu for pref offers a model on the serve that is up
// now (ready), and whether that is known. Without a current listing it asks the serve in the
// background, so the next Status can answer; it never starts a serve and never waits on one.
func launchReadiness(pref string) (ready, known bool) {
	up, ok := Serve().upNow()
	if !ok || !up {
		return false, false
	}
	ids, ok := currentListing()
	if !ok {
		refreshListingAsync()
		return false, false
	}
	return menuOffers(ids, pref), true
}

// upNow is Running without waiting: ok is false while the lock is held (a start or a stop in
// progress), which the caller treats as not knowing.
func (s *Supervisor) upNow() (up, ok bool) {
	if !s.mu.TryLock() {
		return false, false
	}
	defer s.mu.Unlock()
	return s.up, true
}

// menuOffers reports whether Catalog(ids, pref) would be non-empty, without Catalog's price lookup:
// that takes modelsMu, which Models holds across a CLI run of up to ten seconds, and Status must
// not wait on it. The price does not change the answer: on the free route an empty free side is
// rescued into the whole list, so any usable id offers one. TestMenuOffersMatchesCatalog pins the
// equivalence.
func menuOffers(ids []string, pref string) bool {
	pref = CatalogPref(pref)
	if pref == UsageOff {
		return false
	}
	for _, id := range ids {
		if !keepInMenu(id) {
			continue
		}
		if pref != UsageOwn || keepForUsage(id, UsageOwn) {
			return true
		}
	}
	return false
}

// listingRefreshing keeps refreshListingAsync to one read at a time.
var listingRefreshing atomic.Bool

// refreshListingAsync reads the running serve's listing in the background. A seam for tests.
var refreshListingAsync = func() {
	if !listingRefreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer listingRefreshing.Store(false)
		readServeListing()
	}()
}

// readServeListing records the listing of the serve that is up, when it has settled. It touches
// nothing of Models' cache: the price and retirement tables belong to the list Models returned.
func readServeListing() {
	gen := genSnap.Load()
	addr, up := oauthProbe()
	if !up || !daemonSettled(addr) {
		return
	}
	var env envelope[[]daemonModel]
	if err := daemonJSON("GET", addr, "/api/model", nil, &env); err != nil {
		return
	}
	noteServeListing(gen, filterDaemonModels(env.Data))
}
