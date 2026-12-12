package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
)

// The exact Registry versions a featured list names, read for the member's view and shared by
// every tenant (one featured list names about a hundred). The view is for display only: an add
// reads the version again and never consults this cache. A version's content is not fixed (the
// Registry's administrators can edit one in place), so an entry stands for featuredVersionTTL,
// not for good.
//
// What one Control Plane asks of the Registry is bounded whatever the views ask of it: at most
// featuredVersionFlights reads running or waiting; a read starts only once it holds one of
// featuredVersionReads slots and then a token of featuredVersionRate, and not while a failure
// is cooling down (featuredVersionCooldown), checked right before it starts. A version that
// cannot be asked for now is answered unavailable, not queued, and a read that never reached the
// Registry leaves no trace: no failure kept, no cooldown. A read that reached the Registry and
// failed starts the cooldown before its slot is given back, so no read waiting for that slot
// starts on the old cooldown. Each view waits on at most featuredViewWorkers versions at a time.
//
// A read, its outcome and its entry are one exact version's, whatever remotes a list names of
// it: the Registry answers the same for every index. The entry keeps every remote, each bounded
// for display (mcpcatalog.BoundServerRemotes), and a view picks its indexes after the read, so
// the search's cap on how many remotes an entry shows does not decide which listed remotes exist.
const (
	featuredVersionTTL = 6 * time.Hour
	// featuredVersionFailTTL: a failed read is kept this long, so one version that cannot be
	// read is not asked once per member view.
	featuredVersionFailTTL = 5 * time.Minute
	// featuredVersionCooldown: after any failed read, no new read starts for this long: a
	// Registry that is down is not asked again by every version not yet in the cache.
	featuredVersionCooldown = 30 * time.Second
	// featuredVersionReads bounds the reads running upstream at once; featuredVersionFlights
	// bounds the reads running or waiting to run, across all callers.
	featuredVersionReads   = 4
	featuredVersionFlights = 32
	// featuredVersionRate and featuredVersionBurst bound how often reads start: a cache that
	// keeps losing entries cannot turn into a steady stream of reads.
	featuredVersionRate  = rate.Limit(4)
	featuredVersionBurst = featuredVersionReads
	// featuredViewWorkers bounds the versions one call waits on at once.
	featuredViewWorkers = 8
	// featuredVersionBudget bounds one read, its waits included, detached from the caller who
	// started it.
	featuredVersionBudget = 30 * time.Second
	// The cache's bounds: entries, and bytes measured as the JSON size of the server it holds
	// plus featuredVersionIndexBytes for each entry of its indexes. Entries are bounded first
	// (mcpcatalog.BoundServerRemotes), so a list's hundred versions fit many times.
	featuredVersionEntries = 1024
	featuredVersionBytes   = 16 << 20
	// featuredVersionIndexBytes is what one entry of a read's index maps is counted as.
	featuredVersionIndexBytes = 16
)

// versionRead is one exact version's read, bounded as the search bounds what it shows: found
// false for a version the Registry answers 404 for (or one whose name or version is no lookup
// key), failed true when it could not be read now. overBound holds the indexes whose remote
// exists but is over the display bounds. remoteAt maps a remote's index to its place in
// server.Remotes, built once per read so a view finds each listed remote without scanning the
// version's remotes once per item.
type versionRead struct {
	server         mcpcatalog.RegistryServer
	remoteAt       map[int]int
	headersOmitted map[int]bool
	overBound      map[int]bool
	found          bool
	failed         bool
}

type cachedVersion struct {
	at   time.Time
	ttl  time.Duration
	size int
	read versionRead
}

type versionFlight struct {
	done chan struct{}
	read versionRead
}

type versionCache struct {
	read  func(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, error)
	now   func() time.Time
	sem   chan struct{}
	limit *rate.Limiter
	// maxFlights, workers and cooldown are the bounds above; tests lower them.
	maxFlights int
	workers    int
	cooldown   time.Duration

	// life bounds every read this cache starts, detached from the caller who asked for it
	// (Featured.Shutdown cancels it); flying counts the reads running.
	life   context.Context
	flying sync.WaitGroup

	mu        sync.Mutex
	entries   map[string]cachedVersion
	flights   map[string]*versionFlight
	coolUntil time.Time
}

func newVersionCache(read func(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, error), now func() time.Time) *versionCache {
	return &versionCache{read: read, now: now, life: context.Background(), sem: make(chan struct{}, featuredVersionReads),
		limit:      rate.NewLimiter(featuredVersionRate, featuredVersionBurst),
		maxFlights: featuredVersionFlights, workers: featuredViewWorkers, cooldown: featuredVersionCooldown,
		entries: map[string]cachedVersion{}, flights: map[string]*versionFlight{}}
}

func versionKey(name, version string) string { return name + "@" + version }

// get answers name@version from the cache, or from the one upstream read every caller asking
// the same version waits on. One not cached and not being read is answered unavailable at
// once, and not kept, while the flights are full or a failure is cooling down. ctx bounds only
// this caller's wait: one who leaves gets unavailable and the read goes on for the others.
func (c *versionCache) get(ctx context.Context, name, version string) versionRead {
	key := versionKey(name, version)
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && c.now().Sub(e.at) < e.ttl {
		c.mu.Unlock()
		return e.read
	}
	f, ok := c.flights[key]
	if !ok {
		// A caller who has gone starts nothing.
		if ctx.Err() != nil || c.life.Err() != nil || len(c.flights) >= c.maxFlights || c.now().Before(c.coolUntil) {
			c.mu.Unlock()
			return versionRead{failed: true}
		}
		f = &versionFlight{done: make(chan struct{})}
		c.flights[key] = f
		c.flying.Add(1)
		go c.fly(key, name, version, f)
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.read
	case <-ctx.Done():
		return versionRead{failed: true}
	}
}

func (c *versionCache) fly(key, name, version string, f *versionFlight) {
	defer c.flying.Done()
	ctx, cancel := context.WithTimeout(c.life, featuredVersionBudget)
	defer cancel()
	rd, reached := c.readOnce(ctx, name, version)
	ttl := featuredVersionTTL
	if rd.failed {
		ttl = featuredVersionFailTTL
	}
	size := 0
	if b, err := json.Marshal(rd.server); err == nil {
		size = len(b) + featuredVersionIndexBytes*(len(rd.remoteAt)+len(rd.overBound)+len(rd.headersOmitted))
	}
	c.mu.Lock()
	delete(c.flights, key)
	if reached {
		if size <= featuredVersionBytes {
			// Stored under the lock that removes the flight, so a caller arriving now finds
			// the read instead of starting a second one.
			c.entries[key] = cachedVersion{at: c.now(), ttl: ttl, size: size, read: rd}
			c.prune()
		}
	}
	c.mu.Unlock()
	f.read = rd
	close(f.done)
}

// readOnce reads name@version once it holds a slot and a rate token, unless a failure is
// cooling down by then. reached is false when no request was sent: the read is then unavailable
// for its waiters only.
func (c *versionCache) readOnce(ctx context.Context, name, version string) (versionRead, bool) {
	unavailable := versionRead{failed: true}
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return unavailable, false
	}
	defer func() { <-c.sem }()
	// The rate is taken after the slot, so it times the reads' actual starts.
	if c.limit.Wait(ctx) != nil {
		return unavailable, false
	}
	c.mu.Lock()
	cooling := c.now().Before(c.coolUntil)
	c.mu.Unlock()
	if cooling {
		return unavailable, false
	}
	s, err := c.read(ctx, name, version)
	switch {
	case err == nil:
		var rd versionRead
		rd.server, rd.headersOmitted, rd.overBound, rd.found = mcpcatalog.BoundServerRemotes(s)
		rd.remoteAt = make(map[int]int, len(rd.server.Remotes))
		for i, r := range rd.server.Remotes {
			// The last of a repeated index wins.
			rd.remoteAt[r.Index] = i
		}
		return rd, true
	case errors.Is(err, mcpcatalog.ErrNotFound):
		return versionRead{}, true
	}
	// Still holding the slot: a read waiting for it must see this cooldown.
	c.mu.Lock()
	c.coolUntil = c.now().Add(c.cooldown)
	c.mu.Unlock()
	return unavailable, true
}

// prune drops the expired entries once the cache is over a bound, then the oldest until it is
// within both. The caller holds the lock.
func (c *versionCache) prune() {
	bytes := 0
	for _, e := range c.entries {
		bytes += e.size
	}
	if len(c.entries) <= featuredVersionEntries && bytes <= featuredVersionBytes {
		return
	}
	now := c.now()
	for k, e := range c.entries {
		if now.Sub(e.at) >= e.ttl {
			delete(c.entries, k)
			bytes -= e.size
		}
	}
	for len(c.entries) > featuredVersionEntries || bytes > featuredVersionBytes {
		var oldest string
		var at time.Time
		first := true
		for k, e := range c.entries {
			if first || e.at.Before(at) {
				oldest, at, first = k, e.at, false
			}
		}
		bytes -= c.entries[oldest].size
		delete(c.entries, oldest)
	}
}

// getAll reads every version l names, each once, c.workers at a time. The answer is keyed by
// versionKey; the caller picks the listed remotes from it.
func (c *versionCache) getAll(ctx context.Context, l mcpcatalog.FeaturedList) map[string]versionRead {
	type nv struct{ name, version string }
	out := map[string]versionRead{}
	var todo []nv
	for _, r := range l.Remotes {
		key := versionKey(r.Name, r.Version)
		if _, ok := out[key]; !ok {
			out[key] = versionRead{failed: true}
			todo = append(todo, nv{r.Name, r.Version})
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := make(chan nv)
	for i := 0; i < c.workers && i < len(todo); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for v := range next {
				rd := c.get(ctx, v.name, v.version)
				mu.Lock()
				out[versionKey(v.name, v.version)] = rd
				mu.Unlock()
			}
		}()
	}
	for _, v := range todo {
		next <- v
	}
	close(next)
	wg.Wait()
	return out
}

// warm reads ahead the versions of a newly fetched list, so the first member to look does not
// wait on them. It is bounded like any view.
func (c *versionCache) warm(l mcpcatalog.FeaturedList) {
	ctx, cancel := context.WithTimeout(c.life, 5*time.Minute)
	defer cancel()
	c.getAll(ctx, l)
}
