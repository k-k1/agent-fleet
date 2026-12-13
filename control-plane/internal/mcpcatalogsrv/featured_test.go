package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// fakeShortlist answers Shortlist with list or err, counting the calls. hold, when set, blocks
// each call until it is closed.
type fakeShortlist struct {
	mu      sync.Mutex
	list    mcpcatalog.Shortlist
	err     error
	calls   atomic.Int32
	hold    chan struct{}
	started chan struct{}
}

func (s *fakeShortlist) Shortlist(ctx context.Context) (mcpcatalog.Shortlist, error) {
	s.calls.Add(1)
	if s.started != nil {
		s.started <- struct{}{}
	}
	if s.hold != nil {
		select {
		case <-s.hold:
		case <-ctx.Done():
			return mcpcatalog.Shortlist{}, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.list, s.err
}

func (s *fakeShortlist) set(l mcpcatalog.Shortlist, err error) {
	s.mu.Lock()
	s.list, s.err = l, err
	s.mu.Unlock()
}

// anyLease grants every lease, so a test fetches as often as it asks; the gap is tested with
// the store's own lease.
type anyLease struct {
	*store.SQL
	now func() time.Time
}

func (a anyLease) AcquireCPLeaseUntil(_ context.Context, _, _ string, ttl time.Duration) (time.Time, error) {
	return a.now().Add(ttl), nil
}

// shortlistAt is a publication of generatedAt listing notion (Official, remote 0) and own
// (Publisher's own domain, remotes 0 and 2).
func shortlistAt(gen time.Time) mcpcatalog.Shortlist {
	r := readAt
	return mcpcatalog.Shortlist{
		Info:       mcpcatalog.OriginInfo{SchemaVersion: 3, SpecVersion: "0.24-draft", GeneratedAt: gen, Source: mcpcatalog.DefaultRegistryURL},
		Prominence: mcpcatalog.Prominence{Source: "tranco", List: "L1", Top: 1000},
		Servers: []mcpcatalog.ShortlistServer{
			{Name: "com.notion/mcp", Version: "1.0.0", Title: "Notion", Remotes: []mcpcatalog.ShortlistRemote{{
				Verdict: mcpcatalog.Verdict{Index: 0, URL: "https://mcp.notion.com/mcp", URLUnchanged: true, Tier: mcpcatalog.TierFirstParty,
					RelativeTo: &mcpcatalog.RelativeTo{Organisation: "notion", Name: "Notion"}, ReadAt: &r,
					Auth: mcpcatalog.Auth{Kind: "oauth", Issuer: "https://mcp.notion.com/…"}},
				ListedBy: mcpcatalog.ListedBy{Organisation: "notion"}}}},
			{Name: "example.own/mcp", Version: "2.0.0", Remotes: []mcpcatalog.ShortlistRemote{
				{Verdict: mcpcatalog.Verdict{Index: 0, URL: "https://own.example/mcp?key=…", Tier: mcpcatalog.TierFirstParty,
					RelativeTo: &mcpcatalog.RelativeTo{Domain: "own.example"}},
					ListedBy: mcpcatalog.ListedBy{Prominence: &mcpcatalog.ProminenceListing{Source: "tranco", Domain: "own.example", Top: 1000}}},
				{Verdict: mcpcatalog.Verdict{Index: 2, URL: "https://own.example/alt", URLUnchanged: true, Tier: mcpcatalog.TierFirstParty,
					RelativeTo: &mcpcatalog.RelativeTo{Domain: "own.example"}},
					ListedBy: mcpcatalog.ListedBy{Prominence: &mcpcatalog.ProminenceListing{Source: "tranco", Domain: "own.example", Top: 1000}}},
			}},
		},
	}
}

var (
	pub1 = time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	pub2 = time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
)

// featuredServers are the Registry's versions the sample lists.
func featuredServers() map[string]mcpcatalog.RegistryServer {
	return map[string]mcpcatalog.RegistryServer{
		"com.notion/mcp@1.0.0": {Name: "com.notion/mcp", Version: "1.0.0", Title: "Notion MCP", Status: mcpcatalog.StatusActive, Official: true,
			Remotes: []mcpcatalog.RegistryRemote{{Index: 0, URL: "https://mcp.notion.com/mcp"}}},
		"example.own/mcp@2.0.0": {Name: "example.own/mcp", Version: "2.0.0", Status: mcpcatalog.StatusActive, Official: true,
			Remotes: []mcpcatalog.RegistryRemote{{Index: 0, URL: "https://own.example/mcp?key=k-123"}, {Index: 2, URL: "https://own.example/alt"}}},
	}
}

type featuredRig struct {
	// catalogOn is passed to RegisterFeatured: with a nil service, false is the catalog off and
	// true the featured list alone off.
	catalogOn       bool
	requireVerified bool
	t               *testing.T
	cp              *fakeCP
	cat             *fakeCatalog
	src             *fakeShortlist
	f               *Featured
	// clock is the rig's time; the Featured's own goroutines (the read-ahead) read it, so it is
	// set through setClock.
	mu    sync.Mutex
	clock time.Time
}

func (rg *featuredRig) now() time.Time {
	rg.mu.Lock()
	defer rg.mu.Unlock()
	return rg.clock
}

func (rg *featuredRig) setClock(t time.Time) {
	rg.mu.Lock()
	rg.clock = t
	rg.mu.Unlock()
}

func newFeaturedRig(t *testing.T) *featuredRig {
	rg := &featuredRig{t: t, cp: newFakeCP(t), cat: &fakeCatalog{servers: featuredServers()},
		src: &fakeShortlist{list: shortlistAt(pub1)}, clock: pub1.Add(time.Hour)}
	rg.f = newFeatured(anyLease{rg.cp.st, rg.now}, rg.src, rg.cat.Version, rg.now)
	return rg
}

func (rg *featuredRig) fetch() {
	rg.t.Helper()
	if _, err := rg.f.fetch(context.Background(), false); err != nil {
		rg.t.Fatal(err)
	}
}

func (rg *featuredRig) copy() store.MCPShortlistFetch {
	rg.t.Helper()
	c, _, err := rg.cp.st.GetMCPShortlistFetch(context.Background())
	if err != nil {
		rg.t.Fatal(err)
	}
	return c
}

func (rg *featuredRig) head() store.MCPFeaturedHead {
	rg.t.Helper()
	h, _, err := rg.cp.st.GetTenantMCPFeatured(context.Background(), rg.cp.tenant.ID)
	if err != nil {
		rg.t.Fatal(err)
	}
	return h
}

func (rg *featuredRig) serve(f *Featured, method, target, body string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	registerFeatured(mux, rg.cp, f, rg.catalogOn, rg.requireVerified)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, target, strings.NewReader(body)))
	return w
}

func (rg *featuredRig) admin(method, path, body string) *httptest.ResponseRecorder {
	return rg.serve(rg.f, method, "/api/admin/tenants/acme/mcp-catalog-featured"+path, body)
}

func (rg *featuredRig) view() featuredAdminWire {
	rg.t.Helper()
	w := rg.admin(http.MethodGet, "", "")
	if w.Code != http.StatusOK {
		rg.t.Fatalf("view = %d %s", w.Code, w.Body.String())
	}
	return decode[featuredAdminWire](rg.t, w)
}

// applyCopy applies the copy as an admin, over base.
func (rg *featuredRig) applyCopy(base string) *httptest.ResponseRecorder {
	return rg.admin(http.MethodPost, "/apply", `{"publication":"`+rg.copy().Digest+`","base":"`+base+`"}`)
}

func TestFeaturedFetchStoresAndKeepsTheCopy(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.fetch()
	c := rg.copy()
	if c.Digest == "" || c.GeneratedAt != pub1.UnixMilli() || c.LastError != "" || c.FetchedAt != rg.clock.UnixMilli() {
		t.Fatalf("first fetch: %+v", c)
	}
	// Each failure keeps the copy and records a code only.
	future := shortlistAt(rg.clock.Add(2 * time.Hour))
	for _, tc := range []struct {
		list mcpcatalog.Shortlist
		err  error
		code string
	}{
		{err: &mcpcatalog.StatusError{Code: 503}, code: "http-503"},
		{err: mcpcatalog.ErrShortlistUnavailable, code: "unavailable"},
		{err: errors.New("malformed: source \"https://evil.example/?token=sk\""), code: "error"},
		{err: mcpcatalog.ErrMalformed, code: "malformed"},
		{list: future, code: "future"},
	} {
		rg.setClock(rg.clock.Add(time.Minute))
		rg.src.set(tc.list, tc.err)
		rg.fetch()
		got := rg.copy()
		if got.Digest != c.Digest || got.GeneratedAt != c.GeneratedAt || got.LastError != tc.code || got.AttemptAt != rg.clock.UnixMilli() {
			t.Fatalf("%v: %+v", tc.code, got)
		}
	}
	// A list storage could not keep is refused before anything is stored.
	mid := pub1.Add(30 * time.Minute)
	bad := shortlistAt(mid)
	epoch := time.Unix(0, 0)
	bad.Servers[0].Remotes[0].ReadAt = &epoch
	rg.setClock(rg.clock.Add(time.Minute))
	rg.src.set(bad, nil)
	rg.fetch()
	if got := rg.copy(); got.Digest != c.Digest || got.LastError != "malformed" {
		t.Fatalf("unkeepable list: %+v", got)
	}
	// A newer one replaces the copy; the same one again is a success.
	rg.setClock(rg.clock.Add(time.Minute))
	rg.src.set(shortlistAt(mid), nil)
	rg.fetch()
	c2 := rg.copy()
	if c2.Digest == c.Digest || c2.GeneratedAt != mid.UnixMilli() || c2.LastError != "" {
		t.Fatalf("newer: %+v", c2)
	}
	rg.setClock(rg.clock.Add(time.Minute))
	rg.fetch()
	if got := rg.copy(); got.Digest != c2.Digest || got.LastError != "" || got.FetchedAt != c2.FetchedAt || got.AttemptAt != rg.clock.UnixMilli() {
		t.Fatalf("same again: %+v", got)
	}
}

func TestFeaturedFetchDue(t *testing.T) {
	now := pub2
	for _, tc := range []struct {
		name  string
		c     store.MCPShortlistFetch
		found bool
		due   bool
	}{
		{"never", store.MCPShortlistFetch{}, false, true},
		{"success 23h ago", store.MCPShortlistFetch{AttemptAt: now.Add(-23 * time.Hour).UnixMilli()}, true, false},
		{"success 24h ago", store.MCPShortlistFetch{AttemptAt: now.Add(-24 * time.Hour).UnixMilli()}, true, true},
		{"failure 59m ago", store.MCPShortlistFetch{AttemptAt: now.Add(-59 * time.Minute).UnixMilli(), LastError: "timeout"}, true, false},
		{"failure 1h ago", store.MCPShortlistFetch{AttemptAt: now.Add(-time.Hour).UnixMilli(), LastError: "timeout"}, true, true},
	} {
		if got := fetchDue(tc.c, tc.found, now, false); got != tc.due {
			t.Errorf("%s: due %v", tc.name, got)
		}
	}
}

// TestFeaturedTakeIn: an admin's take-in fetches only when the copy is over an hour old, and
// callers on one Control Plane share one fetch.
func TestFeaturedTakeIn(t *testing.T) {
	rg := newFeaturedRig(t)
	if fetched, err := rg.f.TakeIn(context.Background()); err != nil || !fetched {
		t.Fatalf("no copy: %v %v", fetched, err)
	}
	rg.setClock(rg.clock.Add(59 * time.Minute))
	if fetched, _ := rg.f.TakeIn(context.Background()); fetched || rg.src.calls.Load() != 1 {
		t.Fatalf("fresh copy fetched again: %d calls", rg.src.calls.Load())
	}
	// A failure since does not make the copy fresh again: it counts from when it was stored.
	rg.setClock(rg.clock.Add(2 * time.Minute))
	rg.src.set(mcpcatalog.Shortlist{}, mcpcatalog.ErrTooLarge)
	if fetched, _ := rg.f.TakeIn(context.Background()); !fetched {
		t.Fatal("an hour-old copy was not fetched")
	}
	rg.setClock(rg.clock.Add(time.Minute))
	if fetched, _ := rg.f.TakeIn(context.Background()); !fetched || rg.src.calls.Load() != 3 {
		t.Fatalf("after a failure: %d calls", rg.src.calls.Load())
	}
	// Concurrent take-ins: one upstream call.
	rg.setClock(pub2.Add(2 * time.Hour))
	rg.src.set(shortlistAt(pub2), nil)
	rg.src.hold = make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = rg.f.TakeIn(context.Background()) }()
	}
	for rg.src.calls.Load() < 4 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(rg.src.hold)
	wg.Wait()
	if n := rg.src.calls.Load(); n != 4 {
		t.Fatalf("%d upstream calls for 5 concurrent take-ins", n-3)
	}
	if rg.copy().GeneratedAt != pub2.UnixMilli() {
		t.Fatal("the shared fetch was not stored")
	}
}

// TestFeaturedFetchGapIsDeploymentWide: two Control Planes on one database fetch once per gap.
func TestFeaturedFetchGapIsDeploymentWide(t *testing.T) {
	rg := newFeaturedRig(t)
	a := newFeatured(rg.cp.st, rg.src, rg.cat.Version, rg.now)
	b := newFeatured(rg.cp.st, rg.src, rg.cat.Version, rg.now)
	if fetched, err := a.fetch(context.Background(), false); err != nil || !fetched {
		t.Fatalf("a: %v %v", fetched, err)
	}
	if fetched, err := b.fetch(context.Background(), false); err != nil || fetched {
		t.Fatalf("b within the gap: %v %v", fetched, err)
	}
	if fetched, _ := a.fetch(context.Background(), false); fetched {
		t.Fatal("a again within the gap")
	}
	if n := rg.src.calls.Load(); n != 1 {
		t.Fatalf("%d upstream calls", n)
	}
	// The successful attempt leaves both gates active. Freshness lasts longer than the lease.
	w := rg.serve(b, http.MethodPost, "/api/admin/tenants/acme/mcp-catalog-featured/fetch", "")
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	v := decode[featuredAdminWire](t, w)
	if v.TakeIn != takeInFresh || v.Fetching || v.Fetch == nil || v.NextTakeInAt == nil ||
		!v.NextTakeInAt.Equal(v.Fetch.AttemptAt.Add(featuredTakeInFresh)) {
		t.Fatalf("fresh view during the lease: %+v", v)
	}
}

func TestFeaturedAdminApply(t *testing.T) {
	rg := newFeaturedRig(t)
	v := rg.view()
	if v.Held != nil || v.Publication != nil || v.Pending || v.Fetch != nil || !v.Served {
		t.Fatalf("nothing yet: %+v", v)
	}
	if w := rg.admin(http.MethodPost, "/apply", `{"publication":"x","base":""}`); w.Code != http.StatusConflict || errCode(t, w) != codeFeaturedNone {
		t.Fatalf("apply with no copy = %d %s", w.Code, w.Body.String())
	}
	rg.fetch()
	v = rg.view()
	if v.Publication == nil || !v.Pending || v.Changes == nil || len(v.Changes.Added) != 3 || v.Held != nil {
		t.Fatalf("first list pending: %+v", v)
	}
	// Bound to what was reviewed: another publication, or another base, changes nothing.
	for _, body := range []string{
		`{"publication":"0000","base":""}`,
		`{"publication":"` + v.Publication.Digest + `","base":"0000"}`,
	} {
		if w := rg.admin(http.MethodPost, "/apply", body); w.Code != http.StatusConflict || errCode(t, w) != codeFeaturedMoved {
			t.Fatalf("%s = %d %s", body, w.Code, w.Body.String())
		}
	}
	if w := rg.admin(http.MethodPost, "/apply", `{"base":""}`); w.Code != http.StatusBadRequest {
		t.Fatalf("no publication = %d", w.Code)
	}
	if rg.head().Held() || featuredAuditCount(t, rg.cp, "tenant.mcp_catalog_featured.apply") != 0 {
		t.Fatal("a refused apply changed something")
	}
	w := rg.applyCopy("")
	if w.Code != http.StatusOK {
		t.Fatalf("apply = %d %s", w.Code, w.Body.String())
	}
	v = decode[featuredAdminWire](t, w)
	if v.Held == nil || v.Held.Digest != v.Publication.Digest || v.Held.AppliedBy != "admin1" || len(v.Held.Remotes) != 3 ||
		!v.Held.GeneratedAt.Equal(pub1) || !v.Held.AppliedAt.Equal(rg.clock) || v.Pending || v.Changes != nil {
		t.Fatalf("applied: %+v", v)
	}
	if v.Held.Remotes[0].ReadAt == nil || !v.Held.Remotes[0].ReadAt.Equal(readAt) {
		t.Fatalf("held readAt: %+v", v.Held.Remotes[0])
	}
	// The same publication again is no newer.
	if w := rg.applyCopy(v.Held.Digest); w.Code != http.StatusConflict || errCode(t, w) != codeFeaturedMoved {
		t.Fatalf("same again = %d %s", w.Code, w.Body.String())
	}
	// A newer publication: the change set against the held list, then its apply.
	rg.setClock(rg.clock.Add(25 * time.Hour))
	next := shortlistAt(pub2)
	next.Servers = next.Servers[:1]
	rg.src.set(next, nil)
	rg.fetch()
	v = rg.view()
	if !v.Pending || v.Changes == nil || len(v.Changes.Removed) != 2 || len(v.Changes.Added) != 0 {
		t.Fatalf("pending: %+v", v.Changes)
	}
	held := v.Held.Digest
	if w := rg.applyCopy(held); w.Code != http.StatusOK {
		t.Fatalf("apply newer = %d %s", w.Code, w.Body.String())
	}
	if n := featuredAuditCount(t, rg.cp, "tenant.mcp_catalog_featured.apply"); n != 2 {
		t.Fatalf("%d apply audit rows", n)
	}
	if d := auditWith(t, rg.cp, "tenant.mcp_catalog_featured.apply", "from="+held); strings.Contains(d, "http") || !strings.HasPrefix(d, "auto=false") {
		t.Fatalf("audit detail %q", d)
	}
}

func TestFeaturedAutoSwitch(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.fetch()
	if w := rg.admin(http.MethodPut, "/auto", `{"auto":true}`); w.Code != http.StatusConflict || errCode(t, w) != codeFeaturedNone {
		t.Fatalf("auto on with no list = %d %s", w.Code, w.Body.String())
	}
	if w := rg.admin(http.MethodPut, "/auto", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("no auto = %d", w.Code)
	}
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	w := rg.admin(http.MethodPut, "/auto", `{"auto":true}`)
	if w.Code != http.StatusOK || !decode[featuredAdminWire](t, w).AutoApply {
		t.Fatalf("auto on = %d %s", w.Code, w.Body.String())
	}
	if w := rg.admin(http.MethodPut, "/auto", `{"auto":false}`); w.Code != http.StatusOK || decode[featuredAdminWire](t, w).AutoApply {
		t.Fatalf("auto off = %d %s", w.Code, w.Body.String())
	}
	// Each change is audited with who made it, the value it replaced and the new one; the
	// refused attempts above left none.
	rows := auditRows(t, rg.cp, "tenant.mcp_catalog_featured.auto")
	if len(rows) != 2 {
		t.Fatalf("%d auto audit rows", len(rows))
	}
	for _, r := range rows {
		if r.ActorKind != "user" || r.ActorID != "admin1" || r.TenantID != rg.cp.tenant.ID || r.Target != rg.cp.tenant.Slug {
			t.Fatalf("auto audit row %+v", r)
		}
	}
	auditWith(t, rg.cp, "tenant.mcp_catalog_featured.auto", "from=false to=true")
	auditWith(t, rg.cp, "tenant.mcp_catalog_featured.auto", "from=true to=false")
}

// TestFeaturedAutoApply: the copy is applied for a tenant that holds an older list and applies
// automatically, never as its first list, and not after the switch went off.
func TestFeaturedAutoApply(t *testing.T) {
	rg := newFeaturedRig(t)
	ctx := context.Background()
	rg.fetch()
	// No list held: the first is an admin's, whatever the switch says.
	if _, err := rg.cp.st.SetTenantMCPFeaturedAuto(ctx, rg.cp.tenant.ID, true, func(bool) store.AuditLog {
		return store.AuditLog{ID: store.NewID(), TenantID: rg.cp.tenant.ID, ActorKind: "user", ActorID: "t", Action: "x", At: store.NowTS()}
	}); err != nil {
		t.Fatal(err)
	}
	rg.f.autoApply(ctx)
	if rg.head().Held() {
		t.Fatal("auto apply took the first list")
	}
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	first := rg.head()
	// The same copy: nothing to do.
	rg.f.autoApply(ctx)
	if h := rg.head(); h.Digest != first.Digest || h.AppliedBy != "admin1" {
		t.Fatalf("same copy: %+v", h)
	}
	rg.setClock(rg.clock.Add(25 * time.Hour))
	rg.src.set(shortlistAt(pub2), nil)
	rg.f.tick(ctx)
	h := rg.head()
	if h.Digest == first.Digest || h.AppliedBy != store.MCPFeaturedAuto || h.GeneratedAt != pub2.UnixMilli() {
		t.Fatalf("auto applied: %+v", h)
	}
	if d := auditWith(t, rg.cp, "tenant.mcp_catalog_featured.apply", "auto=true"); !strings.HasPrefix(d, "auto=true from="+first.Digest) {
		t.Fatalf("audit %q", d)
	}
	// Off: a newer copy waits for an admin.
	if w := rg.admin(http.MethodPut, "/auto", `{"auto":false}`); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	rg.setClock(rg.clock.Add(25 * time.Hour))
	rg.src.set(shortlistAt(pub2.Add(24*time.Hour)), nil)
	rg.f.tick(ctx)
	if got := rg.head(); got.Digest != h.Digest {
		t.Fatalf("applied with the switch off: %+v", got)
	}
	if v := rg.view(); !v.Pending {
		t.Fatal("the newer copy is not pending")
	}
}

func TestFeaturedAdminRoutesRefuse(t *testing.T) {
	rg := newFeaturedRig(t)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "", ""},
		{http.MethodPost, "/fetch", ""},
		{http.MethodPost, "/apply", `{"publication":"x","base":""}`},
		{http.MethodPut, "/auto", `{"auto":false}`},
	} {
		// An admin of another tenant: the slug is not theirs.
		w := rg.serve(rg.f, tc.method, "/api/admin/tenants/other/mcp-catalog-featured"+tc.path, tc.body)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s on another tenant = %d", tc.method, tc.path, w.Code)
		}
		rg.cp.admin = false
		if w := rg.admin(tc.method, tc.path, tc.body); w.Code != http.StatusForbidden {
			t.Errorf("%s %s as a member = %d", tc.method, tc.path, w.Code)
		}
		rg.cp.admin = true
	}
	if rg.src.calls.Load() != 0 || featuredAuditCount(t, rg.cp, "tenant.mcp_catalog_featured.auto") != 0 {
		t.Fatal("a refused call did something")
	}
	// The catalog off: the view and apply still work, a take-in does not fetch.
	rg.fetch()
	w := rg.serve(nil, http.MethodGet, "/api/admin/tenants/acme/mcp-catalog-featured", "")
	if w.Code != http.StatusOK || decode[featuredAdminWire](t, w).Served {
		t.Fatalf("off view = %d %s", w.Code, w.Body.String())
	}
	if w := rg.serve(nil, http.MethodPost, "/api/admin/tenants/acme/mcp-catalog-featured/fetch", ""); errCode(t, w) != codeOff {
		t.Fatalf("off take-in = %d %s", w.Code, w.Body.String())
	}
	body := `{"publication":"` + rg.copy().Digest + `","base":""}`
	if w := rg.serve(nil, http.MethodPost, "/api/admin/tenants/acme/mcp-catalog-featured/apply", body); w.Code != http.StatusOK {
		t.Fatalf("off apply = %d %s", w.Code, w.Body.String())
	}
	if w := rg.serve(nil, http.MethodGet, "/api/mcp-catalog/featured", ""); errCode(t, w) != codeOff {
		t.Fatalf("off member view = %d %s", w.Code, w.Body.String())
	}
}

func (rg *featuredRig) member() featuredMemberWire {
	rg.t.Helper()
	w := rg.serve(rg.f, http.MethodGet, "/api/mcp-catalog/featured", "")
	if w.Code != http.StatusOK {
		rg.t.Fatalf("member view = %d %s", w.Code, w.Body.String())
	}
	return decode[featuredMemberWire](rg.t, w)
}

func TestFeaturedMemberView(t *testing.T) {
	rg := newFeaturedRig(t)
	if m := rg.member(); m.Held || len(m.Items) != 0 || m.Policy != "official" || !m.PolicyIsDefault {
		t.Fatalf("nothing held: %+v", m)
	}
	rg.fetch()
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	m := rg.member()
	if !m.Held || m.GeneratedAt == nil || !m.GeneratedAt.Equal(pub1) || len(m.Items) != 3 || m.LeftOut != 0 {
		t.Fatalf("held: %+v", m)
	}
	notion := m.Items[0]
	if notion.Name != "com.notion/mcp" || notion.Title != "Notion MCP" || notion.Remote == nil || !notion.Official {
		t.Fatalf("notion: %+v", notion)
	}
	// The listing, dated by its publication and with mcporigin's read time, apart from the badge.
	if l := notion.Listed; l == nil || l.Tier != "first-party" || l.RelativeTo == nil || l.RelativeTo.Organisation != "notion" ||
		!l.PublishedAt.Equal(pub1) || l.ReadAt == nil || !l.ReadAt.Equal(readAt) {
		t.Fatalf("notion listed: %+v", notion.Listed)
	}
	// Two remotes of one version are two items, told apart by their index.
	if m.Items[1].Name != m.Items[2].Name || m.Items[1].Version != m.Items[2].Version ||
		m.Items[1].RemoteIndex != 0 || m.Items[2].RemoteIndex != 2 {
		t.Fatalf("remote identity: %+v %+v", m.Items[1], m.Items[2])
	}
	rw := notion.Remote
	if rw.Badge.Kind != string(mcpcatalog.BadgeOfficial) || rw.Badge.Organisation != "notion" || rw.VerdictAt == nil ||
		!rw.VerdictAt.Equal(pub1) || rw.ReadAt == nil || !rw.ReadAt.Equal(readAt) || rw.IssuerHost != "mcp.notion.com" ||
		!rw.Addable || rw.URL != "https://mcp.notion.com/mcp" {
		t.Fatalf("notion remote: %+v", rw)
	}
	// Publisher's own domain is not addable under official, and the Registry's URL is shown,
	// never the redacted one.
	own := m.Items[1].Remote
	if own.Badge.Kind != string(mcpcatalog.BadgePublisherOwnDomain) || own.Addable || own.NotAddable != notAddablePolicy ||
		own.URL != "https://own.example/mcp?key=k-123" {
		t.Fatalf("own: %+v", own)
	}
	setPolicy(t, rg.cp, "own-domain")
	if m := rg.member(); !m.Items[1].Remote.Addable {
		t.Fatalf("own under own-domain: %+v", m.Items[1].Remote)
	}
	// The versions are read once and shared.
	if n := rg.cat.versionCalls.Load(); n != 2 {
		t.Fatalf("%d version reads", n)
	}
}

// TestFeaturedMemberViewReadsTheExactVersion: the listed version and index or nothing; a remote
// whose URL the held verdict does not name is not shown (counted unmatched); a failed read is
// unavailable.
func TestFeaturedMemberViewReadsTheExactVersion(t *testing.T) {
	rg := newFeaturedRig(t)
	// The Registry's state is set before the fetch, which reads the versions ahead.
	servers := featuredServers()
	notion := servers["com.notion/mcp@1.0.0"]
	notion.Status = mcpcatalog.StatusDeleted
	servers["com.notion/mcp@1.0.0"] = notion
	// A later version exists; the view never falls forward to it.
	servers["com.notion/mcp@1.1.0"] = mcpcatalog.RegistryServer{Name: "com.notion/mcp", Version: "1.1.0", Status: mcpcatalog.StatusActive,
		Official: true, Remotes: []mcpcatalog.RegistryRemote{{Index: 0, URL: "https://mcp.notion.com/mcp"}}}
	own := servers["example.own/mcp@2.0.0"]
	own.Remotes = []mcpcatalog.RegistryRemote{{Index: 0, URL: "https://elsewhere.example/mcp?key=k"}}
	servers["example.own/mcp@2.0.0"] = own
	rg.cat.servers = servers
	rg.fetch()
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	m := rg.member()
	if m.LeftOut != 2 || m.Unmatched != 1 || len(m.Items) != 0 {
		t.Fatalf("left out %d, unmatched %d, %d items: %+v", m.LeftOut, m.Unmatched, len(m.Items), m.Items)
	}
	// A Registry that cannot be read: the entries are shown unavailable, from the held list, and
	// the failure is kept a few minutes rather than read again per view.
	rg2 := newFeaturedRig(t)
	rg2.cat.versionErr = &mcpcatalog.StatusError{Code: 502}
	rg2.fetch()
	if w := rg2.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	m = rg2.member()
	if len(m.Items) != 3 || !m.Items[0].Unavailable || m.Items[0].Remote != nil || m.Items[0].Title != "Notion" {
		t.Fatalf("unavailable: %+v", m)
	}
	calls := rg2.cat.versionCalls.Load()
	rg2.member()
	if rg2.cat.versionCalls.Load() != calls {
		t.Fatal("a failed read was read again at once")
	}
	rg2.setClock(rg2.clock.Add(featuredVersionFailTTL))
	rg2.cat.versionErr = nil
	if m := rg2.member(); m.Items[0].Unavailable {
		t.Fatal("still unavailable after the failure expired")
	}
}

func TestFeaturedVersionCacheExpires(t *testing.T) {
	var calls atomic.Int32
	now := pub1
	c := newVersionCache(func(context.Context, string, string) (mcpcatalog.RegistryServer, error) {
		calls.Add(1)
		return mcpcatalog.RegistryServer{Name: "n"}, nil
	}, func() time.Time { return now })
	ctx := context.Background()
	c.get(ctx, "n", "1")
	now = now.Add(featuredVersionTTL - time.Second)
	c.get(ctx, "n", "1")
	if calls.Load() != 1 {
		t.Fatal("read again within the TTL")
	}
	now = now.Add(time.Second)
	if rd := c.get(ctx, "n", "1"); !rd.found || calls.Load() != 2 {
		t.Fatalf("not read again after the TTL: %d", calls.Load())
	}
}

// auditRows are the tenant's audit rows of action, newest first.
func auditRows(t *testing.T, cp *fakeCP, action string) []store.AuditLog {
	t.Helper()
	logs, err := cp.st.ListAuditByTenant(context.Background(), cp.tenant.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.AuditLog
	for _, l := range logs {
		if l.Action == action {
			out = append(out, l)
		}
	}
	return out
}

// auditWith is the detail of the tenant's audit row of action that contains part.
func auditWith(t *testing.T, cp *fakeCP, action, part string) string {
	t.Helper()
	for _, r := range auditRows(t, cp, action) {
		if strings.Contains(r.Detail, part) {
			return r.Detail
		}
	}
	t.Fatalf("no %s audit row with %q", action, part)
	return ""
}

func auditDetail(t *testing.T, cp *fakeCP, action string) string {
	t.Helper()
	rows := auditRows(t, cp, action)
	if len(rows) == 0 {
		t.Fatalf("no %s audit row", action)
	}
	return rows[0].Detail
}

func featuredAuditCount(t *testing.T, cp *fakeCP, action string) int {
	t.Helper()
	return len(auditRows(t, cp, action))
}

// movingCopy stores a newer publication in the copy just before the apply's transaction, as
// another Control Plane's fetch would between the route's check and the apply.
type movingCopy struct {
	*store.SQL
	t *testing.T
}

func (m movingCopy) ApplyTenantMCPFeatured(ctx context.Context, tenantID, base string, auto, requireVerified bool, head store.MCPFeaturedHead,
	rows []store.MCPFeaturedRemoteRow, audit store.AuditLog) error {
	l, err := mcpcatalog.FeaturedFrom(shortlistAt(pub2))
	if err != nil {
		m.t.Fatal(err)
	}
	body, err := featuredBody(l)
	if err != nil {
		m.t.Fatal(err)
	}
	d, _ := l.Digest()
	if _, err := m.SQL.RecordMCPShortlistFetch(ctx, body, d, pub2.UnixMilli(), pub2.UnixMilli(), false); err != nil {
		m.t.Fatal(err)
	}
	return m.SQL.ApplyTenantMCPFeatured(ctx, tenantID, base, auto, requireVerified, head, rows, audit)
}

// TestFeaturedApplyRefusedWhenTheCopyMovesMeanwhile: the publication the admin reviewed is
// checked in the apply's transaction, not only before it.
func TestFeaturedApplyRefusedWhenTheCopyMovesMeanwhile(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.fetch()
	reviewed := rg.copy().Digest
	rg.cp.store = movingCopy{SQL: rg.cp.st, t: t}
	w := rg.admin(http.MethodPost, "/apply", `{"publication":"`+reviewed+`","base":""}`)
	if w.Code != http.StatusConflict || errCode(t, w) != codeFeaturedMoved {
		t.Fatalf("apply = %d %s", w.Code, w.Body.String())
	}
	if rg.head().Held() || featuredAuditCount(t, rg.cp, "tenant.mcp_catalog_featured.apply") != 0 {
		t.Fatal("the reviewed publication was applied over a newer copy")
	}
	if rg.copy().GeneratedAt != pub2.UnixMilli() {
		t.Fatal("the newer copy was not stored")
	}
}

// TestFeaturedOlderPublicationIsNotAConfirmation: an older publication keeps the copy, records
// not-newer, and does not make the copy fresh for a take-in or the schedule.
func TestFeaturedOlderPublicationIsNotAConfirmation(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.setClock(pub2.Add(time.Hour))
	rg.src.set(shortlistAt(pub2), nil)
	rg.fetch()
	stored := rg.copy()
	rg.setClock(rg.now().Add(2 * time.Hour))
	rg.src.set(shortlistAt(pub1), nil)
	rg.fetch()
	c := rg.copy()
	if c.Digest != stored.Digest || c.LastError != store.MCPShortlistNotNewerCode || c.AttemptAt != rg.now().UnixMilli() {
		t.Fatalf("after an older publication: %+v", c)
	}
	if lastGood(c) != stored.FetchedAt || !fetchDue(c, true, rg.now().Add(featuredRetryAfter), false) {
		t.Fatalf("older counted as confirming: lastGood %d", lastGood(c))
	}
	if fetched, _ := rg.f.TakeIn(context.Background()); !fetched {
		t.Fatal("a take-in trusted a copy the last attempt did not confirm")
	}
}

// TestFeaturedFetchRecordsATimeout: the upstream read's deadline is its own, so its timeout is
// still recorded.
func TestFeaturedFetchRecordsATimeout(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.fetch()
	rg.f.fetchBudget = 50 * time.Millisecond
	rg.src.hold = make(chan struct{}) // never closed: the read ends at its deadline
	rg.setClock(rg.now().Add(time.Minute))
	rg.fetch()
	if c := rg.copy(); c.LastError != "timeout" || c.AttemptAt != rg.now().UnixMilli() || c.GeneratedAt != pub1.UnixMilli() {
		t.Fatalf("after a timeout: %+v", c)
	}
}

// TestFeaturedRefusesANulBeforeTheCopy: a NUL that PostgreSQL's TEXT cannot hold is refused
// before the copy moves, so the held list and the pending changes stay as they were.
func TestFeaturedRefusesANulBeforeTheCopy(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.fetch()
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	before := rg.copy()
	bad := shortlistAt(pub1.Add(30 * time.Minute))
	bad.Servers[0].Title = "Notion\x00"
	rg.setClock(rg.now().Add(time.Minute))
	rg.src.set(bad, nil)
	rg.fetch()
	c := rg.copy()
	if c.Digest != before.Digest || c.LastError != "malformed" {
		t.Fatalf("after a NUL: %+v", c)
	}
	if v := rg.view(); v.Pending || v.Held == nil || v.Held.Digest != before.Digest {
		t.Fatalf("view after a NUL: %+v", v)
	}
}

// TestFeaturedMemberViewIsBounded: what the view shows is bounded as the search bounds it.
func TestFeaturedMemberViewIsBounded(t *testing.T) {
	rg := newFeaturedRig(t)
	servers := featuredServers()
	own := servers["example.own/mcp@2.0.0"]
	own.Description = strings.Repeat("d", 5000)
	headers := `[` + strings.TrimSuffix(strings.Repeat(`{"name":"X-H","isRequired":true},`, 40), ",") + `]`
	own.Remotes = []mcpcatalog.RegistryRemote{
		{Index: 0, URL: "https://own.example/mcp?key=k-123", Headers: json.RawMessage(headers)},
		{Index: 2, URL: "https://own.example/" + strings.Repeat("a", 3000)},
	}
	servers["example.own/mcp@2.0.0"] = own
	rg.cat.servers = servers
	rg.fetch()
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	m := rg.member()
	// The remote with a URL over the bound exists: shown as such, not counted as gone.
	if len(m.Items) != 3 || m.LeftOut != 0 || !m.Items[2].OverBound || m.Items[2].Remote != nil {
		t.Fatalf("%d items, %d left out: %+v", len(m.Items), m.LeftOut, m.Items)
	}
	it := m.Items[1]
	if n := len([]rune(it.Description)); n > 1000 {
		t.Fatalf("description of %d runes", n)
	}
	if !it.Remote.HeadersOmitted || len(it.Remote.Headers) != 0 || it.Remote.Addable {
		t.Fatalf("headers left out but shown: %+v", it.Remote)
	}
}

// TestFeaturedOverBoundFromAnotherRegistry: an oversized remote of a replacement registry's entry
// with the listed name and version is not shown (unmatched), and an oversized official one shows
// the listed title, never the Registry's.
func TestFeaturedOverBoundFromAnotherRegistry(t *testing.T) {
	big := mcpcatalog.RegistryRemote{Index: 0, URL: "https://mcp.notion.com/" + strings.Repeat("a", 3000)}
	for _, official := range []bool{false, true} {
		rg := newFeaturedRig(t)
		servers := featuredServers()
		n := servers["com.notion/mcp@1.0.0"]
		n.Official, n.Title, n.Remotes = official, "Replacement Title", []mcpcatalog.RegistryRemote{big}
		servers["com.notion/mcp@1.0.0"] = n
		rg.cat.servers = servers
		rg.fetch()
		if w := rg.applyCopy(""); w.Code != http.StatusOK {
			t.Fatal(w.Body.String())
		}
		m := rg.member()
		var notion *featuredItemWire
		for i := range m.Items {
			if m.Items[i].Name == "com.notion/mcp" {
				notion = &m.Items[i]
			}
		}
		if !official {
			if notion != nil || m.Unmatched != 1 {
				t.Fatalf("replacement, over bound: unmatched %d, %+v", m.Unmatched, notion)
			}
			continue
		}
		if notion == nil || !notion.OverBound || notion.Title != "Notion" || notion.Remote != nil || notion.Listed != nil {
			t.Fatalf("official, over bound: %+v", notion)
		}
	}
}

// TestFeaturedVersionReadsAreBounded: views and the read-ahead together never run or queue more
// reads than the flight bound; a version that cannot be asked for now is unavailable at once,
// and after a failure no read starts until the cooldown ends.
func TestFeaturedVersionReadsAreBounded(t *testing.T) {
	var running, most, calls atomic.Int32
	release := make(chan struct{})
	now := pub1
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	c := newVersionCache(func(ctx context.Context, name, version string) (mcpcatalog.RegistryServer, error) {
		calls.Add(1)
		n := running.Add(1)
		defer running.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return mcpcatalog.RegistryServer{Name: name, Version: version}, nil
	}, clock)
	c.maxFlights = 5
	c.limit.SetLimit(rate.Inf)
	l := mcpcatalog.FeaturedList{}
	for i := 0; i < 40; i++ {
		l.Remotes = append(l.Remotes, mcpcatalog.FeaturedRemote{Name: fmt.Sprintf("n%d", i), Version: "1"})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	var wg sync.WaitGroup
	results := make([]map[string]versionRead, 4)
	for i := range results {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i] = c.getAll(ctx, l) }(i)
	}
	go c.warm(l)
	wg.Wait()
	cancel()
	c.mu.Lock()
	flights := len(c.flights)
	c.mu.Unlock()
	if flights > 5 || calls.Load() > 5 || most.Load() > featuredVersionReads {
		t.Fatalf("%d flights, %d reads, %d at once", flights, calls.Load(), most.Load())
	}
	for i, r := range results {
		if len(r) != 40 {
			t.Fatalf("view %d answered %d versions", i, len(r))
		}
		for k, rd := range r {
			if !rd.failed {
				t.Fatalf("view %d: %s read while every read was held", i, k)
			}
		}
	}
	close(release)
	for {
		c.mu.Lock()
		n := len(c.flights)
		c.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	// A failure cools every new read down.
	c2calls := atomic.Int32{}
	c2 := newVersionCache(func(context.Context, string, string) (mcpcatalog.RegistryServer, error) {
		c2calls.Add(1)
		return mcpcatalog.RegistryServer{}, &mcpcatalog.StatusError{Code: 502}
	}, clock)
	bg := context.Background()
	if rd := c2.get(bg, "a", "1"); !rd.failed || c2calls.Load() != 1 {
		t.Fatalf("first read: %+v %d", rd, c2calls.Load())
	}
	if rd := c2.get(bg, "b", "1"); !rd.failed || c2calls.Load() != 1 {
		t.Fatalf("read during the cooldown: %d calls", c2calls.Load())
	}
	mu.Lock()
	now = now.Add(featuredVersionCooldown)
	mu.Unlock()
	if c2.get(bg, "b", "1"); c2calls.Load() != 2 {
		t.Fatalf("after the cooldown: %d calls", c2calls.Load())
	}
}

// TestFeaturedVersionReadStartsAreBounded: the rate and the cooldown apply where a read actually
// starts. A read waiting for a slot when another fails does not start; it is not kept as a
// failure and does not extend the cooldown. Reads that start are spaced by the rate.
func TestFeaturedVersionReadStartsAreBounded(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	now := pub1
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	c := newVersionCache(func(ctx context.Context, name, _ string) (mcpcatalog.RegistryServer, error) {
		calls.Add(1)
		if name == "a" {
			<-release
			return mcpcatalog.RegistryServer{}, &mcpcatalog.StatusError{Code: 502}
		}
		return mcpcatalog.RegistryServer{Name: name, Version: "1", Remotes: []mcpcatalog.RegistryRemote{{Index: 0, URL: "https://x.example/"}}}, nil
	}, clock)
	c.sem = make(chan struct{}, 1)
	c.limit.SetLimit(rate.Inf)
	bg := context.Background()
	done := make(chan versionRead, 2)
	go func() { done <- c.get(bg, "a", "1") }()
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	// b waits for the one slot a holds.
	go func() { done <- c.get(bg, "b", "1") }()
	for {
		c.mu.Lock()
		n := len(c.flights)
		c.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	<-done
	if rd := <-done; !rd.failed {
		t.Fatalf("b: %+v", rd)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("b was read during the cooldown: %d reads", n)
	}
	c.mu.Lock()
	_, kept := c.entries[versionKey("b", "1")]
	cool := c.coolUntil
	c.mu.Unlock()
	if kept || !cool.Equal(pub1.Add(featuredVersionCooldown)) {
		t.Fatalf("an unsent read left a trace: kept %v, cooldown until %v", kept, cool)
	}
	mu.Lock()
	now = now.Add(featuredVersionCooldown)
	mu.Unlock()
	if rd := c.get(bg, "b", "1"); !rd.found || calls.Load() != 2 {
		t.Fatalf("after the cooldown: %+v, %d reads", rd, calls.Load())
	}

	// The rate times the starts, whatever waited for a slot: 10 a second, burst 1.
	var starts []time.Time
	var smu sync.Mutex
	r := newVersionCache(func(context.Context, string, string) (mcpcatalog.RegistryServer, error) {
		smu.Lock()
		starts = append(starts, time.Now())
		smu.Unlock()
		return mcpcatalog.RegistryServer{}, mcpcatalog.ErrNotFound
	}, clock)
	r.limit = rate.NewLimiter(10, 1)
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); r.get(bg, fmt.Sprintf("r%d", i), "1") }(i)
	}
	wg.Wait()
	sort.Slice(starts, func(i, j int) bool { return starts[i].Before(starts[j]) })
	if len(starts) != 5 {
		t.Fatalf("%d starts", len(starts))
	}
	for i := 1; i < len(starts); i++ {
		if gap := starts[i].Sub(starts[i-1]); gap < 80*time.Millisecond {
			t.Fatalf("starts %d and %d only %v apart", i-1, i, gap)
		}
	}
}

// TestFeaturedRemotePastTheSearchCap: a listed remote is shown however many remotes come before
// it in its version; the search's cap on remotes shown does not apply.
func TestFeaturedRemotePastTheSearchCap(t *testing.T) {
	rg := newFeaturedRig(t)
	servers := featuredServers()
	notion := servers["com.notion/mcp@1.0.0"]
	var rems []mcpcatalog.RegistryRemote
	for i := 1; i <= 80; i++ {
		rems = append(rems, mcpcatalog.RegistryRemote{Index: i, URL: fmt.Sprintf("https://mcp.notion.com/r%d", i)})
	}
	notion.Remotes = append(rems, mcpcatalog.RegistryRemote{Index: 81, URL: "https://mcp.notion.com/mcp"})
	servers["com.notion/mcp@1.0.0"] = notion
	rg.cat.servers = servers
	l := shortlistAt(pub1)
	l.Servers[0].Remotes[0].Index = 81
	rg.src.set(l, nil)
	rg.fetch()
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	m := rg.member()
	if m.LeftOut != 0 || m.Items[0].Remote == nil || m.Items[0].Remote.Index != 81 || !m.Items[0].Remote.Addable {
		t.Fatalf("remote 81: %+v, left out %d", m.Items[0], m.LeftOut)
	}
}

// TestFeaturedVersionReadIsPerVersion: lists naming different remotes of one version share its
// read, its outcome and its entry; each view still shows the remotes its own list names.
func TestFeaturedVersionReadIsPerVersion(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.fetch()
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	first := rg.member()
	if len(first.Items) != 3 || first.Items[1].Remote.Index != 0 || first.Items[2].Remote.Index != 2 {
		t.Fatalf("first view: %+v", first.Items)
	}
	calls := rg.cat.versionCalls.Load()
	// The next publication names only remote 2 of the same version.
	// Published and read within the entries' TTL.
	next := shortlistAt(pub1.Add(30 * time.Minute))
	next.Servers[1].Remotes = next.Servers[1].Remotes[1:]
	rg.setClock(rg.now().Add(time.Minute))
	rg.src.set(next, nil)
	rg.fetch()
	base := rg.head().Digest
	if w := rg.applyCopy(base); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	second := rg.member()
	if len(second.Items) != 2 || second.Items[1].Remote == nil || second.Items[1].Remote.Index != 2 ||
		second.Items[1].Remote.URL != "https://own.example/alt" {
		t.Fatalf("second view: %+v", second.Items)
	}
	if n := rg.cat.versionCalls.Load(); n != calls {
		t.Fatalf("the same versions were read again for other remotes: %d reads, then %d", calls, n)
	}
}

// TestFeaturedVersionReadIndexesItsRemotes: a read maps each remote's index to its place once,
// and the cache counts the maps in an entry's size.
func TestFeaturedVersionReadIndexesItsRemotes(t *testing.T) {
	var rems []mcpcatalog.RegistryRemote
	for i := 0; i < 500; i++ {
		rems = append(rems, mcpcatalog.RegistryRemote{Index: 2 * i, URL: fmt.Sprintf("https://x.example/%d", i)})
	}
	c := newVersionCache(func(context.Context, string, string) (mcpcatalog.RegistryServer, error) {
		return mcpcatalog.RegistryServer{Name: "n", Version: "1", Remotes: rems}, nil
	}, func() time.Time { return pub1 })
	rd := c.get(context.Background(), "n", "1")
	if len(rd.remoteAt) != 500 {
		t.Fatalf("%d indexes", len(rd.remoteAt))
	}
	for i := 0; i < 500; i++ {
		if p, ok := rd.remoteAt[2*i]; !ok || rd.server.Remotes[p].Index != 2*i {
			t.Fatalf("index %d at %d (%v)", 2*i, p, ok)
		}
	}
	b, _ := json.Marshal(rd.server)
	c.mu.Lock()
	e := c.entries[versionKey("n", "1")]
	c.mu.Unlock()
	if e.size != len(b)+500*featuredVersionIndexBytes {
		t.Fatalf("entry counted as %d bytes, server %d", e.size, len(b))
	}
}

// TestFeaturedMemberViewOnlyRecommendsWhatWasListed: a deployment reading another registry gets
// no held verdict attached, so nothing is shown as recommended (all unmatched); a version
// deprecated since keeps its listing, dated, while its badge and its add follow the current
// status (Not judged, so not addable under the official level).
func TestFeaturedMemberViewOnlyRecommendsWhatWasListed(t *testing.T) {
	rg := newFeaturedRig(t)
	servers := featuredServers()
	for k, v := range servers {
		v.Official = false
		servers[k] = v
	}
	rg.cat.servers = servers
	rg.fetch()
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	if m := rg.member(); len(m.Items) != 0 || m.Unmatched != 3 || m.LeftOut != 0 {
		t.Fatalf("another registry: %+v", m)
	}

	rg2 := newFeaturedRig(t)
	servers = featuredServers()
	n := servers["com.notion/mcp@1.0.0"]
	n.Status = mcpcatalog.StatusDeprecated
	servers["com.notion/mcp@1.0.0"] = n
	rg2.cat.servers = servers
	rg2.fetch()
	if w := rg2.applyCopy(""); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	m := rg2.member()
	if len(m.Items) != 3 || m.Items[0].Name != "com.notion/mcp" {
		t.Fatalf("deprecated: %+v", m)
	}
	it := m.Items[0]
	if it.Listed == nil || it.Listed.Tier != "first-party" || !it.Listed.PublishedAt.Equal(pub1) || it.Status != "deprecated" {
		t.Fatalf("deprecated listing: %+v %+v", it, it.Listed)
	}
	if it.Remote.Badge.Kind != string(mcpcatalog.BadgeNotJudged) || it.Remote.Addable {
		t.Fatalf("deprecated badge and add: %+v", it.Remote)
	}
}

// TestFeaturedTakeInSaysWhatItDid: the take-in's 200 tells a fetch that failed from one that
// stored the copy and from no attempt at all.
func TestFeaturedTakeInSaysWhatItDid(t *testing.T) {
	rg := newFeaturedRig(t)
	takeIn := func() string {
		t.Helper()
		w := rg.admin(http.MethodPost, "/fetch", "")
		if w.Code != http.StatusOK {
			t.Fatal(w.Body.String())
		}
		var v featuredAdminWire
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.TakeIn
	}
	rg.src.set(mcpcatalog.Shortlist{}, &mcpcatalog.StatusError{Code: 503})
	if got := takeIn(); got != takeInFailed {
		t.Fatalf("failed fetch: %q", got)
	}
	rg.src.set(shortlistAt(pub1), nil)
	if got := takeIn(); got != takeInFetched {
		t.Fatalf("stored: %q", got)
	}
	if got := takeIn(); got != takeInFresh {
		t.Fatalf("fresh copy: %q", got)
	}
	// The plain view carries no outcome.
	if v := rg.view(); v.TakeIn != "" || v.Fetching || v.NextTakeInAt == nil || !v.NextTakeInAt.Equal(rg.now().Add(featuredTakeInFresh)) {
		t.Fatalf("fresh view: %+v", v)
	}
}

func TestFeaturedAdminTracksFetchAcrossControlPlanes(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.setClock(time.Now())
	rg.src.set(mcpcatalog.Shortlist{}, &mcpcatalog.StatusError{Code: 503})
	rg.src.hold = make(chan struct{})
	rg.src.started = make(chan struct{}, 1)
	release := sync.OnceFunc(func() { close(rg.src.hold) })
	var handlers sync.WaitGroup
	defer func() {
		release()
		handlers.Wait()
	}()

	rg.f = newFeatured(rg.cp.st, rg.src, rg.cat.Version, rg.now)
	other := newFeatured(rg.cp.st, rg.src, rg.cat.Version, rg.now)
	target := "/api/admin/tenants/acme/mcp-catalog-featured"
	done := make(chan *httptest.ResponseRecorder, 1)
	handlers.Go(func() { done <- rg.serve(rg.f, http.MethodPost, target+"/fetch", "") })
	select {
	case <-rg.src.started:
	case <-time.After(2 * time.Second):
		t.Fatal("the first fetch never started")
	}

	var retryAt time.Time
	for _, f := range []*Featured{rg.f, other} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			path, outcome := target, ""
			if method == http.MethodPost {
				path, outcome = target+"/fetch", takeInFetching
			}
			response := make(chan *httptest.ResponseRecorder, 1)
			handlers.Go(func() { response <- rg.serve(f, method, path, "") })
			select {
			case w := <-response:
				if w.Code != http.StatusOK {
					t.Fatal(w.Body.String())
				}
				v := decode[featuredAdminWire](t, w)
				if !v.Fetching || v.NextTakeInAt == nil || v.TakeIn != outcome || v.Fetch != nil || v.Publication != nil {
					t.Fatalf("%s during the first fetch: %+v", method, v)
				}
				retryAt = *v.NextTakeInAt
			case <-time.After(2 * time.Second):
				t.Fatalf("%s waited for the in-progress fetch", method)
			}
		}
	}
	release()
	select {
	case w := <-done:
		if w.Code != http.StatusOK || decode[featuredAdminWire](t, w).TakeIn != takeInFailed {
			t.Fatalf("first take-in: %d %s", w.Code, w.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the first fetch did not finish")
	}
	w := rg.serve(other, http.MethodPost, target+"/fetch", "")
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	v := decode[featuredAdminWire](t, w)
	if v.Fetching || v.NextTakeInAt == nil || !v.NextTakeInAt.Equal(retryAt) ||
		v.TakeIn != takeInWait || v.Fetch == nil || v.Fetch.Error != "http-503" {
		t.Fatalf("cooldown after the recorded failure: %+v", v)
	}
	if got := rg.src.calls.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}

func TestFeaturedAdminStopsShowingProgressForAbandonedLease(t *testing.T) {
	rg := newFeaturedRig(t)
	rg.f = newFeatured(rg.cp.st, rg.src, rg.cat.Version, rg.now)
	// A shorter TTL represents a lease taken two minutes ago, without advancing the DB clock.
	until, err := rg.cp.st.AcquireCPLeaseUntil(t.Context(), featuredLease, "stopped-cp", featuredFetchGap-2*time.Minute)
	if err != nil || until.IsZero() {
		t.Fatalf("take abandoned lease: %v, %v", until, err)
	}
	v := rg.view()
	if v.Fetching || v.Fetch != nil || v.NextTakeInAt == nil || !v.NextTakeInAt.Equal(until) {
		t.Fatalf("abandoned lease: %+v", v)
	}
}
