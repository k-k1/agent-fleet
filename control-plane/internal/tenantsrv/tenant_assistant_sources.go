// tenant_assistant_sources.go — the tenant-wide switch for the MCP sources of the Assistant (ADR
// 0159 decision 7), separate from the watch sources' (tenant_watch_sources.go).
//
// With it off (the default) the Workspace Agent reads no source, whatever a member saved. It
// belongs to the tenant_admin because what is read is later given to a model.
package tenantsrv

import (
	"encoding/json"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// tenantAssistantSourcesWire is the GET and PUT body of /api/admin/tenants/{slug}/assistant-sources,
// read by the Console's `TenantAssistantSourcesView`.
type tenantAssistantSourcesWire struct {
	Tenant  string `json:"tenant"`
	Enabled bool   `json:"enabled"`
}

// TenantAssistantSources (GET /api/admin/tenants/{slug}/assistant-sources) returns the switch.
func (a Admin) TenantAssistantSources(w http.ResponseWriter, r *http.Request) {
	_, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	on, err := a.cp.Store().GetTenantAssistantSources(r.Context(), t.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, tenantAssistantSourcesWire{Tenant: t.Slug, Enabled: on})
}

// SetTenantAssistantSources (PUT /api/admin/tenants/{slug}/assistant-sources) stores it and audits
// the change. The body must carry `enabled`: a missing key must not read as "off".
func (a Admin) SetTenantAssistantSources(w http.ResponseWriter, r *http.Request) {
	ident, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Enabled == nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "enabled (true or false) is required"})
		return
	}
	if err := a.cp.Store().SetTenantAssistantSources(r.Context(), t.ID, *body.Enabled); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	detail := "enabled=false"
	if *body.Enabled {
		detail = "enabled=true"
	}
	_ = a.cp.Store().InsertAudit(r.Context(), store.AuditLog{
		ID: store.NewID(), TenantID: t.ID, ActorKind: "user", ActorID: ident.ID,
		Action: "tenant.assistant_sources", Target: t.Slug, Detail: detail, At: store.NowTS(),
	})
	writeJSON(w, http.StatusOK, tenantAssistantSourcesWire{Tenant: t.Slug, Enabled: *body.Enabled})
}
