package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/egresssrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalogsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// emptyCatalog answers every search with no servers.
type emptyCatalog struct{}

func (emptyCatalog) Search(context.Context, string) (mcpcatalog.SearchView, error) {
	return mcpcatalog.SearchView{}, nil
}

func (emptyCatalog) Version(context.Context, string, string) (mcpcatalog.RegistryServer, error) {
	return mcpcatalog.RegistryServer{}, mcpcatalog.ErrNotFound
}

func (emptyCatalog) Lookup(context.Context, string) (mcpcatalog.OriginInfo, mcpcatalog.OriginEntry, error) {
	return mcpcatalog.OriginInfo{}, mcpcatalog.OriginEntry{}, mcpcatalog.ErrNotFound
}

func (emptyCatalog) Latest(context.Context, string) (mcpcatalog.RegistryServer, error) {
	return mcpcatalog.RegistryServer{}, mcpcatalog.ErrNotFound
}

func (emptyCatalog) Registry() string { return mcpcatalog.DefaultRegistryURL }

// mcpCatalogMux serves the catalog's routes through the real memberAuth, as routes.go does.
func mcpCatalogMux(mgr *manager) *http.ServeMux {
	mux := http.NewServeMux()
	mcpcatalogsrv.Register(mux, cpMCPCatalog{memberAuth{mgr}}, emptyCatalog{}, nil)
	return mux
}

func callMCPCatalog(mux *http.ServeMux, method, path, email, tenant, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-Forwarded-Email", email)
	if tenant != "" {
		r.Header.Set("X-AF-Tenant", tenant)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// The policy routes go through tenantAdminFor: another tenant's admin and a plain member are
// refused, the tenant's own admin and a super_admin are not.
func TestMCPCatalogPolicyRouteAuthorisation(t *testing.T) {
	ctx := context.Background()
	st, mgr, _, _, _ := networkFixture(t) // tenant "sales"; boss@acme.co.jp is its tenant_admin
	ops, _ := st.CreateTenant(ctx, "ops", "Ops")
	opsAdmin, _ := st.UpsertIdentity(ctx, "opsadmin@example.com", "opsadmin-example-com", "")
	opsMember, _ := st.UpsertIdentity(ctx, "opsmember@example.com", "opsmember-example-com", "")
	if _, err := st.EnsureMembership(ctx, opsAdmin.ID, ops.ID, "tenant_admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureMembership(ctx, opsMember.ID, ops.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertIdentity(ctx, "op@example.com", "op-example-com", "super_admin"); err != nil {
		t.Fatal(err)
	}
	mux := mcpCatalogMux(mgr)
	const path = "/api/admin/tenants/ops/mcp-catalog-policy"
	stored := func() string {
		p, err := st.GetTenantMCPCatalogPolicy(ctx, ops.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Positive control: ops' own admin reads and writes.
	if w := callMCPCatalog(mux, "GET", path, "opsadmin@example.com", "", ""); w.Code != http.StatusOK {
		t.Fatalf("own admin GET = %d %s", w.Code, w.Body.String())
	}
	if w := callMCPCatalog(mux, "PUT", path, "opsadmin@example.com", "", `{"policy":"own-domain"}`); w.Code != http.StatusOK || stored() != "own-domain" {
		t.Fatalf("own admin PUT = %d %s, stored %q", w.Code, w.Body.String(), stored())
	}

	for _, who := range []string{"boss@acme.co.jp", "opsmember@example.com"} {
		if w := callMCPCatalog(mux, "GET", path, who, "", ""); w.Code != http.StatusForbidden {
			t.Errorf("%s GET = %d %s, want 403", who, w.Code, w.Body.String())
		}
		if w := callMCPCatalog(mux, "PUT", path, who, "", `{"policy":"not-warning"}`); w.Code != http.StatusForbidden {
			t.Errorf("%s PUT = %d %s, want 403", who, w.Code, w.Body.String())
		}
	}
	if stored() != "own-domain" {
		t.Fatalf("a refused PUT changed the policy to %q", stored())
	}

	if w := callMCPCatalog(mux, "PUT", path, "op@example.com", "", `{"policy":"not-warning"}`); w.Code != http.StatusOK || stored() != "not-warning" {
		t.Errorf("super_admin PUT = %d %s, stored %q", w.Code, w.Body.String(), stored())
	}
	rows, _ := st.ListAuditByTenant(ctx, ops.ID, 10)
	var details []string
	for _, r := range rows {
		if r.Action == "tenant.mcp_catalog_policy" {
			details = append(details, r.Detail)
		}
	}
	if len(details) != 2 {
		t.Errorf("audit rows = %q, want the two accepted PUTs", details)
	}
}

// A member of two tenants gets the policy of the membership the request selects.
func TestMCPCatalogSearchUsesTheSelectedMembership(t *testing.T) {
	ctx := context.Background()
	st, mgr, sales, _, member := networkFixture(t) // yamada@acme.co.jp is a member of "sales"
	ops, _ := st.CreateTenant(ctx, "ops", "Ops")
	if _, err := st.EnsureMembership(ctx, member.ID, ops.ID, "member"); err != nil {
		t.Fatal(err)
	}
	for id, p := range map[string]string{sales.ID: "official", ops.ID: "not-warning"} {
		if _, err := st.PutTenantMCPCatalogPolicy(ctx, id, p, func(string) store.AuditLog {
			return store.AuditLog{ID: store.NewID(), TenantID: id, ActorKind: "user", ActorID: "t",
				Action: "tenant.mcp_catalog_policy", At: store.NowTS()}
		}); err != nil {
			t.Fatal(err)
		}
	}
	mux := mcpCatalogMux(mgr)
	for _, c := range []struct{ tenant, want string }{{"sales", "official"}, {"ops", "not-warning"}} {
		for _, path := range []string{"/api/mcp-catalog/search?q=notion", "/api/mcp-catalog"} {
			w := callMCPCatalog(mux, "GET", path, "yamada@acme.co.jp", c.tenant, "")
			var got struct {
				Policy string `json:"policy"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.Policy != c.want {
				t.Errorf("%s as %s = %d %s, want policy %s", path, c.tenant, w.Code, w.Body.String(), c.want)
			}
		}
	}
	if w := callMCPCatalog(mux, "GET", "/api/mcp-catalog/search?q=notion", "nobody@example.com", "sales", ""); w.Code < 400 {
		t.Errorf("a caller with no membership = %d, want a refusal", w.Code)
	}
}

// catalogRes is the env's member resolved to a workspace at endpoint in state.
func catalogRes(t *testing.T, env *workItemEnv, endpoint, state string) *resolved {
	t.Helper()
	ctx := context.Background()
	id, err := env.st.UpsertIdentity(ctx, "wi@example.com", "wi", "")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := env.st.ListMemberships(ctx, id.ID)
	if err != nil || len(ms) != 1 {
		t.Fatalf("memberships %v %v", ms, err)
	}
	return &resolved{rt: stubRuntime{endpoint: endpoint, token: "tok", state: state},
		ws: store.Workspace{ID: "ws1", MembershipID: ms[0].MembershipID}, ident: id, mv: ms[0]}
}

// The distribution's connection test reaches the Agent's probe route, signed for that path and
// body as the administrator's own request; AdminMembership finds that administrator's membership
// in the tenant and no other.
func TestMCPCatalogProbeCallsTheAgentSigned(t *testing.T) {
	env := newWorkItemEnv(t, "running")
	c := cpMCPCatalog{memberAuth{env.api.mgr}}
	var path, mark string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, mark = r.URL.Path, r.Header.Get(memberOriginHeader)
		_, _ = w.Write([]byte(`{"probe":{},"noOAuth":true}`))
	}))
	defer srv.Close()
	body := []byte(`{"url":"https://m.example/mcp"}`)
	var got mcpcatalogsrv.AgentAnswer
	res := catalogRes(t, env, srv.URL, "running")
	if ok := c.agentCatalogCall(httptest.NewRecorder(), context.Background(), context.Background(), res, true,
		func(context.Context) ([]byte, bool) { return body, true },
		func(_ context.Context, a mcpcatalogsrv.AgentAnswer) { got = a }); !ok {
		t.Fatal("refused")
	}
	pub := memberOriginKey(env.api.mgr.tokenSignMaster(), memberOriginKeyVersion()).Public().(ed25519.PublicKey)
	cl := decodeMark(t, pub, mark)
	sum := sha256.Sum256(body)
	if path != "/mcp-servers/catalog/probe" || cl.Path != "/mcp-servers/catalog/probe" || cl.BodySHA256 != hex.EncodeToString(sum[:]) ||
		cl.Membership != res.mv.MembershipID || got.Status != http.StatusOK || !got.Complete {
		t.Fatalf("agent saw %s, claims %+v, answer %+v", path, cl, got)
	}
	// A membership whose workspace was never opened has none to run the test in, and finding
	// that creates no workspace row.
	if _, found, err := c.AdminMembership(context.Background(), res.ident, res.mv.TenantID); err != nil || found {
		t.Fatalf("no workspace: %v %v", found, err)
	}
	if _, ok, _ := env.st.GetWorkspaceByMembership(context.Background(), res.mv.MembershipID); ok {
		t.Fatal("AdminMembership created a workspace")
	}
	if err := env.st.CreateWorkspace(context.Background(), store.Workspace{ID: store.NewID(), TenantID: res.mv.TenantID,
		MembershipID: res.mv.MembershipID, ContainerName: "af-wi", Network: "n", DataDir: "d", AgentPort: "1", AgentToken: "t",
		State: "running", CreatedAt: store.NowTS()}); err != nil {
		t.Fatal(err)
	}
	mv, found, err := c.AdminMembership(context.Background(), res.ident, res.mv.TenantID)
	if err != nil || !found || mv.MembershipID != res.mv.MembershipID {
		t.Fatalf("own tenant: %+v %v %v", mv, found, err)
	}
	// A member with a workspace is not an administrator for it.
	if res.mv.Role == "tenant_admin" || c.IsTenantAdmin(context.Background(), res.ident, res.mv.TenantID) {
		t.Errorf("IsTenantAdmin holds for role %q", res.mv.Role)
	}
	if k1, k2 := c.DistributeConfirmKey(), c.DistributeConfirmKey(); len(k1) != sha256.Size || string(k1) != string(k2) ||
		string(k1) == string(env.api.mgr.tokenSignMaster()) {
		t.Error("the confirmation key is not a stable key derived apart from the master")
	}
	if _, found, err := c.AdminMembership(context.Background(), res.ident, "another-tenant"); err != nil || found {
		t.Fatalf("another tenant: %v %v", found, err)
	}
}

// The catalog add reaches the Agent only signed as the member's own request, covering the exact
// body sent, and only in the member's own running workspace while the membership stands. The
// body is judged after those checks, and the answer is handed on with a context the client's
// going away does not cancel.
func TestMCPCatalogAddCallsTheAgentSigned(t *testing.T) {
	env := newWorkItemEnv(t, "running")
	c := cpMCPCatalog{memberAuth{env.api.mgr}}
	var raw []byte
	var path, auth, mark string
	var onAgent func()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, mark = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get(memberOriginHeader)
		raw, _ = io.ReadAll(r.Body)
		if onAgent != nil {
			onAgent()
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"catalog_probe_inconclusive"}}`))
	}))
	defer srv.Close()
	body := []byte(`{"def":{"name":"x"},"ref":{"name":"n"}}`)
	judged := 0
	judge := func(context.Context) ([]byte, bool) { judged++; return body, true }
	var got mcpcatalogsrv.AgentAnswer
	var answerCtx context.Context
	answered := func(ctx context.Context, a mcpcatalogsrv.AgentAnswer) { got, answerCtx = a, ctx }

	// The client goes away while the Agent works: its answer is still read and handed on.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	kept := context.WithoutCancel(reqCtx)
	onAgent = cancelReq
	res := catalogRes(t, env, srv.URL, "running")
	if ok := c.agentCatalogCall(httptest.NewRecorder(), reqCtx, kept, res, false, judge, answered); !ok {
		t.Fatal("refused")
	}
	onAgent = nil
	if got.Status != http.StatusConflict || !got.Complete || !strings.Contains(string(got.Body), "catalog_probe_inconclusive") || answerCtx.Err() != nil {
		t.Fatalf("answer %+v, context %v", got, answerCtx.Err())
	}
	if path != "/mcp-servers/catalog" || auth != "Bearer tok" || string(raw) != string(body) || judged != 1 {
		t.Errorf("agent saw %s with %q and %s (judged %d)", path, auth, raw, judged)
	}
	pub := memberOriginKey(env.api.mgr.tokenSignMaster(), memberOriginKeyVersion()).Public().(ed25519.PublicKey)
	cl := decodeMark(t, pub, mark)
	sum := sha256.Sum256(body)
	if cl.Method != "POST" || cl.Path != "/mcp-servers/catalog" || cl.BodySHA256 != hex.EncodeToString(sum[:]) ||
		cl.Membership != res.mv.MembershipID || cl.Workspace != "ws1" || cl.Subject != res.ident.ID {
		t.Errorf("claims = %+v", cl)
	}

	gone := catalogRes(t, env, srv.URL, "running")
	gone.mv.TenantID = "another-tenant"
	path, judged = "", 0
	for name, res := range map[string]*resolved{
		"stopped":                 catalogRes(t, env, srv.URL, "stopped"),
		"another's workspace":     func() *resolved { r := catalogRes(t, env, srv.URL, "running"); r.ws.MembershipID = "else"; return r }(),
		"membership not the same": gone,
	} {
		w := httptest.NewRecorder()
		if ok := c.agentCatalogCall(w, context.Background(), context.Background(), res, false, judge, answered); ok || path != "" || judged != 0 {
			t.Errorf("%s: ok %v, agent reached %q, judged %d", name, ok, path, judged)
		}
		want := map[string]string{"stopped": "workspace_not_running", "another's workspace": "forbidden",
			"membership not the same": "membership_removed"}[name]
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s = %d %s", name, w.Code, w.Body.String())
		}
	}

	// An answer above the bound is handed on cut and marked incomplete.
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", mcpcatalogsrv.AddAnswerMax+10)))
	}))
	defer big.Close()
	c.agentCatalogCall(httptest.NewRecorder(), context.Background(), context.Background(), catalogRes(t, env, big.URL, "running"), false, judge, answered)
	if got.Status != http.StatusOK || got.Complete || len(got.Body) != mcpcatalogsrv.AddAnswerMax {
		t.Errorf("oversized answer: %d complete %v len %d", got.Status, got.Complete, len(got.Body))
	}
}

// The catalog asks only for the exact hosts its server dials: never a domain suffix, a wildcard
// or a TCP passthrough.
func TestMCPCatalogEgressHostsOnly(t *testing.T) {
	for host, want := range map[string]string{
		"MCP.Example.com":           "mcp.example.com",
		"mcp.example.com.":          "mcp.example.com",
		"127.0.0.1":                 "127.0.0.1",
		".example.com":              "",
		"*.example.com":             "",
		"tcp:db.example.com:5432":   "",
		"mcp.example.com:443":       "",
		"https://mcp.example.com/x": "",
		"":                          "",
	} {
		got, ok := catalogEgressHost(host)
		if ok != (want != "") || got != want {
			t.Errorf("%q = %q %v, want %q", host, got, ok, want)
		}
	}
}

// The catalog add files the same proposed rows as the egress note does: never an active one,
// once per entry, and a full queue is reported rather than failing the add.
func TestMCPCatalogProposeEgress(t *testing.T) {
	ctx := context.Background()
	env := newWorkItemEnv(t, "running")
	c := cpMCPCatalog{memberAuth{env.api.mgr}}
	ident, mv := store.Identity{ID: "u", Email: "m@example.com"}, store.MembershipView{TenantID: "t"}
	p, err := c.ProposeEgress(ctx, ident, mv, "MCP.Example.com", "MCP catalog: x")
	if err != nil || p.State != "proposed" || p.Host != "mcp.example.com" || p.ID == "" {
		t.Fatalf("first = %+v %v", p, err)
	}
	again, _ := c.ProposeEgress(ctx, ident, mv, "mcp.example.com", "MCP catalog: x")
	if again.State != "proposed" || again.ID != p.ID {
		t.Errorf("again = %+v, want the same request", again)
	}
	rows, _ := env.st.ListAllowlist(ctx, "", 100)
	if len(rows) != 1 || rows[0].State != "proposed" || rows[0].AddedBy != "m@example.com" {
		t.Errorf("rows = %+v", rows)
	}
	if bad, _ := c.ProposeEgress(ctx, ident, mv, "not a host", "x"); bad.State != "invalid" {
		t.Errorf("invalid host = %+v", bad)
	}
	for i := len(rows); i < egresssrv.MaxOpenProposals; i++ {
		if err := env.st.AddAllowlist(ctx, store.AllowlistEntry{ID: store.NewID(), Entry: "h" + strconv.Itoa(i) + ".example.com",
			State: "proposed", AddedAt: store.NowTS()}); err != nil {
			t.Fatal(err)
		}
	}
	if full, err := c.ProposeEgress(ctx, ident, mv, "new.example.com", "x"); err != nil || full.State != "capped" {
		t.Errorf("full queue = %+v %v", full, err)
	}
}

// The issuer confirmation is audited from the Agent's answer: the definition and the issuer it
// recorded, and nothing out of shape.
func TestCatalogIssuerConfirmedAudit(t *testing.T) {
	sum := sha256.Sum256([]byte("https://AS.example.com/tenant/0f3a9c2e"))
	cases := []struct{ body, target, detail string }{
		{`{"id":"mcp-0123456789abcdef","catalogRef":{"issuer":"https://AS.example.com/tenant/0f3a9c2e"}}`, "mcp-0123456789abcdef",
			"issuer=as.example.com issuerSHA256=" + hex.EncodeToString(sum[:])},
		{`{"id":"../etc","catalogRef":{"issuer":"https://as.example.com x"}}`, "", "issuer=unknown"},
		{`{"id":"mcp-0123456789abcdef","catalogRef":{"issuer":"http://as.example.com"}}`, "mcp-0123456789abcdef", "issuer=unknown"},
		{`not json`, "", "unknown"},
	}
	for _, c := range cases {
		if target, detail := catalogIssuerConfirmed([]byte(c.body)); target != c.target || detail != c.detail {
			t.Errorf("%s = %q %q, want %q %q", c.body, target, detail, c.target, c.detail)
		}
	}
}

// The add applies the tenant's sign-in method and network rules again before it signs: the add
// resolved the member before its Registry read, and an admin may have tightened them since.
func TestMCPCatalogAddAppliesTheTenantRules(t *testing.T) {
	f := newAccessFixture(t)
	c := cpMCPCatalog{memberAuth{f.mgr}}
	reached := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		w.WriteHeader(http.StatusConflict)
	}))
	defer srv.Close()
	ms, err := f.st.ListMemberships(context.Background(), f.member.ID)
	if err != nil || len(ms) != 1 {
		t.Fatalf("memberships %v %v", ms, err)
	}
	res := &resolved{rt: stubRuntime{endpoint: srv.URL, token: "tok", state: "running"},
		ws: store.Workspace{ID: "ws1", MembershipID: ms[0].MembershipID}, ident: f.member, mv: ms[0]}
	judge := func(context.Context) ([]byte, bool) { return []byte(`{}`), true }
	add := func(provider, ip string) (string, string) {
		r := f.req(http.MethodPost, "/api/mcp-catalog/add", "", "member@example.com", "", provider, ip)
		w := httptest.NewRecorder()
		c.agentCatalogCall(w, r.Context(), context.Background(), res, false, judge, func(context.Context, mcpcatalogsrv.AgentAnswer) {})
		return accessErrCode(w), w.Body.String()
	}
	if code, body := add("entra", inOffice); code != "" || reached != 1 {
		t.Fatalf("allowed member: %q %s, reached %d", code, body, reached)
	}
	if code, _ := add("entra", elsewhere); code != "ip_not_allowed" || reached != 1 {
		t.Errorf("outside the network: %q, reached %d", code, reached)
	}
	if code, _ := add("google", inOffice); code != "provider_required" || reached != 1 {
		t.Errorf("another sign-in method: %q, reached %d", code, reached)
	}

	// A workspace that cannot be reached is answered without its internal address.
	srv.Close()
	if code, body := add("entra", inOffice); code != "agent_unreachable" || strings.Contains(body, "127.0.0.1") {
		t.Errorf("unreachable = %q %s", code, body)
	}
}

// The status reads the member's definitions from their own Agent's list, in the shape the Agent
// answers (every definition, masked, with fields the status does not read), keeping the user
// definitions with a catalog reference whole. Only in the member's own running workspace; an
// answer that cannot be read whole is refused, never read in part.
func TestMCPCatalogRefsComeFromTheMembersAgent(t *testing.T) {
	env := newWorkItemEnv(t, "running")
	c := cpMCPCatalog{memberAuth{env.api.mgr}}
	long := strings.Repeat("p", 2000)
	list := `{"servers":[
		{"id":"mcp-a","name":"a","origin":"user","transport":"http","url":"https://mcp.a.example/mcp","editable":true,"ready":true,
		 "catalogRef":{"registry":"https://registry.modelcontextprotocol.io","name":"a.example/s","version":"1.0.0","remoteIndex":2,
		  "url":"https://mcp.a.example/` + long + `","issuer":"https://auth.a.example/t/1","verdictAt":"2026-12-08T10:37:36Z","addedAt":1765000000}},
		{"id":"mcp-b","name":"b","origin":"user","catalogRef":{"registry":"r","name":"b.example/s","version":"2","remoteIndex":0,"url":"u","noOAuth":true,"addedAt":1}},
		{"id":"mcp-lost","origin":"user","catalogRef":{"registry":"r","name":"l.example/s","version":"1","url":"u","lost":true}},
		{"id":"mcp-t","origin":"tenant","catalogRef":{"registry":"r","name":"t.example/s","version":"1","url":"u"}},
		{"id":"mcp-plain","origin":"user","url":"https://plain.example/mcp"},
		{"id":"af","origin":"builtin","clashes":["claude"]}],
		"tenantFetchedAt":"2026-12-10T00:00:00Z","shadowed":[],"watchSources":[]}`
	answer, status := list, http.StatusOK
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.Method+" "+r.URL.Path, r.Header.Get("Authorization")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	read := func(res *resolved) ([]mcpcatalogsrv.CatalogRef, int, string) {
		w := httptest.NewRecorder()
		refs, ok := c.agentCatalogRefs(w, context.Background(), res)
		if ok != (w.Code == http.StatusOK) {
			t.Fatalf("ok %v with %d", ok, w.Code)
		}
		return refs, w.Code, accessErrCode(w)
	}
	refs, code, _ := read(catalogRes(t, env, srv.URL, "running"))
	want := []mcpcatalogsrv.CatalogRef{
		{ID: "mcp-a", Registry: "https://registry.modelcontextprotocol.io", Name: "a.example/s", Version: "1.0.0", RemoteIndex: 2,
			URL: "https://mcp.a.example/" + long, Issuer: "https://auth.a.example/t/1"},
		{ID: "mcp-b", Registry: "r", Name: "b.example/s", Version: "2", URL: "u", NoOAuth: true},
	}
	if code != http.StatusOK || !reflect.DeepEqual(refs, want) || path != "GET /mcp-servers" || auth != "Bearer tok" {
		t.Fatalf("refs %+v (%d) via %s %q", refs, code, path, auth)
	}

	res := catalogRes(t, env, srv.URL, "running")
	res.ws.MembershipID = "someone-else"
	if _, code, kind := read(res); code != http.StatusForbidden || kind != "forbidden" {
		t.Errorf("another's workspace: %d %s", code, kind)
	}
	if _, code, kind := read(catalogRes(t, env, srv.URL, "stopped")); code != http.StatusConflict || kind != "workspace_not_running" {
		t.Errorf("stopped: %d %s", code, kind)
	}
	for name, a := range map[string]struct {
		status int
		body   string
	}{
		"an error answer": {http.StatusInternalServerError, `{"error":{"code":"store_failed"}}`},
		"not JSON":        {http.StatusOK, `{"servers":[`},
		// Whole JSON within the bound, the rest blank: cut at the bound it still parses.
		"over the bound": {http.StatusOK, `{"servers":[]}` + strings.Repeat(" ", mcpcatalogsrv.RefsAnswerMax)},
	} {
		status, answer = a.status, a.body
		if _, code, kind := read(catalogRes(t, env, srv.URL, "running")); code != http.StatusBadGateway || kind != "agent_unreachable" {
			t.Errorf("%s: %d %s", name, code, kind)
		}
	}
	srv.Close()
	w := httptest.NewRecorder()
	if _, ok := c.agentCatalogRefs(w, context.Background(), catalogRes(t, env, srv.URL, "running")); ok ||
		w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "127.0.0.1") {
		t.Errorf("unreachable: %d %s", w.Code, w.Body.String())
	}
}

// shortlistCatalog is emptyCatalog that also reads a shortlist (always unavailable), so the
// featured list is on.
type shortlistCatalog struct{ emptyCatalog }

func (shortlistCatalog) Shortlist(context.Context) (mcpcatalog.Shortlist, error) {
	return mcpcatalog.Shortlist{}, mcpcatalog.ErrShortlistUnavailable
}

// The featured list's admin routes go through tenantAdminFor and its member route through the
// selected membership: another tenant's admin and a plain member are refused the admin routes,
// and a member sees only the list of the tenant the request selects.
func TestMCPCatalogFeaturedRouteAuthorisation(t *testing.T) {
	ctx := context.Background()
	st, mgr, _, _, member := networkFixture(t) // tenant "sales"; boss@acme.co.jp is its tenant_admin
	ops, _ := st.CreateTenant(ctx, "ops", "Ops")
	opsAdmin, _ := st.UpsertIdentity(ctx, "opsadmin@example.com", "opsadmin-example-com", "")
	if _, err := st.EnsureMembership(ctx, opsAdmin.ID, ops.ID, "tenant_admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureMembership(ctx, member.ID, ops.ID, "member"); err != nil {
		t.Fatal(err)
	}
	// A copy of a publication, as a fetch stores it.
	gen := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	l := mcpcatalog.FeaturedList{GeneratedAt: gen, SpecVersion: "0.24-draft", ProminenceList: "L1",
		Remotes: []mcpcatalog.FeaturedRemote{{Name: "com.notion/mcp", Version: "1.0.0", URL: "https://mcp.notion.com/mcp",
			Tier: mcpcatalog.TierFirstParty, RelativeTo: &mcpcatalog.RelativeTo{Organisation: "notion", Name: "Notion"}}}}
	body, _ := json.Marshal(l)
	digest, err := l.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordMCPShortlistFetch(ctx, string(body), digest, gen.UnixMilli(), gen.UnixMilli(), true); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mcpcatalogsrv.RegisterFeatured(mux, cpMCPCatalog{memberAuth{mgr}}, mcpcatalogsrv.NewFeatured(st, shortlistCatalog{}), true)
	const path = "/api/admin/tenants/ops/mcp-catalog-featured"
	apply := `{"publication":"` + digest + `","base":""}`
	held := func(id string) bool {
		h, _, err := st.GetTenantMCPFeatured(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return h.Held()
	}
	for _, who := range []string{"boss@acme.co.jp", "yamada@acme.co.jp"} {
		for _, c := range []struct{ method, path, body string }{
			{"GET", path, ""}, {"POST", path + "/apply", apply}, {"PUT", path + "/auto", `{"auto":false}`}, {"POST", path + "/fetch", ""},
		} {
			if w := callMCPCatalog(mux, c.method, c.path, who, "", c.body); w.Code != http.StatusForbidden {
				t.Errorf("%s %s %s = %d %s, want 403", who, c.method, c.path, w.Code, w.Body.String())
			}
		}
	}
	if held(ops.ID) {
		t.Fatal("a refused apply applied")
	}
	// Positive control: ops' own admin applies.
	if w := callMCPCatalog(mux, "POST", path+"/apply", "opsadmin@example.com", "", apply); w.Code != http.StatusOK || !held(ops.ID) {
		t.Fatalf("own admin apply = %d %s", w.Code, w.Body.String())
	}
	// The member of both tenants sees ops' list only when the request selects ops.
	for _, c := range []struct {
		tenant string
		held   bool
	}{{"ops", true}, {"sales", false}} {
		w := callMCPCatalog(mux, "GET", "/api/mcp-catalog/featured", "yamada@acme.co.jp", c.tenant, "")
		var got struct {
			Held bool `json:"held"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Held != c.held {
			t.Errorf("member in %s = %d %s, want held %v", c.tenant, w.Code, w.Body.String(), c.held)
		}
	}
	if held(mustTenant(t, st, "sales")) {
		t.Fatal("another tenant holds the list")
	}
}

func mustTenant(t *testing.T, st store.Store, slug string) string {
	t.Helper()
	tn, ok, err := st.GetTenantBySlug(context.Background(), slug)
	if err != nil || !ok {
		t.Fatalf("tenant %s: %v %v", slug, ok, err)
	}
	return tn.ID
}

// TestMCPCatalogFeaturedSwitchInBuildMux: the real route table tells the two switches apart. With
// the catalog on and no featured service (AF_MCP_CATALOG_FEATURED=off), the member's featured list
// and the take-in answer mcp_catalog_featured_off while the catalog's own info route still
// answers; with the catalog off too, they answer mcp_catalog_off.
func TestMCPCatalogFeaturedSwitchInBuildMux(t *testing.T) {
	_, mgr, _, _, _ := networkFixture(t) // boss@acme.co.jp is the tenant_admin of "sales"
	for _, c := range []struct {
		cat  mcpcatalogsrv.Catalog
		code string
	}{{shortlistCatalog{}, "mcp_catalog_featured_off"}, {nil, "mcp_catalog_off"}} {
		mux := buildMux(config{consoleDir: t.TempDir(), mgr: mgr, egressDedup: &egresssrv.AuditDedup{}, mcpCatalog: c.cat})
		for _, r := range []struct{ method, path string }{
			{"GET", "/api/mcp-catalog/featured"},
			{"POST", "/api/admin/tenants/sales/mcp-catalog-featured/fetch"},
		} {
			w := callMCPCatalog(mux, r.method, r.path, "boss@acme.co.jp", "", "")
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"`+c.code+`"`) {
				t.Errorf("catalog %v: %s %s = %d %s, want %s", c.cat != nil, r.method, r.path, w.Code, w.Body.String(), c.code)
			}
		}
		if c.cat != nil {
			if w := callMCPCatalog(mux, "GET", "/api/mcp-catalog", "boss@acme.co.jp", "", ""); w.Code != http.StatusOK {
				t.Errorf("catalog info with the featured list off = %d %s", w.Code, w.Body.String())
			}
		}
	}
}
