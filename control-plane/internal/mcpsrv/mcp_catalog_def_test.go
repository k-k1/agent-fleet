package mcpsrv

// A tenant definition made or moved by the MCP catalog distribution (ADR 0150 decisions 5 and 6,
// #6081 phase 4): held to the admin form's rules, stored with its reference, and adopted in place
// only while a registered client stays at its own issuer.

import (
	"context"
	"net/http"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

var catTenant = store.Tenant{ID: "tenant-a", Slug: "a"}

func catDef(name, url string) CatalogDefinition {
	return CatalogDefinition{Name: name, Label: "L", Session: true, Kinds: []string{"codex", "claude"},
		Ref: store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/s", Version: "1.0.0",
			URL: url, Issuer: "https://as.example.com/realm"}}
}

func TestCreateCatalogDefinitionStoresTheReference(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	row, aerr := a.CreateCatalogDefinition(ctx, catTenant, "admin@example.com", catDef("cat", "https://m.example.com/mcp"))
	if aerr != nil {
		t.Fatal(aerr)
	}
	got, _, _ := a.store.GetMCPServer(ctx, "tenant-a", row.ID)
	if got.Catalog != withPinGen(catDef("", "https://m.example.com/mcp").Ref, 1) || got.URL != "https://m.example.com/mcp" || got.Auth != mcpAuthOAuth ||
		got.Kinds != "claude,codex" || got.Targets != "session" || !got.Enabled || got.CreatedBy != "admin@example.com" || got.Revision != 1 {
		t.Fatalf("stored %+v", got)
	}
	d := catDef("plain", "https://n.example.com/mcp")
	d.Ref.Issuer, d.Ref.NoOAuth = "", true
	row, aerr = a.CreateCatalogDefinition(ctx, catTenant, "x", d)
	if aerr != nil || row.Auth != "" {
		t.Fatalf("%v %+v", aerr, row)
	}
}

// The admin form's rules hold: name, this deployment's own endpoint, the name in use.
func TestCreateCatalogDefinitionRefusals(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	cp := a.cp.(testCP)
	cp.publicBase = "https://af.example.com"
	a = NewServerAPI(cp)
	if _, aerr := a.CreateCatalogDefinition(ctx, catTenant, "x", catDef("taken", "https://m.example.com/mcp")); aerr != nil {
		t.Fatal(aerr)
	}
	for name, c := range map[string]struct {
		d    CatalogDefinition
		code string
	}{
		"bad name":     {catDef("bad name", "https://m.example.com/mcp"), codeMCPNameInvalid},
		"reserved":     {catDef("af", "https://m.example.com/mcp"), codeMCPNameReserved},
		"own endpoint": {catDef("own", "https://af.example.com/mcp"), codeMCPURLOwnMCP},
		"name in use":  {catDef("TAKEN", "https://m.example.com/mcp"), codeMCPNameTaken},
	} {
		_, aerr := a.CreateCatalogDefinition(ctx, catTenant, "x", c.d)
		if aerr == nil || aerr.Code != c.code {
			t.Errorf("%s: %+v", name, aerr)
		}
	}
	rows, _ := a.store.ListMCPServers(ctx, "tenant-a")
	for _, r := range rows {
		if r.Name != "taken" {
			t.Errorf("stored %s", r.Name)
		}
	}
}

// adoptRow stores a pinned row with an optional confidential client at clientIssuer.
func adoptRow(t *testing.T, a ServerAPI, ctx context.Context, clientIssuer string) store.MCPServerRow {
	t.Helper()
	row := store.MCPServerRow{ID: "s1", TenantID: "tenant-a", Name: "hosted", Transport: "http", URL: "https://m.example.com/v1",
		Targets: "session", Enabled: true, Auth: mcpAuthOAuth, DailyCallLimit: 7,
		Catalog: store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/s", Version: "1.0.0",
			URL: "https://m.example.com/v1", Issuer: "https://as.example.com/realm"},
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}
	if clientIssuer != "" {
		b := mcpServerBody{Auth: mcpAuthOAuth, OAuthClient: &mcpOAuthClientBody{Issuer: clientIssuer, ClientID: "corp", ClientSecret: "s3cret"}}
		if err := a.resolveOAuthClient(ctx, "tenant-a", b, nil, &row); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.store.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1")
	return got
}

func v2Ref(issuer string, noOAuth bool) store.MCPServerCatalog {
	return store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/s", Version: "2.0.0", RemoteIndex: 1,
		URL: "https://m.example.com/v2", Issuer: issuer, NoOAuth: noOAuth, VerdictAt: "2026-12-01T00:00:00Z"}
}

func TestAdoptCatalogDefinition(t *testing.T) {
	t.Run("public client", func(t *testing.T) {
		a, ctx := newMCPServerAPITest(t, true)
		before := adoptRow(t, a, ctx, "")
		row, aerr := a.AdoptCatalogDefinition(ctx, catTenant, "s1", before.Revision, v2Ref("https://other.example.com", false))
		if aerr != nil {
			t.Fatal(aerr)
		}
		got, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1")
		if got.URL != "https://m.example.com/v2" || got.Catalog != withPinGen(v2Ref("https://other.example.com", false), 2) || got.Revision != before.Revision+1 ||
			row.Revision != got.Revision || got.Name != "hosted" || got.DailyCallLimit != 7 || got.LimitRevision != before.LimitRevision {
			t.Fatalf("adopted %+v", got)
		}
	})
	t.Run("client at the new issuer stays", func(t *testing.T) {
		a, ctx := newMCPServerAPITest(t, true)
		before := adoptRow(t, a, ctx, "https://as.example.com/")
		if _, aerr := a.AdoptCatalogDefinition(ctx, catTenant, "s1", before.Revision, v2Ref("https://as.example.com", false)); aerr != nil {
			t.Fatal(aerr)
		}
		got, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1")
		if got.OAuthClientID != "corp" || got.OAuthSecretEnc == "" || got.OAuthIssuer != "https://as.example.com/" {
			t.Fatalf("the client was not kept: %+v", got)
		}
	})
	t.Run("OAuth ends with the limit in force", func(t *testing.T) {
		a, ctx := newMCPServerAPITest(t, true)
		before := adoptRow(t, a, ctx, "")
		if _, aerr := a.AdoptCatalogDefinition(ctx, catTenant, "s1", before.Revision, v2Ref("", true)); aerr != nil {
			t.Fatal(aerr)
		}
		got, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1")
		if got.Auth != "" || !got.Catalog.NoOAuth || got.LimitRevision != got.Revision {
			t.Fatalf("adopted %+v", got)
		}
	})
	for name, c := range map[string]struct {
		client string
		ref    store.MCPServerCatalog
		rev    int64
		code   string
	}{
		"client at another issuer": {"https://as.example.com/realm", v2Ref("https://as.example.com/realm/", false), 0, codeMCPAdoptClient},
		"client, OAuth ended":      {"https://as.example.com/realm", v2Ref("", true), 0, codeMCPAdoptClient},
		"saved since":              {"", v2Ref("https://as.example.com/realm", false), -1, codeMCPChanged},
		"another entry": {"", func() store.MCPServerCatalog {
			r := v2Ref("https://x.example", false)
			r.Name = "io.example/other"
			return r
		}(), 0, codeMCPAdoptOther},
		"another registry": {"", func() store.MCPServerCatalog {
			r := v2Ref("https://x.example", false)
			r.Registry = "https://r2.example"
			return r
		}(), 0, codeMCPAdoptOther},
	} {
		t.Run(name, func(t *testing.T) {
			a, ctx := newMCPServerAPITest(t, true)
			before := adoptRow(t, a, ctx, c.client)
			_, aerr := a.AdoptCatalogDefinition(ctx, catTenant, "s1", before.Revision+c.rev, c.ref)
			if aerr == nil || aerr.Code != c.code || aerr.Status != http.StatusConflict {
				t.Fatalf("%+v", aerr)
			}
			got, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1")
			if got.Revision != before.Revision || got.Catalog != before.Catalog || got.URL != before.URL {
				t.Fatalf("a refused adoption wrote %+v", got)
			}
		})
	}
	t.Run("headers", func(t *testing.T) {
		for name, set := range map[string]string{"static": `headers_enc='sealed', key_ref='k'`, "each member's": `user_secret=1`} {
			a, ctx := newMCPServerAPITest(t, true)
			before := adoptRow(t, a, ctx, "")
			if _, err := a.store.(*store.SQL).DB().ExecContext(ctx, `UPDATE mcp_server SET auth='', `+set+` WHERE id='s1'`); err != nil {
				t.Fatal(err)
			}
			if _, aerr := a.AdoptCatalogDefinition(ctx, catTenant, "s1", before.Revision, v2Ref("", true)); aerr == nil ||
				aerr.Code != codeMCPAdoptHeaders {
				t.Errorf("%s: %+v", name, aerr)
			}
			if got, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1"); got.URL != before.URL || got.Catalog != before.Catalog {
				t.Errorf("%s: a refused adoption wrote %+v", name, got)
			}
		}
	})
	t.Run("own endpoint and another tenant", func(t *testing.T) {
		a, ctx := newMCPServerAPITest(t, true)
		cp := a.cp.(testCP)
		cp.publicBase = "https://af.example.com"
		a = NewServerAPI(cp)
		before := adoptRow(t, a, ctx, "")
		r := v2Ref("https://x.example", false)
		r.URL = "https://af.example.com/mcp"
		if _, aerr := a.AdoptCatalogDefinition(ctx, catTenant, "s1", before.Revision, r); aerr == nil || aerr.Code != codeMCPURLOwnMCP {
			t.Fatalf("own endpoint: %+v", aerr)
		}
		if _, aerr := a.AdoptCatalogDefinition(ctx, store.Tenant{ID: "tenant-b"}, "s1", before.Revision, v2Ref("https://x.example", false)); aerr == nil ||
			aerr.Status != http.StatusNotFound {
			t.Fatalf("another tenant: %+v", aerr)
		}
	})
}

// A pinned row's generic save may set its client at exactly the pin's issuer, or remove it; any
// other issuer stays refused.
func TestPinnedRowTakesAClientAtThePinOnly(t *testing.T) {
	a, ctx := catalogAdmin(t)
	base := func(c map[string]any) map[string]any {
		m := map[string]any{"name": "hosted", "url": bridgeResource, "auth": mcpAuthOAuth,
			"targets": map[string]any{"session": true}, "enabled": true}
		if c != nil {
			m["oauth_client"] = c
		}
		return m
	}
	adminPut(t, a, base(map[string]any{"issuer": testCatalogRef.Issuer + "/", "client_id": "corp", "client_secret": "s"}), http.StatusConflict)
	adminPut(t, a, base(map[string]any{"issuer": testCatalogRef.Issuer, "client_id": "corp", "client_secret": "s"}), http.StatusOK)
	if row, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1"); row.OAuthIssuer != testCatalogRef.Issuer || row.Catalog != testCatalogRef {
		t.Fatalf("%+v", row)
	}
	adminPut(t, a, base(nil), http.StatusOK)
	if row, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1"); row.OAuthIssuer != "" || row.OAuthClientID != "" || row.Catalog != testCatalogRef {
		t.Fatalf("%+v", row)
	}
}

// withPinGen is c at pin generation gen, as the store reads it back.
func withPinGen(c store.MCPServerCatalog, gen int64) store.MCPServerCatalog {
	c.PinGen = gen
	return c
}
