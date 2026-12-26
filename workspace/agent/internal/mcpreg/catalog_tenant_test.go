package mcpreg

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// tenantCatalogDef is a tenant definition of the server at base distributed with a catalog
// reference that records issuer (noOAuth: no OAuth).
func tenantCatalogDef(base, issuer string, noOAuth bool) ServerDef {
	ref := secrets.MCPCatalogRef{Registry: "r", Name: "com.example/mcp", Version: "1", URL: base + "/mcp", Issuer: issuer, NoOAuth: noOAuth}
	d := ServerDef{ID: "t-cat", Name: "tenant-catalog", Origin: OriginTenant, Transport: TransportHTTP, URL: base + "/mcp",
		Enabled: true, Targets: Targets{Session: true}, CatalogRef: &ref}
	if !noOAuth {
		d.Auth = AuthOAuth
	}
	return d
}

// pollTenant serves defs as the CP's answer and fetches it, as the poll does.
func pollTenant(t *testing.T, defs ...ServerDef) TenantFetchResult {
	t.Helper()
	serveTenant(t, map[string]any{"servers": defs})
	res, err := fetchTenant()
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// The Control Plane's reference is kept only when it describes the definition it came with; a
// definition whose reference does not is dropped rather than kept unchecked. A plain definition is
// unaffected.
func TestAcceptTenantCatalogRef(t *testing.T) {
	const base = "https://mcp.example"
	good := tenantCatalogDef(base, "https://as.example", false)
	open := tenantCatalogDef(base, "", true)
	open.ID, open.Name = "t-open", "tenant-open"
	plain := tenantDef("wiki")
	kept, dropped := acceptTenant([]ServerDef{good, open, plain})
	if dropped != 0 || len(kept) != 3 || kept[0].CatalogRef == nil || kept[0].CatalogRef.Issuer != "https://as.example" ||
		kept[1].CatalogRef == nil || !kept[1].CatalogRef.NoOAuth || kept[2].CatalogRef != nil {
		t.Fatalf("kept %+v dropped %d", kept, dropped)
	}
	for name, edit := range map[string]func(d *ServerDef){
		"another URL":             func(d *ServerDef) { d.CatalogRef.URL = "https://other.example/mcp" },
		"no name":                 func(d *ServerDef) { d.CatalogRef.Name = " " },
		"no version":              func(d *ServerDef) { d.CatalogRef.Version = "" },
		"no registry":             func(d *ServerDef) { d.CatalogRef.Registry = "" },
		"negative index":          func(d *ServerDef) { d.CatalogRef.RemoteIndex = -1 },
		"lost":                    func(d *ServerDef) { d.CatalogRef.Lost = true },
		"no issuer":               func(d *ServerDef) { d.CatalogRef.Issuer = "" },
		"unusable issuer":         func(d *ServerDef) { d.CatalogRef.Issuer = "https://as.example/?x=1" },
		"issuer and no OAuth":     func(d *ServerDef) { d.CatalogRef.NoOAuth = true },
		"no OAuth with an issuer": func(d *ServerDef) { d.CatalogRef.NoOAuth, d.Auth = true, "" },
		"issuer without OAuth":    func(d *ServerDef) { d.Auth = "" },
		"no OAuth but signs in":   func(d *ServerDef) { d.CatalogRef.Issuer, d.CatalogRef.NoOAuth = "", true },
	} {
		d := tenantCatalogDef(base, "https://as.example", false)
		ref := *d.CatalogRef
		d.CatalogRef = &ref
		edit(&d)
		if kept, dropped := acceptTenant([]ServerDef{d}); dropped != 1 || len(kept) != 0 {
			t.Errorf("%s: kept %+v", name, kept)
		}
	}
}

// A sign-in to a tenant definition whose server now names another issuer than the reference
// records stops before anything is registered or kept, with the code that says the administrator
// confirms. The member cannot confirm it.
func TestTenantCatalogSignInStopsForTheAdministrator(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	for _, c := range []struct {
		issuer  string
		noOAuth bool
	}{{"https://as.other.example", false}, {"", true}} {
		pollTenant(t, tenantCatalogDef(f.url(""), c.issuer, c.noOAuth))
		_, err := StartOAuth(context.Background(), "t-cat", startReq(nil))
		var oe *OAuthError
		if !errors.As(err, &oe) || oe.Code != OAuthErrCatalogIssuerChangedTenant || oe.Issuer != f.url("") || oe.Status != http.StatusConflict {
			t.Fatalf("recorded %q noOAuth %v: start = %v", c.issuer, c.noOAuth, err)
		}
		if !strings.Contains(oe.Message, "administrator") {
			t.Errorf("message %q", oe.Message)
		}
	}
	if n, p := len(f.regs), pendingAuthCount(); n != 0 || p != 0 {
		t.Errorf("a stopped sign-in made %d registrations and kept %d states", n, p)
	}
	_, err := ConfirmCatalogIssuer(context.Background(), "t-cat", f.url(""))
	wantCode(t, err, OAuthErrNotCatalog)

	pollTenant(t, tenantCatalogDef(f.url(""), f.url("/"), false))
	if _, err := StartOAuth(context.Background(), "t-cat", startReq(nil)); err != nil {
		t.Errorf("the recorded issuer = %v, want the sign-in to start", err)
	}
}

// A poll whose reference names another issuer ends the definition's own grants made anywhere
// else, and keeps one at the new issuer; a grant at the old one is not used even before that.
func TestTenantPollMovingTheIssuerEndsItsOtherGrants(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	pollTenant(t, tenantCatalogDef(f.url(""), "https://as.old.example", false))
	plantGrant(t, "t-cat", "https://as.old.example", f.url("/mcp"))
	plantGrant(t, "t-cat", f.url(""), f.url("/mcp"))

	res := pollTenant(t, tenantCatalogDef(f.url(""), f.url(""), false))
	if len(res.EndedOAuth) != 1 || !res.EndedOAuth[0].IssuerMoved || !res.EndedOAuth[0].Catalog {
		t.Fatalf("ended %+v", res.EndedOAuth)
	}
	if g := currentGrant("t-cat"); g == nil || g.Issuer != f.url("") {
		t.Errorf("grant in use after the poll: %+v", g)
	}
	if err := EndTenantSignIn(context.Background(), res.EndedOAuth[0]); err != nil {
		t.Fatal(err)
	}
	s, _ := secrets.Load()
	if len(s.MCPOAuth) != 1 || s.MCPOAuth[0].Issuer != f.url("") {
		t.Errorf("grants after the move: %+v", s.MCPOAuth)
	}

	// An unchanged reference, and one only another spelling of the same issuer, end nothing.
	if res := pollTenant(t, tenantCatalogDef(f.url(""), f.url("/"), false)); len(res.EndedOAuth) != 0 {
		t.Errorf("same issuer ended %+v", res.EndedOAuth)
	}
}

// What counts as the reference moving to another authorization server.
func TestCatalogIssuerMoved(t *testing.T) {
	a := &secrets.MCPCatalogRef{Issuer: "https://as.example"}
	for _, c := range []struct {
		prev, next *secrets.MCPCatalogRef
		moved      bool
	}{
		{a, &secrets.MCPCatalogRef{Issuer: "https://as.example/"}, false},
		{a, &secrets.MCPCatalogRef{Issuer: "https://as.other.example"}, true},
		{a, &secrets.MCPCatalogRef{NoOAuth: true}, true},
		{&secrets.MCPCatalogRef{NoOAuth: true}, a, true},
		{&secrets.MCPCatalogRef{NoOAuth: true}, &secrets.MCPCatalogRef{NoOAuth: true}, false},
		{nil, a, true},
		{a, nil, false},
	} {
		if got := catalogIssuerMoved(c.prev, c.next); got != c.moved {
			t.Errorf("%+v -> %+v: moved %v", c.prev, c.next, got)
		}
	}
}

// A poll whose answer carries a pinned definition at the same URL without its reference keeps the
// reference: only a URL change makes it plain. A definition that never had one stays plain.
func TestTenantPollKeepsAPinItsAnswerLacks(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	pollTenant(t, tenantCatalogDef(f.url(""), "https://as.other.example", false))
	plain := tenantCatalogDef(f.url(""), "", false)
	plain.CatalogRef = nil
	if res := pollTenant(t, plain); len(res.EndedOAuth) != 0 || res.Dropped != 0 {
		t.Errorf("ended %+v dropped %d", res.EndedOAuth, res.Dropped)
	}
	_, err := StartOAuth(context.Background(), "t-cat", startReq(nil))
	wantCode(t, err, OAuthErrCatalogIssuerChangedTenant)

	// Kept, the reference must still fit: a definition that left OAuth is dropped.
	noAuth := plain
	noAuth.Auth = ""
	if res := pollTenant(t, noAuth); res.Dropped != 1 || res.Servers != 0 {
		t.Errorf("a kept pin that no longer fits: %+v", res)
	}

	// Another URL is another server: plain from now on.
	pollTenant(t, tenantCatalogDef(f.url(""), "https://as.other.example", false))
	moved := plain
	moved.URL = f.url("/mcp?v=2")
	pollTenant(t, moved)
	if d, err := Get("t-cat"); err != nil || d.CatalogRef != nil {
		t.Fatalf("re-pointed: %+v %v", d.CatalogRef, err)
	}
	// The re-pointing ended the pin: back at the first URL, still plain.
	pollTenant(t, plain)
	if d, err := Get("t-cat"); err != nil || d.CatalogRef != nil {
		t.Fatalf("back at the first URL: %+v %v", d.CatalogRef, err)
	}

	// A legacy definition with no reference before stays plain.
	legacy := tenantDef("wiki")
	pollTenant(t, legacy)
	if d, _ := Get(legacy.ID); d.CatalogRef != nil {
		t.Errorf("a legacy definition gained %+v", d.CatalogRef)
	}
}

// A poll that changes a catalog definition's reference ends the sign-ins prepared before it, even
// when a later poll puts the same reference back: they were checked against a definition that
// went away meanwhile.
func TestTenantPollEndsSignInsPreparedBeforeIt(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	def := tenantCatalogDef(f.url(""), f.url(""), false)
	pollTenant(t, def)
	req := startReq(nil)
	mustStart(t, "t-cat", req)
	moved := tenantCatalogDef(f.url(""), "https://as.other.example", false)
	pollTenant(t, moved)
	pollTenant(t, def)
	_, err := CompleteOAuth(context.Background(), "t-cat", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	var oe *OAuthError
	if !errors.As(err, &oe) || (oe.Code != OAuthErrStateMismatch && oe.Code != OAuthErrStateUnknown) {
		t.Errorf("callback after the reference moved and came back = %v", err)
	}
	if n := f.tokenCount(); n != 0 {
		t.Errorf("%d token requests for a sign-in prepared before the reference changed", n)
	}
}

// defsChanged lists what a poll changes that a sign-in or bearer in flight was checked against.
func TestDefsChanged(t *testing.T) {
	const base = "https://mcp.example"
	a := tenantCatalogDef(base, "https://as.example", false)
	b := tenantDef("wiki")
	gone := tenantCatalogDef(base, "https://as.example", false)
	gone.ID = "t-gone"
	moved := a
	r := *a.CatalogRef
	r.Version = "2"
	moved.CatalogRef = &r
	if got := defsChanged([]ServerDef{a, b}, []ServerDef{a, b}); len(got) != 0 {
		t.Errorf("unchanged: %v", got)
	}
	if got := defsChanged([]ServerDef{a, b, gone}, []ServerDef{moved, b}); strings.Join(got, ",") != "t-cat,t-gone" {
		t.Errorf("changed: %v", got)
	}
	pinned := b
	pr := *a.CatalogRef
	pinned.CatalogRef = &pr
	client := a
	client.OAuthClient = &secrets.MCPTenantClient{Issuer: "https://as.example", ClientID: "c2"}
	renamed := b
	renamed.Name = "wiki2"
	if got := defsChanged([]ServerDef{a, b}, []ServerDef{client, pinned}); strings.Join(got, ",") != "t-cat,t-wiki" {
		t.Errorf("client and plain-to-pinned: %v", got)
	}
	if got := defsChanged([]ServerDef{b}, []ServerDef{renamed}); len(got) != 0 {
		t.Errorf("a rename: %v", got)
	}
}

// The probe answers what the add would record and stores nothing. An issuer on another host
// than mcporigin observed is answered, not refused; nothing to compare is said so.
func TestProbeFromCatalog(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	for _, c := range []struct {
		observed         string
		compared, agrees bool
	}{
		{strings.Replace(f.url("/…"), "127.0.0.1", "127.0.0.1.", 1), true, true},
		{"https://as.elsewhere.example/…", true, false},
		{"", false, false},
	} {
		res, err := ProbeFromCatalog(context.Background(), CatalogProbeRequest{URL: f.url("/mcp"), ObservedIssuer: c.observed})
		if err != nil {
			t.Fatalf("observed %q: %v", c.observed, err)
		}
		if res.Issuer != f.url("") || res.NoOAuth || res.IssuerCompared != c.compared || res.IssuerHostAgrees != c.agrees ||
			res.Probe.OAuthCheck != OAuthCheckIssuer || strings.Join(res.EgressHosts, ",") != "127.0.0.1" {
			t.Errorf("observed %q: %+v", c.observed, res)
		}
	}

	g := newGoogleFake(t)
	g.prm = ""
	res, err := ProbeFromCatalog(context.Background(), CatalogProbeRequest{URL: g.url("/mcp"), ObservedIssuer: "https://as.example/"})
	if err != nil || !res.NoOAuth || res.Issuer != "" || res.IssuerCompared || res.Probe.OAuthCheck != OAuthCheckNone {
		t.Errorf("no OAuth: %+v %v", res, err)
	}

	broken := newOAuthFake(t)
	broken.challenge = `Bearer resource_metadata="%PRM%"`
	broken.raw["/prm"] = "not json"
	_, err = ProbeFromCatalog(context.Background(), CatalogProbeRequest{URL: broken.url("/mcp")})
	var ce *CatalogError
	if !errors.As(err, &ce) || ce.Code != CatalogErrProbe || ce.Status != http.StatusConflict {
		t.Errorf("inconclusive = %v", err)
	}
	_, err = ProbeFromCatalog(context.Background(), CatalogProbeRequest{URL: f.url("/mcp"), Headers: map[string]string{"X-Key": "v"}})
	if !errors.As(err, &ce) || ce.Code != CatalogErrHeadersWithOAuth {
		t.Errorf("headers with OAuth = %v", err)
	}
	if _, err = ProbeFromCatalog(context.Background(), CatalogProbeRequest{}); !errors.As(err, &ce) || ce.Code != CatalogErrInvalid {
		t.Errorf("no URL = %v", err)
	}
	if got := storedMCP(t); len(got) != 0 {
		t.Errorf("a probe stored %+v", got)
	}
}

// tenantAnswer stands in for the CP's GET /internal/mcp-servers with an answer the test changes
// (set), from any goroutine.
func tenantAnswer(t *testing.T) (set func(defs ...ServerDef)) {
	t.Helper()
	var mu sync.Mutex
	var cur []ServerDef
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defs := append([]ServerDef(nil), cur...)
		mu.Unlock()
		if answerCatalogPin(w, r, defs) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": defs})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_MCP_TOKEN", "tok")
	return func(defs ...ServerDef) {
		mu.Lock()
		cur = defs
		mu.Unlock()
	}
}

// A sign-in started at a plain tenant definition ends when a poll pins it to a catalog issuer
// while the browser is away: no token is asked for.
func TestTenantPollPinningAPlainDefinitionEndsItsSignIn(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	plain := tenantCatalogDef(f.url(""), "", false)
	plain.CatalogRef = nil
	pollTenant(t, plain)
	req := startReq(nil)
	mustStart(t, "t-cat", req)
	pollTenant(t, tenantCatalogDef(f.url(""), f.url(""), false))
	_, err := CompleteOAuth(context.Background(), "t-cat", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	var oe *OAuthError
	if !errors.As(err, &oe) || (oe.Code != OAuthErrStateMismatch && oe.Code != OAuthErrStateUnknown) {
		t.Errorf("callback after the pin = %v", err)
	}
	if n := f.tokenCount(); n != 0 {
		t.Errorf("%d token requests", n)
	}
}

// A poll whose cache write fails changes nothing, so it ends no sign-in either.
func TestTenantPollThatFailsToWriteEndsNoSignIn(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	pollTenant(t, tenantCatalogDef(f.url(""), f.url(""), false))
	before := catalogGate("t-cat").gen
	old := tenantCacheWrite
	tenantCacheWrite = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	t.Cleanup(func() { tenantCacheWrite = old })
	serveTenant(t, map[string]any{"servers": []ServerDef{tenantCatalogDef(f.url(""), "https://as.other.example", false)}})
	if _, err := fetchTenant(); err == nil {
		t.Fatal("the failed write was not reported")
	}
	if g := catalogGate("t-cat"); g.gen != before {
		t.Errorf("generation %d -> %d after a write that failed", before, g.gen)
	}
}

// The cleanup a poll queued for a moved issuer judges grants by the reference the definition has
// when it runs: a later poll's issuer and a grant made there are kept, and a sign-in open there is
// not ended.
func TestDelayedIssuerCleanupKeepsALaterPin(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	pollTenant(t, tenantCatalogDef(f.url(""), "https://as.a.example", false))
	plantGrant(t, "t-cat", "https://as.a.example", f.url("/mcp"))
	res := pollTenant(t, tenantCatalogDef(f.url(""), "https://as.b.example", false))
	if len(res.EndedOAuth) != 1 {
		t.Fatalf("ended %+v", res.EndedOAuth)
	}
	queued := res.EndedOAuth[0]
	pollTenant(t, tenantCatalogDef(f.url(""), f.url(""), false))
	plantGrant(t, "t-cat", f.url(""), f.url("/mcp"))
	req := startReq(nil)
	mustStart(t, "t-cat", req)

	if err := EndTenantSignIn(context.Background(), queued); err != nil {
		t.Fatal(err)
	}
	s, _ := secrets.Load()
	if len(s.MCPOAuth) != 1 || s.MCPOAuth[0].Issuer != f.url("") {
		t.Errorf("grants after the delayed cleanup: %+v", s.MCPOAuth)
	}
	if pendingAuthCount() != 1 {
		t.Errorf("the cleanup ended the sign-in open at the current issuer")
	}
}

// A renewal reads the definition under its gate: a grant a poll's pin no longer allows is not
// renewed, and no refresh token is sent.
func TestRenewalAfterAPinIsNotSent(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	plain := tenantCatalogDef(f.url(""), "", false)
	plain.CatalogRef = nil
	pollTenant(t, plain)
	plantGrant(t, "t-cat", f.url(""), f.url("/mcp")) // expired: ExpiresAt 0
	pollTenant(t, tenantCatalogDef(f.url(""), "https://as.other.example", false))
	if _, _, _, err := refreshGrantGen(context.Background(), "t-cat", ""); err == nil {
		t.Error("a grant at the old issuer was renewed")
	}
	if n := f.tokenCount(); n != 0 {
		t.Errorf("%d token requests", n)
	}
}

// A bearer chosen before a poll pins its definition elsewhere is not sent, on the first attempt or
// on the retry after a 401; the relay answers that the sign-in changed.
func TestRelayFencesTheBearerAgainstAPoll(t *testing.T) {
	for _, tc := range []struct {
		retry, move bool
	}{{false, false}, {true, false}, {false, true}} {
		retry := tc.retry
		up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
			if retry && n == 0 {
				http.Error(w, "expired", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
		})
		e := newRelayEnv(t, up)
		set := tenantAnswer(t)
		def := tenantCatalogDef(up.srv.URL, e.as.url(""), false)
		set(def)
		if _, err := fetchTenant(); err != nil {
			t.Fatal(err)
		}
		now := time.Now().Unix()
		if err := secrets.Update(func(s *secrets.Data) error {
			s.MCPOAuth = append(s.MCPOAuth, secrets.MCPOAuthGrant{ServerID: "t-cat", Issuer: e.as.url(""), Registration: OAuthRegDCR,
				ClientID: "c", TokenAuth: "none", TokenEndpoint: e.as.url("/token"), Resource: def.URL,
				AccessToken: "tok-tenant", RefreshToken: "rt-tenant", ExpiresAt: now + 3600, ConnectedAt: now})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var sends atomic.Int32
		old := beforeFencedSend
		beforeFencedSend = func(id string) {
			if id != "t-cat" {
				return
			}
			// The pin moves before the first send, or before the retry's.
			if n := sends.Add(1); (!retry && n == 1) || (retry && n == 2) {
				next := tenantCatalogDef(up.srv.URL, "https://as.other.example", false)
				if tc.move {
					// Same issuer, another address: the grant no longer serves it.
					next = tenantCatalogDef(up.srv.URL, e.as.url(""), false)
					next.URL = up.srv.URL + "/other"
					next.CatalogRef.URL = next.URL
				}
				set(next)
				_, _ = fetchTenant()
			}
		}
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
		resp := e.do(http.MethodPost, relayPathPrefix+"t-cat", strings.NewReader(body), nil)
		text := readAll(t, resp)
		beforeFencedSend = old
		want := 0
		if retry {
			want = 1
		}
		if up.count() != want || resp.StatusCode != http.StatusBadGateway || !strings.Contains(text, "changed") {
			t.Errorf("retry %v: upstream saw %d calls, relay answered %d %s", retry, up.count(), resp.StatusCode, text)
		}
	}
}

// For a catalog definition the client must be the one its reference's issuer names exactly, for a
// new sign-in and for a grant carried from before the pin; a pinned definition is never a group's
// peer or member, and a group's grant does not serve it.
func TestCatalogPinRulesForTenantClientsAndPeers(t *testing.T) {
	c := &secrets.MCPTenantClient{Issuer: "https://as.example/realm/", ClientID: "c"}
	d := tenantCatalogDef("https://mcp.example", "https://as.example/realm", false)
	d.OAuthClient = c
	srv := OAuthServer{Issuer: "https://as.example/realm"}
	if _, ok := tenantClient(d, srv); ok {
		t.Error("a client at /realm/ was taken for a catalog definition pinned to /realm")
	}
	plain := d
	plain.CatalogRef = nil
	if _, ok := tenantClient(plain, srv); !ok {
		t.Error("a plain definition lost its client")
	}
	carried := &secrets.MCPOAuthGrant{ServerID: d.ID, Issuer: "https://as.example/realm", Registration: OAuthRegTenant,
		ClientID: "c", TokenAuth: tokenAuthCP, Resource: d.URL, Members: []secrets.MCPOAuthGrantMember{{ServerID: d.ID, Resource: d.URL}}}
	c.Confidential = true
	if grantApplies(carried, d) {
		t.Error("a carried tenant grant whose client is at /realm/ serves a definition pinned to /realm")
	}
	if !grantApplies(carried, plain) {
		t.Error("a plain definition lost its carried grant")
	}

	client := &secrets.MCPTenantClient{Issuer: "https://as.example", ClientID: "c"}
	reg := Registry{Servers: []ServerDef{
		{ID: "a", Origin: OriginTenant, Transport: TransportHTTP, URL: "https://a.example/mcp", Auth: AuthOAuth, Enabled: true, OAuthClient: client},
		{ID: "b", Origin: OriginTenant, Transport: TransportHTTP, URL: "https://b.example/mcp", Auth: AuthOAuth, Enabled: true, OAuthClient: client,
			CatalogRef: &secrets.MCPCatalogRef{Registry: "r", Name: "n", Version: "1", URL: "https://b.example/mcp", Issuer: "https://as.example"}},
		{ID: "c", Origin: OriginTenant, Transport: TransportHTTP, URL: "https://c.example/mcp", Auth: AuthOAuth, Enabled: true, OAuthClient: client},
	}}
	peers, ok := groupPeers(reg, reg.Servers[0])
	if !ok || len(peers) != 1 || peers[0].ID != "c" {
		t.Errorf("peers %+v", peers)
	}
	group := grantGroup(reg.Servers[0])
	if memberStillValid(reg, secrets.MCPOAuthGrantMember{ServerID: "b", Resource: "https://b.example/mcp"}, group) {
		t.Error("a pinned member is still valid")
	}
	if !memberStillValid(reg, secrets.MCPOAuthGrantMember{ServerID: "c", Resource: "https://c.example/mcp"}, group) {
		t.Error("a plain member is not valid")
	}
	shared := &secrets.MCPOAuthGrant{ServerID: "a", Issuer: "https://as.example", Group: group, Registration: OAuthRegTenant, ClientID: "c"}
	if grantApplies(shared, reg.Servers[1]) || !grantApplies(shared, reg.Servers[2]) {
		t.Error("a group's grant serves a pinned definition, or not a plain one")
	}
	if shareStartable(reg, reg.Servers[1]) {
		t.Error("a pinned definition starts a shared sign-in")
	}
}

// A peer the tenant pins while a shared sign-in is open is not in the token request, and the grant
// does not serve it.
func TestPeerPinnedDuringASharedSignInIsLeftOut(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c, "s:a")
	b := grantSetDef("t-b", f.url("/b/mcp"), c, "s:b")
	distributeSet(t, a, b)
	req := startReq(nil)
	_, q := mustStart(t, "t-a", req)
	if got := sorted(q["resource"]); len(got) != 2 {
		t.Fatalf("authorization resources = %v", got)
	}
	pinned := b
	pinned.CatalogRef = &secrets.MCPCatalogRef{Registry: "r", Name: "n", Version: "1", URL: b.URL, Issuer: f.url("")}
	distributeSet(t, a, pinned)
	if _, err := CompleteOAuth(context.Background(), "t-a", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")}); err != nil {
		t.Fatal(err)
	}
	if n := f.tokenCount(); n != 1 {
		t.Fatalf("%d token requests", n)
	}
	if got := f.tokens[0]["resource"]; !reflect.DeepEqual(got, []string{a.URL}) {
		t.Errorf("token resources = %v", got)
	}
	if st := statusOf(t, "t-b"); st.State == OAuthStateConnected {
		t.Errorf("the pinned peer is served by the group's grant: %+v", st)
	}
	if st := statusOf(t, "t-a"); st.State != OAuthStateConnected {
		t.Errorf("t-a: %+v", st)
	}
}

// A pinned definition signs in alone: its sign-in asks for no peer of its group.
func TestPinnedDefinitionSignsInAlone(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	c := publicClient(f)
	a := grantSetDef("t-a", f.url("/mcp"), c, "s:a")
	a.CatalogRef = &secrets.MCPCatalogRef{Registry: "r", Name: "n", Version: "1", URL: a.URL, Issuer: f.url("")}
	b := grantSetDef("t-b", f.url("/b/mcp"), c, "s:b")
	distributeSet(t, a, b)
	serveTenant(t, map[string]any{"servers": []ServerDef{a, b}}) // the live pin
	_, q := signInVia(t, f, "t-a")
	if got := q["resource"]; !reflect.DeepEqual(got, []string{a.URL}) {
		t.Errorf("authorization resources = %v", got)
	}
	if got := f.tokens[0]["resource"]; !reflect.DeepEqual(got, []string{a.URL}) {
		t.Errorf("token resources = %v", got)
	}
	if st := statusOf(t, "t-a"); st.State != OAuthStateConnected {
		t.Errorf("t-a: %+v", st)
	}
}

// A pin is kept while its definition is absent from the answer or refused, and across a restart:
// the definition coming back at the same URL without a reference is pinned as before.
func TestTenantPinOutlivesAnAbsentOrRefusedPoll(t *testing.T) {
	for _, middle := range []string{"absent", "refused"} {
		withTempHome(t)
		resetOAuthState(t)
		f := newASFake(t, nil)
		pollTenant(t, tenantCatalogDef(f.url(""), "https://as.b.example", false))
		switch middle {
		case "absent":
			pollTenant(t, tenantDef("wiki"))
		case "refused":
			bad := tenantCatalogDef(f.url(""), "https://as.b.example", false)
			bad.CatalogRef.Version = ""
			if res := pollTenant(t, bad); res.Dropped != 1 {
				t.Fatalf("refused: %+v", res)
			}
		}
		restartInMemory() // a restart: only the files remain
		plain := tenantCatalogDef(f.url(""), "", false)
		plain.CatalogRef = nil
		pollTenant(t, plain)
		d, err := Get("t-cat")
		if err != nil || d.CatalogRef == nil || d.CatalogRef.Issuer != "https://as.b.example" {
			t.Fatalf("%s: restored as %+v (%v)", middle, d.CatalogRef, err)
		}
		plantGrant(t, "t-cat", f.url(""), d.URL)
		if g := currentGrant("t-cat"); g != nil {
			t.Errorf("%s: a grant at the old issuer serves the restored definition", middle)
		}
	}
}

// A sign-in whose discovery ran before a poll pinned the definition, at the very issuer it found,
// is stale: nothing is registered on that attempt.
func TestStartOAuthRefusesAPinMadeDuringDiscovery(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	plain := tenantCatalogDef(f.url(""), "", false)
	plain.CatalogRef = nil
	pollTenant(t, plain)
	serveTenant(t, map[string]any{"servers": []ServerDef{tenantCatalogDef(f.url(""), f.url(""), false)}})
	old := startDiscovered
	startDiscovered = func() {
		if _, err := fetchTenant(); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { startDiscovered = old })
	_, err := StartOAuth(context.Background(), "t-cat", startReq(nil))
	wantCode(t, err, OAuthErrStateMismatch)
	if n := len(f.regs); n != 0 {
		t.Errorf("%d registrations", n)
	}
}

// The grants an issuer move ends leave the store with the move: the original grant at A does not
// serve again after A->B->A, before the cleanup or after a restart, and one made at A after the
// move stays through the cleanup.
func TestIssuerMoveEndsTheOriginalGrantAtOnce(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	pollTenant(t, tenantCatalogDef(f.url(""), f.url(""), false))
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, secrets.MCPOAuthGrant{ServerID: "t-cat", Issuer: f.url(""), Registration: OAuthRegDCR,
			ClientID: "c", TokenAuth: "none", TokenEndpoint: f.url("/token"), RevocationEndpoint: f.url("/revoke"),
			Resource: f.url("/mcp"), AccessToken: "at-old", RefreshToken: "rt-old", ConnectedAt: 1})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res := pollTenant(t, tenantCatalogDef(f.url(""), "https://as.b.example", false))
	if len(res.EndedOAuth) != 1 || len(res.EndedOAuth[0].Removed) != 1 {
		t.Fatalf("ended %+v", res.EndedOAuth)
	}
	queued := res.EndedOAuth[0]
	again := pollTenant(t, tenantCatalogDef(f.url(""), f.url(""), false))
	for _, e := range again.EndedOAuth {
		if len(e.Removed) != 0 {
			t.Errorf("the move back removes %d grants", len(e.Removed))
		}
	}
	if g := currentGrant("t-cat"); g != nil {
		t.Errorf("the original grant serves again after A->B->A: %+v", g)
	}
	restartInMemory() // a restart before the cleanup ran
	if g := currentGrant("t-cat"); g != nil {
		t.Errorf("the original grant serves after a restart: %+v", g)
	}
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, secrets.MCPOAuthGrant{ServerID: "t-cat", Issuer: f.url(""), Registration: OAuthRegDCR,
			ClientID: "c", TokenAuth: "none", TokenEndpoint: f.url("/token"), Resource: f.url("/mcp"),
			AccessToken: "at-new", RefreshToken: "rt-new", ConnectedAt: 2})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := EndTenantSignIn(context.Background(), queued); err != nil {
		t.Fatal(err)
	}
	s, _ := secrets.Load()
	if len(s.MCPOAuth) != 1 || s.MCPOAuth[0].AccessToken != "at-new" {
		t.Errorf("grants after the cleanup: %+v", s.MCPOAuth)
	}
	f.mu.Lock()
	revoked := len(f.revokes)
	f.mu.Unlock()
	if revoked != 0 { // the pin moved: nothing goes to the issuer it left
		t.Errorf("%d revocations of the removed grant", revoked)
	}
}

// A poll whose cache write fails puts back the grants it took out for an issuer move.
func TestFailedPollKeepsTheGrantsItWouldEnd(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	pollTenant(t, tenantCatalogDef(f.url(""), f.url(""), false))
	plantGrant(t, "t-cat", f.url(""), f.url("/mcp"))
	old := tenantCacheWrite
	tenantCacheWrite = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	t.Cleanup(func() { tenantCacheWrite = old })
	serveTenant(t, map[string]any{"servers": []ServerDef{tenantCatalogDef(f.url(""), "https://as.other.example", false)}})
	if _, err := fetchTenant(); err == nil {
		t.Fatal("the failed write was not reported")
	}
	if g := currentGrant("t-cat"); g == nil {
		t.Error("the grant was lost with a poll that was not applied")
	}
}

// A poll that pins the definition while its code is being exchanged ends the sign-in before the
// grant is stored: the token is revoked rather than kept.
func TestTenantPollDuringTheExchangeStoresNoGrant(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	set := tenantAnswer(t)
	plain := tenantCatalogDef(f.url(""), "", false)
	plain.CatalogRef = nil
	set(plain)
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	req := startReq(nil)
	mustStart(t, "t-cat", req)
	polled := make(chan struct{})
	f.tokenReply = func(int, url.Values) (int, string) {
		set(tenantCatalogDef(f.url(""), f.url(""), false))
		go func() {
			defer close(polled)
			_, _ = fetchTenant()
		}()
		// The poll waits for the exchange's read side; once it waits, the store's read side
		// queues behind it.
		time.Sleep(100 * time.Millisecond)
		return http.StatusOK, `{"access_token":"at","token_type":"Bearer","refresh_token":"rt","expires_in":3600}`
	}
	_, err := CompleteOAuth(context.Background(), "t-cat", CompleteRequest{State: req.State, Code: "c", Iss: f.url("")})
	<-polled
	if err == nil {
		t.Error("the sign-in was completed across the poll")
	}
	if s, _ := secrets.Load(); len(s.MCPOAuth) != 0 {
		t.Errorf("stored %+v", s.MCPOAuth)
	}
}

// relayTenantEnv is a relay with the tenant catalog definition t-cat signed in at the relay env's
// authorization server, the tenant's answer settable with set.
func relayTenantEnv(t *testing.T, h func(w http.ResponseWriter, r *http.Request, n int)) (e *relayEnv, up *upstream, set func(defs ...ServerDef), def ServerDef) {
	t.Helper()
	up = newUpstream(t, h)
	e = newRelayEnv(t, up)
	set = tenantAnswer(t)
	def = tenantCatalogDef(up.srv.URL, e.as.url(""), false)
	set(def)
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, secrets.MCPOAuthGrant{ServerID: "t-cat", Issuer: e.as.url(""), Registration: OAuthRegDCR,
			ClientID: "c", TokenAuth: "none", TokenEndpoint: e.as.url("/token"), Resource: def.URL,
			AccessToken: "tok-tenant", RefreshToken: "rt-tenant", ExpiresAt: now + 3600, ConnectedAt: now})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return e, up, set, def
}

// pollWithin applies the tenant's answer, failing the test when that takes more than d.
func pollWithin(t *testing.T, d time.Duration) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := fetchTenant()
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("poll: %v", err)
		}
	case <-time.After(d):
		t.Fatal("the poll waited for a call that does not answer")
	}
}

// A server that never answers does not hold a change of its definition: the poll that pins it
// elsewhere cuts the call still waiting for its answer, a later tenant update goes through too,
// and the CLI is told the sign-in changed.
func TestTenantChangeCutsACallWaitingForItsAnswer(t *testing.T) {
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	e, _, set, def := relayTenantEnv(t, func(w http.ResponseWriter, r *http.Request, n int) {
		arrived <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	type answer struct {
		code int
		body string
	}
	got := make(chan answer, 1)
	go func() {
		resp := e.do(http.MethodPost, relayPathPrefix+"t-cat", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`), nil)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		got <- answer{resp.StatusCode, string(b)}
	}()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the call did not reach the server")
	}
	set(tenantCatalogDef(strings.TrimSuffix(def.URL, "/mcp"), "https://as.other.example", false))
	pollWithin(t, 3*time.Second)
	if d, _ := Get("t-cat"); d.CatalogRef == nil || d.CatalogRef.Issuer != "https://as.other.example" {
		t.Errorf("the pin was not applied: %+v", d.CatalogRef)
	}
	set(tenantCatalogDef(strings.TrimSuffix(def.URL, "/mcp"), "https://as.other.example", false), tenantDef("wiki"))
	pollWithin(t, 3*time.Second)
	select {
	case a := <-got:
		if a.code != http.StatusBadGateway || !strings.Contains(a.body, "changed") {
			t.Errorf("the CLI was answered %d %s", a.code, a.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the CLI was never answered")
	}
}

// A call whose answer is already streaming is not cut by a change: the stream is read without the
// gate.
func TestTenantChangeLeavesAStreamingAnswer(t *testing.T) {
	next := make(chan struct{})
	e, _, set, def := relayTenantEnv(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-next:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n")
	})
	resp := e.do(http.MethodPost, relayPathPrefix+"t-cat", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`),
		map[string]string{"Accept": "application/json, text/event-stream"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("relay answered %d", resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	if _, err := br.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	set(tenantCatalogDef(strings.TrimSuffix(def.URL, "/mcp"), "https://as.other.example", false))
	pollWithin(t, 3*time.Second)
	close(next)
	rest, err := io.ReadAll(br)
	if err != nil || !strings.Contains(string(rest), `"result"`) {
		t.Errorf("the stream was cut: %q %v", rest, err)
	}
}

// A change that starts after a send's check, before the send is registered, is not left waiting
// for it: the send is not made.
func TestTenantChangeBetweenTheCheckAndTheSend(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	e, up, set, def := relayTenantEnv(t, func(w http.ResponseWriter, r *http.Request, n int) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	polled := make(chan error, 1)
	old := fencedSendChecked
	fencedSendChecked = func(id string) {
		if id != "t-cat" {
			return
		}
		// The pin moves after the Control Plane confirmed it for this call, and the poll that
		// brings the move lands between the check and the send.
		set(tenantCatalogDef(strings.TrimSuffix(def.URL, "/mcp"), "https://as.other.example", false))
		go func() {
			_, err := fetchTenant()
			polled <- err
		}()
		g := catalogGate(id)
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			g.sendMu.Lock()
			w := g.writers
			g.sendMu.Unlock()
			if w > 0 {
				return
			}
		}
		t.Error("the poll never asked for the write side")
	}
	cleanupAfterRelays(t, func() { fencedSendChecked = old })
	type answer struct {
		code int
		body string
	}
	got := make(chan answer, 1)
	go func() {
		resp := e.do(http.MethodPost, relayPathPrefix+"t-cat", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`), nil)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		got <- answer{resp.StatusCode, string(b)}
	}()
	var a answer
	select {
	case a = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the send was made and waits for its answer")
	}
	fencedSendChecked = old
	select {
	case err := <-polled:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the poll waited for the send")
	}
	if up.count() != 0 || a.code != http.StatusBadGateway {
		t.Errorf("upstream saw %d calls, relay answered %d %s", up.count(), a.code, a.body)
	}
}

// A change of a catalog definition's issuer and tenant client together ends the grants it found:
// a sign-in completed after the poll, and one still open, survive the delayed cleanup.
func TestCatalogClientAndIssuerChangeKeepsALaterSignIn(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	before := tenantCatalogDef(f.url(""), "https://as.a.example", false)
	before.OAuthClient = &secrets.MCPTenantClient{Issuer: "https://as.a.example", ClientID: "corp-a"}
	pollTenant(t, before)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCPOAuth = append(s.MCPOAuth, secrets.MCPOAuthGrant{ServerID: "t-cat", Issuer: "https://as.a.example", Registration: OAuthRegTenant,
			ClientID: "corp-a", TokenAuth: "none", TokenEndpoint: f.url("/token"), RevocationEndpoint: f.url("/revoke"),
			Resource: f.url("/mcp"), AccessToken: "at-old", RefreshToken: "rt-old", ConnectedAt: 1})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	after := tenantCatalogDef(f.url(""), f.url(""), false)
	after.OAuthClient = &secrets.MCPTenantClient{Issuer: f.url(""), ClientID: "corp-b"}
	res := pollTenant(t, after)
	if len(res.EndedOAuth) != 1 || !res.EndedOAuth[0].Catalog || len(res.EndedOAuth[0].Removed) != 1 {
		t.Fatalf("ended %+v", res.EndedOAuth)
	}
	if s, _ := secrets.Load(); len(s.MCPOAuth) != 0 {
		t.Fatalf("the old grant is still stored: %+v", s.MCPOAuth)
	}
	mustStart(t, "t-cat", startReq(nil))
	plantGrant(t, "t-cat", f.url(""), f.url("/mcp"))
	if err := EndTenantSignIn(context.Background(), res.EndedOAuth[0]); err != nil {
		t.Fatal(err)
	}
	if s, _ := secrets.Load(); len(s.MCPOAuth) != 1 || s.MCPOAuth[0].Issuer != f.url("") {
		t.Errorf("grants after the cleanup: %+v", s.MCPOAuth)
	}
	if pendingAuthCount() != 1 {
		t.Error("the cleanup ended the sign-in open at the new issuer")
	}
	f.mu.Lock()
	revoked := len(f.revokes)
	f.mu.Unlock()
	if revoked != 0 { // the pin moved: nothing goes to the issuer it left
		t.Errorf("%d revocations", revoked)
	}
}

// Grants a set retired and that are still in the store serve nothing, and the next poll takes
// them out before it applies its answer.
func TestRetiredGrantsLeaveTheStoreAtTheNextPoll(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	pollTenant(t, tenantCatalogDef(f.url(""), "https://as.b.example", false))
	plantGrant(t, "t-cat", f.url(""), f.url("/mcp"))
	s, _ := secrets.Load()
	key := grantKey(&s.MCPOAuth[0])
	c := loadTenantCache()
	if err := writeTenantCacheWith(c.Servers, c.FetchedAt, c.WatchSources, []string{key}); err != nil {
		t.Fatal(err)
	}
	if g := currentGrant("t-cat"); g != nil {
		t.Errorf("a retired grant serves: %+v", g)
	}
	pollTenant(t, tenantCatalogDef(f.url(""), f.url(""), false))
	if s, _ := secrets.Load(); len(s.MCPOAuth) != 0 {
		t.Errorf("the retired grant survived the poll: %+v", s.MCPOAuth)
	}
	if c := loadTenantCache(); len(c.Retired) != 0 {
		t.Errorf("still listed: %v", c.Retired)
	}
}

// A member's edit or removal of a row it cannot write is refused without cutting the calls
// waiting for their answer.
func TestRefusedEditCutsNoCall(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	pollTenant(t, tenantDef("wiki"))
	g := catalogGate("t-wiki")
	cut := false
	key := new(int)
	g.sendMu.Lock()
	if g.sends == nil {
		g.sends = map[*int]func(){}
	}
	g.sends[key] = func() { cut = true }
	g.sendMu.Unlock()
	t.Cleanup(func() {
		g.sendMu.Lock()
		delete(g.sends, key)
		g.sendMu.Unlock()
	})
	if _, err := Update("t-wiki", tenantDef("wiki")); !errors.Is(err, ErrReadOnly) {
		t.Errorf("update = %v", err)
	}
	if err := Delete("t-wiki"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("delete = %v", err)
	}
	if err := Delete("t-none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete of nothing = %v", err)
	}
	if cut {
		t.Error("a refused edit cut a call")
	}
}

// A re-pointed definition that has, or gains, a catalog reference ends every own grant when the
// poll applies, whatever issuer it was made at.
func TestCatalogRepointEndsItsGrantsAtOnce(t *testing.T) {
	for _, from := range []string{"plain", "pinned"} {
		withTempHome(t)
		resetOAuthState(t)
		f := newASFake(t, nil)
		before := tenantCatalogDef(f.url(""), f.url(""), false)
		if from == "plain" {
			before.CatalogRef = nil
		}
		pollTenant(t, before)
		plantGrant(t, "t-cat", f.url(""), f.url("/mcp"))
		after := tenantCatalogDef(f.url(""), f.url(""), false)
		after.URL = f.url("/v2/mcp")
		after.CatalogRef.URL = after.URL
		res := pollTenant(t, after)
		if len(res.EndedOAuth) != 1 || !res.EndedOAuth[0].Catalog || len(res.EndedOAuth[0].Removed) != 1 {
			t.Errorf("%s: ended %+v", from, res.EndedOAuth)
		}
		if s, _ := secrets.Load(); len(s.MCPOAuth) != 0 {
			t.Errorf("%s: still stored %+v", from, s.MCPOAuth)
		}
	}
}

// A grant a change retired serves nothing while it is still in the store, at the same issuer and
// URL, before and after a restart; the next poll takes it out.
func TestRetiredGrantAtTheSamePinServesNothing(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	def := tenantCatalogDef(f.url(""), f.url(""), false)
	pollTenant(t, def)
	plantGrant(t, "t-cat", f.url(""), f.url("/mcp"))
	if g := currentGrant("t-cat"); g == nil {
		t.Fatal("the grant does not serve before it is retired")
	}
	s, _ := secrets.Load()
	key := grantKey(&s.MCPOAuth[0])
	c := loadTenantCache()
	if err := writeTenantCacheWith(c.Servers, c.FetchedAt, c.WatchSources, []string{key}); err != nil {
		t.Fatal(err)
	}
	if g := currentGrant("t-cat"); g != nil {
		t.Errorf("a retired grant serves: %+v", g)
	}
	if _, _, _, err := refreshGrantGen(context.Background(), "t-cat", ""); err == nil {
		t.Error("a retired grant was renewed")
	}
	restartInMemory() // a restart: only the files remain
	if retiredSnap.file != nil {
		t.Fatal("the restart kept the remembered set")
	}
	if s, _ := secrets.Load(); len(s.MCPOAuth) != 1 {
		t.Fatalf("the restart lost the stored grant: %+v", s.MCPOAuth)
	}
	if g := currentGrant("t-cat"); g != nil {
		t.Errorf("a retired grant serves after a restart: %+v", g)
	}
	// A cache that is there and cannot be read for a moment keeps the grant out, and a read
	// that works again finds the set (an empty one was not remembered).
	forgetRetiredSnap()
	if err := os.Chmod(tenantCachePath(), 0); err != nil {
		t.Fatal(err)
	}
	if !grantRetired(&s.MCPOAuth[0]) {
		t.Error("an unreadable cache let the grant through")
	}
	if retiredSnap.file != nil {
		t.Error("a failed read was remembered")
	}
	if err := os.Chmod(tenantCachePath(), 0o600); err != nil {
		t.Fatal(err)
	}
	if !grantRetired(&s.MCPOAuth[0]) || retiredSnap.file == nil {
		t.Error("the read that works again did not find the set")
	}
	pollTenant(t, def)
	if s, _ := secrets.Load(); len(s.MCPOAuth) != 0 {
		t.Errorf("the retired grant survived the poll: %+v", s.MCPOAuth)
	}
	if n := f.tokenCount(); n != 0 {
		t.Errorf("%d token requests", n)
	}
}

// A poll that has grants to end and cannot read the store applies nothing.
func TestPollThatCannotReadTheGrantsAppliesNothing(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	pollTenant(t, tenantCatalogDef(f.url(""), f.url(""), false))
	plantGrant(t, "t-cat", f.url(""), f.url("/mcp"))
	before := loadTenantCache()
	if err := os.WriteFile(secrets.Path(), []byte("not a store"), 0o600); err != nil {
		t.Fatal(err)
	}
	serveTenant(t, map[string]any{"servers": []ServerDef{tenantCatalogDef(f.url(""), "https://as.other.example", false)}})
	if _, err := fetchTenant(); err == nil {
		t.Fatal("the poll applied without reading the grants")
	}
	if after := loadTenantCache(); !reflect.DeepEqual(after.Servers, before.Servers) {
		t.Errorf("the set changed: %+v", after.Servers)
	}
}
