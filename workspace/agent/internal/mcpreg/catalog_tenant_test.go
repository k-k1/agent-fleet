package mcpreg

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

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
	if len(res.EndedOAuth) != 1 || !res.EndedOAuth[0].IssuerMoved || res.EndedOAuth[0].Issuer != f.url("") || !res.EndedOAuth[0].Catalog {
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

// A poll whose answer carries no reference leaves the definition a plain tenant one: its
// sign-in is not checked against the issuer it recorded before, and no grant ends for it.
func TestTenantPollWithoutTheRefFallsBackToPlain(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	pollTenant(t, tenantCatalogDef(f.url(""), "https://as.other.example", false))
	plain := tenantCatalogDef(f.url(""), "", false)
	plain.CatalogRef = nil
	if res := pollTenant(t, plain); len(res.EndedOAuth) != 0 {
		t.Errorf("ended %+v", res.EndedOAuth)
	}
	if _, err := StartOAuth(context.Background(), "t-cat", startReq(nil)); err != nil {
		t.Errorf("plain start = %v", err)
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

// catalogDefsChanged lists what a poll changes of the catalog definitions, and nothing else.
func TestCatalogDefsChanged(t *testing.T) {
	const base = "https://mcp.example"
	a := tenantCatalogDef(base, "https://as.example", false)
	b := tenantDef("wiki")
	gone := tenantCatalogDef(base, "https://as.example", false)
	gone.ID = "t-gone"
	moved := a
	r := *a.CatalogRef
	r.Version = "2"
	moved.CatalogRef = &r
	if got := catalogDefsChanged([]ServerDef{a, b}, []ServerDef{a, b}); len(got) != 0 {
		t.Errorf("unchanged: %v", got)
	}
	got := catalogDefsChanged([]ServerDef{a, b, gone}, []ServerDef{moved, b})
	if strings.Join(got, ",") != "t-cat,t-gone" {
		t.Errorf("changed: %v", got)
	}
	plainNow := a
	plainNow.CatalogRef = nil
	if got := catalogDefsChanged([]ServerDef{a}, []ServerDef{plainNow}); strings.Join(got, ",") != "t-cat" {
		t.Errorf("reference dropped: %v", got)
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
