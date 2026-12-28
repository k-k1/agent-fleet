package mcpoauth

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpoauth/mcpoauthtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

type tokenInsertHold struct {
	store.Store
	once sync.Once
	hook func()
}

func (s *tokenInsertHold) InsertMCPOAuthToken(ctx context.Context, tok store.MCPOAuthToken) error {
	if tok.Kind == store.MCPOAuthAccessKind {
		s.once.Do(s.hook)
	}
	return s.Store.InsertMCPOAuthToken(ctx, tok)
}

func TestMCPOAuthTenantDisableDuringRefresh(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	client := e.RegisterClient(loopbackCB)
	tk := e.Connect(client, loopbackCB, "read")
	original := e.cp.store
	e.cp.store = &tokenInsertHold{Store: original, hook: func() {
		if err := original.SetTenantMCPOAuth(context.Background(), e.Tenant.ID, false, e.Ident.ID, e.now().Unix()); err != nil {
			t.Fatal(err)
		}
		if err := original.SetTenantMCPOAuth(context.Background(), e.Tenant.ID, true, e.Ident.ID, e.now().Unix()); err != nil {
			t.Fatal(err)
		}
	}}
	w := e.Refresh(client, tk.Refresh)
	if w.Code != 400 || mcpoauthtest.JSONField(t, w, "error") != "invalid_grant" {
		t.Fatalf("in-flight refresh: %d %s", w.Code, w.Body)
	}
}

func TestMCPOAuthTenantDisableDuringCodeExchange(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	client := e.RegisterClient(loopbackCB)
	verifier, challenge := mcpoauthtest.PKCEPair()
	ticket := e.TicketFrom(e.Authorize(e.AuthQuery(client, loopbackCB, challenge)))
	code := mcpoauthtest.LocationQuery(t, e.Consent(ticket, url.Values{"membership": {e.MembershipID()}, "scope": {"read"}})).Get("code")
	original := e.cp.store
	e.cp.store = &grantHold{Store: original, hook: func() {
		for _, enabled := range []bool{false, true} {
			if err := original.SetTenantMCPOAuth(context.Background(), e.Tenant.ID, enabled, e.Ident.ID, e.now().Unix()); err != nil {
				t.Fatal(err)
			}
		}
	}}
	w := e.Post(mcpOAuthToken, url.Values{"grant_type": {"authorization_code"}, "client_id": {client}, "code": {code}, "redirect_uri": {loopbackCB}, "code_verifier": {verifier}, "resource": {testResource}})
	if w.Code != 400 || mcpoauthtest.JSONField(t, w, "error") != "invalid_grant" {
		t.Fatalf("in-flight exchange: %d %s", w.Code, w.Body)
	}
	rows, err := original.ListAuditByTenant(context.Background(), e.Tenant.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	foundRefusal := false
	for _, row := range rows {
		if row.Action == "mcp.oauth.grant" && row.Detail == "refused reason=tenant-disabled" {
			foundRefusal = true
		}
	}
	if !foundRefusal {
		t.Fatal("disabled grant creation lacks refusal audit")
	}
}

func TestMCPOAuthConsentOmitsOnlyDisabledTenants(t *testing.T) {
	t.Parallel()
	e := newMCPOAuthEnv(t)
	ctx := context.Background()
	disabledMembership := e.MembershipID()
	other, err := e.cp.store.CreateTenant(ctx, "other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.cp.store.EnsureMembership(ctx, e.Ident.ID, other.ID, "member"); err != nil {
		t.Fatal(err)
	}
	client := e.RegisterClient(loopbackCB)
	_, challenge := mcpoauthtest.PKCEPair()
	if err := e.cp.store.SetTenantMCPOAuth(ctx, e.Tenant.ID, false, e.Ident.ID, e.now().Unix()); err != nil {
		t.Fatal(err)
	}
	w := e.Authorize(e.AuthQuery(client, loopbackCB, challenge))
	if w.Code != 200 || !strings.Contains(w.Body.String(), ">Other</b>") || strings.Contains(w.Body.String(), `value="`+disabledMembership+`"`) {
		t.Fatalf("tenant choices: %d %s", w.Code, w.Body)
	}
}
