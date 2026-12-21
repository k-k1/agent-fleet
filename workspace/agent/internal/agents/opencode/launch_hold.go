package opencode

import (
	"sync"
	"time"
)

// A launch record read from the shared serve (default_model.go) is a demand for that serve until
// the launch has confirmed it. Nothing else counts it: the probe never starts the serve and the
// Managed handle registers only after the session was created, so an idle grace that ends in
// between folds the serve up and the launch lands on a replacement (a retry succeeds under a
// restriction; otherwise it records an unresolved route). A hold closes that window by counting in
// dependents() from the observation until the check ran.
//
// Every hold expires, so a launch that never reaches its check (a refusal before the session
// starts, a caller that gave up) cannot keep the serve alive: the serve-pid check stays the
// authority for a hold that lapsed.

// launchHoldTTL is how long a hold counts at most. It covers a create's Ensure and the session's
// first connection; a variable for tests.
var launchHoldTTL = 30 * time.Second

var launchHolds struct {
	mu   sync.Mutex
	next uint64
	at   map[uint64]time.Time // id -> expiry
}

// holdServeForLaunch counts one launch as demand for the shared serve. The release it returns is
// safe to call more than once.
func holdServeForLaunch() (release func()) {
	launchHolds.mu.Lock()
	defer launchHolds.mu.Unlock()
	if launchHolds.at == nil {
		launchHolds.at = map[uint64]time.Time{}
	}
	launchHolds.next++
	id := launchHolds.next
	launchHolds.at[id] = time.Now().Add(launchHoldTTL)
	return func() {
		launchHolds.mu.Lock()
		delete(launchHolds.at, id)
		launchHolds.mu.Unlock()
	}
}

// launchHolding is the number of holds that have not been released or expired.
func launchHolding() int {
	launchHolds.mu.Lock()
	defer launchHolds.mu.Unlock()
	now := time.Now()
	for id, until := range launchHolds.at {
		if !now.Before(until) {
			delete(launchHolds.at, id)
		}
	}
	return len(launchHolds.at)
}
