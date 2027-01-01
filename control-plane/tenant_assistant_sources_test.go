package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func callAssistantSources(mgr *manager, email, method, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/admin/tenants/sales/assistant-sources", strings.NewReader(body))
	r.SetPathValue("slug", "sales")
	r.Header.Set("X-Forwarded-Email", email)
	w := httptest.NewRecorder()
	if method == http.MethodGet {
		newAdminAPI(mgr).tenantAssistantSources(w, r)
	} else {
		newAdminAPI(mgr).setTenantAssistantSources(w, r)
	}
	return w
}

// The switch is off by default, a tenant_admin turns it on and off, and each change is audited.
func TestTenantAssistantSourcesSwitch(t *testing.T) {
	ctx := context.Background()
	st, mgr, tn, _, _ := networkFixture(t)

	w := callAssistantSources(mgr, "boss@acme.co.jp", http.MethodGet, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("default = %d %s, want off", w.Code, w.Body.String())
	}
	if w = callAssistantSources(mgr, "boss@acme.co.jp", http.MethodPut, `{"enabled":true}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":true`) {
		t.Fatalf("on = %d %s", w.Code, w.Body.String())
	}
	if on, err := st.GetTenantAssistantSources(ctx, tn.ID); err != nil || !on {
		t.Fatalf("stored = %v, %v; want on", on, err)
	}
	if w = callAssistantSources(mgr, "boss@acme.co.jp", http.MethodPut, `{"enabled":false}`); w.Code != http.StatusOK {
		t.Fatalf("off = %d %s", w.Code, w.Body.String())
	}
	rows, err := st.ListAuditByTenant(ctx, tn.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.Action == "tenant.assistant_sources" && r.Target == "sales" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("audit rows = %d, want two tenant.assistant_sources entries", n)
	}
}

// A plain member can neither read nor change it, and a body without `enabled` is refused.
func TestTenantAssistantSourcesSwitchGuards(t *testing.T) {
	st, mgr, tn, _, _ := networkFixture(t)
	for _, m := range []string{http.MethodGet, http.MethodPut} {
		if w := callAssistantSources(mgr, "yamada@acme.co.jp", m, `{"enabled":true}`); w.Code != http.StatusForbidden {
			t.Errorf("member %s = %d %s, want 403", m, w.Code, w.Body.String())
		}
	}
	if w := callAssistantSources(mgr, "boss@acme.co.jp", http.MethodPut, `{}`); w.Code != http.StatusBadRequest {
		t.Errorf("empty body = %d, want 400", w.Code)
	}
	if on, _ := st.GetTenantAssistantSources(context.Background(), tn.ID); on {
		t.Error("a refused write must leave the switch off")
	}
}

// A tenant_admin of another tenant can neither read nor change this tenant's switch, and nothing
// is audited for the refused write.
func TestTenantAssistantSourcesOtherTenantAdminRefused(t *testing.T) {
	ctx := context.Background()
	st, mgr, tn, _, _ := networkFixture(t)
	other, _ := st.CreateTenant(ctx, "ops", "Ops")
	rival, _ := st.UpsertIdentity(ctx, "rival@other.co.jp", "rival-other-co-jp", "tenant_admin")
	if _, err := st.EnsureMembership(ctx, rival.ID, other.ID, "tenant_admin"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{http.MethodGet, http.MethodPut} {
		if w := callAssistantSources(mgr, "rival@other.co.jp", m, `{"enabled":true}`); w.Code != http.StatusForbidden {
			t.Errorf("other tenant's admin %s = %d %s, want 403", m, w.Code, w.Body.String())
		}
	}
	if on, _ := st.GetTenantAssistantSources(ctx, tn.ID); on {
		t.Error("another tenant's admin turned the switch on")
	}
	rows, _ := st.ListAuditByTenant(ctx, tn.ID, 10)
	for _, r := range rows {
		if r.Action == "tenant.assistant_sources" {
			t.Errorf("audit row for a refused write: %+v", r)
		}
	}
}
