package mcpcatalogsrv

// The tenant distribution of a catalog entry (ADR 0150 decisions 5 and 6, #6081 phase 4).
// Pinned here:
//   - the URL and the reference come from the Registry and the administrator's own connection
//     test, never the request;
//   - every badge but Official and Publisher's own domain, and an issuer on another host than
//     mcporigin observed, needs a confirmation that repeats the reason, and a stale one asks again;
//   - nothing is stored, proposed or audited before the confirmation, and nothing is probed before
//     the Registry, the remote and the administrator's workspace pass;
//   - an adoption moves the same definition in one write, and only one pinned to the entry.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const distPath = "/api/admin/tenants/acme/mcp-catalog/distribute"

func distBody(name string, extra map[string]any) string {
	m := map[string]any{"name": name, "version": "1.0.0", "remoteIndex": 0, "defName": "dist",
		"targets": map[string]any{"session": true}}
	for k, v := range extra {
		if v == nil {
			delete(m, k)
			continue
		}
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// probeAnswer is the Agent's probe answer for issuer (none: no OAuth), compared with mcporigin's
// observation as agrees says (nil: not compared).
func probeAnswer(issuer string, agrees *bool) string {
	m := map[string]any{"probe": map[string]any{"ok": true}, "issuer": issuer, "noOAuth": issuer == "",
		"issuerCompared": agrees != nil, "issuerHostAgrees": agrees != nil && *agrees,
		"egressHosts": []string{"MCP.Example.com", "auth.example.com", "mcp.example.com"}}
	b, _ := json.Marshal(m)
	return string(b)
}

var yes, no = true, false

func distRows(t *testing.T, cp *fakeCP) []store.MCPServerRow {
	t.Helper()
	rows, err := cp.st.ListMCPServers(context.Background(), cp.tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func distAudit(t *testing.T, cp *fakeCP) []string {
	t.Helper()
	logs, err := cp.st.ListAuditByTenant(context.Background(), cp.tenant.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range logs {
		if l.Action == "mcp.catalog.distribute" {
			out = append(out, l.Detail)
		}
	}
	return out
}

func TestDistributeStoresTheRegistrysRemoteWithTheProbedIssuer(t *testing.T) {
	cp := newFakeCP(t)
	const issuer = "https://mcp.notion.com/t/0123"
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(issuer, &yes))
	cat := fresh(server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp"))
	w := serve(cp, cat, http.MethodPost, distPath, distBody("notion.com/mcp", map[string]any{
		"label": "Notion", "targets": map[string]any{"assistant": true, "session": true}, "kinds": []string{"codex", "claude"}}))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var sent agentProbeRequest
	if len(cp.probeBodies) != 1 || json.Unmarshal(cp.probeBodies[0], &sent) != nil ||
		sent != (agentProbeRequest{URL: "https://mcp.notion.com/mcp", ObservedIssuer: "https://MCP.Notion.com/…"}) {
		t.Fatalf("probe bodies %s", cp.probeBodies)
	}
	if len(cp.probedFor) != 1 || cp.probedFor[0] != "m-admin1" {
		t.Errorf("probed in %v, want the administrator's own membership", cp.probedFor)
	}
	rows := distRows(t, cp)
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	want := store.MCPServerCatalog{Registry: mcpcatalog.DefaultRegistryURL, Name: "notion.com/mcp", Version: "1.0.0",
		URL: "https://mcp.notion.com/mcp", Issuer: issuer, VerdictAt: "2026-12-08T10:37:36Z"}
	if r.Catalog != want || r.Name != "dist" || r.Label != "Notion" || r.URL != "https://mcp.notion.com/mcp" || r.Auth != "oauth" ||
		r.Targets != "assistant,session" || r.Kinds != "claude,codex" || !r.Enabled || r.OAuthClientID != "" {
		t.Fatalf("stored %+v", r)
	}
	out := decode[distributeWire](t, w)
	if out.Server.ID != r.ID || out.Server.CatalogRef.Issuer != issuer || out.Badge.Kind != "official" || out.Adopted {
		t.Errorf("answer %+v", out)
	}
	if strings.Join(cp.proposed, ",") != "auth.example.com,mcp.example.com" {
		t.Errorf("egress proposed for %v", cp.proposed)
	}
	audit := distAudit(t, cp)
	if len(audit) != 1 {
		t.Fatalf("audit %v", audit)
	}
	for _, piece := range []string{"mode=create", "id=" + r.ID, "version=1.0.0", "index=0", "badge=official",
		mcpcatalog.AuditIssuer(issuer), "verdictAt=2026-12-08T10:37:36Z", "readAt=2026-12-07T03:00:00Z"} {
		if !strings.Contains(audit[0], piece) {
			t.Errorf("audit %q lacks %q", audit[0], piece)
		}
	}
	if strings.Contains(audit[0], "/t/0123") || strings.Contains(audit[0], "confirmed=") {
		t.Errorf("audit %q", audit[0])
	}
}

// A server the test found without OAuth is stored as one, and its reference says so.
func TestDistributeRecordsNoOAuth(t *testing.T) {
	cp := newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("", nil))
	cat := fresh(server("own.example/s", mcpcatalog.StatusActive, ownDomain(), "https://own.example/mcp"))
	if w := serve(cp, cat, http.MethodPost, distPath, distBody("own.example/s", nil)); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r := distRows(t, cp)[0]
	if r.Auth != "" || !r.Catalog.NoOAuth || r.Catalog.Issuer != "" {
		t.Fatalf("stored %+v", r)
	}
	if a := distAudit(t, cp); len(a) != 1 || !strings.Contains(a[0], "issuer=none") {
		t.Fatalf("audit %v", a)
	}
}

// Every badge but Official and Publisher's own domain asks for a confirmation that repeats the
// reason; so does an issuer on another host than mcporigin observed, which makes the entry a
// Warning. Without it, or with another reason, nothing is stored, proposed or audited.
func TestDistributeConfirmations(t *testing.T) {
	const issuer = "https://auth.example.com/realm"
	issuerRef := "issuer-host:" + strings.ReplaceAll(mcpcatalog.AuditIssuer(issuer), " ", ",")
	cases := []struct {
		name   string
		v      *mcpcatalog.Verdict
		agrees *bool
		badge  string
		reason string // "" = no confirmation needed
	}{
		{"official", official(), &yes, "official", ""},
		{"own domain", ownDomain(), nil, "publisher-own-domain", ""},
		{"third party", thirdParty(), nil, "third-party", "third-party"},
		{"operator not confirmed", tier(mcpcatalog.TierUnconfirmed, "no-reading"), nil, "operator-not-confirmed", "operator-not-confirmed"},
		{"not judged", nil, nil, "not-judged", "not-judged"},
		{"warning", lookalike(), nil, "warning", "warning:issuer,lookalike"},
		{"warning by the URL rule", tier(mcpcatalog.TierWarning, ""), nil, "warning", "warning:url"},
		{"official, issuer on another host", official(), &no, "warning", issuerRef},
		{"third party, issuer on another host", thirdParty(), &no, "warning", "third-party;" + issuerRef},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cp := newFakeCP(t)
			cp.probe = agentAnswers(http.StatusOK, probeAnswer(issuer, c.agrees))
			cat := fresh(server("e.example/s", mcpcatalog.StatusActive, c.v, "https://e.example/mcp"))
			try := func(confirm any) *httptest.ResponseRecorder {
				return serve(cp, cat, http.MethodPost, distPath, distBody("e.example/s", map[string]any{"confirm": confirm}))
			}
			if c.reason == "" {
				if w := try(nil); w.Code != http.StatusOK {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				return
			}
			for _, confirm := range []any{nil,
				map[string]any{"badge": c.badge, "reason": c.reason + "x"},
				map[string]any{"badge": "official", "reason": c.reason}} {
				w := try(confirm)
				got := decode[confirmAnswer](t, w)
				if w.Code != http.StatusConflict || got.Error.Code != codeConfirm ||
					got.Confirm != (confirmWire{Badge: c.badge, Reason: c.reason}) || got.Badge.Kind != c.badge || got.Issuer != issuer {
					t.Fatalf("confirm %v: %d %s", confirm, w.Code, w.Body)
				}
			}
			if rows, a := distRows(t, cp), distAudit(t, cp); len(rows) != 0 || len(a) != 0 || len(cp.proposed) != 0 {
				t.Fatalf("an unconfirmed distribution left rows %d, audit %v, egress %v", len(rows), a, cp.proposed)
			}
			w := try(map[string]any{"badge": c.badge, "reason": c.reason})
			if w.Code != http.StatusOK || decode[distributeWire](t, w).Badge.Kind != c.badge {
				t.Fatalf("confirmed: %d %s", w.Code, w.Body)
			}
			if a := distAudit(t, cp); len(a) != 1 || !strings.Contains(a[0], "badge="+c.badge) || !strings.Contains(a[0], "confirmed="+c.reason) {
				t.Fatalf("audit %v", a)
			}
		})
	}
}

// A confirmation given for one state of the entry is not taken for another: mcporigin's verdict
// moved from Third party to Warning between the answer and the repeated request.
func TestDistributeAsksAgainWhenTheReasonMoved(t *testing.T) {
	cp := newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com", nil))
	cat := fresh(server("e.example/s", mcpcatalog.StatusActive, lookalike(), "https://e.example/mcp"))
	w := serve(cp, cat, http.MethodPost, distPath, distBody("e.example/s", map[string]any{
		"confirm": map[string]any{"badge": "third-party", "reason": "third-party"}}))
	if got := decode[confirmAnswer](t, w); w.Code != http.StatusConflict || got.Confirm.Reason != "warning:issuer,lookalike" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(distRows(t, cp)) != 0 {
		t.Fatal("stored on a stale confirmation")
	}
}

// The member policy does not bind the administrator: "official only" still lets a confirmed
// Third party through.
func TestDistributeIgnoresTheMemberPolicy(t *testing.T) {
	cp := newFakeCP(t)
	setPolicy(t, cp, string(mcpcatalog.PolicyOfficial))
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com", nil))
	cat := fresh(server("e.example/s", mcpcatalog.StatusActive, thirdParty(), "https://e.example/mcp"))
	w := serve(cp, cat, http.MethodPost, distPath, distBody("e.example/s", map[string]any{
		"confirm": map[string]any{"badge": "third-party", "reason": "third-party"}}))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// Each refusal stops before the connection test, in the order of the checks.
func TestDistributeRefusalsBeforeTheProbe(t *testing.T) {
	hdr := server("hdr.example/s", mcpcatalog.StatusActive, official(), "https://hdr.example/mcp")
	hdr.Server.Remotes[0].Headers = json.RawMessage(`[{"name":"X-Key","isSecret":true}]`)
	vars := server("vars.example/s", mcpcatalog.StatusActive, official(), "https://{env}.vars.example/mcp")
	vars.Server.Remotes[0].Variables = json.RawMessage(`{"env":{}}`)
	cat := fresh(hdr, vars,
		server("gone.example/s", mcpcatalog.StatusDeleted, official(), "https://gone.example/mcp"),
		server("ok.example/s", mcpcatalog.StatusActive, official(), "https://ok.example/mcp"))
	cases := []struct {
		name   string
		body   string
		setup  func(*fakeCP)
		status int
		code   string
	}{
		{"not an admin", distBody("ok.example/s", nil), func(cp *fakeCP) { cp.admin = false }, http.StatusForbidden, "forbidden"},
		{"no workspace in the tenant", distBody("ok.example/s", nil), func(cp *fakeCP) { cp.noAdminMembership = true },
			http.StatusConflict, codeNoWorkspace},
		{"deleted", distBody("gone.example/s", nil), nil, http.StatusConflict, codeRefused},
		{"missing", distBody("none.example/s", nil), nil, http.StatusConflict, codeRefused},
		{"declared headers", distBody("hdr.example/s", nil), nil, http.StatusConflict, codeRemoteHeaders},
		{"URL template", distBody("vars.example/s", nil), nil, http.StatusConflict, codeRemoteUnusable},
		{"no remote at the index", distBody("ok.example/s", map[string]any{"remoteIndex": 3}), nil, http.StatusConflict, codeRemoteUnusable},
		{"no def name", distBody("ok.example/s", map[string]any{"defName": nil}), nil, http.StatusBadRequest, "bad_request"},
		{"no targets", distBody("ok.example/s", map[string]any{"targets": nil}), nil, http.StatusBadRequest, "bad_request"},
		{"a URL of its own", distBody("ok.example/s", map[string]any{"url": "https://evil.example/mcp"}), nil, http.StatusBadRequest, "bad_request"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cp := newFakeCP(t)
			cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com", &yes))
			if c.setup != nil {
				c.setup(cp)
			}
			w := serve(cp, cat, http.MethodPost, distPath, c.body)
			if w.Code != c.status || errCode(t, w) != c.code {
				t.Fatalf("%d %s, want %d %s", w.Code, w.Body, c.status, c.code)
			}
			if len(cp.probeBodies) != 0 || len(distRows(t, cp)) != 0 {
				t.Fatalf("probed %d time(s)", len(cp.probeBodies))
			}
		})
	}
}

// The Agent's refusal of the test is the administrator's answer as it came, and an answer that
// does not settle the issuer stores nothing.
func TestDistributeProbeAnswers(t *testing.T) {
	cat := fresh(server("ok.example/s", mcpcatalog.StatusActive, official(), "https://ok.example/mcp"))
	refusal := `{"error":{"code":"catalog_probe_inconclusive","message":"m","probe":{"ok":false}}}`
	for name, c := range map[string]struct {
		status int
		body   string
		want   int
		cut    bool
	}{
		"refused":     {http.StatusConflict, refusal, http.StatusConflict, false},
		"unsettled":   {http.StatusOK, `{"probe":{},"issuer":"","noOAuth":false}`, http.StatusBadGateway, false},
		"both":        {http.StatusOK, `{"probe":{},"issuer":"https://a.example","noOAuth":true}`, http.StatusBadGateway, false},
		"cut":         {http.StatusOK, probeAnswer("https://a.example", &yes), http.StatusBadGateway, true},
		"not running": {0, "", http.StatusConflict, false},
	} {
		t.Run(name, func(t *testing.T) {
			cp := newFakeCP(t)
			if c.status != 0 {
				cp.probe = agentAnswers(c.status, c.body)
			}
			cp.cut = c.cut
			w := serve(cp, cat, http.MethodPost, distPath, distBody("ok.example/s", nil))
			if w.Code != c.want || (name == "refused" && strings.TrimSpace(w.Body.String()) != refusal) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if len(distRows(t, cp)) != 0 || len(cp.proposed) != 0 || len(distAudit(t, cp)) != 0 {
				t.Fatal("stored after a test that did not settle")
			}
		})
	}
}

// adoptFixture stores a definition pinned to version 1.0.0 of e.example/s and answers its id.
func adoptFixture(t *testing.T, cp *fakeCP) store.MCPServerRow {
	t.Helper()
	row := store.MCPServerRow{ID: "def-1", TenantID: cp.tenant.ID, Name: "kept", Label: "Kept", Transport: "http",
		URL: "https://e.example/v1", Targets: "session", Enabled: true, Auth: "oauth",
		Catalog: store.MCPServerCatalog{Registry: mcpcatalog.DefaultRegistryURL, Name: "e.example/s", Version: "1.0.0",
			URL: "https://e.example/v1", Issuer: "https://auth.example.com/old", IssuerPending: "https://auth.example.com/p"},
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}
	if err := cp.st.CreateMCPServer(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	got, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
	return got
}

func version2(url string) mcpcatalog.ServerView {
	sv := server("e.example/s", mcpcatalog.StatusActive, official(), url)
	sv.Server.Version = "2.0.0"
	sv.Origin.Entry.Version = "2.0.0"
	return sv
}

func adoptBody(id string, extra map[string]any) string {
	m := map[string]any{"name": "e.example/s", "version": "2.0.0", "remoteIndex": 0, "adoptId": id}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// An adoption moves the same definition to the new version in one write: URL, auth and the whole
// reference, a pending issuer change ended, the revision raised; its name and placement stay.
func TestDistributeAdoptsInPlace(t *testing.T) {
	cp := newFakeCP(t)
	before := adoptFixture(t, cp)
	const issuer = "https://auth.example.com/new"
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(issuer, &yes))
	cat := fresh(version2("https://e.example/v2"))
	w := serve(cp, cat, http.MethodPost, distPath, adoptBody("def-1", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rows := distRows(t, cp)
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	r := rows[0]
	if r.ID != "def-1" || r.Name != "kept" || r.Label != "Kept" || r.URL != "https://e.example/v2" || r.Revision != before.Revision+1 ||
		r.Catalog.Version != "2.0.0" || r.Catalog.URL != "https://e.example/v2" || r.Catalog.Issuer != issuer || r.Catalog.IssuerPending != "" {
		t.Fatalf("adopted %+v", r)
	}
	if out := decode[distributeWire](t, w); !out.Adopted || out.Server.ID != "def-1" || out.Server.Revision != r.Revision {
		t.Errorf("answer %+v", out)
	}
	if a := distAudit(t, cp); len(a) != 1 || !strings.Contains(a[0], "mode=adopt") || !strings.Contains(a[0], "id=def-1") ||
		!strings.Contains(a[0], "version=2.0.0") {
		t.Fatalf("audit %v", a)
	}
}

func TestDistributeAdoptionRefusals(t *testing.T) {
	cat := fresh(version2("https://e.example/v2"), server("other.example/s", mcpcatalog.StatusActive, official(), "https://other.example/mcp"))
	cases := []struct {
		name   string
		body   string
		setup  func(*testing.T, *fakeCP)
		status int
		code   string
		probed bool
	}{
		{"unknown id", adoptBody("nope", nil), nil, http.StatusNotFound, "mcp_not_found", false},
		{"another entry", `{"name":"other.example/s","version":"1.0.0","remoteIndex":0,"adoptId":"def-1"}`, nil,
			http.StatusConflict, codeAdoptOther, false},
		{"a plain definition", adoptBody("plain-1", nil), func(t *testing.T, cp *fakeCP) {
			if err := cp.st.CreateMCPServer(context.Background(), store.MCPServerRow{ID: "plain-1", TenantID: cp.tenant.ID,
				Name: "plain", Transport: "http", URL: "https://e.example/v1", Targets: "session"}); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, codeAdoptOther, false},
		{"with naming", adoptBody("def-1", map[string]any{"defName": "x"}), nil, http.StatusBadRequest, "bad_request", false},
		{"with targets", adoptBody("def-1", map[string]any{"targets": map[string]any{"session": true}}), nil,
			http.StatusBadRequest, "bad_request", false},
		{"saved during the test", adoptBody("def-1", nil), func(t *testing.T, cp *fakeCP) {
			cp.duringProbe = func() {
				r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
				r.Label = "renamed"
				if err := cp.st.UpdateMCPServer(context.Background(), r); err != nil {
					t.Error(err)
				}
			}
		}, http.StatusConflict, "mcp_changed_meanwhile", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cp := newFakeCP(t)
			before := adoptFixture(t, cp)
			cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com/new", &yes))
			if c.setup != nil {
				c.setup(t, cp)
			}
			w := serve(cp, cat, http.MethodPost, distPath, c.body)
			if w.Code != c.status || errCode(t, w) != c.code {
				t.Fatalf("%d %s, want %d %s", w.Code, w.Body, c.status, c.code)
			}
			if (len(cp.probeBodies) != 0) != c.probed {
				t.Fatalf("probed %d time(s)", len(cp.probeBodies))
			}
			after, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
			if after.Catalog != before.Catalog || after.URL != before.URL {
				t.Fatalf("the definition moved: %+v", after)
			}
			if len(distAudit(t, cp)) != 0 {
				t.Fatal("audited a refused adoption")
			}
		})
	}
}

// Another tenant's definition cannot be adopted by id: the lookup is the administrator's tenant's.
func TestDistributeAdoptionStaysInTheTenant(t *testing.T) {
	cp := newFakeCP(t)
	other, err := cp.st.CreateTenant(context.Background(), "other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	row := store.MCPServerRow{ID: "theirs", TenantID: other.ID, Name: "theirs", Transport: "http", URL: "https://e.example/v1",
		Targets: "session", Auth: "oauth", Catalog: store.MCPServerCatalog{Registry: mcpcatalog.DefaultRegistryURL, Name: "e.example/s",
			Version: "1.0.0", URL: "https://e.example/v1", Issuer: "https://auth.example.com"}}
	if err := cp.st.CreateMCPServer(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com", &yes))
	w := serve(cp, fresh(version2("https://e.example/v2")), http.MethodPost, distPath, adoptBody("theirs", nil))
	if w.Code != http.StatusNotFound || len(cp.probeBodies) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got, _, _ := cp.st.GetMCPServer(context.Background(), other.ID, "theirs"); got.URL != row.URL || got.Catalog.Version != "1.0.0" {
		t.Fatalf("the other tenant's definition moved: %+v", got)
	}
}
