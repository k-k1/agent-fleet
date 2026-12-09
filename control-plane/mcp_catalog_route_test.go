package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
