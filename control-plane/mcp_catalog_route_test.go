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
	"strconv"
	"strings"
	"testing"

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

func (emptyCatalog) Registry() string { return mcpcatalog.DefaultRegistryURL }

// mcpCatalogMux serves the catalog's routes through the real memberAuth, as routes.go does.
func mcpCatalogMux(mgr *manager) *http.ServeMux {
	mux := http.NewServeMux()
	mcpcatalogsrv.Register(mux, cpMCPCatalog{memberAuth{mgr}}, emptyCatalog{})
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

// The catalog add reaches the Agent only signed as the member's own request, covering the exact
// body sent, and only in the member's own running workspace.
func TestMCPCatalogAddCallsTheAgentSigned(t *testing.T) {
	env := newWorkItemEnv(t, "running")
	c := cpMCPCatalog{memberAuth{env.api.mgr}}
	var raw []byte
	var path, auth, mark string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, mark = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get(memberOriginHeader)
		raw, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"catalog_probe_inconclusive"}}`))
	}))
	defer srv.Close()
	body := []byte(`{"def":{"name":"x"},"ref":{"name":"n"}}`)
	w := httptest.NewRecorder()
	status, resp, ok := c.agentCatalogAdd(w, consoleMergeReq(""), mergeRes(env, srv.URL, "running"), body)
	if !ok || status != http.StatusConflict || !strings.Contains(string(resp), "catalog_probe_inconclusive") {
		t.Fatalf("= %v %d %s", ok, status, resp)
	}
	if path != "/mcp-servers/catalog" || auth != "Bearer tok" || string(raw) != string(body) {
		t.Errorf("agent saw %s with %q and %s", path, auth, raw)
	}
	pub := memberOriginKey(env.api.mgr.tokenSignMaster(), memberOriginKeyVersion()).Public().(ed25519.PublicKey)
	cl := decodeMark(t, pub, mark)
	sum := sha256.Sum256(body)
	if cl.Method != "POST" || cl.Path != "/mcp-servers/catalog" || cl.BodySHA256 != hex.EncodeToString(sum[:]) ||
		cl.Membership != env.mid || cl.Workspace != "ws1" || cl.Subject != "user1" {
		t.Errorf("claims = %+v", cl)
	}

	path = ""
	for name, res := range map[string]*resolved{
		"stopped":             mergeRes(env, srv.URL, "stopped"),
		"another's workspace": func() *resolved { r := mergeRes(env, srv.URL, "running"); r.ws.MembershipID = "else"; return r }(),
	} {
		w := httptest.NewRecorder()
		if _, _, ok := c.agentCatalogAdd(w, consoleMergeReq(""), res, body); ok || path != "" {
			t.Errorf("%s: ok %v, agent reached %q", name, ok, path)
		}
		if name == "stopped" && (w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "workspace_not_running")) {
			t.Errorf("stopped = %d %s", w.Code, w.Body.String())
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
	for i := len(rows); i < maxOpenEgressProposals; i++ {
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
	cases := []struct{ body, target, detail string }{
		{`{"id":"mcp-0123456789abcdef","catalogRef":{"issuer":"https://as.example.com/t"}}`, "mcp-0123456789abcdef", "issuer=https://as.example.com/t"},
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
