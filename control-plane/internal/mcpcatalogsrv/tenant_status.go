package mcpcatalogsrv

import (
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// tenantStatus is GET /api/admin/tenants/{slug}/mcp-catalog/status: the status of the tenant's
// definitions pinned to a catalog entry, from the daily check of the versions the tenants' pool
// holds (store.TrackTenantMCPCatalogVersions). It answers in the shape of the member's status,
// one entry for each pinned definition by its id, and never reads the Registry or mcporigin itself.
//
// Unlike a member's, it shows a row from its first check, not from a claim: the tenant pins the
// version itself, and the row holds only what the Registry and mcporigin publish. A pinned version
// the pool does not hold (it was full, or another registry's) is untracked, with what its
// definition records.
func (a api) tenantStatus(w http.ResponseWriter, r *http.Request) {
	_, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	if a.cat == nil {
		writeOff(w)
		return
	}
	rows, err := a.cp.Store().ListMCPServers(r.Context(), t.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	reg := a.cat.Registry()
	held, err := a.cp.Store().TenantMCPCatalogStatus(r.Context(), t.ID, reg)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	now := a.clock()
	out := statusWire{Refs: []refStatusWire{}}
	for _, row := range rows {
		c := row.Catalog
		if c.Registry == "" {
			continue
		}
		rs := refStatusWire{ID: row.ID, Name: c.Name, Version: c.Version, RemoteIndex: c.RemoteIndex}
		ref := CatalogRef{ID: row.ID, Registry: c.Registry, Name: c.Name, Version: c.Version, RemoteIndex: c.RemoteIndex,
			URL: c.URL, Issuer: c.Issuer, NoOAuth: c.NoOAuth}
		st, isHeld := held[store.MCPCatalogStatusKey{Registry: reg, Name: c.Name, Version: c.Version}]
		switch {
		case c.Registry != reg:
			rs.State = refOtherRegistry
		case !isHeld:
			rs.State = refUntracked
		default:
			refAnswer(&rs, ref, st, 0, now)
			// refAnswer dates staleness from a claim, which a tenant row has none of: before its
			// first whole check, the row is late once a check of it has failed.
			if rs.State == refPending {
				rs.Stale = st.Failures > 0
			}
		}
		out.Refs = append(out.Refs, rs)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
