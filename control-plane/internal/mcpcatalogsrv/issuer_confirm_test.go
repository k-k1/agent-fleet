package mcpcatalogsrv

// The tenant issuer confirmation (ADR 0150 decision 5, #6081 phase 4). Pinned here: only the
// pending issuer of a definition pinned to OAuth at its own URL can be confirmed, only when the
// administrator's own fresh test selects exactly it, only with the token answered for that
// definition, revision and pair of issuers, and in one write that ends the pending change.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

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
	moved := "issuer-moved:" + reasonIssuer(oldIssuer, false) + ">" + reasonIssuer(pendingIssuer, false)
	if w.Code != http.StatusConflict || got.Error.Code != codeConfirm || !strings.HasSuffix(got.Confirm.Reason, moved) || got.Confirm.Token == "" ||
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
	want.Issuer, want.IssuerPending, want.PinGen = pendingIssuer, "", before.Catalog.PinGen+1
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
	// Confirmed once: the same request again names the issuer now pinned.
	w = serve(cp, cat, http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
	if w.Code != http.StatusConflict || errCode(t, w) != codeIssuerUnchanged {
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
		{"the pinned issuer", issuerPath, oldIssuer, nil, http.StatusConflict, codeIssuerUnchanged},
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
		w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, alterConfirmMAC(t, token)))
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

// pinnedVersion is the Registry's entry for the fixture's pin, judged as v.
func pinnedVersion(v *mcpcatalog.Verdict) Catalog {
	return fresh(server("e.example/s", mcpcatalog.StatusActive, v, "https://e.example/v1"))
}

// observedOn is v with an observed issuer on host.
func observedOn(v *mcpcatalog.Verdict, host string) *mcpcatalog.Verdict {
	v.Auth = mcpcatalog.Auth{Kind: "oauth", Issuer: "https://" + host + "/…"}
	return v
}

// The confirmation is made against mcporigin's current verdict for the pinned remote, read fresh:
// its badge, the observation the test is compared with, and the comparison are shown and bound to
// the token; another host is an advisory Warning that can still be confirmed; and nothing is
// confirmed without the evidence.
func TestIssuerConfirmShowsTheCurrentVerdict(t *testing.T) {
	moved := "issuer-moved:" + reasonIssuer(oldIssuer, false) + ">" + reasonIssuer(pendingIssuer, false)
	cases := []struct {
		name       string
		cat        Catalog
		agrees     *bool
		badge      string
		reason     string
		comparison string
		observed   string
	}{
		{"official, same host", pinnedVersion(observedOn(official(), "auth.example.com")), &yes, "official", moved, "same-host",
			"https://auth.example.com/…"},
		{"official, another host", pinnedVersion(observedOn(official(), "other.example")), &no, "warning",
			"issuer-host:" + reasonIssuer(pendingIssuer, false) + ";" + moved, "different-host", "https://other.example/…"},
		{"third party, nothing observed", pinnedVersion(thirdParty()), nil, "third-party", "third-party;" + moved, "not-compared", ""},
		{"a warning", pinnedVersion(lookalike()), nil, "warning", "warning:issuer,lookalike;" + moved, "not-compared", ""},
		{"the version is gone", fresh(), nil, "not-judged", "not-judged;" + moved, "not-compared", ""},
		{"the remote moved", fresh(server("e.example/s", mcpcatalog.StatusActive, observedOn(official(), "auth.example.com"),
			"https://e.example/elsewhere")), nil, "not-judged", "not-judged;" + moved, "not-compared", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cp := newFakeCP(t)
			adoptFixture(t, cp)
			cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, c.agrees))
			w := serve(cp, c.cat, http.MethodPost, issuerPath, issuerBody(pendingIssuer, ""))
			got := decode[confirmAnswer](t, w)
			if w.Code != http.StatusConflict || got.Confirm.Badge != c.badge || got.Badge.Kind != c.badge || got.Confirm.Reason != c.reason ||
				got.IssuerCheck.Comparison != c.comparison || got.IssuerCheck.ObservedIssuer != c.observed {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			var sent agentProbeRequest
			if json.Unmarshal(cp.probeBodies[0], &sent) != nil || sent.ObservedIssuer != c.observed {
				t.Errorf("probe sent %s", cp.probeBodies[0])
			}
			w = serve(cp, c.cat, http.MethodPost, issuerPath, issuerBody(pendingIssuer, got.Confirm.Token))
			if out := decode[issuerConfirmWire](t, w); w.Code != http.StatusOK || out.Badge.Kind != c.badge || out.IssuerCheck.Comparison != c.comparison {
				t.Fatalf("confirmed: %d %s", w.Code, w.Body)
			}
			if a := issuerAudit(t, cp); len(a) != 1 || !strings.Contains(a[0], "badge="+c.badge) || !strings.Contains(a[0], "comparison="+c.comparison) ||
				!strings.Contains(a[0], "confirmed="+c.reason) {
				t.Fatalf("audit %v", a)
			}
		})
	}
	t.Run("a verdict that moved asks again", func(t *testing.T) {
		cp := newFakeCP(t)
		adoptFixture(t, cp)
		// No observed issuer: only the reading's time moves.
		cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
		first := thirdParty()
		earlier := readAt
		first.ReadAt = &earlier
		token := issuerToken(t, cp, pinnedVersion(first))
		reread := thirdParty()
		later := readAt.Add(time.Hour)
		reread.ReadAt = &later
		w := serve(cp, pinnedVersion(reread), http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
		if got := decode[confirmAnswer](t, w); w.Code != http.StatusConflict || got.Confirm.Token == token {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
	t.Run("an unreadable Registry confirms nothing", func(t *testing.T) {
		cp := newFakeCP(t)
		adoptFixture(t, cp)
		cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
		cat := fresh()
		cat.versionErr = errors.New("down")
		w := serve(cp, cat, http.MethodPost, issuerPath, issuerBody(pendingIssuer, ""))
		if w.Code != http.StatusServiceUnavailable || len(cp.probedFor) != 0 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
	t.Run("the member policy does not apply", func(t *testing.T) {
		cp := newFakeCP(t)
		adoptFixture(t, cp)
		setPolicy(t, cp, string(mcpcatalog.PolicyOfficial))
		cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
		cat := pinnedVersion(lookalike())
		token := issuerToken(t, cp, cat)
		if w := serve(cp, cat, http.MethodPost, issuerPath, issuerBody(pendingIssuer, token)); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
}

// The fake's administrator demoted in the store after the role was read in the handler: the
// write's own check refuses, and nothing is written or audited.
func TestIssuerConfirmTheWriteChecksTheRoleAgain(t *testing.T) {
	cp := newFakeCP(t)
	adoptFixture(t, cp)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
	token := issuerToken(t, cp, fresh())
	if _, err := cp.st.DB().Exec(`UPDATE membership SET role='member' WHERE id='m-admin1'`); err != nil {
		t.Fatal(err)
	}
	w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
	if w.Code != http.StatusForbidden {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); r.Catalog.Issuer != oldIssuer || len(issuerAudit(t, cp)) != 0 {
		t.Fatalf("written: %+v", r.Catalog)
	}
}

// The pending issuer is a member's report, a hint: the administrator's own connection test decides.
// Nothing pending, another issuer pending, and a report that replaces the pending one while the
// test runs (before the final transaction) all leave the confirmation of what the test selected
// possible.
func TestIssuerConfirmDoesNotDependOnThePendingReport(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, cp *fakeCP){
		"nothing pending": execStmt(`UPDATE mcp_server SET catalog_issuer_pending=''`),
		"another pending": execStmt(`UPDATE mcp_server SET catalog_issuer_pending='https://bogus.example.net'`),
		"replaced during the test": func(t *testing.T, cp *fakeCP) {
			probe := cp.probe
			cp.probe = func(body []byte) (int, string) {
				if _, err := cp.st.DB().Exec(`UPDATE mcp_server SET catalog_issuer_pending='https://bogus.example.net'`); err != nil {
					t.Error(err)
				}
				return probe(body)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cp := newFakeCP(t)
			before := adoptFixture(t, cp)
			cp.probe = agentAnswers(http.StatusOK, probeAnswer(pendingIssuer, nil))
			cat := fresh()
			setup(t, cp)
			token := issuerToken(t, cp, cat)
			w := serve(cp, cat, http.MethodPost, issuerPath, issuerBody(pendingIssuer, token))
			if w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
			if r.Catalog.Issuer != pendingIssuer || r.Catalog.IssuerPending != "" || r.Catalog.PinGen != before.Catalog.PinGen+1 {
				t.Fatalf("stored %+v", r.Catalog)
			}
		})
	}
}

// What the administrator's test selected is what is confirmed: naming the reported issuer when the
// test selects another is stale, whatever is pending.
func TestIssuerConfirmNamesWhatTheTestSelected(t *testing.T) {
	cp := newFakeCP(t)
	before := adoptFixture(t, cp)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com/real", nil))
	w := serve(cp, fresh(), http.MethodPost, issuerPath, issuerBody(pendingIssuer, ""))
	if w.Code != http.StatusConflict || errCode(t, w) != codeIssuerStale {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); r.Catalog != before.Catalog || r.Revision != before.Revision {
		t.Fatalf("written: %+v", r)
	}
}

// execStmt is a setup that runs stmt on the fake Control Plane's store.
func execStmt(stmt string) func(*testing.T, *fakeCP) {
	return func(t *testing.T, cp *fakeCP) {
		if _, err := cp.st.DB().Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}
