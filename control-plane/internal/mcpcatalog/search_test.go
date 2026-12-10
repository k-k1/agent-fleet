package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestSearchRecorded runs the real clients against the recorded search for "notion" and the
// recorded lookups: the official server and the third-party one get their verdicts, a name
// mcporigin answers 404 for is Not judged, and the Registry is asked with the search bounds.
func TestSearchRecorded(t *testing.T) {
	reg, org := newFakeServer(t), newFakeServer(t)
	reg.json("/v0/servers?limit=50&search=notion&version=latest", readTestdata(t, "registry/search_notion.json"))
	org.json("/v0/lookup?name=com.notion%2Fmcp", readTestdata(t, "mcporigin/lookup_com.notion_mcp.json"))
	org.json("/v0/lookup?name=com.insightfulpipe%2Fnotion", readTestdata(t, "mcporigin/lookup_com.insightfulpipe_notion.json"))
	rc := testRegistry(t, reg)
	s := NewSearcher(rc, testOrigin(t, org))
	if rc.PageLimit != searchPageLimit || rc.MaxPages != searchMaxPages {
		t.Fatalf("paging = %d x %d, want the search bounds", rc.PageLimit, rc.MaxPages)
	}
	v, err := s.Search(context.Background(), "notion")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Badge{}
	for _, sv := range v.Servers {
		for _, r := range sv.Server.Remotes {
			got[sv.Server.Name] = BadgeShown(sv.Server.Status, sv.Verdict(r)).Badge
		}
	}
	want := map[string]Badge{
		"com.notion/mcp":              BadgeOfficial,
		"com.insightfulpipe/notion":   BadgeThirdParty,
		"ai.smithery/smithery-notion": BadgeNotJudged,
	}
	for name, b := range want {
		if got[name] != b {
			t.Errorf("%s = %q, want %q", name, got[name], b)
		}
	}
	if _, listed := got["com.foreverworks/notion"]; listed {
		t.Error("a server without a streamable-http remote was listed")
	}
}

// The facts and reasons a Warning or Third party names decode from mcporigin's lookup as
// published (recorded 2026-12-09).
func TestOriginFactsRecorded(t *testing.T) {
	org := newFakeServer(t)
	org.json("/v0/lookup?name=com.insightfulpipe%2Fnotion", readTestdata(t, "mcporigin/lookup_com.insightfulpipe_notion_facts.json"))
	_, e, err := testOrigin(t, org).Lookup(context.Background(), "com.insightfulpipe/notion")
	if err != nil {
		t.Fatal(err)
	}
	v := e.Verdict(0)
	if v == nil || v.Tier != TierThirdParty {
		t.Fatalf("verdict = %+v", v)
	}
	c := v.Facts.BrandClaim
	if !c.Failed() || c.Match != "term" || c.Organisation != "notion" || c.Term != "Notion" || c.HostDomain != "insightfulmcp.com" {
		t.Errorf("brand claim = %+v", c)
	}
	if v.Facts.Lookalike.Result != FactPass || v.Facts.Issuer.Result != FactPass || v.Facts.Host.Host != "notion.insightfulmcp.com" {
		t.Errorf("facts = %+v", v.Facts)
	}
	if len(v.Reasons) != 1 || !strings.Contains(v.Reasons[0], "insightfulmcp.com") {
		t.Errorf("reasons = %q", v.Reasons)
	}
}

// fakeRegistry answers every query with the servers names() returns, counting calls and the
// calls in flight; release, when set, holds each call until it is closed.
type fakeRegistry struct {
	calls, inFlight, maxInFlight atomic.Int32
	release                      chan struct{}
	releaseOnce                  sync.Once
	names                        func(q string) []string
	official                     bool
	err                          error
}

func (f *fakeRegistry) Search(ctx context.Context, q string) (SearchResult, error) {
	f.calls.Add(1)
	n := f.inFlight.Add(1)
	defer f.inFlight.Add(-1)
	for {
		m := f.maxInFlight.Load()
		if n <= m || f.maxInFlight.CompareAndSwap(m, n) {
			break
		}
	}
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return SearchResult{}, ctx.Err()
		}
	}
	if f.err != nil {
		return SearchResult{}, f.err
	}
	var res SearchResult
	for _, name := range f.names(q) {
		res.Servers = append(res.Servers, RegistryServer{
			Name: name, Version: "1.0.0", Status: StatusActive, Official: f.official,
			Remotes: []RegistryRemote{{Index: 0, URL: "https://" + strings.ReplaceAll(name, "/", ".") + "/mcp"}},
		})
	}
	return res, nil
}

// open lets every held call through; it may be called more than once.
func (f *fakeRegistry) open() { f.releaseOnce.Do(func() { close(f.release) }) }

func oneName(q string) []string { return []string{"x.example/" + q} }

// fakeOrigin answers lookups by name: a verdict for names in known, 404 for the rest, and err
// for names in failing. It counts calls per name and the lookups in flight.
type fakeOrigin struct {
	mu                    sync.Mutex
	calls                 map[string]int
	inFlight, maxInFlight atomic.Int32
	hold                  time.Duration
	known, failing        map[string]bool
}

func (f *fakeOrigin) Lookup(_ context.Context, name string) (OriginInfo, OriginEntry, error) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[name]++
	f.mu.Unlock()
	n := f.inFlight.Add(1)
	defer f.inFlight.Add(-1)
	for {
		m := f.maxInFlight.Load()
		if n <= m || f.maxInFlight.CompareAndSwap(m, n) {
			break
		}
	}
	time.Sleep(f.hold)
	switch {
	case f.failing[name]:
		return OriginInfo{}, OriginEntry{}, &StatusError{Code: 503}
	case f.known[name]:
		return OriginInfo{GeneratedAt: time.Unix(1, 0)}, OriginEntry{Name: name, Version: "1.0.0", Verdicts: []Verdict{{
			Index: 0, URL: "https://x/mcp", Tier: TierFirstParty, RelativeTo: &RelativeTo{Organisation: "x", Name: "X"},
		}}}, nil
	}
	return OriginInfo{}, OriginEntry{}, ErrNotFound
}

func (f *fakeOrigin) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestSearchCacheExpires(t *testing.T) {
	reg := &fakeRegistry{names: oneName, official: true}
	org := &fakeOrigin{known: map[string]bool{"x.example/q1": true}}
	clk := &fakeClock{t: time.Unix(1000, 0)}
	s := newSearcher(reg, org)
	s.now = clk.now
	ctx := context.Background()

	first, err := s.Search(ctx, "q1")
	if err != nil || len(first.Servers) != 1 || first.Servers[0].Origin == nil {
		t.Fatalf("first search = %+v, %v", first, err)
	}
	clk.advance(SearchTTL - time.Second)
	again, _ := s.Search(ctx, "q1")
	if reg.calls.Load() != 1 || org.count("x.example/q1") != 1 {
		t.Fatalf("within the TTL: registry %d, lookups %d, want 1 and 1", reg.calls.Load(), org.count("x.example/q1"))
	}
	if !again.At.Equal(first.At) {
		t.Errorf("a cached answer must keep its time: %v, want %v", again.At, first.At)
	}
	clk.advance(2 * time.Second)
	if _, err := s.Search(ctx, "q1"); err != nil {
		t.Fatal(err)
	}
	if reg.calls.Load() != 2 || org.count("x.example/q1") != 2 {
		t.Errorf("after the TTL: registry %d, lookups %d, want 2 and 2", reg.calls.Load(), org.count("x.example/q1"))
	}
}

// A failed search is not cached: the next caller asks the Registry again.
func TestSearchErrorNotCached(t *testing.T) {
	reg := &fakeRegistry{names: oneName, err: &StatusError{Code: 502}}
	s := newSearcher(reg, &fakeOrigin{})
	for i := 0; i < 2; i++ {
		if _, err := s.Search(context.Background(), "q"); err == nil {
			t.Fatal("want the Registry's error")
		}
	}
	if reg.calls.Load() != 2 {
		t.Errorf("registry calls = %d, want 2", reg.calls.Load())
	}
}

// Callers asking the same query while it is being fetched share one upstream search.
func TestSearchSingleFlight(t *testing.T) {
	reg := &fakeRegistry{names: oneName, official: true, release: make(chan struct{})}
	s := newSearcher(reg, &fakeOrigin{})
	const n = 10
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Search(context.Background(), "same")
			errs <- err
		}()
	}
	waitFor(t, func() bool { return reg.calls.Load() == 1 })
	// Give the other callers time to arrive while the first search is held.
	time.Sleep(50 * time.Millisecond)
	reg.open()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := reg.calls.Load(); got != 1 {
		t.Errorf("registry calls = %d, want 1", got)
	}
}

// A caller that gives up does not cancel the search the others wait on.
func TestSearchCallerCancelDoesNotCancelFlight(t *testing.T) {
	reg := &fakeRegistry{names: oneName, official: true, release: make(chan struct{})}
	s := newSearcher(reg, &fakeOrigin{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := s.Search(ctx, "q"); done <- err }()
	waitFor(t, func() bool { return reg.calls.Load() == 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller = %v, want context.Canceled", err)
	}
	reg.open()
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, ok := s.results["q"]
		return ok
	})
	if _, err := s.Search(context.Background(), "q"); err != nil || reg.calls.Load() != 1 {
		t.Errorf("after the flight: err %v, registry calls %d, want the cached answer", err, reg.calls.Load())
	}
}

// At most searchesInFlight distinct searches run upstream at once; the rest wait for a slot.
func TestSearchSlotsBound(t *testing.T) {
	reg := &fakeRegistry{names: oneName, official: true, release: make(chan struct{})}
	s := newSearcher(reg, &fakeOrigin{})
	const n = searchesInFlight + 3
	var wg sync.WaitGroup
	errs := make(chan error, n)
	t.Cleanup(func() { reg.open(); wg.Wait() })
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.Search(context.Background(), fmt.Sprintf("q%d", i))
			errs <- err
		}(i)
	}
	waitFor(t, func() bool { return reg.inFlight.Load() >= searchesInFlight })
	time.Sleep(50 * time.Millisecond)
	if got := reg.inFlight.Load(); got != searchesInFlight {
		t.Fatalf("in flight = %d, want %d", got, searchesInFlight)
	}
	reg.open()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if got := reg.maxInFlight.Load(); got != searchesInFlight {
		t.Errorf("max in flight = %d, want %d", got, searchesInFlight)
	}
	if got := reg.calls.Load(); got != n {
		t.Errorf("registry calls = %d, want %d", got, n)
	}
}

// A search that finds no slot within the wait is ErrBusy, and does not reach the Registry.
func TestSearchBusy(t *testing.T) {
	reg := &fakeRegistry{names: oneName, official: true, release: make(chan struct{})}
	s := newSearcher(reg, &fakeOrigin{})
	s.slotWait = 50 * time.Millisecond
	var wg sync.WaitGroup
	t.Cleanup(func() { reg.open(); wg.Wait() })
	for i := 0; i < searchesInFlight; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); _, _ = s.Search(context.Background(), fmt.Sprintf("hold%d", i)) }(i)
	}
	waitFor(t, func() bool { return reg.inFlight.Load() == searchesInFlight })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := s.Search(ctx, "late"); !errors.Is(err, ErrBusy) {
		t.Errorf("extra search = %v, want ErrBusy", err)
	}
	if got := reg.calls.Load(); got != searchesInFlight {
		t.Errorf("registry calls = %d, want %d (the busy one must not be sent)", got, searchesInFlight)
	}
	reg.open()
	wg.Wait()
}

// One search's lookups run at most lookupsInFlight at a time, once per name.
func TestSearchLookupsBound(t *testing.T) {
	var names []string
	for i := 0; i < 30; i++ {
		names = append(names, fmt.Sprintf("x.example/s%02d", i))
	}
	// The same name twice is looked up once.
	names = append(names, names[0])
	reg := &fakeRegistry{names: func(string) []string { return names }, official: true}
	org := &fakeOrigin{hold: 20 * time.Millisecond, known: map[string]bool{names[0]: true}}
	s := newSearcher(reg, org)
	v, err := s.Search(context.Background(), "many")
	if err != nil {
		t.Fatal(err)
	}
	if got := org.maxInFlight.Load(); got > lookupsInFlight || got < 2 {
		t.Errorf("max lookups in flight = %d, want 2..%d", got, lookupsInFlight)
	}
	if org.count(names[0]) != 1 {
		t.Errorf("a repeated name was looked up %d times, want 1", org.count(names[0]))
	}
	if v.Servers[0].Origin == nil || v.Servers[30].Origin == nil {
		t.Error("both listings of the repeated name must carry its verdict")
	}
}

// A server from another registry is never looked up: its name proves nothing (decision 7).
func TestSearchOtherRegistryNotLookedUp(t *testing.T) {
	reg := &fakeRegistry{names: oneName, official: false}
	org := &fakeOrigin{known: map[string]bool{"x.example/q": true}}
	s := newSearcher(reg, org)
	v, err := s.Search(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if org.count("x.example/q") != 0 || v.Servers[0].Origin != nil {
		t.Errorf("lookups %d, origin %+v, want none", org.count("x.example/q"), v.Servers[0].Origin)
	}
}

// "No entry" is cached like a verdict; a failure is not, and after one failure the rest of the
// search's names are not requested.
func TestSearchLookupFailures(t *testing.T) {
	reg := &fakeRegistry{names: func(q string) []string {
		if q == "a" {
			return []string{"x.example/missing"}
		}
		return []string{"x.example/down", "x.example/b1", "x.example/b2", "x.example/b3"}
	}, official: true}
	org := &fakeOrigin{failing: map[string]bool{"x.example/down": true}}
	s := newSearcher(reg, org)
	s.lookups = 1 // one at a time, so the failure is seen before the next name
	ctx := context.Background()

	v, err := s.Search(ctx, "a")
	if err != nil || v.Servers[0].Origin != nil || v.Servers[0].OriginUnavailable {
		t.Fatalf("missing = %+v %v, want no entry and not unavailable", v.Servers[0], err)
	}
	s.mu.Lock()
	delete(s.results, "a")
	s.mu.Unlock()
	if _, err := s.Search(ctx, "a"); err != nil || org.count("x.example/missing") != 1 {
		t.Errorf("\"no entry\" must be cached: lookups %d", org.count("x.example/missing"))
	}

	v, err = s.Search(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	for _, sv := range v.Servers {
		if !sv.OriginUnavailable || sv.Origin != nil {
			t.Errorf("%s = %+v, want unavailable", sv.Server.Name, sv)
		}
	}
	for _, n := range []string{"x.example/b1", "x.example/b2", "x.example/b3"} {
		if org.count(n) != 0 {
			t.Errorf("%s was looked up after mcporigin failed", n)
		}
	}
	s.mu.Lock()
	_, cached := s.verdicts["x.example/down"]
	s.mu.Unlock()
	if cached {
		t.Error("a failed lookup was cached")
	}
}

func TestNormalizeQuery(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"  notion  ", "notion", true},
		{"google \t  drive", "google drive", true},
		{"a", "", false},
		{"  a  ", "", false},
		{"ab", "ab", true},
		{"日本", "日本", true},
		{strings.Repeat("x", 100), strings.Repeat("x", 100), true},
		{strings.Repeat("x", 101), "", false},
		{"no\x00tion", "", false},
		{"no\x7ftion", "", false},
	}
	for _, c := range cases {
		got, ok := NormalizeQuery(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("NormalizeQuery(%q) = %q %v, want %q %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

type stamped struct {
	at   time.Time
	size int
}

func (v stamped) stamp() (time.Time, int) { return v.at, v.size }

func TestPruneCache(t *testing.T) {
	now := time.Unix(10_000, 0)
	m := map[string]stamped{}
	for i := 0; i < 5; i++ {
		m[fmt.Sprintf("k%d", i)] = stamped{now.Add(-time.Duration(i) * time.Minute), 10}
	}
	pruneCache(m, now, time.Hour, 5, 100)
	if len(m) != 5 {
		t.Fatalf("at the cap nothing is dropped: %d", len(m))
	}
	m["k5"] = stamped{now.Add(-2 * time.Hour), 10} // expired
	pruneCache(m, now, time.Hour, 5, 100)
	if _, ok := m["k5"]; ok || len(m) != 5 {
		t.Fatalf("the expired entry must go first: %v", m)
	}
	m["k6"] = stamped{now, 10}
	pruneCache(m, now, time.Hour, 5, 100)
	if _, ok := m["k4"]; ok || len(m) != 5 {
		t.Errorf("over the cap the oldest must go: %v", m)
	}
	// Under the entry cap but over the byte budget: the oldest go until it fits.
	m["big"] = stamped{now, 40}
	pruneCache(m, now, time.Hour, 10, 60)
	if _, ok := m["big"]; !ok || len(m) != 3 {
		t.Errorf("over the byte budget = %v, want big and the two newest", m)
	}
}

// A view with a name mcporigin could not be read for is not cached: once mcporigin is back the
// same query gets the verdict. The verdict the failed search did get is reused, not fetched again.
func TestSearchUnavailableNotCached(t *testing.T) {
	reg := &fakeRegistry{names: func(string) []string { return []string{"x.example/ok", "x.example/down"} }, official: true}
	org := &fakeOrigin{known: map[string]bool{"x.example/ok": true, "x.example/down": true},
		failing: map[string]bool{"x.example/down": true}}
	s := newSearcher(reg, org)
	s.lookups = 1
	ctx := context.Background()
	v, err := s.Search(ctx, "q")
	if err != nil || !v.Servers[1].OriginUnavailable || v.Servers[0].Origin == nil {
		t.Fatalf("first = %+v %v", v.Servers, err)
	}
	org.failing = nil
	v, err = s.Search(ctx, "q")
	if err != nil || v.Servers[1].OriginUnavailable || v.Servers[1].Origin == nil {
		t.Fatalf("after recovery = %+v %v, want the verdict", v.Servers, err)
	}
	if reg.calls.Load() != 2 || org.count("x.example/ok") != 1 {
		t.Errorf("registry calls %d, lookups of the good name %d; want 2 and 1 (from the verdict cache)",
			reg.calls.Load(), org.count("x.example/ok"))
	}
	if _, err := s.Search(ctx, "q"); err != nil || reg.calls.Load() != 2 {
		t.Errorf("a complete view must be cached: registry calls %d", reg.calls.Load())
	}
}

// After a failed lookup the names not yet requested still get their verdict from the cache;
// only mcporigin is not asked.
func TestSearchSkippedNamesUseVerdictCache(t *testing.T) {
	reg := &fakeRegistry{names: func(q string) []string {
		if q == "warm" {
			return []string{"x.example/b"}
		}
		return []string{"x.example/down", "x.example/b", "x.example/c"}
	}, official: true}
	org := &fakeOrigin{known: map[string]bool{"x.example/b": true, "x.example/c": true},
		failing: map[string]bool{"x.example/down": true}}
	s := newSearcher(reg, org)
	s.lookups = 1
	ctx := context.Background()
	if _, err := s.Search(ctx, "warm"); err != nil {
		t.Fatal(err)
	}
	v, err := s.Search(ctx, "q")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ServerView{}
	for _, sv := range v.Servers {
		got[sv.Server.Name] = sv
	}
	if b := got["x.example/b"]; b.OriginUnavailable || b.Origin == nil {
		t.Errorf("cached name after the failure = %+v, want its cached verdict", b)
	}
	if c := got["x.example/c"]; !c.OriginUnavailable || org.count("x.example/c") != 0 {
		t.Errorf("uncached name after the failure = %+v, lookups %d; want unavailable and none", c, org.count("x.example/c"))
	}
	if org.count("x.example/b") != 1 {
		t.Errorf("cached name looked up %d times, want 1", org.count("x.example/b"))
	}
}

// While the slots are full, distinct queries may wait up to maxFlights in all; one more is
// ErrBusy at once, and a caller asking a query already in flight still joins it.
func TestSearchFlightsBound(t *testing.T) {
	reg := &fakeRegistry{names: oneName, official: true, release: make(chan struct{})}
	s := newSearcher(reg, &fakeOrigin{})
	var wg sync.WaitGroup
	t.Cleanup(func() { reg.open(); wg.Wait() })
	for i := 0; i < maxFlights; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); _, _ = s.Search(context.Background(), fmt.Sprintf("q%d", i)) }(i)
	}
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.flights) == maxFlights
	})
	start := time.Now()
	if _, err := s.Search(context.Background(), "one-more"); !errors.Is(err, ErrBusy) || time.Since(start) > time.Second {
		t.Errorf("a new query past the bound = %v after %v, want ErrBusy at once", err, time.Since(start))
	}
	joined := make(chan error, 1)
	go func() { _, err := s.Search(context.Background(), "q0"); joined <- err }()
	select {
	case err := <-joined:
		t.Fatalf("joining a query in flight returned early: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	reg.open()
	if err := <-joined; err != nil {
		t.Errorf("joined search = %v", err)
	}
	wg.Wait()
	s.mu.Lock()
	left := len(s.flights)
	s.mu.Unlock()
	if left != 0 {
		t.Errorf("%d flights left", left)
	}
}

// A registry that ignores the limit is held to the servers one search reads. The entries are
// small: the bound is on their number.
func TestSearchServerCount(t *testing.T) {
	reg := &boundsRegistry{n: 150, server: func(i int) RegistryServer {
		return RegistryServer{Name: fmt.Sprintf("x.example/s%d", i), Version: "1", Status: StatusActive,
			Remotes: []RegistryRemote{{URL: "https://x.example/mcp"}}}
	}}
	v, err := newSearcher(reg, &fakeOrigin{}).Search(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Servers) != maxSearchServers || !v.Truncated {
		t.Errorf("servers = %d truncated %v, want %d and true", len(v.Servers), v.Truncated, maxSearchServers)
	}
}

// Display text is clipped; one server with one remote whose every field is oversized. The
// long values are built once and shared.
func TestSearchClipsText(t *testing.T) {
	long := strings.Repeat("é", 5000)
	longURL := "https://x.example/" + strings.Repeat("a", maxURLBytes)
	hdr := json.RawMessage(fmt.Sprintf(`[{"name":"X-Key","description":%q,"isSecret":true,"isRequired":true}]`, long))
	vars := json.RawMessage(`{"v":"` + long + `"}`)
	reg := &boundsRegistry{n: 1, server: func(int) RegistryServer {
		return RegistryServer{Name: "x.example/s", Version: "1", Status: StatusActive, Title: long, Description: long,
			StatusMessage: long, WebsiteURL: longURL, Remotes: []RegistryRemote{
				{Index: 0, URL: "https://x.example/mcp", Headers: hdr, Variables: vars},
				{Index: 1, URL: longURL},
			}}
	}}
	v, err := newSearcher(reg, &fakeOrigin{}).Search(context.Background(), "q")
	if err != nil || len(v.Servers) != 1 {
		t.Fatalf("view = %+v %v", v, err)
	}
	sv := v.Servers[0]
	srv := sv.Server
	if n := len([]rune(srv.Title)); n != maxTitleRunes {
		t.Errorf("title = %d runes", n)
	}
	if n := len([]rune(srv.Description)); n != maxDescRunes {
		t.Errorf("description = %d runes", n)
	}
	if n := len([]rune(srv.StatusMessage)); n != maxStatusMsgRunes || srv.WebsiteURL != "" {
		t.Errorf("status message = %d runes, website kept %v", n, srv.WebsiteURL != "")
	}
	// The remote with a URL too long to show is left out and counted, never clipped.
	if len(srv.Remotes) != 1 || sv.RemotesOmitted != 1 {
		t.Fatalf("remotes = %d, omitted %d; want 1 and 1", len(srv.Remotes), sv.RemotesOmitted)
	}
	r := srv.Remotes[0]
	if h := r.HeaderInputs(); len(h) != 1 || h[0].Name != "X-Key" || len([]rune(h[0].Description)) != maxHeaderDescRunes || !h[0].Required {
		t.Errorf("headers = %+v", h)
	}
	if !r.HasVariables() || len(r.Variables) > maxVariablesBytes {
		t.Errorf("oversized variables must stay a template: %d bytes, %v", len(r.Variables), r.HasVariables())
	}
}

// Name and version are identifiers: one over the bound leaves the server out rather than being
// clipped, so two long versions that share a prefix never take each other's verdict.
func TestSearchLongIdentifiersLeftOut(t *testing.T) {
	prefix := strings.Repeat("1", maxIDBytes)
	reg := &boundsRegistry{n: 3, server: func(i int) RegistryServer {
		s := RegistryServer{Name: "x.example/s", Version: prefix + "-a", Status: StatusActive, Official: true,
			Remotes: []RegistryRemote{{URL: "https://x.example/mcp"}}}
		switch i {
		case 1:
			s.Name, s.Version = "x.example/"+strings.Repeat("n", maxIDBytes), "1"
		case 2:
			s.Name, s.Version = "x.example/ok", "1"
		}
		return s
	}}
	org := &entryOrigin{entries: map[string]OriginEntry{
		"x.example/s": {Name: "x.example/s", Version: prefix + "-b", Verdicts: []Verdict{{URL: "https://x.example/mcp", Tier: TierWarning}}},
	}}
	v, err := newSearcher(reg, org).Search(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Servers) != 1 || v.Servers[0].Server.Name != "x.example/ok" || !v.Truncated {
		t.Errorf("servers = %+v, want only x.example/ok and truncated", v.Servers)
	}
	if org.count("x.example/s") != 0 {
		t.Error("a server left out was looked up")
	}
	// The same holds for mcporigin's side: an over-long version is no entry, never a clipped one.
	if lk, ok := boundLookup(OriginInfo{}, org.entries["x.example/s"]); ok || lk != nil {
		t.Errorf("an entry with an over-long version was kept: %+v", lk)
	}
}

// The remotes and declared headers of real entries are kept whole: Cloudflare's server lists
// about 15 remotes, and a ninth required header is still asked for. Past the bounds the loss is
// said, never silent.
func TestSearchKeepsRemotesAndHeaders(t *testing.T) {
	var hs []string
	for i := 0; i < 9; i++ {
		hs = append(hs, fmt.Sprintf(`{"name":"X-H%d","isRequired":true}`, i))
	}
	nine := json.RawMessage("[" + strings.Join(hs, ",") + "]")
	for i := 9; i <= maxRemoteHeaders; i++ {
		hs = append(hs, fmt.Sprintf(`{"name":"X-H%d"}`, i))
	}
	tooMany := json.RawMessage("[" + strings.Join(hs, ",") + "]")
	longName := json.RawMessage(`[{"name":"X-` + strings.Repeat("h", maxHeaderNameBytes) + `","isRequired":true}]`)
	reg := &boundsRegistry{n: 2, server: func(i int) RegistryServer {
		n := 15
		if i == 1 {
			n = maxServerRemotes + 3
		}
		s := RegistryServer{Name: fmt.Sprintf("x.example/s%d", i), Version: "1", Status: StatusActive}
		for r := 0; r < n; r++ {
			s.Remotes = append(s.Remotes, RegistryRemote{Index: r, URL: fmt.Sprintf("https://r%d.x.example/mcp", r)})
		}
		s.Remotes[0].Headers, s.Remotes[1].Headers, s.Remotes[2].Headers = nine, tooMany, longName
		return s
	}}
	v, err := newSearcher(reg, &fakeOrigin{}).Search(context.Background(), "q")
	if err != nil || len(v.Servers) != 2 {
		t.Fatalf("view = %d servers, %v", len(v.Servers), err)
	}
	cf := v.Servers[0]
	if len(cf.Server.Remotes) != 15 || cf.RemotesOmitted != 0 {
		t.Errorf("15 remotes kept %d, omitted %d", len(cf.Server.Remotes), cf.RemotesOmitted)
	}
	if h := cf.Server.Remotes[0].HeaderInputs(); len(h) != 9 || !h[8].Required || cf.HeadersOmitted[0] {
		t.Errorf("nine required headers = %d kept, omitted %v", len(h), cf.HeadersOmitted[0])
	}
	for _, idx := range []int{1, 2} {
		if !cf.HeadersOmitted[idx] || cf.Server.Remotes[idx].Headers != nil {
			t.Errorf("remote %d: headers over the bound must be left out and said", idx)
		}
	}
	if big := v.Servers[1]; len(big.Server.Remotes) != maxServerRemotes || big.RemotesOmitted != 3 {
		t.Errorf("remotes = %d, omitted %d; want %d and 3", len(big.Server.Remotes), big.RemotesOmitted, maxServerRemotes)
	}
}

// Only the publication's time of a lookup's info is kept, and the entry's verdicts are clipped.
func TestBoundLookup(t *testing.T) {
	long := strings.Repeat("x", 5000)
	var vs []Verdict
	for i := 0; i < maxEntryVerdicts+10; i++ {
		vs = append(vs, Verdict{Index: i, URL: "https://x.example/mcp", Tier: TierWarning,
			Facts:   Facts{Lookalike: Fact{Result: FactFail, Domain: long, Term: long}},
			Reasons: []string{long, long, long, long, long, long}})
	}
	at := time.Unix(1, 0)
	lk, ok := boundLookup(OriginInfo{SchemaVersion: 3, SpecVersion: long, Source: DefaultRegistryURL, GeneratedAt: at},
		OriginEntry{Name: "x.example/s", Version: "1", Verdicts: vs})
	if !ok || lk.Info != (OriginInfo{GeneratedAt: at}) {
		t.Fatalf("info = %+v, want the time alone", lk.Info)
	}
	if len(lk.Entry.Verdicts) != maxEntryVerdicts {
		t.Fatalf("verdicts = %d", len(lk.Entry.Verdicts))
	}
	v := lk.Entry.Verdicts[0]
	if len(v.Reasons) != maxReasons || len([]rune(v.Reasons[0])) != maxStatusMsgRunes ||
		len([]rune(v.Facts.Lookalike.Domain)) != maxShortRunes || v.Facts.Lookalike.Result != FactFail {
		t.Errorf("verdict = %d reasons, domain %d runes", len(v.Reasons), len([]rune(v.Facts.Lookalike.Domain)))
	}
}

// The verdict cache keeps no more of a lookup than boundLookup does.
func TestSearchCachesBoundedLookup(t *testing.T) {
	reg := &fakeRegistry{names: oneName, official: true}
	org := &entryOrigin{spec: strings.Repeat("v", 1<<20), entries: map[string]OriginEntry{
		"x.example/q": {Name: "x.example/q", Version: "1.0.0", Verdicts: []Verdict{{URL: "https://x/mcp", Tier: TierThirdParty}}},
	}}
	s := newSearcher(reg, org)
	v, err := s.Search(context.Background(), "q")
	if err != nil || v.Servers[0].Origin == nil {
		t.Fatalf("view = %+v %v", v.Servers, err)
	}
	if spec := v.Servers[0].Origin.Info.SpecVersion; spec != "" {
		t.Errorf("the view holds a %d-byte spec version", len(spec))
	}
	s.mu.Lock()
	size := s.verdicts["x.example/q"].size
	s.mu.Unlock()
	if size > 4096 {
		t.Errorf("cached lookup = %d bytes", size)
	}
}

// entryOrigin answers lookups from entries, with info carrying spec as its spec version.
type entryOrigin struct {
	mu      sync.Mutex
	calls   map[string]int
	spec    string
	entries map[string]OriginEntry
}

func (o *entryOrigin) Lookup(_ context.Context, name string) (OriginInfo, OriginEntry, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.calls == nil {
		o.calls = map[string]int{}
	}
	o.calls[name]++
	e, ok := o.entries[name]
	if !ok {
		return OriginInfo{}, OriginEntry{}, ErrNotFound
	}
	return OriginInfo{SchemaVersion: 3, SpecVersion: o.spec, GeneratedAt: time.Unix(1, 0)}, e, nil
}

func (o *entryOrigin) count(name string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls[name]
}

// The caches hold no more bytes than their budgets: the oldest searches and verdicts go first,
// and one larger than the whole budget is not kept at all.
func TestSearchCacheBudget(t *testing.T) {
	reg := &fakeRegistry{names: oneName, official: true}
	org := &fakeOrigin{known: map[string]bool{"x.example/a": true, "x.example/b": true}}
	s := newSearcher(reg, org)
	ctx := context.Background()
	if _, err := s.Search(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	one, oneVerdict := s.results["a"].size, s.verdicts["x.example/a"].size
	s.mu.Unlock()
	if one == 0 || oneVerdict == 0 {
		t.Fatalf("sizes = %d, %d; want measured", one, oneVerdict)
	}
	s.resultBytes, s.verdictBytes = one+one/2, oneVerdict+oneVerdict/2
	if _, err := s.Search(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_, keptA := s.results["a"]
	_, keptB := s.results["b"]
	_, keptVA := s.verdicts["x.example/a"]
	s.mu.Unlock()
	if keptA || !keptB || keptVA {
		t.Errorf("over the budget: search a kept %v, b kept %v, verdict a kept %v; want only the newest", keptA, keptB, keptVA)
	}
	s.resultBytes, s.verdictBytes = 1, 1
	s.mu.Lock()
	s.results, s.verdicts = map[string]cachedSearch{}, map[string]cachedVerdict{}
	s.mu.Unlock()
	if _, err := s.Search(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	n, nv := len(s.results), len(s.verdicts)
	s.mu.Unlock()
	if n != 0 || nv != 0 {
		t.Errorf("an entry larger than the budget was cached: %d searches, %d verdicts", n, nv)
	}
}

// boundsRegistry answers every search with n servers built by server, ignoring any limit.
type boundsRegistry struct {
	server func(int) RegistryServer
	n      int
}

func (b *boundsRegistry) Search(context.Context, string) (SearchResult, error) {
	var res SearchResult
	for i := 0; i < b.n; i++ {
		res.Servers = append(res.Servers, b.server(i))
	}
	return res, nil
}

func TestRemoteInputs(t *testing.T) {
	r := RegistryRemote{URL: "https://x.example/mcp", Headers: []byte(`[
		{"name":"Authorization","isSecret":true,"isRequired":true,"value":"Bearer {k}"},
		{"description":"no name"},
		{"name":"X-Org"}]`)}
	h := r.HeaderInputs()
	if len(h) != 2 || h[0].Name != "Authorization" || !h[0].Secret || !h[0].Required || h[1].Name != "X-Org" || h[1].Required {
		t.Errorf("headers = %+v", h)
	}
	if (RegistryRemote{Headers: []byte(`{"not":"a list"}`)}).HeaderInputs() != nil {
		t.Error("an unreadable header list must yield none")
	}
	vars := map[string]RegistryRemote{
		"plain":         {URL: "https://x.example/mcp"},
		"null vars":     {URL: "https://x.example/mcp", Variables: []byte(`null`)},
		"empty vars":    {URL: "https://x.example/mcp", Variables: []byte(`{}`)},
		"host template": {URL: "https://x-{env}.example/mcp"},
		"path template": {URL: "https://x.example/t/{tenant_id}/mcp"},
		"declared":      {URL: "https://x.example/mcp", Variables: []byte(`{"env":{"isRequired":true}}`)},
		"unreadable":    {URL: "https://x.example/mcp", Variables: []byte(`[1]`)},
	}
	want := map[string]bool{"plain": false, "null vars": false, "empty vars": false,
		"host template": true, "path template": true, "declared": true, "unreadable": true}
	for name, r := range vars {
		if got := r.HasVariables(); got != want[name] {
			t.Errorf("%s: HasVariables = %v, want %v", name, got, want[name])
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached in 5 s")
		}
		time.Sleep(time.Millisecond)
	}
}

// TestBoundServerAt: only the remotes asked for are kept, however many come before them; text
// and headers are bounded as the search bounds them; a URL over the bound is reported apart.
func TestBoundServerAt(t *testing.T) {
	var rems []RegistryRemote
	for i := 0; i < 100; i++ {
		rems = append(rems, RegistryRemote{Index: i, URL: fmt.Sprintf("https://x.example/%d", i)})
	}
	rems[90].URL = "https://x.example/" + strings.Repeat("a", maxURLBytes)
	rems[95].Headers = json.RawMessage(`[` + strings.TrimSuffix(strings.Repeat(`{"name":"X"},`, maxRemoteHeaders+1), ",") + `]`)
	s := RegistryServer{Name: "n", Version: "1", Description: strings.Repeat("d", 5000), Remotes: rems}
	b, headers, over, ok := BoundServerAt(s, map[int]bool{80: true, 90: true, 95: true, 200: true})
	if !ok || len(b.Remotes) != 2 || b.Remotes[0].Index != 80 || b.Remotes[1].Index != 95 {
		t.Fatalf("kept %+v (%v)", b.Remotes, ok)
	}
	if !over[90] || len(over) != 1 || !headers[95] || b.Remotes[1].Headers != nil {
		t.Fatalf("over %v, headers %v", over, headers)
	}
	if n := len([]rune(b.Description)); n > maxDescRunes {
		t.Fatalf("description of %d runes", n)
	}
	if _, _, _, ok := BoundServerAt(RegistryServer{Name: strings.Repeat("n", maxIDBytes+1), Version: "1"}, nil); ok {
		t.Fatal("an over-long name is a lookup key")
	}
}
