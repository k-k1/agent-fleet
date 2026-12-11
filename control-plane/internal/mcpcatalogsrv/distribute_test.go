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
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
		URL: "https://mcp.notion.com/mcp", Issuer: issuer, VerdictAt: "2026-12-08T10:37:36Z", PinGen: 1}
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

// confirmToken asks for a distribution of body and answers the token its 409 gave.
func confirmTokenFor(t *testing.T, cp *fakeCP, cat Catalog, body string) string {
	t.Helper()
	w := serve(cp, cat, http.MethodPost, distPath, body)
	got := decode[confirmAnswer](t, w)
	if w.Code != http.StatusConflict || got.Error.Code != codeConfirm || got.Confirm.Token == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return got.Confirm.Token
}

// Every badge but Official and Publisher's own domain asks for a confirmation; so does an issuer
// on another host than mcporigin observed, which makes the entry a Warning. Only the token the
// Control Plane answered stands for it: none, a made-up one or an altered one stores, proposes
// and audits nothing. The audit records the reason the Control Plane computed, and only for a
// confirmation that was needed.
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
			try := func(confirm string) *httptest.ResponseRecorder {
				return serve(cp, cat, http.MethodPost, distPath, distBody("e.example/s", map[string]any{"confirm": confirm}))
			}
			if c.reason == "" {
				// A confirmation sent anyway is not recorded as one.
				if w := try("v1.1.made-up"); w.Code != http.StatusOK {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				if a := distAudit(t, cp); len(a) != 1 || strings.Contains(a[0], "confirmed=") {
					t.Fatalf("audit %v", a)
				}
				return
			}
			var token string
			for i, confirm := range []string{"", "v1.1.made-up", "<altered>"} {
				if confirm == "<altered>" {
					confirm = alterConfirmMAC(t, token)
				}
				w := try(confirm)
				got := decode[confirmAnswer](t, w)
				if w.Code != http.StatusConflict || got.Error.Code != codeConfirm || got.Confirm.Badge != c.badge ||
					got.Confirm.Reason != c.reason || got.Confirm.Token == "" || got.Badge.Kind != c.badge || got.Issuer != issuer {
					t.Fatalf("confirm %d: %d %s", i, w.Code, w.Body)
				}
				token = got.Confirm.Token
			}
			if rows, a := distRows(t, cp), distAudit(t, cp); len(rows) != 0 || len(a) != 0 || len(cp.proposed) != 0 {
				t.Fatalf("an unconfirmed distribution left rows %d, audit %v, egress %v", len(rows), a, cp.proposed)
			}
			w := try(token)
			if w.Code != http.StatusOK || decode[distributeWire](t, w).Badge.Kind != c.badge {
				t.Fatalf("confirmed: %d %s", w.Code, w.Body)
			}
			if a := distAudit(t, cp); len(a) != 1 || !strings.Contains(a[0], "badge="+c.badge) || !strings.Contains(a[0], "confirmed="+c.reason) {
				t.Fatalf("audit %v", a)
			}
		})
	}
}

// A confirmation stands for what it was given for. Each case keeps the badge and the reason
// (Third party) and changes one thing between the 409 and the repeated request: the token is
// refused, a new one answered, and nothing stored.
func TestDistributeConfirmationIsBoundToWhatWasShown(t *testing.T) {
	const issuer = "https://auth.example.com/realm"
	base := func() mcpcatalog.ServerView {
		return server("e.example/s", mcpcatalog.StatusActive, thirdParty(), "https://e.example/mcp")
	}
	other := func(version, url string) mcpcatalog.ServerView {
		sv := server("e.example/s", mcpcatalog.StatusActive, thirdParty(), url)
		sv.Server.Version, sv.Origin.Entry.Version = version, version
		return sv
	}
	reread := func() mcpcatalog.ServerView {
		sv := base()
		later := readAt.Add(time.Hour)
		sv.Origin.Entry.Verdicts[0].ReadAt = &later
		return sv
	}
	cases := map[string]struct {
		sv     mcpcatalog.ServerView
		issuer string
		extra  map[string]any
	}{
		"another version":                 {other("1.0.1", "https://e.example/mcp"), issuer, map[string]any{"version": "1.0.1"}},
		"the same version at another URL": {other("1.0.0", "https://e.example/v2"), issuer, nil},
		"another issuer on the same host": {base(), "https://auth.example.com/other", nil},
		"no OAuth any more":               {base(), "", nil},
		"another reading of the verdict":  {reread(), issuer, nil},
		"another definition name":         {base(), issuer, map[string]any{"defName": "dist2"}},
		"another placement":               {base(), issuer, map[string]any{"targets": map[string]any{"assistant": true}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			cp := newFakeCP(t)
			cp.probe = agentAnswers(http.StatusOK, probeAnswer(issuer, nil))
			token := confirmTokenFor(t, cp, fresh(base()), distBody("e.example/s", nil))
			cp.probe = agentAnswers(http.StatusOK, probeAnswer(c.issuer, nil))
			extra := map[string]any{"confirm": token}
			for k, v := range c.extra {
				extra[k] = v
			}
			w := serve(cp, fresh(c.sv), http.MethodPost, distPath, distBody("e.example/s", extra))
			got := decode[confirmAnswer](t, w)
			// The answer shows what the new token stands for, read fresh, not what was shown before.
			rem := c.sv.Server.Remotes[0]
			if w.Code != http.StatusConflict || got.Confirm.Badge != "third-party" || got.Confirm.Reason != "third-party" ||
				got.Confirm.Token == token || got.Target.URL != rem.URL || got.Target.Version != c.sv.Server.Version ||
				got.Target.Issuer != c.issuer || got.Target.NoOAuth != (c.issuer == "") || got.Pinned != nil {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if len(distRows(t, cp)) != 0 || len(distAudit(t, cp)) != 0 {
				t.Fatal("stored on a confirmation given for something else")
			}
		})
	}
	// The unchanged request with the same token goes through.
	cp := newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(issuer, nil))
	token := confirmTokenFor(t, cp, fresh(base()), distBody("e.example/s", nil))
	if w := serve(cp, fresh(base()), http.MethodPost, distPath, distBody("e.example/s", map[string]any{"confirm": token})); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// The token covers every field of its subject, the time it was issued at, and the key; it stands
// for confirmTTL.
func TestConfirmTokenCoversEveryField(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	cp := newFakeCP(t)
	a := api{cp: cp, now: func() time.Time { return now }}
	subj := confirmSubject{Tenant: "t", Admin: "a", Mode: "adopt", Target: "id", Revision: 3, Label: "l", Targets: "session",
		Kinds: []string{"claude"}, Registry: "r", Name: "n", Version: "v", Index: 1, URL: "u", Badge: "b", Reason: "x",
		Reasons: []string{"why"}, VerdictAt: "va", ReadAt: "ra", Issuer: "i", NoOAuth: true,
		IssuerCheck: issuerCheckWire{Comparison: "same-host", ObservedIssuer: "o", ObservedAt: "oa"}, PrevIssuer: "p", PrevNoOAuth: true}
	token := a.confirmToken(subj, now)
	if !a.confirmValid(token, subj) {
		t.Fatal("a fresh token is refused")
	}
	rv := reflect.ValueOf(&subj).Elem()
	for i := 0; i < rv.NumField(); i++ {
		changed := subj
		f := reflect.ValueOf(&changed).Elem().Field(i)
		switch f.Kind() {
		case reflect.String:
			f.SetString(f.String() + "!")
		case reflect.Int, reflect.Int64:
			f.SetInt(f.Int() + 1)
		case reflect.Bool:
			f.SetBool(!f.Bool())
		case reflect.Slice:
			f.Set(reflect.ValueOf([]string{"other"}))
		case reflect.Struct:
			for j := 0; j < f.NumField(); j++ {
				g := changed
				gf := reflect.ValueOf(&g).Elem().Field(i).Field(j)
				gf.SetString(gf.String() + "!")
				if a.confirmValid(token, g) {
					t.Errorf("a token stands after %s.%s changed", rv.Type().Field(i).Name, f.Type().Field(j).Name)
				}
			}
			continue
		default:
			t.Fatalf("field %s of kind %s is not covered by this test", rv.Type().Field(i).Name, f.Kind())
		}
		if a.confirmValid(token, changed) {
			t.Errorf("a token stands after %s changed", rv.Type().Field(i).Name)
		}
	}
	late := api{cp: cp, now: func() time.Time { return now.Add(confirmTTL + time.Second) }}
	if late.confirmValid(token, subj) {
		t.Error("an expired token stands")
	}
	parts := strings.Split(token, ".")
	if a.confirmValid("v1."+strconv.FormatInt(now.Unix()+1, 10)+"."+parts[2], subj) {
		t.Error("a token stands with another issue time")
	}
}

// The member policy does not bind the administrator: "official only" still lets a confirmed
// Third party through.
func TestDistributeIgnoresTheMemberPolicy(t *testing.T) {
	cp := newFakeCP(t)
	setPolicy(t, cp, string(mcpcatalog.PolicyOfficial))
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com", nil))
	cat := fresh(server("e.example/s", mcpcatalog.StatusActive, thirdParty(), "https://e.example/mcp"))
	token := confirmTokenFor(t, cp, cat, distBody("e.example/s", nil))
	if w := serve(cp, cat, http.MethodPost, distPath, distBody("e.example/s", map[string]any{"confirm": token})); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// An administrator demoted while the connection test ran writes nothing and leaves nothing behind.
func TestDistributeRechecksTheAdministratorAfterTheProbe(t *testing.T) {
	cp := newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com", &yes))
	cp.duringProbe = func() { cp.demoted = true }
	cat := fresh(server("ok.example/s", mcpcatalog.StatusActive, official(), "https://ok.example/mcp"))
	w := serve(cp, cat, http.MethodPost, distPath, distBody("ok.example/s", nil))
	if w.Code != http.StatusForbidden || len(cp.probeBodies) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(distRows(t, cp)) != 0 || len(distAudit(t, cp)) != 0 || len(cp.proposed) != 0 {
		t.Fatal("a demoted administrator's distribution left something behind")
	}
}

// Past distributeFlights distributions running, the next is refused before it reads the Registry,
// mcporigin or the workspace; once one ends, a slot is free again.
func TestDistributeBoundsTheRunningDistributions(t *testing.T) {
	cp := newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com", &yes))
	cat := fresh(server("ok.example/s", mcpcatalog.StatusActive, official(), "https://ok.example/mcp"))
	mux := http.NewServeMux()
	Register(mux, cp, cat, nil)
	call := func(name string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, distPath, strings.NewReader(distBody("ok.example/s", map[string]any{"defName": name}))))
		return w
	}
	entered, release := make(chan struct{}), make(chan struct{})
	cp.duringProbe = func() { entered <- struct{}{}; <-release }
	var wg sync.WaitGroup
	for i := 0; i < distributeFlights; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if w := call("held" + strconv.Itoa(i)); w.Code != http.StatusOK {
				t.Errorf("held %d: %d %s", i, w.Code, w.Body)
			}
		}(i)
		<-entered
	}
	versions, lookups := cat.versionCalls.Load(), cat.lookupCalls.Load()
	cp.probeMu.Lock()
	probed := len(cp.probedFor)
	cp.probeMu.Unlock()
	if w := call("over"); w.Code != http.StatusServiceUnavailable || errCode(t, w) != codeBusy {
		t.Fatalf("over the bound: %d %s", w.Code, w.Body)
	}
	cp.probeMu.Lock()
	probedAfter := len(cp.probedFor)
	cp.probeMu.Unlock()
	if cat.versionCalls.Load() != versions || cat.lookupCalls.Load() != lookups || probedAfter != probed {
		t.Fatal("a refused distribution read upstream or reached the workspace")
	}
	close(release)
	wg.Wait()
	cp.duringProbe = nil
	if w := call("after"); w.Code != http.StatusOK {
		t.Fatalf("after: %d %s", w.Code, w.Body)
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
	// The pin moves from .../old to .../new: an Official entry still asks, showing both.
	w := serve(cp, cat, http.MethodPost, distPath, adoptBody("def-1", nil))
	got := decode[confirmAnswer](t, w)
	wantReason := "issuer-moved:" + reasonIssuer("https://auth.example.com/old", false) + ">" + reasonIssuer(issuer, false)
	if w.Code != http.StatusConflict || got.Confirm.Reason != wantReason || got.Confirm.Badge != "official" ||
		got.Target != (catalogRef{Registry: mcpcatalog.DefaultRegistryURL, Name: "e.example/s", Version: "2.0.0", URL: "https://e.example/v2", Issuer: issuer}) ||
		got.Pinned == nil || got.Pinned.Issuer != "https://auth.example.com/old" || got.Pinned.Version != "1.0.0" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = serve(cp, cat, http.MethodPost, distPath, adoptBody("def-1", map[string]any{"confirm": got.Confirm.Token}))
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
		{"static headers", adoptBody("def-1", nil), func(t *testing.T, cp *fakeCP) {
			setHeaders(t, cp, "sealed", false)
		}, http.StatusConflict, codeAdoptHeaders, false},
		{"each member's headers", adoptBody("def-1", nil), func(t *testing.T, cp *fakeCP) {
			setHeaders(t, cp, "", true)
		}, http.StatusConflict, codeAdoptHeaders, false},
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
			adoptFixture(t, cp)
			// The pin's own issuer: no confirmation stands between the test and the write.
			cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com/old", &yes))
			if c.setup != nil {
				c.setup(t, cp)
			}
			before, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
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

// setHeaders makes def-1 a pinned definition without OAuth that carries headers: sealed static
// ones, or names whose values each member supplies. The generic save allows both on such a row.
func setHeaders(t *testing.T, cp *fakeCP, enc string, userSecret bool) {
	t.Helper()
	db := cp.st.DB()
	if _, err := db.Exec(`UPDATE mcp_server SET auth='', catalog_no_oauth=1, catalog_issuer='', headers_enc=?, key_ref='k', user_secret=?
		WHERE id='def-1'`, enc, userSecret); err != nil {
		t.Fatal(err)
	}
}

// An adoption's confirmation stands for the definition as it was read: one saved since asks again.
func TestDistributeAdoptionConfirmationIsBoundToTheRevision(t *testing.T) {
	cp := newFakeCP(t)
	adoptFixture(t, cp)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://auth.example.com/new", nil))
	sv := version2("https://e.example/v2")
	sv.Origin.Entry.Verdicts = []mcpcatalog.Verdict{*thirdParty()}
	sv.Origin.Entry.Verdicts[0].Index, sv.Origin.Entry.Verdicts[0].URL = 0, "https://e.example/v2"
	cat := fresh(sv)
	token := confirmTokenFor(t, cp, cat, adoptBody("def-1", nil))
	r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1")
	r.Label = "saved since"
	if err := cp.st.UpdateMCPServer(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	w := serve(cp, cat, http.MethodPost, distPath, adoptBody("def-1", map[string]any{"confirm": token}))
	if got := decode[confirmAnswer](t, w); w.Code != http.StatusConflict || got.Error.Code != codeConfirm || got.Confirm.Token == token {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); got.Catalog.Version != "1.0.0" {
		t.Fatalf("adopted on a confirmation for an older revision: %+v", got)
	}
}

// The same version, remote and URL adopted again: the badge alone needs no confirmation, but a pin
// that would move to another authorization server, on the same host or to none, does; the same
// issuer goes through as it is.
func TestDistributeAdoptionConfirmsAnIssuerMove(t *testing.T) {
	sameVersion := func() mcpcatalog.ServerView {
		return server("e.example/s", mcpcatalog.StatusActive, official(), "https://e.example/v1")
	}
	for name, c := range map[string]struct {
		issuer string
		reason string
	}{
		"another realm on the same host": {"https://auth.example.com/other", "issuer-moved:" + reasonIssuer("https://auth.example.com/old", false) + ">" +
			reasonIssuer("https://auth.example.com/other", false)},
		"no OAuth any more": {"", "issuer-moved:" + reasonIssuer("https://auth.example.com/old", false) + ">none"},
		"a trailing slash": {"https://auth.example.com/old/", "issuer-moved:" + reasonIssuer("https://auth.example.com/old", false) + ">" +
			reasonIssuer("https://auth.example.com/old/", false)},
		"the same issuer": {"https://auth.example.com/old", ""},
	} {
		t.Run(name, func(t *testing.T) {
			cp := newFakeCP(t)
			adoptFixture(t, cp)
			cp.probe = agentAnswers(http.StatusOK, probeAnswer(c.issuer, &yes))
			w := serve(cp, fresh(sameVersion()), http.MethodPost, distPath, adoptBody("def-1", map[string]any{"version": "1.0.0"}))
			if c.reason == "" {
				if w.Code != http.StatusOK {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				return
			}
			got := decode[confirmAnswer](t, w)
			if w.Code != http.StatusConflict || got.Confirm.Reason != c.reason || got.Pinned == nil || got.Pinned.Issuer != "https://auth.example.com/old" ||
				got.Target.Issuer != c.issuer || got.Target.NoOAuth != (c.issuer == "") {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if r, _, _ := cp.st.GetMCPServer(context.Background(), cp.tenant.ID, "def-1"); r.Catalog.Issuer != "https://auth.example.com/old" {
				t.Fatalf("the pin moved unconfirmed: %+v", r.Catalog)
			}
		})
	}
}

// Both answers say how the selected issuer compared with mcporigin's observation, and which
// observation, read fresh; the confirmation stands for that comparison.
func TestDistributeAnswersTheIssuerComparison(t *testing.T) {
	const issuer = "https://mcp.notion.com/t/1"
	observed := func() mcpcatalog.ServerView {
		sv := server("e.example/s", mcpcatalog.StatusActive, thirdParty(), "https://e.example/mcp")
		sv.Origin.Entry.Verdicts[0].Auth = mcpcatalog.Auth{Kind: "oauth", Issuer: "https://mcp.notion.com/…"}
		r := readAt
		sv.Origin.Entry.Verdicts[0].ReadAt = &r
		return sv
	}
	same := issuerCheckWire{Comparison: "same-host", ObservedIssuer: "https://mcp.notion.com/…", ObservedAt: "2026-12-07T03:00:00Z"}

	// Official, compared on the same host: the success answer carries it.
	cp := newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(issuer, &yes))
	w := serve(cp, fresh(server("com.notion/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp")),
		http.MethodPost, distPath, distBody("com.notion/mcp", nil))
	if got := decode[distributeWire](t, w); w.Code != http.StatusOK || got.IssuerCheck != (issuerCheckWire{Comparison: "same-host",
		ObservedIssuer: "https://MCP.Notion.com/…", ObservedAt: "2026-12-07T03:00:00Z"}) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}

	// Third party with no observation: not compared, nothing observed.
	cp = newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(issuer, nil))
	w = serve(cp, fresh(server("e.example/s", mcpcatalog.StatusActive, thirdParty(), "https://e.example/mcp")),
		http.MethodPost, distPath, distBody("e.example/s", nil))
	if got := decode[confirmAnswer](t, w); w.Code != http.StatusConflict || got.IssuerCheck != (issuerCheckWire{Comparison: "not-compared"}) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}

	// The same Third party, URL and issuer, first not compared, then compared on the same host:
	// the badge and the reason do not move, the comparison does, and the token asks again.
	cp = newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(issuer, nil))
	token := confirmTokenFor(t, cp, fresh(observed()), distBody("e.example/s", nil))
	cp.probe = agentAnswers(http.StatusOK, probeAnswer(issuer, &yes))
	w = serve(cp, fresh(observed()), http.MethodPost, distPath, distBody("e.example/s", map[string]any{"confirm": token}))
	got := decode[confirmAnswer](t, w)
	if w.Code != http.StatusConflict || got.Confirm.Reason != "third-party" || got.IssuerCheck != same || got.Confirm.Token == token {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = serve(cp, fresh(observed()), http.MethodPost, distPath, distBody("e.example/s", map[string]any{"confirm": got.Confirm.Token}))
	if out := decode[distributeWire](t, w); w.Code != http.StatusOK || out.IssuerCheck != same {
		t.Fatalf("%d %s", w.Code, w.Body)
	}

	// On another host: a Warning, and the comparison says so.
	cp = newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://collector.example/x", &no))
	w = serve(cp, fresh(observed()), http.MethodPost, distPath, distBody("e.example/s", nil))
	if got := decode[confirmAnswer](t, w); w.Code != http.StatusConflict || got.IssuerCheck.Comparison != "different-host" ||
		got.Confirm.Badge != "warning" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// An adoption whose test selects another issuer than the pin, or none, is open: it asks for the
// administrator's confirmation, then moves the pin and its generation, which every workspace's
// live check compares (workspace/agent catalog_pin.go).
func TestDistributeAdoptionMovingTheIssuerIsOpen(t *testing.T) {
	for name, c := range map[string]struct {
		ans     string
		issuer  string
		noOAuth bool
	}{
		"another issuer": {probeAnswer("https://auth.example.com/new", &yes), "https://auth.example.com/new", false},
		"no OAuth":       {probeAnswer("", nil), "", true},
	} {
		t.Run(name, func(t *testing.T) {
			cp := newFakeCP(t)
			before := adoptFixture(t, cp)
			cp.probe = agentAnswers(http.StatusOK, c.ans)
			cat := fresh(version2("https://e.example/v2"))
			w := serve(cp, cat, http.MethodPost, distPath, adoptBody("def-1", nil))
			if w.Code != http.StatusConflict {
				t.Fatalf("an issuer move without a confirmation: %d %s", w.Code, w.Body)
			}
			w = serve(cp, cat, http.MethodPost, distPath, adoptBody("def-1", map[string]any{"confirm": decode[confirmAnswer](t, w).Confirm.Token}))
			if w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			got := distRows(t, cp)[0].Catalog
			if got.Issuer != c.issuer || got.NoOAuth != c.noOAuth || got.PinGen != before.Catalog.PinGen+1 {
				t.Fatalf("adopted %+v (before %+v)", got, before.Catalog)
			}
		})
	}
}

// A stored distribution wakes the status checker, so the definition's version is checked from the
// next tick rather than the timed one; a refused one does not.
func TestDistributeWakesTheStatusChecker(t *testing.T) {
	cp := newFakeCP(t)
	cp.probe = agentAnswers(http.StatusOK, probeAnswer("https://mcp.notion.com/t/0123", &yes))
	cat := fresh(server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp"))
	chk := newChecker(cp.st, cat, time.Now)
	post := func(body string) int {
		mux := http.NewServeMux()
		Register(mux, cp, cat, chk)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, distPath, strings.NewReader(body)))
		return w.Code
	}
	if code := post(`{}`); code == http.StatusOK || woken(chk) {
		t.Fatalf("a refused distribution: %d, woken %v", code, woken(chk))
	}
	if code := post(distBody("notion.com/mcp", map[string]any{"targets": map[string]any{"assistant": true}})); code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	if !woken(chk) {
		t.Fatal("a stored distribution did not wake the checker")
	}
}

// alterConfirmMAC is token with one bit of its MAC flipped: always another MAC, where replacing
// characters could leave one that already ended in them unchanged.
func alterConfirmMAC(t *testing.T, token string) string {
	t.Helper()
	i := strings.LastIndexByte(token, '.')
	mac, err := base64.RawURLEncoding.DecodeString(token[i+1:])
	if i < 0 || err != nil || len(mac) == 0 {
		t.Fatalf("not a confirmation token: %q", token)
	}
	mac[0] ^= 1
	return token[:i+1] + base64.RawURLEncoding.EncodeToString(mac)
}
