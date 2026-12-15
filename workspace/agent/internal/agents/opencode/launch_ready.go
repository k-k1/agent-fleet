package opencode

import (
	"context"
	"sync"
	"sync/atomic"
)

// Status's connected answers "may the shared serve start": a stored key, the account, the free
// route, or the approved custom endpoint. None of those says the serve then has a model to run: a
// custom connection whose provider has no model in opencode's configuration, or a key under a name
// no opencode provider reads, passes that gate and leaves the launch menu empty. launch_ready is
// the second answer, read from the running serve's own listing: whether the launch menu this
// route shows offers at least one model. It is reported only while it is known (a settled listing
// of the serve that is live now), so a stopped serve or a new one says nothing rather than
// repeating what an earlier serve answered; its configuration may have changed since.

// serveListing is the model listing of one serve life, read once that serve had settled.
type serveListing struct {
	gen int64
	ids []string
	ok  bool
}

var (
	listingMu   sync.Mutex
	lastListing serveListing
	// listingEpoch moves whenever the serve's catalogue may change without a new serve (an
	// account login or logout reloads it in place, InvalidateModels). A read started before the
	// move is dropped, so it cannot bring the old catalogue back.
	listingEpoch atomic.Int64
)

// listingStart is what a listing read records before it asks the serve: the epoch it belongs to.
func listingStart() int64 { return listingEpoch.Load() }

// noteServeListing records ids as the settled listing of serve generation gen, read in epoch. It is
// dropped unless that serve is still the live one (up, not stopping, same generation) and the
// epoch has not moved; the checks run under listingMu, so a read that passed them cannot land
// after a newer one, nor after invalidateListing.
func noteServeListing(gen, epoch int64, ids []string) {
	listingMu.Lock()
	defer listingMu.Unlock()
	if !listingCurrent(gen, epoch) {
		return
	}
	lastListing = serveListing{gen: gen, ids: append([]string(nil), ids...), ok: true}
}

// listingCurrent reports whether a listing of serve generation gen, read in epoch, still describes
// the serve that is live.
func listingCurrent(gen, epoch int64) bool {
	live, ok := Serve().liveGen()
	return ok && live == gen && listingEpoch.Load() == epoch
}

// invalidateListing forgets the recorded listing and moves the epoch, so a read in flight is
// dropped too.
func invalidateListing() {
	listingMu.Lock()
	listingEpoch.Add(1)
	lastListing = serveListing{}
	listingMu.Unlock()
}

// currentListing returns the recorded listing when it belongs to serve generation gen.
func currentListing(gen int64) ([]string, bool) {
	listingMu.Lock()
	l := lastListing
	listingMu.Unlock()
	if !l.ok || l.gen != gen {
		return nil, false
	}
	return l.ids, true
}

// readinessWait says why launchReadiness has no answer yet although asking again shortly may give
// one. The Console counts its asks per reason, so a serve still starting does not use up the asks
// that wait for its listing.
type readinessWait string

const (
	waitNone readinessWait = ""
	// waitListing: a serve is live and its listing is being read in the background.
	waitListing readinessWait = "listing"
	// waitBusy: the supervisor's lock is held, by a start (seconds) or by the health check an
	// Ensure makes on every session resume (common and short).
	waitBusy readinessWait = "busy"
)

// launchReadiness reports whether the launch menu for pref offers a model on the serve that is
// live now (ready), whether that is known, and if not, whether asking again shortly may answer
// (wait). It never starts a serve and never waits on one.
func launchReadiness(pref string) (ready, known bool, wait readinessWait) {
	gen, st := Serve().liveState()
	switch st {
	case serveBusy:
		return false, false, waitBusy
	case serveNotLive:
		return false, false, waitNone
	}
	ids, ok := currentListing(gen)
	if !ok {
		refreshListingAsync()
		return false, false, waitListing
	}
	return menuOffers(ids, pref), true, waitNone
}

// serveState is what liveState could tell about the serve without waiting.
type serveState int

const (
	serveLive    serveState = iota
	serveNotLive            // none up, or it is being stopped or replaced
	serveBusy               // the supervisor's lock is held: a start, a stop or a health check
)

// liveState reports the generation of the serve that is live now, without waiting on the lock.
func (s *Supervisor) liveState() (gen int64, st serveState) {
	if !s.mu.TryLock() {
		return 0, serveBusy
	}
	defer s.mu.Unlock()
	if !s.up || s.stopping {
		return 0, serveNotLive
	}
	return int64(s.gen), serveLive
}

// liveGen is liveState for a writer: ok only for a serve known to be live.
func (s *Supervisor) liveGen() (gen int64, ok bool) {
	gen, st := s.liveState()
	return gen, st == serveLive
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
	gen, _ := Serve().liveGen() // not live: noteServeListing drops the read
	epoch := listingStart()
	addr, up := oauthProbe()
	if !up || !daemonSettled(context.Background(), addr) {
		return
	}
	var env envelope[[]daemonModel]
	if err := daemonJSON("GET", addr, "/api/model", nil, &env); err != nil {
		return
	}
	noteServeListing(gen, epoch, filterDaemonModels(env.Data))
}
