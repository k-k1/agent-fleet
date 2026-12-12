package mcpcatalogsrv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// askTenant gets the tenant's status as its administrator.
func (rg *statusRig) askTenant() *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/admin/tenants/{slug}/mcp-catalog/status", rg.api().tenantStatus)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/tenants/"+rg.cp.tenant.Slug+"/mcp-catalog/status", nil))
	return w
}

func (rg *statusRig) tenantRefs() map[string]refStatusWire {
	rg.t.Helper()
	w := rg.askTenant()
	if w.Code != http.StatusOK {
		rg.t.Fatalf("tenant status = %d %s", w.Code, w.Body.String())
	}
	out := map[string]refStatusWire{}
	for _, r := range decode[statusWire](rg.t, w).Refs {
		out[r.ID] = r
	}
	return out
}

// The administrator sees the daily check of each definition pinned to the catalog, by its id, from
// the tenants' pool and with no claim: untracked until the pool holds its version, then pending,
// then the check itself, a deleted version as a Warning. A plain definition is not listed, and one
// pinned to another registry says so.
func TestTenantStatusAnswersThePinnedDefinitions(t *testing.T) {
	cat := fresh(version("1.0.0", mcpcatalog.StatusActive, official(), notionURL))
	rg := newStatusRig(t, cat)
	rg.cp.admin = true
	ctx := context.Background()
	pin := func(id, registry string) {
		row := store.MCPServerRow{ID: id, TenantID: rg.cp.tenant.ID, Name: id, Transport: "http", URL: notionURL, Enabled: true,
			CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}
		if registry != "" {
			row.Catalog = store.MCPServerCatalog{Registry: registry, Name: notionName, Version: "1.0.0", URL: notionURL, NoOAuth: true}
		}
		if err := rg.cp.st.CreateMCPServer(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	pin("pinned", mcpcatalog.DefaultRegistryURL)
	pin("plain", "")
	pin("elsewhere", "https://registry.other.example")
	refs := rg.tenantRefs()
	if len(refs) != 2 || refs["pinned"].State != refUntracked || refs["elsewhere"].State != refOtherRegistry {
		t.Fatalf("before the pool holds it: %+v", refs)
	}
	if _, _, err := rg.cp.st.TrackTenantMCPCatalogVersions(ctx, mcpcatalog.DefaultRegistryURL, rg.clock.UnixMilli(), 10); err != nil {
		t.Fatal(err)
	}
	if r := rg.tenantRefs()["pinned"]; r.State != refPending || r.Stale {
		t.Fatalf("admitted, not checked: %+v", r)
	}
	rg.check()
	r := rg.tenantRefs()["pinned"]
	// The definition recorded no OAuth, which differs from the issuer mcporigin observed: a Warning.
	if r.State != refChecked || r.Status != "active" || r.Remote == nil || r.Issuer != string(mcpcatalog.IssuerDifferentHost) ||
		r.Badge == nil || r.Badge.Kind != string(mcpcatalog.BadgeWarning) || r.Stale {
		t.Fatalf("checked: %+v", r)
	}
	cat.servers[notionName+"@1.0.0"] = version("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL).Server
	rg.clock = rg.clock.Add(statusCheckEvery + 1)
	rg.check()
	if r := rg.tenantRefs()["pinned"]; r.Status != "deleted" || r.Badge == nil || r.Badge.Kind != string(mcpcatalog.BadgeWarning) {
		t.Fatalf("deleted: %+v", r)
	}
}

// A first check that failed makes the pending row late.
func TestTenantStatusFailedFirstCheckIsStale(t *testing.T) {
	cat := fresh()
	rg := newStatusRig(t, cat)
	rg.cp.admin = true
	ctx := context.Background()
	if err := rg.cp.st.CreateMCPServer(ctx, store.MCPServerRow{ID: "pinned", TenantID: rg.cp.tenant.ID, Name: "pinned", Transport: "http",
		URL: notionURL, Enabled: true, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		Catalog: store.MCPServerCatalog{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0", URL: notionURL, NoOAuth: true}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rg.cp.st.TrackTenantMCPCatalogVersions(ctx, mcpcatalog.DefaultRegistryURL, rg.clock.UnixMilli(), 10); err != nil {
		t.Fatal(err)
	}
	key := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0"}
	if err := rg.cp.st.RecordMCPCatalogCheck(ctx, key, store.MCPCatalogCheck{At: rg.clock.UnixMilli(), NextAt: rg.clock.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if r := rg.tenantRefs()["pinned"]; r.State != refPending || !r.Stale {
		t.Fatalf("after a failed first check: %+v", r)
	}
}

// Only a tenant administrator gets it, and only where the catalog is on.
func TestTenantStatusIsTheAdministrators(t *testing.T) {
	rg := newStatusRig(t, fresh())
	rg.cp.admin = false
	if w := rg.askTenant(); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "refs") {
		t.Errorf("not an admin: %d %s", w.Code, w.Body.String())
	}
	rg.cp.admin = true
	rg.cat = nil
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/admin/tenants/{slug}/mcp-catalog/status", api{cp: rg.cp}.tenantStatus)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/tenants/"+rg.cp.tenant.Slug+"/mcp-catalog/status", nil))
	if w.Code != http.StatusNotFound || errCode(t, w) != "mcp_catalog_off" {
		t.Errorf("catalog off: %d %s", w.Code, w.Body.String())
	}
}
