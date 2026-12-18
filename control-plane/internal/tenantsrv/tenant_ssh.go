package tenantsrv

import (
	"encoding/json"
	"net/http"
	"time"
)

// tenantSSHWire is the Workspace SSH opt-in and the deployment capability read by the Console's
// console/src/features/settings/tenant/tenantSSH.tsx. Served is false where the deployment does
// not offer SSH at all (AF_SSH is off or the public URL is not https): the switch is then hidden.
type tenantSSHWire struct {
	Enabled bool `json:"enabled"`
	Served  bool `json:"served"`
}

// TenantSSH returns the opt-in to the tenant admin or a deployment admin.
func (a Admin) TenantSSH(w http.ResponseWriter, r *http.Request) {
	_, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	enabled, err := a.cp.Store().GetTenantSSH(r.Context(), t.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, tenantSSHWire{enabled, a.cp.SSHServed()})
}

// SetTenantSSH switches the opt-in. The store audits it, and turning it off revokes the tenant's
// devices and approvals in the same transaction. Only after that has committed are this
// replica's open streams of the tenant closed; other replicas' end at their next re-check.
func (a Admin) SetTenantSSH(w http.ResponseWriter, r *http.Request) {
	ident, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.Enabled == nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "enabled must be a boolean"})
		return
	}
	if err := a.cp.Store().SetTenantSSH(r.Context(), t.ID, *body.Enabled, ident.ID, time.Now().Unix()); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !*body.Enabled {
		a.cp.CloseSSHTenantStreams(t.ID)
	}
	writeJSON(w, http.StatusOK, tenantSSHWire{*body.Enabled, a.cp.SSHServed()})
}
