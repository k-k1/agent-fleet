package main

// What the /mcp authorization server (internal/mcpoauth) needs a real manager for: the adapter in
// mcp_wiring.go, the auth gate, the super-admin gate and the deployment warnings.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpoauth"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpoauth/mcpoauthtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	testBase     = mcpoauthtest.Base
	testResource = mcpoauthtest.Resource
	testIssuer   = mcpoauthtest.Issuer
	loopbackCB   = mcpoauthtest.LoopbackCB
)

// mcpOAuthEnv is the authorization server and /mcp on a manager in dev auth, on the real clock.
type mcpOAuthEnv struct {
	*mcpoauthtest.Env
	mgr *manager
	api *mcpoauth.API
}

// newTestMCPOAuth is the authorization server on mgr with no brand set.
func newTestMCPOAuth(mgr *manager, sw mcpoauth.Switches) *mcpoauth.API {
	return mcpoauth.New(mcpOAuthAdapter{mgr, newBrandResolver(brandConfig{}, nil)}, &mgr.mcpOAuth, sw)
}

func newMCPOAuthEnv(t *testing.T) *mcpOAuthEnv {
	t.Helper()
	base := mcpoauthtest.New(t)
	mgr := &manager{
		rts: map[string]cachedRT{}, store: base.Store, authMode: "dev", devUser: mcpoauthtest.MemberKey, emailHeader: "X-Forwarded-Email",
		provisionMode: "auto", defaultTenantID: base.Tenant.ID, conns: newConnRegistry(), tenantLogin: newTenantLoginCache(base.Store),
		publicBaseURL: testBase,
	}
	e := &mcpOAuthEnv{Env: base, mgr: mgr, api: newTestMCPOAuth(mgr, mcpoauth.Switches{MCPEnabled: true, OAuthOn: true})}
	e.api.Mount(e.Mux)
	e.api.MountMCP(e.Mux, mcpsrv.New(cpDeps{mgr}))
	return e
}

func TestMCPOAuthAuthGateExemptions(t *testing.T) {
	t.Parallel()
	newMCPOAuthEnv(t)
	for _, p := range []string{mcpoauthtest.PRMPath, mcpoauthtest.MetadataPath, mcpoauthtest.TokenPath, mcpoauthtest.RegisterPath, mcpoauthtest.RevokePath} {
		if !isAuthExempt(p) {
			t.Errorf("%s must be reachable without a session", p)
		}
	}
	for _, p := range []string{mcpoauth.AuthorizePath, mcpoauth.ConsentPath} {
		if isAuthExempt(p) {
			t.Errorf("%s must stay behind authGate", p)
		}
	}
}

func TestMCPOAuthAuthorizeAppliesTheTenantNetworkRestriction(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	id := e.RegisterClient(loopbackCB)
	_, challenge := pkcePair()
	// A non-admin member behind the gateway (a deployment super admin is exempt from the rule).
	e.mgr.authMode = "proxy"
	if err := e.mgr.store.SetTenantAllowedCIDRs(context.Background(), e.Tenant.ID, "203.0.113.0/24"); err != nil {
		t.Fatal(err)
	}
	e.mgr.tenantLogin.invalidate()
	get := func(ip *clientIPInfo) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", testBase+mcpoauth.AuthorizePath+"?"+e.AuthQuery(id, loopbackCB, challenge).Encode(), nil)
		req.Header.Set("X-Forwarded-Email", "member@example.com")
		if ip != nil {
			req = req.WithContext(context.WithValue(req.Context(), clientIPKey{}, *ip))
		}
		rec := httptest.NewRecorder()
		e.Mux.ServeHTTP(rec, req)
		return rec
	}
	// An address outside the range, and one nobody could name, are both denied.
	for _, ip := range []*clientIPInfo{{IP: netip.MustParseAddr("198.51.100.9"), OK: true}, nil} {
		lq := mcpoauthtest.LocationQuery(t, get(ip))
		if lq.Get("error") != "access_denied" || lq.Get("iss") != testIssuer {
			t.Errorf("restricted tenant from %v: %v, want access_denied", ip, lq)
		}
	}
	e.TicketFrom(get(&clientIPInfo{IP: netip.MustParseAddr("203.0.113.7"), OK: true}))
}

func TestMCPOAuthAuthorizeAppliesTheTenantSignInMethod(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	id := e.RegisterClient(loopbackCB)
	_, challenge := pkcePair()
	if err := e.mgr.store.SetTenantLogin(context.Background(), e.Tenant.ID, "entra", "", "", ""); err != nil {
		t.Fatal(err)
	}
	e.mgr.tenantLogin.invalidate()
	get := func(provider string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", testBase+mcpoauth.AuthorizePath+"?"+e.AuthQuery(id, loopbackCB, challenge).Encode(), nil)
		req = req.WithContext(withLoginRef(req.Context(), loginRef{provider: provider}))
		rec := httptest.NewRecorder()
		e.Mux.ServeHTTP(rec, req)
		return rec
	}
	if lq := mcpoauthtest.LocationQuery(t, get("github")); lq.Get("error") != "access_denied" || lq.Get("iss") != testIssuer {
		t.Errorf("a sign-in the tenant does not accept: %v, want access_denied", lq)
	}
	e.TicketFrom(get("entra"))
}

func TestMCPOAuthDisabledAuthorizeIs404BehindTheAuthGateToo(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		cfg := oauthTestConfig(t)
		cfg.mgr.publicBaseURL = testBase
		cfg.mgr.store = brandTestStore(t)
		sw := mcpoauth.Switches{MCPEnabled: on, OAuthOn: on}
		mux := http.NewServeMux()
		newTestMCPOAuth(cfg.mgr, sw).Mount(mux)
		gate := cfg.authGate(mux)
		for _, path := range []string{mcpoauth.AuthorizePath, mcpoauth.ConsentPath} {
			req := httptest.NewRequest("GET", testBase+path, nil)
			req.Header.Set("Accept", "text/html")
			rec := httptest.NewRecorder()
			gate.ServeHTTP(rec, req)
			want := http.StatusFound // served: a signed-out visitor is sent to log in
			if !on {
				want = http.StatusNotFound
			}
			if rec.Code != want {
				t.Errorf("enabled=%v GET %s through authGate = %d, want %d", on, path, rec.Code, want)
			}
		}
	}
}

func TestMCPOAuthRegistrationCapEvictsOldestGrantlessAndWarns(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	ctx := context.Background()
	st := e.mgr.store
	if w := e.mgr.deploymentWarnings(); slices.Contains(w, deploymentWarnMCPOAuthRegCap) {
		t.Fatalf("warnings before the cap: %v", w)
	}
	// Fill the table: one registration with a grant (the oldest), then grant-less ones.
	now := time.Now().Unix()
	mk := func(i int) string {
		id := "fill-" + strconv.Itoa(i)
		if _, err := st.CreateMCPOAuthClient(ctx, store.MCPOAuthClient{ClientID: id, RedirectURIs: "[]", CreatedAt: now - 1000 + int64(i)}, mcpoauth.MaxClients); err != nil {
			t.Fatal(err)
		}
		return id
	}
	granted := mk(0)
	if err := st.CreateMCPOAuthGrant(ctx, store.MCPOAuthGrant{ID: "g-fill", ClientID: granted, IdentityID: e.Ident.ID, MembershipID: "m",
		Scope: "read", Resource: "r", IdleExpiresAt: now + 9999, AbsExpiresAt: now + 9999}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < mcpoauth.MaxClients; i++ {
		mk(i)
	}
	id := e.RegisterClient(loopbackCB)
	if _, ok, _ := st.GetMCPOAuthClient(ctx, id); !ok {
		t.Fatal("the new registration is missing")
	}
	if _, ok, _ := st.GetMCPOAuthClient(ctx, "fill-1"); ok {
		t.Error("the oldest grant-less registration survived")
	}
	if _, ok, _ := st.GetMCPOAuthClient(ctx, granted); !ok {
		t.Error("a registration with a grant was evicted")
	}
	if w := e.mgr.deploymentWarnings(); !slices.Contains(w, deploymentWarnMCPOAuthRegCap) {
		t.Errorf("warnings after the cap was hit: %v", w)
	}
}

func TestMCPOAuthTrustedHostsSuperAdminOnly(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	ctx := context.Background()
	if _, err := e.mgr.store.UpsertIdentity(ctx, "root@acme.co.jp", "root-acme-co-jp", "super_admin"); err != nil {
		t.Fatal(err)
	}
	// The OAuth environment runs in dev auth, where every caller is one person; the admin gate
	// gets its own manager that trusts the forwarded e-mail so callers can differ.
	gate := memberAuth{&manager{store: e.mgr.store, authMode: "proxy", emailHeader: "X-Forwarded-Email",
		defaultTenantID: e.mgr.defaultTenantID, provisionMode: "auto"}}
	call := func(method, email, body string) int {
		r := httptest.NewRequest(method, "/api/admin/mcp-oauth/trusted-hosts", strings.NewReader(body))
		r.Header.Set("X-Forwarded-Email", email)
		rec := httptest.NewRecorder()
		gate.withSuperAdmin(e.api.TrustedAdmin)(rec, r)
		return rec.Code
	}
	for _, email := range []string{"yamada@acme.co.jp", "boss@acme.co.jp"} {
		for _, m := range []string{"GET", "PUT", "DELETE"} {
			if code := call(m, email, `{"hosts":["evil.example"]}`); code != http.StatusForbidden && code != http.StatusUnauthorized {
				t.Errorf("%s by %s = %d, want 403", m, email, code)
			}
		}
	}
	if v, _ := e.mgr.store.GetSetting(ctx, "mcp_oauth_trusted_hosts"); v != "" {
		t.Fatalf("a refused caller stored %q", v)
	}
	if call("PUT", "root@acme.co.jp", `{"hosts":["claude.ai"]}`) != http.StatusOK {
		t.Fatal("the super admin was refused - the refusals above prove nothing")
	}
	if v, _ := e.mgr.store.GetSetting(ctx, "mcp_oauth_trusted_hosts"); v != `["claude.ai"]` {
		t.Fatalf("the super admin's list was stored as %q", v)
	}
}
