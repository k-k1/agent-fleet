package opencode

import (
	"context"
	"time"
)

// WholeCatalog is one settled listing of the serve that is live now: every model this login can
// run on it, and the ids its vendor no longer offers.
type WholeCatalog struct {
	IDs     []string
	Retired map[string]bool
}

// WholeModels reads the running serve's catalog for a caller that refuses what it lacks. ok is
// false when the list is not known to be whole and current, and the caller then has no verdict:
// no live serve, one still loading its plugins, one replaced or invalidated during the read, one
// that waits for a restart to pick up a change, or no answer before ctx ends.
//
// It reads the serve directly. Models answers from a minute-long cache that outlives a restart,
// falls back to a CLI run of up to ten seconds, and holds modelsMu for both, which a launch and
// the picker wait on.
func WholeModels(ctx context.Context) (cat WholeCatalog, ok bool) {
	gen, live := Serve().liveGen()
	if !live {
		return WholeCatalog{}, false
	}
	epoch := listingStart()
	addr, up := oauthProbe()
	if !up || !daemonSettled(ctx, addr) {
		return WholeCatalog{}, false
	}
	var env envelope[[]daemonModel]
	if err := daemonJSONContext(ctx, "GET", addr, "/api/model", nil, &env); err != nil {
		return WholeCatalog{}, false
	}
	cat = WholeCatalog{IDs: filterDaemonModels(env.Data), Retired: retiredOf(env.Data)}
	if !noteServeListing(gen, epoch, cat.IDs) || len(cat.IDs) == 0 {
		return WholeCatalog{}, false
	}
	if _, waiting := PendingRestartInfo(); waiting {
		return WholeCatalog{}, false
	}
	return cat, true
}

// HeldModels is the list Models would answer from its cache now, without waiting: nil when it
// would read again. known is false while a read holds the cache.
func HeldModels() (ids []string, known bool) {
	if !modelsMu.TryLock() {
		return nil, false
	}
	defer modelsMu.Unlock()
	if time.Since(modelsAt) >= time.Minute {
		return nil, true
	}
	return modelsList, true
}
