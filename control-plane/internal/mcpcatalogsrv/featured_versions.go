package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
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
// Registry leaves no trace: no failure kept, no cooldown. Each view waits on at most
// featuredViewWorkers versions at a time.
//
// An entry is keyed by the version and the remote indexes asked for, and keeps only those
// remotes (mcpcatalog.BoundServerAt): the search's cap on how many remotes an entry shows does
// not decide which listed remotes exist.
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
	// The cache's bounds: entries, and bytes measured as the JSON size of what it holds. Entries
	// are bounded first (mcpcatalog.BoundServer), so a list's hundred versions fit many times.
	featuredVersionEntries = 1024
	featuredVersionBytes   = 16 << 20
)

// versionRead is one exact version's read, bounded as the search bounds what it shows: found
// false for a version the Registry answers 404 for (or one whose name or version is no lookup
// key), failed true when it could not be read now. overBound holds the indexes asked for whose
// remote exists but is over the display bounds.
type versionRead struct {
	server         mcpcatalog.RegistryServer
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

	mu        sync.Mutex
	entries   map[string]cachedVersion
	flights   map[string]*versionFlight
	coolUntil time.Time
}

func newVersionCache(read func(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, error), now func() time.Time) *versionCache {
	return &versionCache{read: read, now: now, sem: make(chan struct{}, featuredVersionReads),
		limit:      rate.NewLimiter(featuredVersionRate, featuredVersionBurst),
		maxFlights: featuredVersionFlights, workers: featuredViewWorkers, cooldown: featuredVersionCooldown,
		entries: map[string]cachedVersion{}, flights: map[string]*versionFlight{}}
}

// versionAt is one version and the remote indexes asked of it, in ascending order.
type versionAt struct {
	name, version string
	indexes       []int
}

func (v versionAt) key() string {
	var b strings.Builder
	b.WriteString(v.name + "@" + v.version + "#")
	for i, x := range v.indexes {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(x))
	}
	return b.String()
}

func versionKey(name, version string) string { return name + "@" + version }

// get answers v from the cache, or from the one upstream read every caller asking the same
// version and indexes waits on. One not cached and not being read is answered unavailable at
// once, and not kept, while the flights are full or a failure is cooling down. ctx bounds only
// this caller's wait: one who leaves gets unavailable and the read goes on for the others.
func (c *versionCache) get(ctx context.Context, v versionAt) versionRead {
	key := v.key()
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && c.now().Sub(e.at) < e.ttl {
		c.mu.Unlock()
		return e.read
	}
	f, ok := c.flights[key]
	if !ok {
		// A caller who has gone starts nothing.
		if ctx.Err() != nil || len(c.flights) >= c.maxFlights || c.now().Before(c.coolUntil) {
			c.mu.Unlock()
			return versionRead{failed: true}
		}
		f = &versionFlight{done: make(chan struct{})}
		c.flights[key] = f
		go c.fly(key, v, f)
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.read
	case <-ctx.Done():
		return versionRead{failed: true}
	}
}

func (c *versionCache) fly(key string, v versionAt, f *versionFlight) {
	ctx, cancel := context.WithTimeout(context.Background(), featuredVersionBudget)
	defer cancel()
	rd, reached := c.readOnce(ctx, v)
	ttl := featuredVersionTTL
	if rd.failed {
		ttl = featuredVersionFailTTL
	}
	size := 0
	if b, err := json.Marshal(rd.server); err == nil {
		size = len(b)
	}
	c.mu.Lock()
	delete(c.flights, key)
	if reached {
		if rd.failed {
			c.coolUntil = c.now().Add(c.cooldown)
		}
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

// readOnce reads v once it holds a slot and a rate token, unless a failure is cooling down by
// then. reached is false when no request was sent: the read is then unavailable for its waiters
// only.
func (c *versionCache) readOnce(ctx context.Context, v versionAt) (versionRead, bool) {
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
	s, err := c.read(ctx, v.name, v.version)
	switch {
	case err == nil:
		idx := make(map[int]bool, len(v.indexes))
		for _, i := range v.indexes {
			idx[i] = true
		}
		var rd versionRead
		rd.server, rd.headersOmitted, rd.overBound, rd.found = mcpcatalog.BoundServerAt(s, idx)
		return rd, true
	case errors.Is(err, mcpcatalog.ErrNotFound):
		return versionRead{}, true
	}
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

// getAll reads every version l names with the remote indexes l lists of it, each once,
// c.workers at a time. The answer is keyed by versionKey.
func (c *versionCache) getAll(ctx context.Context, l mcpcatalog.FeaturedList) map[string]versionRead {
	at := map[string]*versionAt{}
	var todo []*versionAt
	for _, r := range l.Remotes {
		key := versionKey(r.Name, r.Version)
		v, ok := at[key]
		if !ok {
			v = &versionAt{name: r.Name, version: r.Version}
			at[key] = v
			todo = append(todo, v)
		}
		v.indexes = append(v.indexes, r.RemoteIndex)
	}
	out := make(map[string]versionRead, len(todo))
	for _, v := range todo {
		sort.Ints(v.indexes)
		out[versionKey(v.name, v.version)] = versionRead{failed: true}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := make(chan *versionAt)
	for i := 0; i < c.workers && i < len(todo); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for v := range next {
				rd := c.get(ctx, *v)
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	c.getAll(ctx, l)
}
