package mcpsrv

// A tenant definition's MCP catalog reference (ADR 0150 decision 6, #6081): written only by the
// catalog distribution, never by a generic save, which may not move the URL, the auth or the
// issuer it describes either, and distributed as the Agent's catalogRef.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

var testCatalogRef = store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/hosted",
	Version: "1.2.0", RemoteIndex: 1, URL: bridgeResource, Issuer: "https://as.example.com/realm",
	VerdictAt: "2026-12-01T00:00:00Z", PinGen: 1}

// catalogAdmin is a ServerAPI whose admin is tenant-a's, with row s1 pinned by the catalog.
func catalogAdmin(t *testing.T) (ServerAPI, context.Context) {
	t.Helper()
	a, ctx := newMCPServerAPITest(t, true)
	tn := store.Tenant{ID: "tenant-a", Slug: "a"}
	cp := a.cp.(testCP)
	cp.admin = &tn
	a = NewServerAPI(cp)
	row := store.MCPServerRow{
		ID: "s1", TenantID: "tenant-a", Name: "hosted", Label: "Hosted", Transport: "http", URL: bridgeResource,
		Targets: "session", Enabled: true, Auth: mcpAuthOAuth, OAuthIssuer: "https://as.example.com/realm", OAuthClientID: "corp",
		Catalog: testCatalogRef, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}
	if err := a.store.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	return a, ctx
}

func adminPut(t *testing.T, a ServerAPI, body map[string]any, want int) {
	t.Helper()
	body["tenant_slug"] = "a"
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPut, "/api/admin/mcp-servers/s1", strings.NewReader(string(raw)))
	r.SetPathValue("id", "s1")
	w := httptest.NewRecorder()
	a.AdminUpsert(w, r)
	if w.Code != want || (want == http.StatusConflict && !strings.Contains(w.Body.String(), codeMCPCatalogPinned)) {
		t.Fatalf("PUT: %d %s, want %d", w.Code, w.Body, want)
	}
}

func catalogOf(t *testing.T, a ServerAPI, ctx context.Context) store.MCPServerCatalog {
	t.Helper()
	row, ok, err := a.store.GetMCPServer(ctx, "tenant-a", "s1")
	if err != nil || !ok {
		t.Fatalf("get: %v %v", ok, err)
	}
	return row.Catalog
}

func TestCatalogRefRoundTripsAndIsDistributed(t *testing.T) {
	a, ctx := catalogAdmin(t)
	if got := catalogOf(t, a, ctx); got != testCatalogRef {
		t.Fatalf("stored %+v", got)
	}
	rec := httptest.NewRecorder()
	a.Distribute(rec, httptest.NewRequest(http.MethodGet, "/internal/mcp-servers", nil), store.MembershipView{TenantID: "tenant-a"})
	want := `"catalogRef":{"registry":"https://registry.example","name":"io.example/hosted","version":"1.2.0","remoteIndex":1,` +
		`"url":"https://m.example.com/mcp","issuer":"https://as.example.com/realm","verdictAt":"2026-12-01T00:00:00Z","pinGen":1}`
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("distribution: %s", rec.Body)
	}
}

// A definition without a reference distributes none: the Agent reads an absent catalogRef as
// "not pinned", and an empty object would pin it to nothing.
func TestDefinitionWithoutARefDistributesNone(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	catalogBridgeRow(t, a, ctx, "https://as.example.com", "")
	rec := httptest.NewRecorder()
	a.Distribute(rec, httptest.NewRequest(http.MethodGet, "/internal/mcp-servers", nil), store.MembershipView{TenantID: "tenant-a"})
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "catalogRef") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestGenericSaveKeepsTheRefAndNeverMovesOrWritesIt(t *testing.T) {
	base := func() map[string]any {
		return map[string]any{"name": "hosted", "url": bridgeResource, "auth": mcpAuthOAuth,
			"oauth_client": map[string]any{"issuer": "https://as.example.com/realm", "client_id": "corp"},
			"targets":      map[string]any{"session": true}, "enabled": true}
	}
	t.Run("label edit keeps it", func(t *testing.T) {
		a, ctx := catalogAdmin(t)
		b := base()
		b["label"] = "Renamed"
		adminPut(t, a, b, 200)
		if got := catalogOf(t, a, ctx); got != testCatalogRef {
			t.Fatalf("a save that kept the URL and sign-in dropped the reference: %+v", got)
		}
	})
	t.Run("a reference in the body is ignored", func(t *testing.T) {
		a, ctx := catalogAdmin(t)
		b := base()
		b["catalogRef"] = map[string]any{"registry": "https://evil.example", "issuer": "https://evil.example"}
		b["catalog"] = b["catalogRef"]
		b["catalog_ref"] = b["catalogRef"]
		adminPut(t, a, b, 200)
		if got := catalogOf(t, a, ctx); got != testCatalogRef {
			t.Fatalf("a generic save wrote the reference: %+v", got)
		}
	})
	t.Run("URL change is refused", func(t *testing.T) {
		a, ctx := catalogAdmin(t)
		b := base()
		b["url"] = "https://other.example.com/mcp"
		adminPut(t, a, b, http.StatusConflict)
		if got := catalogOf(t, a, ctx); got != testCatalogRef {
			t.Fatalf("a refused URL change touched the reference: %+v", got)
		}
	})
	t.Run("issuer change is refused", func(t *testing.T) {
		a, ctx := catalogAdmin(t)
		b := base()
		b["oauth_client"] = map[string]any{"issuer": "https://as.example.com/realm/", "client_id": "corp"}
		adminPut(t, a, b, http.StatusConflict)
		if got := catalogOf(t, a, ctx); got != testCatalogRef {
			t.Fatalf("a refused issuer change touched the reference: %+v", got)
		}
	})
	t.Run("auth change is refused", func(t *testing.T) {
		a, ctx := catalogAdmin(t)
		b := base()
		delete(b, "auth")
		delete(b, "oauth_client")
		adminPut(t, a, b, http.StatusConflict)
		if got := catalogOf(t, a, ctx); got != testCatalogRef {
			t.Fatalf("a refused auth change touched the reference: %+v", got)
		}
	})
}

// A generic create cannot set a reference either: the body has nowhere to carry one.
func TestGenericCreateWritesNoRef(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	tn := store.Tenant{ID: "tenant-a", Slug: "a"}
	cp := a.cp.(testCP)
	cp.admin = &tn
	a = NewServerAPI(cp)
	raw, _ := json.Marshal(map[string]any{"tenant_slug": "a", "name": "hosted", "url": bridgeResource,
		"targets": map[string]any{"session": true}, "enabled": true,
		"catalogRef":  map[string]any{"registry": "https://evil.example", "issuer": "https://evil.example"},
		"catalog_ref": map[string]any{"registry": "https://evil.example", "issuer": "https://evil.example"}})
	w := httptest.NewRecorder()
	a.AdminUpsert(w, httptest.NewRequest(http.MethodPost, "/api/admin/mcp-servers", strings.NewReader(string(raw))))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rows, err := a.store.ListMCPServers(ctx, "tenant-a")
	if err != nil || len(rows) != 1 || rows[0].Catalog != (store.MCPServerCatalog{}) {
		t.Fatalf("%v %+v", err, rows)
	}
}
