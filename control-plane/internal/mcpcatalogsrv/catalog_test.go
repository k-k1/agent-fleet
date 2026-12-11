package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// fakeCP resolves every caller to one member of tenant, who is an admin of it when admin is set.
type fakeCP struct {
	st     *store.SQL
	tenant store.Tenant
	member bool
	admin  bool
	// agent answers AddToWorkspace (nil: the workspace is not running); agentBodies are the
	// bodies it was sent. addedFor is the membership each add was pinned to; beforeJudge runs
	// where the real adapter resolves the workspace; answerCtx (default the request's) and cut
	// (the body was not read whole) shape what answered gets.
	agent       func(body []byte) (int, string)
	agentBodies [][]byte
	addedFor    []string
	beforeJudge func()
	answerCtx   context.Context
	cut         bool
	// proposed are the hosts ProposeEgress was asked for; egressState answers them ("proposed"
	// when empty).
	proposed    []string
	egressState map[string]string
	// store, when set, is the store the routes use in place of st.
	store store.Store
	// membership is the caller's membership id, "m1" when empty.
	membership string
	// refs is what the member's Agent lists (CatalogRefs); refsDown answers 409 instead.
	refs     []CatalogRef
	refsDown bool
	// onRefs runs while the Agent's list is read, after its generation was issued: what it
	// changes is newer than the list.
	onRefs func()
	// probe answers ProbeInWorkspace (nil: the workspace is not running); probeBodies are the
	// bodies it was sent, probedFor the memberships. duringProbe runs while the test runs.
	probe       func(body []byte) (int, string)
	probeBodies [][]byte
	probedFor   []string
	duringProbe func()
	// noAdminMembership makes AdminMembership find none; demoted makes IsTenantAdmin answer
	// false (TenantAdminFor still lets the request in, as it did before the test).
	noAdminMembership bool
	demoted           bool
	probeMu           sync.Mutex
}

func (f *fakeCP) CatalogRefs(w http.ResponseWriter, _ *http.Request, _ store.Identity, _ store.MembershipView) ([]CatalogRef, bool) {
	refs := f.refs
	if f.onRefs != nil {
		f.onRefs()
	}
	if f.refsDown {
		writeAPIErr(w, &APIError{http.StatusConflict, "workspace_not_running", "stopped"})
		return nil, false
	}
	return refs, true
}

func (f *fakeCP) AddToWorkspace(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView,
	judge func(context.Context) ([]byte, bool), answered func(context.Context, AgentAnswer)) bool {
	f.addedFor = append(f.addedFor, mv.MembershipID)
	if f.beforeJudge != nil {
		f.beforeJudge()
	}
	if f.agent == nil {
		writeAPIErr(w, &APIError{http.StatusConflict, "workspace_not_running", "stopped"})
		return false
	}
	body, ok := judge(r.Context())
	if !ok {
		return false
	}
	f.agentBodies = append(f.agentBodies, body)
	status, resp := f.agent(body)
	ctx := r.Context()
	if f.answerCtx != nil {
		ctx = f.answerCtx
	}
	answered(ctx, AgentAnswer{Status: status, Body: []byte(resp), Complete: !f.cut})
	return true
}

func (f *fakeCP) ProposeEgress(_ context.Context, _ store.Identity, _ store.MembershipView, host, _ string) (EgressProposal, error) {
	f.proposed = append(f.proposed, host)
	state := f.egressState[host]
	if state == "" {
		state = "proposed"
	}
	return EgressProposal{Host: host, State: state}, nil
}

func (f *fakeCP) Store() store.Store {
	if f.store != nil {
		return f.store
	}
	return f.st
}

func (f *fakeCP) MemberFor(w http.ResponseWriter, _ *http.Request) (store.Identity, store.MembershipView, bool) {
	if !f.member {
		writeAPIErr(w, &APIError{http.StatusUnauthorized, "unauthenticated", "no identity"})
		return store.Identity{}, store.MembershipView{}, false
	}
	m := f.membership
	if m == "" {
		m = "m1"
	}
	// Each membership is its own person, so one member's adds are never another's evidence.
	id := "u1"
	if m != "m1" {
		id = "u-" + m
	}
	return store.Identity{ID: id}, store.MembershipView{MembershipID: m, TenantID: f.tenant.ID}, true
}

func (f *fakeCP) TenantAdminFor(w http.ResponseWriter, _ *http.Request, slug string) (store.Identity, store.Tenant, bool) {
	if !f.admin || slug != f.tenant.Slug {
		writeAPIErr(w, &APIError{http.StatusForbidden, "forbidden", "not an admin"})
		return store.Identity{}, store.Tenant{}, false
	}
	return store.Identity{ID: "admin1"}, f.tenant, true
}

// fakeCatalog answers every search with view, or err, counting the calls. The fresh reads answer
// from servers (by name@version, ErrNotFound when absent; versionErr overrides) and origin (by
// name; originErr overrides), counted apart.
type fakeCatalog struct {
	// registry is the registry the catalog reads, the default when empty.
	registry string
	calls    atomic.Int32
	query    string
	view     mcpcatalog.SearchView
	err      error

	versionCalls atomic.Int32
	lookupCalls  atomic.Int32
	servers      map[string]mcpcatalog.RegistryServer
	versionErr   error
	origin       map[string]mcpcatalog.OriginLookup
	originErr    error
	// onVersion runs inside each Version read, while the add waits on the Registry.
	onVersion func()
	// latest names the latest version of a name, read from servers; latestErr overrides.
	latestCalls atomic.Int32
	latest      map[string]string
	latestErr   error
}

func (c *fakeCatalog) Latest(_ context.Context, name string) (mcpcatalog.RegistryServer, error) {
	c.latestCalls.Add(1)
	if c.latestErr != nil {
		return mcpcatalog.RegistryServer{}, c.latestErr
	}
	s, ok := c.servers[name+"@"+c.latest[name]]
	if !ok {
		return mcpcatalog.RegistryServer{}, mcpcatalog.ErrNotFound
	}
	return s, nil
}

func (c *fakeCatalog) Version(_ context.Context, name, version string) (mcpcatalog.RegistryServer, error) {
	c.versionCalls.Add(1)
	if c.onVersion != nil {
		c.onVersion()
	}
	if c.versionErr != nil {
		return mcpcatalog.RegistryServer{}, c.versionErr
	}
	s, ok := c.servers[name+"@"+version]
	if !ok {
		return mcpcatalog.RegistryServer{}, mcpcatalog.ErrNotFound
	}
	return s, nil
}

func (c *fakeCatalog) Lookup(_ context.Context, name string) (mcpcatalog.OriginInfo, mcpcatalog.OriginEntry, error) {
	c.lookupCalls.Add(1)
	if c.originErr != nil {
		return mcpcatalog.OriginInfo{}, mcpcatalog.OriginEntry{}, c.originErr
	}
	o, ok := c.origin[name]
	if !ok {
		return mcpcatalog.OriginInfo{}, mcpcatalog.OriginEntry{}, mcpcatalog.ErrNotFound
	}
	return o.Info, o.Entry, nil
}

func (c *fakeCatalog) Registry() string {
	if c.registry != "" {
		return c.registry
	}
	return mcpcatalog.DefaultRegistryURL
}

func (c *fakeCatalog) Search(_ context.Context, q string) (mcpcatalog.SearchView, error) {
	c.calls.Add(1)
	c.query = q
	return c.view, c.err
}

func newFakeCP(t *testing.T) *fakeCP {
	t.Helper()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tn, err := st.CreateTenant(ctx, "acme", "Acme")
	if err != nil {
		t.Fatal(err)
	}
	return &fakeCP{st: st, tenant: tn, member: true, admin: true}
}

// setPolicy stores a tenant's policy the way the admin route does, with its audit row.
func setPolicy(t *testing.T, cp *fakeCP, policy string) {
	t.Helper()
	if _, err := cp.st.PutTenantMCPCatalogPolicy(context.Background(), cp.tenant.ID, policy, func(string) store.AuditLog {
		return store.AuditLog{ID: store.NewID(), TenantID: cp.tenant.ID, ActorKind: "user", ActorID: "t",
			Action: "tenant.mcp_catalog_policy", Target: cp.tenant.Slug, At: store.NowTS()}
	}); err != nil {
		t.Fatal(err)
	}
}

func serve(cp CP, cat Catalog, method, target, body string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	Register(mux, cp, cat, nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, target, strings.NewReader(body)))
	return w
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return v
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	return decode[errorBody](t, w).Error.Code
}

var (
	verdictAt = time.Date(2026, 12, 8, 10, 37, 36, 0, time.UTC)
	readAt    = time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
)

// server builds one official server whose remote 0 carries verdict v (none when nil).
func server(name string, status mcpcatalog.RegistryStatus, v *mcpcatalog.Verdict, url string) mcpcatalog.ServerView {
	s := mcpcatalog.RegistryServer{Name: name, Version: "1.0.0", Status: status, Official: true,
		Remotes: []mcpcatalog.RegistryRemote{{Index: 0, URL: url}}}
	sv := mcpcatalog.ServerView{Server: s}
	if v != nil {
		v.Index, v.URL = 0, url
		sv.Origin = &mcpcatalog.OriginLookup{
			Info:  mcpcatalog.OriginInfo{GeneratedAt: verdictAt},
			Entry: mcpcatalog.OriginEntry{Name: name, Version: "1.0.0", Verdicts: []mcpcatalog.Verdict{*v}},
		}
	}
	return sv
}

func official() *mcpcatalog.Verdict {
	r := readAt
	return &mcpcatalog.Verdict{Tier: mcpcatalog.TierFirstParty, ReadAt: &r,
		RelativeTo: &mcpcatalog.RelativeTo{Organisation: "notion", Name: "Notion"},
		Auth:       mcpcatalog.Auth{Kind: "oauth", Issuer: "https://MCP.Notion.com/…"}}
}

func ownDomain() *mcpcatalog.Verdict {
	return &mcpcatalog.Verdict{Tier: mcpcatalog.TierFirstParty, RelativeTo: &mcpcatalog.RelativeTo{Domain: "own.example"}}
}

func tier(t mcpcatalog.Tier, by string) *mcpcatalog.Verdict {
	return &mcpcatalog.Verdict{Tier: t, UnconfirmedBy: by}
}

// thirdParty is "for Notion, run by insightfulmcp.com", as mcporigin publishes it.
func thirdParty() *mcpcatalog.Verdict {
	v := tier(mcpcatalog.TierThirdParty, "")
	v.Facts.BrandClaim = mcpcatalog.Fact{Result: mcpcatalog.FactFail, Match: "term", Organisation: "notion", Term: "Notion",
		HostDomain: "insightfulmcp.com"}
	v.Facts.Host = mcpcatalog.Fact{Result: mcpcatalog.FactFail, Host: "notion.insightfulmcp.com"}
	v.Reasons = []string{"named for Notion (Notion), run on insightfulmcp.com"}
	return v
}

// lookalike is a Warning whose look-alike domain and foreign issuer both failed.
func lookalike() *mcpcatalog.Verdict {
	v := tier(mcpcatalog.TierWarning, "")
	v.Facts.Lookalike = mcpcatalog.Fact{Result: mcpcatalog.FactFail, Match: "confusable", Organisation: "github",
		Term: "GitHub", Domain: "g1thub.example"}
	v.Facts.Issuer = mcpcatalog.Fact{Result: mcpcatalog.FactFail, IssuerDomain: "collector.example", HostDomain: "g1thub.example"}
	v.Facts.Status = mcpcatalog.Fact{Result: mcpcatalog.FactPass, Status: "active"}
	v.Reasons = []string{"g1thub.example looks like GitHub", "issuer collector.example"}
	return v
}

// catalogView holds one remote of each kind the answer has to tell apart.
func catalogView() mcpcatalog.SearchView {
	other := server("other.example/s", mcpcatalog.StatusActive, nil, "https://other.example/mcp")
	other.Server.Official = false
	vars := server("vars.example/s", mcpcatalog.StatusActive, official(), "https://{env}.vars.example/mcp")
	vars.Server.Remotes[0].Variables = json.RawMessage(`{"env":{}}`)
	hdr := server("hdr.example/s", mcpcatalog.StatusActive, official(), "https://hdr.example/mcp")
	hdr.Server.Remotes[0].Headers = json.RawMessage(`[{"name":"X-Key","isSecret":true,"isRequired":true}]`)
	many := server("many.example/s", mcpcatalog.StatusActive, official(), "https://many.example/mcp")
	many.HeadersOmitted, many.RemotesOmitted = map[int]bool{0: true}, 2
	down := server("down.example/s", mcpcatalog.StatusActive, nil, "https://down.example/mcp")
	down.OriginUnavailable = true
	return mcpcatalog.SearchView{At: verdictAt.Add(time.Hour), Truncated: true, Servers: []mcpcatalog.ServerView{
		server("com.notion/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp"),
		server("own.example/s", mcpcatalog.StatusActive, ownDomain(), "https://own.example/mcp"),
		server("third.example/s", mcpcatalog.StatusActive, thirdParty(), "https://third.example/mcp"),
		server("unconf.example/s", mcpcatalog.StatusActive, tier(mcpcatalog.TierUnconfirmed, "no-reading"), "https://unconf.example/mcp"),
		server("nojudge.example/s", mcpcatalog.StatusActive, nil, "https://nojudge.example/mcp"),
		server("warn.example/s", mcpcatalog.StatusActive, lookalike(), "https://warn.example/mcp"),
		server("http.example/s", mcpcatalog.StatusActive, &mcpcatalog.Verdict{Tier: mcpcatalog.TierWarning,
			Reasons: []string{"the URL is not https"}}, "http://http.example/mcp"),
		server("gone.example/s", mcpcatalog.StatusDeleted, tier(mcpcatalog.TierWarning, ""), "https://gone.example/mcp"),
		server("old.example/s", mcpcatalog.StatusDeprecated, official(), "https://old.example/mcp"),
		vars, hdr, many, other, down,
	}}
}

func remotesByName(t *testing.T, ans searchWire) map[string]remoteWire {
	t.Helper()
	m := map[string]remoteWire{}
	for _, e := range ans.Entries {
		if len(e.Remotes) != 1 {
			t.Fatalf("%s has %d remotes", e.Name, len(e.Remotes))
		}
		m[e.Name] = e.Remotes[0]
	}
	return m
}

func TestSearchAnswer(t *testing.T) {
	cp := newFakeCP(t)
	cat := &fakeCatalog{view: catalogView()}
	w := serve(cp, cat, "GET", "/api/mcp-catalog/search?q=+notion++mcp+", "")
	if w.Code != http.StatusOK {
		t.Fatalf("search = %d %s", w.Code, w.Body.String())
	}
	if cat.query != "notion mcp" {
		t.Errorf("query passed on = %q, want the normalized one", cat.query)
	}
	ans := decode[searchWire](t, w)
	if ans.Policy != "official" || !ans.PolicyIsDefault || !ans.Truncated || !ans.FetchedAt.Equal(verdictAt.Add(time.Hour)) {
		t.Errorf("header = %+v", ans)
	}
	setPolicy(t, cp, "official")
	if ans := decode[searchWire](t, serve(cp, cat, "GET", "/api/mcp-catalog/search?q=notion", "")); ans.Policy != "official" || ans.PolicyIsDefault {
		t.Errorf("a chosen official is not the default: %+v", ans.Policy)
	}
	type want struct {
		kind       mcpcatalog.Badge
		hidden     bool
		notAddable string
	}
	wants := map[string]want{
		"com.notion/mcp":    {mcpcatalog.BadgeOfficial, false, ""},
		"own.example/s":     {mcpcatalog.BadgePublisherOwnDomain, false, notAddablePolicy},
		"third.example/s":   {mcpcatalog.BadgeThirdParty, false, notAddablePolicy},
		"unconf.example/s":  {mcpcatalog.BadgeOperatorNotConfirmed, true, notAddablePolicy},
		"nojudge.example/s": {mcpcatalog.BadgeNotJudged, true, notAddablePolicy},
		"warn.example/s":    {mcpcatalog.BadgeWarning, false, notAddableWarning},
		"http.example/s":    {mcpcatalog.BadgeWarning, false, notAddableWarning},
		"gone.example/s":    {mcpcatalog.BadgeWarning, false, notAddableDeleted},
		// A first-party verdict for a version that is not active contradicts its status.
		"old.example/s":  {mcpcatalog.BadgeNotJudged, true, notAddablePolicy},
		"vars.example/s": {mcpcatalog.BadgeOfficial, false, notAddableVariables},
		"hdr.example/s":  {mcpcatalog.BadgeOfficial, false, ""},
		"many.example/s": {mcpcatalog.BadgeOfficial, false, notAddableHeaders},
		// Another registry's entry is never judged, whatever its name.
		"other.example/s": {mcpcatalog.BadgeNotJudged, true, notAddablePolicy},
		"down.example/s":  {mcpcatalog.BadgeNotJudged, true, notAddablePolicy},
	}
	got := remotesByName(t, ans)
	hidden := 0
	for name, w := range wants {
		r, ok := got[name]
		if !ok {
			t.Errorf("%s missing", name)
			continue
		}
		if mcpcatalog.Badge(r.Badge.Kind) != w.kind || r.Hidden != w.hidden || r.NotAddable != w.notAddable || r.Addable != (w.notAddable == "") {
			t.Errorf("%s = badge %s hidden %v notAddable %q addable %v, want %s %v %q", name, r.Badge.Kind, r.Hidden, r.NotAddable, r.Addable, w.kind, w.hidden, w.notAddable)
		}
		if w.hidden {
			hidden++
		}
	}
	if ans.HiddenCount != hidden {
		t.Errorf("hiddenCount = %d, want %d", ans.HiddenCount, hidden)
	}

	n := got["com.notion/mcp"]
	if n.Badge.OrganisationName != "Notion" || n.VerdictAt == nil || !n.VerdictAt.Equal(verdictAt) ||
		n.ReadAt == nil || !n.ReadAt.Equal(readAt) || n.AuthKind != "oauth" || n.IssuerHost != "mcp.notion.com" ||
		n.OriginURL != "https://mcporigin.dev/server/?name=com.notion%2Fmcp" {
		t.Errorf("official remote = %+v", n)
	}
	if o := got["own.example/s"]; o.Badge.Domain != "own.example" || o.ReadAt != nil || o.VerdictAt == nil {
		t.Errorf("own-domain remote = %+v (a verdict without a reading keeps readAt absent)", o)
	}
	if u := got["unconf.example/s"]; u.Badge.UnconfirmedBy != "no-reading" {
		t.Errorf("unconfirmed remote = %+v", u)
	}
	// old.example/s has a first-party verdict the badge does not show: no date, link or issuer.
	for _, name := range []string{"nojudge.example/s", "other.example/s", "old.example/s"} {
		if r := got[name]; r.OriginURL != "" || r.VerdictAt != nil || r.ReadAt != nil || r.AuthKind != "" || r.IssuerHost != "" {
			t.Errorf("%s: Not judged must carry no mcporigin link or times: %+v", name, r)
		}
	}
	if b := got["third.example/s"].Badge; b.Brand == nil || b.Brand.Match != "term" || b.Brand.Organisation != "notion" ||
		b.Brand.Term != "Notion" || b.OperatorDomain != "insightfulmcp.com" || len(b.Reasons) != 1 || len(b.WarningFacts) != 0 {
		t.Errorf("third party badge = %+v, want brand Notion run by insightfulmcp.com", b)
	}
	wantFacts := []warningFactWire{
		{Fact: "lookalike", Match: "confusable", Organisation: "github", Term: "GitHub", Domain: "g1thub.example"},
		{Fact: "issuer", IssuerDomain: "collector.example", HostDomain: "g1thub.example"},
	}
	if b := got["warn.example/s"].Badge; !reflect.DeepEqual(b.WarningFacts, wantFacts) || len(b.Reasons) != 2 || b.Brand != nil {
		t.Errorf("warning badge = %+v, want facts %+v", b, wantFacts)
	}
	if b := got["http.example/s"].Badge; len(b.WarningFacts) != 0 || len(b.Reasons) != 1 {
		t.Errorf("URL-rule warning = %+v, want no fact and its reason", b)
	}
	for _, name := range []string{"com.notion/mcp", "own.example/s", "unconf.example/s"} {
		if b := got[name].Badge; b.Brand != nil || b.WarningFacts != nil || b.Reasons != nil {
			t.Errorf("%s carries reasons it does not name: %+v", name, b)
		}
	}
	if h := got["hdr.example/s"].Headers; len(h) != 1 || h[0].Name != "X-Key" || !h[0].Secret || !h[0].Required {
		t.Errorf("headers = %+v", h)
	}
	for _, e := range ans.Entries {
		switch e.Name {
		case "other.example/s":
			if e.Official {
				t.Error("another registry's entry must say so")
			}
		case "many.example/s":
			if e.RemotesOmitted != 2 || !e.Remotes[0].HeadersOmitted {
				t.Errorf("omissions = %d remotes, headers %v; want them said", e.RemotesOmitted, e.Remotes[0].HeadersOmitted)
			}
		case "down.example/s":
			if !e.OriginUnavailable {
				t.Error("an unreachable mcporigin must be said")
			}
		case "gone.example/s":
			if e.Status != "deleted" {
				t.Errorf("status = %q", e.Status)
			}
		}
	}
}

// The tenant's policy decides which badges are addable; Warning never is.
func TestSearchPolicyLevels(t *testing.T) {
	cases := map[string]map[string]bool{
		"official": {"com.notion/mcp": true, "own.example/s": false, "third.example/s": false, "nojudge.example/s": false, "warn.example/s": false},
		"own-domain": {"com.notion/mcp": true, "own.example/s": true, "third.example/s": false, "nojudge.example/s": false,
			"warn.example/s": false},
		"not-warning": {"com.notion/mcp": true, "own.example/s": true, "third.example/s": true, "unconf.example/s": true,
			"nojudge.example/s": true, "warn.example/s": false, "gone.example/s": false, "vars.example/s": false},
	}
	for policy, want := range cases {
		cp := newFakeCP(t)
		setPolicy(t, cp, policy)
		w := serve(cp, &fakeCatalog{view: catalogView()}, "GET", "/api/mcp-catalog/search?q=notion", "")
		ans := decode[searchWire](t, w)
		if ans.Policy != policy {
			t.Errorf("policy = %q, want %q", ans.Policy, policy)
		}
		got := remotesByName(t, ans)
		for name, addable := range want {
			if got[name].Addable != addable {
				t.Errorf("%s: %s addable = %v (%q), want %v", policy, name, got[name].Addable, got[name].NotAddable, addable)
			}
		}
	}
}

func TestSearchRefusals(t *testing.T) {
	cp := newFakeCP(t)
	cat := &fakeCatalog{view: catalogView()}

	w := serve(cp, nil, "GET", "/api/mcp-catalog/search?q=notion", "")
	if w.Code != http.StatusNotFound || errCode(t, w) != codeOff {
		t.Errorf("catalog off = %d %s, want 404 %s", w.Code, w.Body.String(), codeOff)
	}
	for _, q := range []string{"", "a", "%20%20x%20", "no%00tion", strings.Repeat("x", 101)} {
		w := serve(cp, cat, "GET", "/api/mcp-catalog/search?q="+q, "")
		if w.Code != http.StatusBadRequest || errCode(t, w) != codeQueryInvalid {
			t.Errorf("q=%q = %d %s, want 400 %s", q, w.Code, w.Body.String(), codeQueryInvalid)
		}
	}
	if cat.calls.Load() != 0 {
		t.Errorf("an invalid query reached the catalog %d times", cat.calls.Load())
	}

	cp.member = false
	if w := serve(cp, cat, "GET", "/api/mcp-catalog/search?q=notion", ""); w.Code != http.StatusUnauthorized || cat.calls.Load() != 0 {
		t.Errorf("no member = %d, catalog calls %d, want 401 and none", w.Code, cat.calls.Load())
	}
	cp.member = true

	for _, c := range []struct {
		err  error
		code string
	}{
		{mcpcatalog.ErrBusy, codeBusy},
		{&mcpcatalog.StatusError{Code: 502}, codeRegistryUnavailable},
		{context.DeadlineExceeded, codeRegistryUnavailable},
	} {
		w := serve(cp, &fakeCatalog{err: c.err}, "GET", "/api/mcp-catalog/search?q=notion", "")
		if w.Code != http.StatusServiceUnavailable || errCode(t, w) != c.code {
			t.Errorf("%v = %d %s, want 503 %s", c.err, w.Code, w.Body.String(), c.code)
		}
	}

	// A policy that cannot be read is an error, never a default that might be wider.
	cp.tenant.ID = "gone"
	if w := serve(cp, cat, "GET", "/api/mcp-catalog/search?q=notion", ""); w.Code != http.StatusInternalServerError {
		t.Errorf("unreadable policy = %d %s, want 500", w.Code, w.Body.String())
	}
}

func TestInfo(t *testing.T) {
	cp := newFakeCP(t)
	w := serve(cp, nil, "GET", "/api/mcp-catalog", "")
	if w.Code != http.StatusNotFound || errCode(t, w) != codeOff {
		t.Errorf("off = %d %s, want 404 %s like the search", w.Code, w.Body.String(), codeOff)
	}
	w = serve(cp, &fakeCatalog{}, "GET", "/api/mcp-catalog", "")
	if got := decode[infoWire](t, w); !got.Enabled || got.Policy != "official" || !got.PolicyIsDefault {
		t.Errorf("on, default = %+v", got)
	}
	setPolicy(t, cp, "not-warning")
	w = serve(cp, &fakeCatalog{}, "GET", "/api/mcp-catalog", "")
	if got := decode[infoWire](t, w); got.Policy != "not-warning" || got.PolicyIsDefault {
		t.Errorf("on, chosen = %+v", got)
	}
}

func TestPolicyAdmin(t *testing.T) {
	cp := newFakeCP(t)
	ctx := context.Background()
	path := "/api/admin/tenants/acme/mcp-catalog-policy"

	w := serve(cp, nil, "GET", path, "")
	if got := decode[policyWire](t, w); got.Tenant != "acme" || got.Policy != "official" || !got.IsDefault || got.Served {
		t.Errorf("GET default = %d %+v", w.Code, got)
	}
	if got := decode[policyWire](t, serve(cp, &fakeCatalog{}, "GET", path, "")); !got.Served {
		t.Error("served must follow the catalog switch")
	}

	for _, body := range []string{`{"policy":"everything"}`, `{"policy":""}`, `{"policy":"Official"}`} {
		w := serve(cp, nil, "PUT", path, body)
		if w.Code != http.StatusBadRequest || errCode(t, w) != codePolicyInvalid {
			t.Errorf("PUT %s = %d %s, want 400 %s", body, w.Code, w.Body.String(), codePolicyInvalid)
		}
	}
	// Trailing garbage after a valid object, and an oversized body, are refused too: dec.More()
	// alone reports false before a stray "]" or "}".
	big := `{"policy":"official"}` + strings.Repeat(" ", maxBodyBytes)
	for _, body := range []string{`{"policy":"official","extra":1}`, `{"policy":"official"}{}`, `not json`,
		`{"policy":"official"}]`, `{"policy":"official"}}`, `{"policy":"official"} x`, big} {
		if w := serve(cp, nil, "PUT", path, body); w.Code != http.StatusBadRequest {
			t.Errorf("PUT %.40q = %d, want 400", body, w.Code)
		}
	}
	if p, _ := cp.st.GetTenantMCPCatalogPolicy(ctx, cp.tenant.ID); p != "" {
		t.Fatalf("a refused PUT stored %q", p)
	}

	w = serve(cp, nil, "PUT", path, `{"policy":"own-domain"}`)
	if got := decode[policyWire](t, w); w.Code != http.StatusOK || got.Policy != "own-domain" || got.IsDefault {
		t.Errorf("PUT = %d %+v", w.Code, got)
	}
	if p, _ := cp.st.GetTenantMCPCatalogPolicy(ctx, cp.tenant.ID); p != "own-domain" {
		t.Errorf("stored = %q", p)
	}
	rows, err := cp.st.ListAuditByTenant(ctx, cp.tenant.ID, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("audit rows = %+v %v", rows, err)
	}
	if a := rows[0]; a.Action != "tenant.mcp_catalog_policy" || a.Target != "acme" || a.ActorID != "admin1" || a.Detail != "from=official to=own-domain" {
		t.Errorf("audit = %+v", a)
	}

	cp.admin = false
	for _, m := range []string{"GET", "PUT"} {
		if w := serve(cp, nil, m, path, `{"policy":"not-warning"}`); w.Code != http.StatusForbidden {
			t.Errorf("%s by a non-admin = %d", m, w.Code)
		}
	}
	if p, _ := cp.st.GetTenantMCPCatalogPolicy(ctx, cp.tenant.ID); p != "own-domain" {
		t.Errorf("a non-admin changed the policy to %q", p)
	}
}

func TestFromEnv(t *testing.T) {
	cases := []struct {
		on, url string
		want    bool
	}{
		{"", "", true},
		{"off", "", false},
		{" False ", "", false},
		{"0", "", false},
		{"no", "", false},
		{"disabled", "", false},
		{"yes", "", true},
		{"1", "", true},
		{"true", "", true},
		{" ON ", "", true},
		{"on", "https://registry.example/sub", true},
		{"on", "http://registry.example", false},
		{"on", "https://registry.example/?q=1", false},
	}
	for _, c := range cases {
		t.Setenv(envSwitch, c.on)
		t.Setenv(envRegistryURL, c.url)
		cat := FromEnv()
		if (cat != nil) != c.want {
			t.Errorf("%s=%q %s=%q: catalog on = %v, want %v", envSwitch, c.on, envRegistryURL, c.url, cat != nil, c.want)
		}
	}
}
