package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpoauth"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpoauth/mcpoauthtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/oauthwire"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestMCPOAuthConnectedOwnershipAndWire(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	registerPATRoutes(e.Mux, config{mgr: e.mgr})
	client := e.RegisterClient(loopbackCB)
	tk := e.Connect(client, loopbackCB, "read")
	rec := e.Do("GET", "/api/mcp-oauth/grants", "", nil)
	var out mcpoauth.ConnectedList
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || !out.Enabled || len(out.Grants) != 1 {
		t.Fatalf("list: %d %s %v", rec.Code, rec.Body, err)
	}
	g := out.Grants[0]
	if g.ClientName != "Test Client" || g.RedirectHost != "127.0.0.1:53682" || g.Tenant != e.Tenant.Slug || g.Scope != "read" || g.CreatedAt == 0 || g.LastUsedAt == 0 {
		t.Fatalf("display fields: %+v", g)
	}
	for _, secret := range []string{"code_hash", "identity_id", "resource", "afmcp_", oauthwire.Hash(tk.Code)} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("wire leaked %q", secret)
		}
	}
	other, err := e.mgr.store.UpsertIdentity(context.Background(), "", "other-user", "")
	if err != nil {
		t.Fatal(err)
	}
	apps := newMCPConnected(e.mgr)
	revoke := func(id string, who store.Identity) *httptest.ResponseRecorder {
		r := httptest.NewRequest("DELETE", "/api/mcp-oauth/grants/"+id, nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		apps.Revoke(w, r, who)
		return w
	}
	foreign, unknown := revoke(g.ID, other), revoke("unknown", other)
	if foreign.Code != 404 || foreign.Code != unknown.Code || foreign.Body.String() != unknown.Body.String() {
		t.Fatalf("IDOR: %d %s / %d %s", foreign.Code, foreign.Body, unknown.Code, unknown.Body)
	}
	if e.MCPCall(tk.Access, "tools/list").Code != 200 {
		t.Fatal("foreign revoke ended owner's grant")
	}
	if w := revoke(g.ID, e.Ident); w.Code != 204 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if e.MCPCall(tk.Access, "tools/list").Code != 401 {
		t.Fatal("revoked access still accepted")
	}
	if w := e.Refresh(client, tk.Refresh); mcpoauthtest.JSONField(t, w, "error") != "invalid_grant" {
		t.Fatalf("revoked refresh: %s", w.Body)
	}
	newTestMCPOAuth(e.mgr, mcpoauth.Switches{}) // the server is off now
	w := e.Do("GET", "/api/mcp-oauth/grants", "", nil)
	if !strings.Contains(w.Body.String(), `"enabled":false`) || !strings.Contains(w.Body.String(), `"grants":[]`) {
		t.Fatalf("deployment flag: %s", w.Body)
	}
}

func TestMCPOAuthTenantGateEveryPath(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	ctx := context.Background()
	client := e.RegisterClient(loopbackCB)
	tk := e.Connect(client, loopbackCB, "read")
	_, challenge := pkcePair()
	q := e.AuthQuery(client, loopbackCB, challenge)
	ticket := e.TicketFrom(e.Authorize(q))
	pat, hash := newPATToken()
	if err := e.mgr.store.CreatePAT(ctx, store.PAT{ID: store.NewID(), IdentityID: e.Ident.ID, MembershipID: e.MembershipID(), Scope: "read", CreatedAt: store.NowTS()}, hash); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.store.SetTenantMCPOAuth(ctx, e.Tenant.ID, false, e.Ident.ID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if w := e.Authorize(q); w.Code != 403 || w.Header().Get("Location") != "" {
		t.Fatalf("authorize: %d %s", w.Code, w.Body)
	}
	if w := e.Consent(ticket, url.Values{"membership": {e.MembershipID()}, "scope": {"read"}}); w.Code == 302 || w.Code == 200 {
		t.Fatalf("stale consent: %d %s", w.Code, w.Body)
	}
	if w := e.Refresh(client, tk.Refresh); mcpoauthtest.JSONField(t, w, "error") != "invalid_grant" {
		t.Fatalf("refresh: %d %s", w.Code, w.Body)
	}
	if w := e.MCPCall(tk.Access, "tools/list"); w.Code != 401 {
		t.Fatalf("mcp: %d %s", w.Code, w.Body)
	}
	if w := e.MCPCall(pat, "tools/list"); w.Code != 200 {
		t.Fatalf("PAT affected: %d %s", w.Code, w.Body)
	}
	if err := e.mgr.store.SetTenantMCPOAuth(ctx, e.Tenant.ID, true, e.Ident.ID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if w := e.MCPCall(tk.Access, "tools/list"); w.Code != 401 {
		t.Fatal("reenable restored old access")
	}
	e.Connect(client, loopbackCB, "read")
}

func TestMCPOAuthTenantAdminScope(t *testing.T) {
	t.Parallel()
	st, mgr, tn, _, _ := networkFixture(t)
	other, err := st.CreateTenant(context.Background(), "other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	call := func(slug, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", "/api/admin/tenants/"+slug+"/mcp-oauth", strings.NewReader(body))
		r.SetPathValue("slug", slug)
		r.Header.Set("X-Forwarded-Email", "boss@acme.co.jp")
		w := httptest.NewRecorder()
		newAdminAPI(mgr).setTenantMCPOAuth(w, r)
		return w
	}
	if w := call(tn.Slug, `{"enabled":false}`); w.Code != http.StatusOK {
		t.Fatalf("own tenant: %d %s", w.Code, w.Body)
	}
	if w := call(other.Slug, `{"enabled":false}`); w.Code != http.StatusForbidden {
		t.Fatalf("foreign tenant: %d %s", w.Code, w.Body)
	}
	if enabled, err := st.GetTenantMCPOAuth(context.Background(), other.ID); err != nil || !enabled {
		t.Fatalf("other tenant changed: %v %v", enabled, err)
	}
}

func TestMCPOAuthTenantGateMemberAndSuperAdmin(t *testing.T) {
	t.Parallel()
	st, mgr, tn, _, member := networkFixture(t)
	ctx := context.Background()
	if _, err := st.UpsertIdentity(ctx, "super@example.com", "super-example-com", "super_admin"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		email string
		want  int
	}{{member.Email, 403}, {"super@example.com", 200}} {
		r := httptest.NewRequest("PUT", "/api/admin/tenants/"+tn.Slug+"/mcp-oauth", strings.NewReader(`{"enabled":false}`))
		r.SetPathValue("slug", tn.Slug)
		r.Header.Set("X-Forwarded-Email", tc.email)
		w := httptest.NewRecorder()
		newAdminAPI(mgr).setTenantMCPOAuth(w, r)
		if w.Code != tc.want {
			t.Fatalf("role status: %d want %d: %s", w.Code, tc.want, w.Body)
		}
	}
	if enabled, err := st.GetTenantMCPOAuth(ctx, tn.ID); err != nil || enabled {
		t.Fatalf("super admin save: %v %v", enabled, err)
	}
}

type ownedRevokeHold struct {
	store.Store
	hook func()
}

func (s ownedRevokeHold) RevokeMCPOAuthGrantOf(ctx context.Context, id, identity, reason string, now int64) (bool, error) {
	s.hook()
	return s.Store.RevokeMCPOAuthGrantOf(ctx, id, identity, reason, now)
}

func TestMCPOAuthConnectedRevokeRaceReturnsNotFound(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	registerPATRoutes(e.Mux, config{mgr: e.mgr})
	client := e.RegisterClient(loopbackCB)
	e.Connect(client, loopbackCB, "read")
	original := e.mgr.store
	grants, err := original.ListMCPOAuthGrantsByIdentity(context.Background(), e.Ident.ID, time.Now().Unix())
	if err != nil || len(grants) != 1 {
		t.Fatal("missing grant", err)
	}
	g := grants[0]
	e.mgr.store = ownedRevokeHold{Store: original, hook: func() {
		if _, err := original.RevokeMCPOAuthGrantOf(context.Background(), g.ID, e.Ident.ID, "revoked by member", time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
	}}
	w := e.Do("DELETE", "/api/mcp-oauth/grants/"+g.ID, "", nil)
	if w.Code != 404 {
		t.Fatalf("raced revoke: %d %s", w.Code, w.Body)
	}
}
