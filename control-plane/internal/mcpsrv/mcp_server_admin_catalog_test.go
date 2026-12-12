package mcpsrv

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The admin list shows a pinned definition's catalog pin and the issuer a member reported, which
// the Console needs for the row and the confirmation; a plain definition shows neither. A save that
// sends them back, or other values, changes neither: a pin moves only by a distribution, an
// adoption or a confirmation.
func TestAdminListShowsTheCatalogPinAndASaveIgnoresIt(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	tn := store.Tenant{ID: "tenant-a", Slug: "a"}
	cp := a.cp.(testCP)
	cp.admin = &tn
	a = NewServerAPI(cp)
	c := store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/s", Version: "1.0.0", RemoteIndex: 0,
		URL: "https://s.example/mcp", Issuer: "https://as.example", IssuerPending: "https://as.moved.example"}
	for _, row := range []store.MCPServerRow{
		{ID: "pinned", TenantID: tn.ID, Name: "pinned", Transport: "http", URL: c.URL, Enabled: true, Auth: mcpAuthOAuth, Targets: "session",
			Catalog: c, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()},
		{ID: "plain", TenantID: tn.ID, Name: "plain", Transport: "http", URL: "https://plain.example/mcp", Enabled: true, Targets: "session",
			CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()},
	} {
		if err := a.store.CreateMCPServer(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	list := func() map[string]mcpServerBody {
		rec := httptest.NewRecorder()
		a.AdminList(rec, httptest.NewRequest(http.MethodGet, "/api/admin/mcp-servers?tenant=a", nil))
		var out struct {
			Servers []mcpServerBody `json:"servers"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("list: %v %s", err, rec.Body)
		}
		m := map[string]mcpServerBody{}
		for _, s := range out.Servers {
			m[s.ID] = s
		}
		return m
	}
	got := list()
	p := got["pinned"]
	if p.CatalogRef == nil || p.CatalogRef.Name != c.Name || p.CatalogRef.Version != c.Version || p.CatalogRef.Issuer != c.Issuer ||
		p.CatalogRef.URL != c.URL || p.CatalogIssuerPending != c.IssuerPending {
		t.Fatalf("pinned: %+v %+v", p, p.CatalogRef)
	}
	if got["plain"].CatalogRef != nil || got["plain"].CatalogIssuerPending != "" {
		t.Fatalf("plain: %+v", got["plain"])
	}
	// The label changes; the pin and the pending issuer sent with other values do not.
	body := p
	body.TenantSlug, body.Label = tn.Slug, "Renamed"
	body.CatalogRef = &distCatalogRef{Registry: "https://evil.example", Name: "x/y", Version: "9", URL: c.URL, Issuer: "https://evil.example"}
	body.CatalogIssuerPending = "https://evil.example"
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPut, "/api/admin/mcp-servers/pinned", strings.NewReader(string(raw)))
	r.SetPathValue("id", "pinned")
	w := httptest.NewRecorder()
	a.AdminUpsert(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	row, _, _ := a.store.GetMCPServer(ctx, tn.ID, "pinned")
	if row.Label != "Renamed" || row.Catalog.Registry != c.Registry || row.Catalog.Name != c.Name || row.Catalog.Issuer != c.Issuer ||
		row.Catalog.IssuerPending != c.IssuerPending {
		t.Fatalf("after the save: %+v", row)
	}
}
