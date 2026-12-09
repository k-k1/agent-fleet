package mcpcatalog

import (
	"context"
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

func TestPruneCache(t *testing.T) {
	now := time.Unix(10_000, 0)
	m := map[string]time.Time{}
	for i := 0; i < 5; i++ {
		m[fmt.Sprintf("k%d", i)] = now.Add(-time.Duration(i) * time.Minute)
	}
	at := func(v time.Time) time.Time { return v }
	pruneCache(m, now, time.Hour, 5, at)
	if len(m) != 5 {
		t.Fatalf("at the cap nothing is dropped: %d", len(m))
	}
	m["k5"] = now.Add(-2 * time.Hour) // expired
	pruneCache(m, now, time.Hour, 5, at)
	if _, ok := m["k5"]; ok || len(m) != 5 {
		t.Fatalf("the expired entry must go first: %v", m)
	}
	m["k6"] = now
	pruneCache(m, now, time.Hour, 5, at)
	if _, ok := m["k4"]; ok || len(m) != 5 {
		t.Errorf("over the cap the oldest must go: %v", m)
	}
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
