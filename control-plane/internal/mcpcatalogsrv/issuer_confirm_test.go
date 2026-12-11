package mcpcatalogsrv

// The tenant issuer confirmation (ADR 0150 decision 5, #6081 phase 4). Pinned here: only the
// pending issuer of a definition pinned to OAuth at its own URL can be confirmed, only when the
// administrator's own fresh test selects exactly it, only with the token answered for that
// definition, revision and pair of issuers, and in one write that ends the pending change.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	issuerPath    = "/api/admin/tenants/acme/mcp-servers/def-1/catalog-issuer"
	oldIssuer     = "https://auth.example.com/old"
	pendingIssuer = "https://auth.example.com/p"
)

func issuerBody(issuer, confirm string) string {
	b, _ := json.Marshal(issuerConfirmRequest{Issuer: issuer, Confirm: confirm})
	return string(b)
}

func issuerAudit(t *testing.T, cp *fakeCP) []string {
	t.Helper()
	logs, err := cp.st.ListAuditByTenant(context.Background(), cp.tenant.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range logs {
		if l.Action == "mcp.catalog.issuer_confirm" {
			out = append(out, l.Detail)
		}
	}
	return out
}

// issuerToken asks for the confirmation and answers its token, checking what the 409 shows.
func issuerToken(t *testing.T, cp *fakeCP, cat Catalog) string {
	t.Helper()
	w := serve(cp, cat, http.MethodPost, issuerPath, issuerBody(pendingIssuer, ""))
	got := decode[confirmAnswer](t, w)
	reason := "issuer-moved:" + reasonIssuer(oldIssuer, false) + ">" + reasonIssuer(pendingIssuer, false)
	if w.Code != http.StatusConflict || got.Error.Code != codeConfirm || got.Confirm.Reason != reason || got.Confirm.Token == "" ||
		got.Issuer != pendingIssuer || got.Target.Issuer != pendingIssuer || got.Target.URL != "https://e.example/v1" ||
		got.Pinned == nil || got.Pinned.Issuer != oldIssuer {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return got.Confirm.Token
}

func TestIssuerConfirmMovesThePinAndEndsThePending(t *testing.T) {
	cp := newFakeCP(t)
	before := adoptFixture(t, cp)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
	cat := fresh()
	token := issuerToken(t, cp, cat)
	if r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); r.Revision != before.Revision || r.Catalog != before.Catalog {
		t.Fatalf("written before the confirmation: %+v", r)
	}
	w := serve(cp, cat, http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
	want := before.Catalog
	want.Issuer, want.IssuerPending = pendingIssuer, ""
	if r.Catalog != want || r.Revision != before.Revision+1 || r.URL != before.URL || r.Auth != "oauth" || r.Name != before.Name {
		t.Fatalf("stored %+v", r)
	}
	if out := decode[issuerConfirmWire](t, w); out.Server.Revision != r.Revision || out.Server.CatalogRef.Issuer != pendingIssuer {
		t.Errorf("answer %s", w.Body)
	}
	var sent agentProbeRequest
	if len(cp.probeBodies) != 2 || json.Unmarshal(cp.probeBodies[1], &sent) != nil || sent != (agentProbeRequest{URL: "https://e.example/v1"}) {
		t.Errorf("probe bodies %s", cp.probeBodies)
	}
	if cp.probedFor[0] != "m-admin1" {
		t.Errorf("probed in %v", cp.probedFor)
	}
	a := issuerAudit(t, cp)
	if len(a) != 1 || !strings.Contains(a[0], "id=def-1") || !strings.Contains(a[0], "from "+mcpcatalog.AuditIssuer(oldIssuer)) ||
		!strings.Contains(a[0], "to "+mcpcatalog.AuditIssuer(pendingIssuer)) || strings.Contains(a[0], "/p") {
		t.Fatalf("audit %v", a)
	}
	// Confirmed once: the same request again finds nothing pending.
	w = serve(cp, cat, http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
	if w.Code != http.StatusConflict || errCode(t, w) != codeIssuerNotPending {
		t.Fatalf("again: %d %s", w.Code, w.Body)
	}
}

// A test that selects another issuer, or no OAuth, says the report is stale and changes nothing,
// with or without a token.
func TestIssuerConfirmRefusesAStaleReport(t *testing.T) {
	for name, answer := range map[string]string{
		"another issuer":         probeAnswer("https://auth.example.com/q", nil),
		"the same, with a slash": probeAnswer(pendingIssuer+"/", nil),
		"the old one":            probeAnswer(oldIssuer, nil),
		"no OAuth":               probeAnswer("", nil),
	} {
		t.Run(name, func(t *testing.T) {
			cp := newFakeCP(t)
			before := adoptFixture(t, cp)
			cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
			token := issuerToken(t, cp, fresh())
			cp.probe = agentAnswers(http.StatusOK, answer)
			w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
			if w.Code != http.StatusConflict || errCode(t, w) != codeIssuerStale {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); r.Catalog != before.Catalog || r.Revision != before.Revision {
				t.Fatalf("written: %+v", r)
			}
			if len(issuerAudit(t, cp)) != 0 {
				t.Fatal("audited")
			}
		})
	}
}

// Each refusal before the test: nothing probed, nothing written.
func TestIssuerConfirmRefusalsBeforeTheProbe(t *testing.T) {
	sql := func(stmt string) func(*testing.T, *fakeCP) {
		return func(t *testing.T, cp *fakeCP) {
			if _, err := cp.st.DB().Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name   string
		path   string
		issuer string
		setup  func(*testing.T, *fakeCP)
		status int
		code   string
	}{
		{"not an admin", issuerPath, pendingIssuer, func(_ *testing.T, cp *fakeCP) { cp.admin = false }, http.StatusForbidden, "forbidden"},
		{"no issuer", issuerPath, "", nil, http.StatusBadRequest, "bad_request"},
		{"unknown id", strings.Replace(issuerPath, "def-1", "nope", 1), pendingIssuer, nil, http.StatusNotFound, "mcp_not_found"},
		{"another issuer than the pending one", issuerPath, "https://auth.example.com/q", nil, http.StatusConflict, codeIssuerNotPending},
		{"nothing pending", issuerPath, pendingIssuer, sql(`UPDATE mcp_server SET catalog_issuer_pending=''`), http.StatusConflict, codeIssuerNotPending},
		{"a plain definition", issuerPath, pendingIssuer, sql(`UPDATE mcp_server SET catalog_registry=''`), http.StatusConflict, codeNotPinnedOAuth},
		{"pinned to no OAuth", issuerPath, pendingIssuer, sql(`UPDATE mcp_server SET catalog_no_oauth=1, catalog_issuer='', auth=''`),
			http.StatusConflict, codeNotPinnedOAuth},
		{"a stale reference", issuerPath, pendingIssuer, sql(`UPDATE mcp_server SET url='https://e.example/moved'`), http.StatusConflict, codeNotPinnedOAuth},
		{"a client at the old issuer", issuerPath, pendingIssuer,
			sql(`UPDATE mcp_server SET oauth_client_id='corp', oauth_issuer='` + oldIssuer + `'`), http.StatusConflict, codeAdoptClient},
		{"no workspace", issuerPath, pendingIssuer, func(_ *testing.T, cp *fakeCP) { cp.noAdminMembership = true }, http.StatusConflict, codeNoWorkspace},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cp := newFakeCP(t)
			adoptFixture(t, cp)
			cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
			if c.setup != nil {
				c.setup(t, cp)
			}
			before, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
			w := serve(cp, fresh(), http.MethodPost, c.path, issuerBody(c.issuer, ""))
			if w.Code != c.status || errCode(t, w) != c.code {
				t.Fatalf("%d %s, want %d %s", w.Code, w.Body, c.status, c.code)
			}
			if len(cp.probedFor) != 0 {
				t.Fatalf("probed %v", cp.probedFor)
			}
			if r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); r.Catalog != before.Catalog || r.Revision != before.Revision {
				t.Fatalf("written: %+v", r)
			}
		})
	}
}

// A client registered at exactly the pending issuer does not stand in the way.
func TestIssuerConfirmKeepsAClientAtTheNewIssuer(t *testing.T) {
	cp := newFakeCP(t)
	adoptFixture(t, cp)
	if _, err := cp.st.DB().Exec(`UPDATE mcp_server SET oauth_client_id='corp', oauth_issuer=?`, pendingIssuer); err != nil {
		t.Fatal(err)
	}
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
	token := issuerToken(t, cp, fresh())
	if w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, token)); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); r.OAuthClientID != "corp" || r.Catalog.Issuer != pendingIssuer {
		t.Fatalf("%+v", r)
	}
}

// The token stands for the definition at its revision and for the pair of issuers: a save in
// between, an altered token, or a token from the distribution asks again; a save during the test
// with a good token is refused by the write.
func TestIssuerConfirmTokenBinding(t *testing.T) {
	t.Run("saved since the 409", func(t *testing.T) {
		cp := newFakeCP(t)
		adoptFixture(t, cp)
		cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
		token := issuerToken(t, cp, fresh())
		r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
		r.Label = "saved"
		if err := cp.st.UpdateMCPServer(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
		if got := decode[confirmAnswer](t, w); w.Code != http.StatusConflict || got.Error.Code != codeConfirm || got.Confirm.Token == token {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
	t.Run("altered", func(t *testing.T) {
		cp := newFakeCP(t)
		adoptFixture(t, cp)
		cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
		token := issuerToken(t, cp, fresh())
		w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, token[:len(token)-2]+"AA"))
		if w.Code != http.StatusConflict || errCode(t, w) != codeConfirm {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
	t.Run("saved during the test", func(t *testing.T) {
		cp := newFakeCP(t)
		adoptFixture(t, cp)
		cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
		token := issuerToken(t, cp, fresh())
		cp.duringProbe = func() {
			r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
			r.Label = "renamed"
			if err := cp.st.UpdateMCPServer(context.Background(), r); err != nil {
				t.Error(err)
			}
		}
		w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
		if w.Code != http.StatusConflict || errCode(t, w) != "mcp_changed_meanwhile" {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); r.Catalog.Issuer != oldIssuer || r.Catalog.IssuerPending != pendingIssuer {
			t.Fatalf("written: %+v", r.Catalog)
		}
	})
	t.Run("demoted during the test", func(t *testing.T) {
		cp := newFakeCP(t)
		adoptFixture(t, cp)
		cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
		token := issuerToken(t, cp, fresh())
		cp.duringProbe = func() { cp.demoted = true }
		w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
		if w.Code != http.StatusForbidden || len(issuerAudit(t, cp)) != 0 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); r.Catalog.Issuer != oldIssuer {
			t.Fatalf("written: %+v", r.Catalog)
		}
	})
}

// Another tenant's definition is not found by id.
func TestIssuerConfirmStaysInTheTenant(t *testing.T) {
	cp := newFakeCP(t)
	other, err := cp.st.CreateTenant(context.Background(), "other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.st.CreateMCPServer(context.Background(), store.MCPServerRow{ID: "def-1", TenantID: other.ID, Name: "theirs",
		Transport: "http", URL: "https://e.example/v1", Targets: "session", Auth: "oauth",
		Catalog: store.MCPServerCatalog{Registry: mcpcatalog.DefaultRegistryURL, Name: "e.example/s", Version: "1.0.0",
			URL: "https://e.example/v1", Issuer: oldIssuer, IssuerPending: pendingIssuer}}); err != nil {
		t.Fatal(err)
	}
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
	w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, ""))
	if w.Code != http.StatusNotFound || len(cp.probedFor) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
