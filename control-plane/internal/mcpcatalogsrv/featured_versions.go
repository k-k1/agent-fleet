package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
)

// The exact Registry versions a featured list names, read for the member's view and shared by
// every tenant (one featured list names about a hundred). The view is for display only: an add
// reads the version again and never consults this cache. A version's content is not fixed (the
// Registry's administrators can edit one in place), so an entry stands for featuredVersionTTL,
// not for good.
const (
	featuredVersionTTL = 6 * time.Hour
	// featuredVersionFailTTL: a failed read is kept this long, so a Registry that is down is not
	// asked once per member view.
	featuredVersionFailTTL = 5 * time.Minute
	// featuredVersionReads bounds the reads running upstream at once, across all callers.
	featuredVersionReads = 4
	// featuredVersionBudget bounds one read, detached from the caller who started it.
	featuredVersionBudget = 30 * time.Second
	// The cache's bounds: entries, and bytes measured as the JSON size of what it holds. An
	// entry over the byte bound is answered and not kept.
	featuredVersionEntries = 1024
	featuredVersionBytes   = 16 << 20
)

// versionRead is one exact version's read: found false for a version the Registry answers 404
// for, failed true when it could not be read.
type versionRead struct {
	server mcpcatalog.RegistryServer
	found  bool
	failed bool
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
	read func(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, error)
	now  func() time.Time
	sem  chan struct{}

	mu      sync.Mutex
	entries map[string]cachedVersion
	flights map[string]*versionFlight
}

func newVersionCache(read func(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, error), now func() time.Time) *versionCache {
	return &versionCache{read: read, now: now, sem: make(chan struct{}, featuredVersionReads),
		entries: map[string]cachedVersion{}, flights: map[string]*versionFlight{}}
}

func versionKey(name, version string) string { return name + "@" + version }

// get answers name@version from the cache, or from one upstream read that every caller asking
// the same version waits on. ctx bounds only this caller's wait: one who leaves gets a failed
// read and the read goes on for the others.
func (c *versionCache) get(ctx context.Context, name, version string) versionRead {
	key := versionKey(name, version)
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && c.now().Sub(e.at) < e.ttl {
		c.mu.Unlock()
		return e.read
	}
	f, ok := c.flights[key]
	if !ok {
		f = &versionFlight{done: make(chan struct{})}
		c.flights[key] = f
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
	ctx, cancel := context.WithTimeout(context.Background(), featuredVersionBudget)
	defer cancel()
	var rd versionRead
	select {
	case c.sem <- struct{}{}:
		s, err := c.read(ctx, name, version)
		<-c.sem
		switch {
		case err == nil:
			rd = versionRead{server: s, found: true}
		case errors.Is(err, mcpcatalog.ErrNotFound):
		default:
			rd.failed = true
		}
	case <-ctx.Done():
		rd.failed = true
	}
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
	if size <= featuredVersionBytes {
		// Stored under the lock that removes the flight, so a caller arriving now finds the
		// read instead of starting a second one.
		c.entries[key] = cachedVersion{at: c.now(), ttl: ttl, size: size, read: rd}
		c.prune()
	}
	c.mu.Unlock()
	f.read = rd
	close(f.done)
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

// getAll reads every version l names, each once, within the cache's upstream bound.
func (c *versionCache) getAll(ctx context.Context, l mcpcatalog.FeaturedList) map[string]versionRead {
	out := map[string]versionRead{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, r := range l.Remotes {
		key := versionKey(r.Name, r.Version)
		mu.Lock()
		_, seen := out[key]
		if !seen {
			out[key] = versionRead{failed: true}
		}
		mu.Unlock()
		if seen {
			continue
		}
		wg.Add(1)
		go func(name, version string) {
			defer wg.Done()
			rd := c.get(ctx, name, version)
			mu.Lock()
			out[versionKey(name, version)] = rd
			mu.Unlock()
		}(r.Name, r.Version)
	}
	wg.Wait()
	return out
}

// warm reads ahead the versions of a newly fetched list, so the first member to look does not
// wait on them.
func (c *versionCache) warm(l mcpcatalog.FeaturedList) {
	ctx, cancel := context.WithTimeout(context.Background(), featuredFetchBudget*5)
	defer cancel()
	c.getAll(ctx, l)
}
