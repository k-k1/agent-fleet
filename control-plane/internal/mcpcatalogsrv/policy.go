package mcpcatalogsrv

import (
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// policyWire is the GET and PUT answer of /api/admin/tenants/{slug}/mcp-catalog-policy.
type policyWire struct {
	Tenant string `json:"tenant"`
	// Policy is the level in force: official, own-domain or not-warning.
	Policy string `json:"policy"`
	// IsDefault is true while the tenant has not chosen (official only applies).
	IsDefault bool `json:"isDefault"`
	// Served is whether this deployment has the catalog on. The policy can be set either way.
	Served bool `json:"served"`
}

// getPolicy (GET /api/admin/tenants/{slug}/mcp-catalog-policy) returns the tenant's policy.
func (a api) getPolicy(w http.ResponseWriter, r *http.Request) {
	_, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	p, isDefault, err := a.policy(r.Context(), t.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, policyWire{Tenant: t.Slug, Policy: string(p), IsDefault: isDefault, Served: a.cat != nil})
}

// putPolicy (PUT /api/admin/tenants/{slug}/mcp-catalog-policy, body {"policy": …}) stores one
// of the three levels and audits the change. There is no "back to default": the default is
// official, which an admin sets by name.
func (a api) putPolicy(w http.ResponseWriter, r *http.Request) {
	ident, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	var body struct {
		Policy string `json:"policy"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if !mcpcatalog.ValidPolicy(body.Policy) {
		var levels []string
		for _, p := range mcpcatalog.Policies {
			levels = append(levels, string(p))
		}
		writeAPIErr(w, &APIError{http.StatusBadRequest, codePolicyInvalid, "policy must be one of " + strings.Join(levels, ", ")})
		return
	}
	// The store writes the audit row in the transaction that changes the policy, from the value
	// that transaction replaced: no change stands without its row.
	_, err := a.cp.Store().PutTenantMCPCatalogPolicy(r.Context(), t.ID, body.Policy, func(before string) store.AuditLog {
		from, _ := mcpcatalog.PolicyOf(before)
		return store.AuditLog{
			ID: store.NewID(), TenantID: t.ID, ActorKind: "user", ActorID: ident.ID,
			Action: "tenant.mcp_catalog_policy", Target: t.Slug,
			Detail: "from=" + string(from) + " to=" + body.Policy, At: store.NowTS(),
		}
	})
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, policyWire{Tenant: t.Slug, Policy: body.Policy, Served: a.cat != nil})
}
