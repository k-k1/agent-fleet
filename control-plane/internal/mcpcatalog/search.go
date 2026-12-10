package mcpcatalog

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// The catalog search of ADR 0150 decision 1: a Registry search, mcporigin's verdict for each
// server found, and a five-minute cache in front of both. What it returns is for display only:
// the add flow reads the Registry and mcporigin again and never consults this cache.

const (
	// SearchTTL is how long a search, and a verdict fetched for one, is served from memory.
	SearchTTL = 5 * time.Minute

	// searchPageLimit x searchMaxPages bounds one search at 100 servers, and so at 100
	// verdict lookups.
	searchPageLimit = 50
	searchMaxPages  = 2

	// searchesInFlight bounds the searches running upstream at once, across all members;
	// searchSlotWait is how long one waits for a slot before ErrBusy.
	searchesInFlight = 4
	searchSlotWait   = 10 * time.Second
	// maxFlights bounds the distinct queries running or waiting for a slot. A new query past
	// it is ErrBusy at once; a caller asking a query already in flight still joins it. Without
	// it every distinct query while the slots are full adds a goroutine and a timer that live
	// up to searchSlotWait, however soon its caller leaves.
	maxFlights = 2 * searchesInFlight
	// lookupsInFlight bounds the verdict lookups of one search.
	lookupsInFlight = 8
	// searchBudget bounds one upstream search, the wait for a slot, the Registry's pages and
	// the lookups included. It is detached from the request that started it, so a member who
	// leaves does not cancel the answer the others waiting on the same query will get.
	searchBudget = 30 * time.Second

	searchCacheEntries  = 256
	verdictCacheEntries = 4096

	// minQueryRunes and maxQueryRunes bound a query after NormalizeQuery.
	minQueryRunes = 2
	maxQueryRunes = 100
)

// ErrBusy is a search that found no free upstream slot within searchSlotWait.
var ErrBusy = errors.New("mcpcatalog: too many catalog searches in flight")

// NormalizeQuery trims the query and collapses inner white space. ok is false for a query
// shorter than 2 or longer than 100 characters, or one with a control character.
func NormalizeQuery(q string) (string, bool) {
	for _, r := range q {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return "", false
		}
	}
	n := strings.Join(strings.Fields(q), " ")
	if c := utf8.RuneCountInString(n); c < minQueryRunes || c > maxQueryRunes {
		return "", false
	}
	return n, true
}

// SearchView is one search's answer.
type SearchView struct {
	Servers   []ServerView
	Truncated bool
	// At is when the Registry was read. A view served from the cache keeps its time.
	At time.Time
}

// ServerView is one server found, with mcporigin's entry for its name.
type ServerView struct {
	Server RegistryServer
	// Origin is mcporigin's entry and the publication it came from; nil when mcporigin has
	// none for the name, could not be read, or the server is not from the official Registry.
	Origin *OriginLookup
	// OriginUnavailable is true when the lookup failed rather than finding nothing. The
	// badge is Not judged either way; the Console may say why.
	OriginUnavailable bool
	// RemotesOmitted counts the server's remotes the search left out (past maxServerRemotes,
	// or with a URL over maxURLBytes); the Console says so on the entry.
	RemotesOmitted int
	// HeadersOmitted holds the remote indexes whose declared headers were left out (too many,
	// or a name too long): such a remote cannot be added from the catalog.
	HeadersOmitted map[int]bool
}

// OriginLookup is what mcporigin's lookup answered for one name.
type OriginLookup struct {
	Info  OriginInfo
	Entry OriginEntry
}

// Verdict is mcporigin's verdict for remote r of this server, or nil (see Join).
func (v ServerView) Verdict(r RegistryRemote) *Verdict {
	if v.Origin == nil {
		return nil
	}
	return Join(v.Server, r, &v.Origin.Entry)
}

// VerdictURLDiffers is VerdictURLDiffers for one of the view's remotes.
func (v ServerView) VerdictURLDiffers(r RegistryRemote) bool {
	return v.Origin != nil && VerdictURLDiffers(v.Server, r, &v.Origin.Entry)
}

type registrySearch interface {
	Search(ctx context.Context, query string) (SearchResult, error)
}

type originLookup interface {
	Lookup(ctx context.Context, name string) (OriginInfo, OriginEntry, error)
}

// Searcher answers catalog searches through its caches. It is safe for concurrent use.
type Searcher struct {
	reg    registrySearch
	origin originLookup
	now    func() time.Time

	ttl, slotWait, budget time.Duration
	slots                 chan struct{}
	lookups, maxFlights   int
	// resultBytes and verdictBytes are the caches' byte budgets.
	resultBytes, verdictBytes int

	mu       sync.Mutex
	results  map[string]cachedSearch
	verdicts map[string]cachedVerdict
	flights  map[string]*searchFlight
}

type cachedSearch struct {
	at   time.Time
	size int
	view SearchView
}

type cachedVerdict struct {
	at     time.Time
	size   int
	lookup *OriginLookup // nil: mcporigin has no entry for the name
}

func (c cachedSearch) stamp() (time.Time, int)  { return c.at, c.size }
func (c cachedVerdict) stamp() (time.Time, int) { return c.at, c.size }

// searchFlight is one upstream search that every caller asking the same query waits on.
type searchFlight struct {
	done chan struct{}
	view SearchView
	err  error
}

// NewSearcher returns a Searcher over reg and origin. It sets reg's paging to the search
// bounds.
func NewSearcher(reg *RegistryClient, origin *OriginClient) *Searcher {
	reg.PageLimit, reg.MaxPages = searchPageLimit, searchMaxPages
	return newSearcher(reg, origin)
}

func newSearcher(reg registrySearch, origin originLookup) *Searcher {
	return &Searcher{
		reg: reg, origin: origin, now: time.Now,
		ttl: SearchTTL, slotWait: searchSlotWait, budget: searchBudget,
		slots:   make(chan struct{}, searchesInFlight),
		lookups: lookupsInFlight, maxFlights: maxFlights,
		resultBytes: searchCacheBytes, verdictBytes: verdictCacheBytes,
		results:  map[string]cachedSearch{},
		verdicts: map[string]cachedVerdict{},
		flights:  map[string]*searchFlight{},
	}
}

// Search answers query, which the caller has passed through NormalizeQuery. A fresh cached
// answer is returned as is; otherwise one upstream search runs for every caller asking the
// same query. ctx only bounds this caller's wait.
func (s *Searcher) Search(ctx context.Context, query string) (SearchView, error) {
	s.mu.Lock()
	if c, ok := s.results[query]; ok && s.now().Sub(c.at) < s.ttl {
		s.mu.Unlock()
		return c.view, nil
	}
	f, ok := s.flights[query]
	if !ok {
		if len(s.flights) >= s.maxFlights {
			s.mu.Unlock()
			return SearchView{}, ErrBusy
		}
		f = &searchFlight{done: make(chan struct{})}
		s.flights[query] = f
		go s.fly(query, f)
	}
	s.mu.Unlock()
	select {
	case <-f.done:
		return f.view, f.err
	case <-ctx.Done():
		return SearchView{}, ctx.Err()
	}
}

func (s *Searcher) fly(query string, f *searchFlight) {
	ctx, cancel := context.WithTimeout(context.Background(), s.budget)
	defer cancel()
	view, err := s.fetch(ctx, query)
	// A view with a name mcporigin could not be read for is not stored: it would show Not
	// judged for five minutes after mcporigin is back. The verdicts it did get are in the
	// verdict cache. The size is measured before taking the lock, which every other search's
	// cache read waits on.
	store, size := err == nil && view.complete(), 0
	if store {
		size = sizeOf(view)
		store = size <= s.resultBytes
	}
	s.mu.Lock()
	delete(s.flights, query)
	if store {
		// Stored under the same lock that removes the flight, so a caller arriving now finds
		// the answer instead of starting a second search.
		s.results[query] = cachedSearch{at: s.now(), size: size, view: view}
		pruneCache(s.results, s.now(), s.ttl, searchCacheEntries, s.resultBytes)
	}
	s.mu.Unlock()
	f.view, f.err = view, err
	close(f.done)
}

func (s *Searcher) fetch(ctx context.Context, query string) (SearchView, error) {
	wait, stop := context.WithTimeout(ctx, s.slotWait)
	select {
	case s.slots <- struct{}{}:
		stop()
	case <-wait.Done():
		stop()
		return SearchView{}, ErrBusy
	}
	defer func() { <-s.slots }()

	res, err := s.reg.Search(ctx, query)
	if err != nil {
		return SearchView{}, err
	}
	servers, cut := boundServers(res.Servers)
	view := SearchView{Servers: make([]ServerView, len(servers)), Truncated: res.Truncated || cut, At: s.now()}
	byName := map[string][]int{}
	var names []string
	for i, b := range servers {
		srv := b.server
		view.Servers[i] = ServerView{Server: srv, RemotesOmitted: b.remotesOmitted, HeadersOmitted: b.headersOmitted}
		// mcporigin judges the official Registry's entries alone (decision 7): another
		// source's name is not looked up at all.
		if !srv.Official {
			continue
		}
		if _, seen := byName[srv.Name]; !seen {
			names = append(names, srv.Name)
		}
		byName[srv.Name] = append(byName[srv.Name], i)
	}
	found := s.lookupAll(ctx, names)
	for name, idx := range byName {
		r := found[name]
		for _, i := range idx {
			view.Servers[i].Origin, view.Servers[i].OriginUnavailable = r.lookup, r.unavailable
		}
	}
	return view, nil
}

type lookupResult struct {
	lookup      *OriginLookup
	unavailable bool
}

// complete reports a view with every verdict it should have looked up: none unavailable.
func (v SearchView) complete() bool {
	for _, s := range v.Servers {
		if s.OriginUnavailable {
			return false
		}
	}
	return true
}

// lookupAll fetches the verdicts for names, at most s.lookups at a time. After the first
// failure that is not "no entry" the remaining names are not requested from mcporigin: an
// unreachable mcporigin would otherwise hold the search for a timeout per name. They are
// still answered from the verdict cache, and count as unavailable only when it has none.
func (s *Searcher) lookupAll(ctx context.Context, names []string) map[string]lookupResult {
	out := make(map[string]lookupResult, len(names))
	var (
		mu     sync.Mutex
		failed bool
		wg     sync.WaitGroup
	)
	sem := make(chan struct{}, s.lookups)
	for _, name := range names {
		sem <- struct{}{}
		mu.Lock()
		skip := failed
		mu.Unlock()
		if skip {
			<-sem
			lk, hit := s.cachedVerdict(name)
			mu.Lock()
			out[name] = lookupResult{lookup: lk, unavailable: !hit}
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(name string) {
			defer func() { <-sem; wg.Done() }()
			lk, unavailable := s.verdict(ctx, name)
			mu.Lock()
			out[name] = lookupResult{lookup: lk, unavailable: unavailable}
			failed = failed || unavailable
			mu.Unlock()
		}(name)
	}
	wg.Wait()
	return out
}

// verdict returns mcporigin's entry for name from the verdict cache or a fresh lookup. A
// failed lookup is not cached.
func (s *Searcher) verdict(ctx context.Context, name string) (*OriginLookup, bool) {
	if lk, hit := s.cachedVerdict(name); hit {
		return lk, false
	}
	info, entry, err := s.origin.Lookup(ctx, name)
	var lk *OriginLookup
	switch {
	case err == nil:
		// An entry whose name or version is over the bound cannot match a server the search
		// kept (those are left out), so it counts as no entry.
		lk, _ = boundLookup(info, entry)
	case errors.Is(err, ErrNotFound):
	default:
		return nil, true
	}
	c := cachedVerdict{at: s.now(), size: sizeOf(lk), lookup: lk}
	s.mu.Lock()
	if c.size <= s.verdictBytes {
		s.verdicts[name] = c
		pruneCache(s.verdicts, s.now(), s.ttl, verdictCacheEntries, s.verdictBytes)
	}
	s.mu.Unlock()
	return lk, false
}

// cachedVerdict is the fresh cached entry for name, if any; hit with a nil lookup is a
// cached "no entry".
func (s *Searcher) cachedVerdict(name string) (lk *OriginLookup, hit bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.verdicts[name]; ok && s.now().Sub(c.at) < s.ttl {
		return c.lookup, true
	}
	return nil, false
}

// pruneCache drops expired entries once m holds more than maxEntries or maxBytes, then the
// oldest until it holds neither. The caller holds the lock.
func pruneCache[V interface{ stamp() (time.Time, int) }](m map[string]V, now time.Time, ttl time.Duration, maxEntries, maxBytes int) {
	total := func() int {
		n := 0
		for _, v := range m {
			_, size := v.stamp()
			n += size
		}
		return n
	}
	bytes := total()
	if len(m) <= maxEntries && bytes <= maxBytes {
		return
	}
	for k, v := range m {
		if at, size := v.stamp(); now.Sub(at) >= ttl {
			delete(m, k)
			bytes -= size
		}
	}
	for len(m) > 0 && (len(m) > maxEntries || bytes > maxBytes) {
		var oldest string
		var oldestAt time.Time
		first := true
		for k, v := range m {
			if at, _ := v.stamp(); first || at.Before(oldestAt) {
				oldest, oldestAt, first = k, at, false
			}
		}
		_, size := m[oldest].stamp()
		delete(m, oldest)
		bytes -= size
	}
}
