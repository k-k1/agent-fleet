package mcpx

// The REST face of the MCP registry (docs/log/48 P0 / ADR0031): user-scoped CRUD plus a
// connection test. Tenant-distributed entries (from the CP) and built-in integrations mix
// into the listing read-only; tenant rows can only be disabled, built-ins not at all.
//
// Secrets (env and header values) are never returned outward: GET always masks, and when a
// PUT sends a masked value straight back the stored value is kept (the same practice
// connections already follows).
//
// A path added here also needs registering in control-plane/routes.go: the CP uses an
// explicit allowlist.
//
// Call MaterializeAll() on every change (docs/log/48 §8.3). Session launch writes the
// config too, so this looks redundant, but it is what guarantees "registering it takes
// effect in each CLI's config immediately": there is no launch hook on the path where the
// user closes the Console and runs a CLI from a terminal by hand.

import (
	"context"
	"errors"
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// Wire error codes. The per-rule validation codes live in mcpreg (ValidationError.Code)
// so the reason survives to the Console; these are the store-level outcomes.
// Adding or renaming one means updating "err.<code>" in
// console/src/lib/i18n/locales/{ja,en}/errors.ts at the same time.
const (
	errCodeMCPNotFound = "mcp_not_found"
	errCodeMCPReadOnly = "mcp_read_only"
	errCodeMCPNoToggle = "mcp_not_toggleable"
	errCodeMCPInvalid  = "mcp_invalid"
	errCodeMCPConflict = "mcp_name_taken"
)

// mcpInvalidCode returns the rule-specific code a ValidationError carries, falling
// back to the generic one so an unlabeled refusal is still a 400 the Console renders.
func mcpInvalidCode(ve *mcpreg.ValidationError) string {
	if ve.Code != "" {
		return ve.Code
	}
	return errCodeMCPInvalid
}

// HandleServersGet returns the effective registry with every secret masked.
func HandleServersGet(w http.ResponseWriter, r *http.Request) {
	reg, err := mcpreg.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	out := make([]mcpServerWire, 0, len(reg.Servers))
	clashes := mcpreg.Clashes(reg)
	for _, d := range reg.Servers {
		w := wireMCPServer(d)
		if d.Origin == mcpreg.OriginBuiltin {
			w.Clashes = clashes[d.Name]
		}
		out = append(out, w)
	}
	httpx.WriteJSON(w, http.StatusOK, mcpRegistryWire{
		Servers:         out,
		TenantFetchedAt: reg.TenantFetchedAt,
		Shadowed:        reg.Shadowed,
		WatchSources:    reg.WatchSources,
	})
}

// mcpServerWire is the masked definition plus the derived flags the Console needs but
// must not compute itself (editability, "can this actually start").
type mcpServerWire struct {
	mcpreg.ServerDef
	Editable bool `json:"editable"`
	Ready    bool `json:"ready"`
	// Clashes are the kinds whose own config holds a server of this builtin's name, so it is
	// not written there.
	Clashes []string `json:"clashes,omitempty"`
}

func wireMCPServer(d mcpreg.ServerDef) mcpServerWire {
	return mcpServerWire{
		ServerDef: mcpreg.Masked(d),
		Editable:  d.Origin == mcpreg.OriginUser,
		Ready:     mcpreg.Ready(d),
	}
}

func HandleServerCreate(w http.ResponseWriter, r *http.Request) {
	var in mcpreg.ServerDef
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	out, err := mcpreg.Create(in)
	if err != nil {
		writeMCPErr(w, err)
		return
	}
	MaterializeAll()
	httpx.WriteJSON(w, http.StatusOK, wireMCPServer(out))
}

func HandleServerUpdate(w http.ResponseWriter, r *http.Request) {
	var in mcpreg.ServerDef
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	// A sign-in belongs to one server URL under OAuth; changing either ends it (revoked at the
	// authorization server when it offers that), and the member signs in again.
	old, oldErr := mcpreg.Get(r.PathValue("id"))
	out, err := mcpreg.Update(r.PathValue("id"), in)
	if err != nil {
		writeMCPErr(w, err)
		return
	}
	// Whatever the authentication is now: a grant belongs to the URL it was made for. A catalog
	// definition's grants were already ended by the edit's own write (mcpreg.Update), and a
	// disconnect by id now could only end a sign-in completed since, under the new definition.
	if oldErr == nil && old.CatalogRef == nil && (out.URL != old.URL || (old.Auth == mcpreg.AuthOAuth && out.Auth != mcpreg.AuthOAuth)) {
		_, _ = mcpreg.DisconnectOAuth(r.Context(), out.ID)
	}
	MaterializeAll()
	httpx.WriteJSON(w, http.StatusOK, wireMCPServer(out))
}

func HandleServerDelete(w http.ResponseWriter, r *http.Request) {
	// Revoke a sign-in at its authorization server before the definition (and with it the
	// local grant) goes. Best effort: deleting the server never waits on the AS.
	if d, err := mcpreg.Get(r.PathValue("id")); err == nil && d.Origin == mcpreg.OriginUser {
		_, _ = mcpreg.DisconnectOAuth(r.Context(), d.ID)
	}
	if err := mcpreg.Delete(r.PathValue("id")); err != nil {
		writeMCPErr(w, err)
		return
	}
	MaterializeAll()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": r.PathValue("id")})
}

type mcpEnabledReq struct {
	Enabled bool `json:"enabled"`
}

// HandleServerEnabled is the one edit a member has over a tenant-distributed
// server: turn it off locally (docs/log/48 §4). For user rows it is just the flag.
// A toggle of a built-in id is refused with mcp_not_toggleable.
func HandleServerEnabled(w http.ResponseWriter, r *http.Request) {
	var req mcpEnabledReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if err := mcpreg.SetEnabled(r.PathValue("id"), req.Enabled); err != nil {
		writeMCPErr(w, err)
		return
	}
	MaterializeAll()
	HandleServersGet(w, r)
}

// probeServer is mcpreg.Probe, replaceable by tests.
var probeServer = mcpreg.Probe

// probeCatalogServer tests a stored catalog definition (mcpreg.ProbeCatalog); replaceable by tests.
var probeCatalogServer = mcpreg.ProbeCatalog

// HandleServerTest runs the handshake (docs/log/48 §10). The body is a definition:
// with an id it is resolved against the stored one first, so masked secrets are
// filled in — which lets the Console test a saved server AND an unsaved edit through
// the same call.
//
// A stdio probe spawns the given command. That is not an escalation: this route is
// behind the CP↔Agent token and only the member's own workspace is reachable through
// it, and the member already has a terminal in that container (ADR0031 decision 2 — what
// must never be possible is a TENANT-distributed command, which the store refuses).
func HandleServerTest(w http.ResponseWriter, r *http.Request) {
	var in mcpreg.ServerDef
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	// The origin comes from the store alone, never from the request: a built-in is tested exactly
	// as stored, and anything else is a member's server whatever the body says. Otherwise a body
	// claiming origin "builtin" could have an arbitrary command started with a built-in's
	// environment (ADR 0133 §8).
	stored, found := mcpreg.ServerDef{}, false
	if in.ID != "" {
		var err error
		stored, err = mcpreg.Get(in.ID)
		if err != nil && !errors.Is(err, mcpreg.ErrNotFound) {
			httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
			return
		}
		found = err == nil
	}
	switch {
	case found && stored.Origin == mcpreg.OriginBuiltin:
		in = stored
	case found:
		if in.Transport == "" { // testing the stored definition as-is
			in = stored
		} else {
			in.Origin = stored.Origin
			in = mcpreg.MergeSecrets(in, stored)
		}
	default:
		in.Origin = mcpreg.OriginUser
	}
	// Enabled is irrelevant to a probe — the point is to test before turning it on.
	probe := in
	probe.Enabled = true
	if err := mcpreg.Validate(probe); err != nil {
		writeMCPErr(w, err)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// A stored definition added from the catalog, tested at the catalog's address, is tested as its
	// add was: under the catalog's network rules, and without the server's own text when it sends
	// header values. A URL the member typed instead is theirs, tested as any other.
	if found && stored.CatalogRef != nil && probe.Transport == mcpreg.TransportHTTP && probe.URL == stored.CatalogRef.URL {
		res := probeCatalogServer(ctx, probe)
		withholdUpstreamText(&res, nil, probe.Headers)
		httpx.WriteJSON(w, http.StatusOK, res)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, probeServer(ctx, probe))
}

func writeMCPErr(w http.ResponseWriter, err error) {
	var ve *mcpreg.ValidationError
	switch {
	case errors.Is(err, mcpreg.ErrNotFound):
		httpx.WriteErr(w, http.StatusNotFound, errCodeMCPNotFound, err.Error())
	case errors.Is(err, mcpreg.ErrNotToggleable):
		httpx.WriteErr(w, http.StatusForbidden, errCodeMCPNoToggle, err.Error())
	case errors.Is(err, mcpreg.ErrReadOnly):
		httpx.WriteErr(w, http.StatusForbidden, errCodeMCPReadOnly, err.Error())
	case errors.Is(err, mcpreg.ErrNameTaken):
		httpx.WriteErr(w, http.StatusConflict, errCodeMCPConflict, err.Error())
	case errors.As(err, &ve):
		httpx.WriteErr(w, http.StatusBadRequest, mcpInvalidCode(ve), err.Error())
	default:
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
	}
}

// mcpRegistryWire is the GET /mcp/servers response (the Console's `Registry`,
// console/src/features/settings/mcp/mcpWire.ts).
//
// was: map[string]any{"servers":…, "tenantFetchedAt":…, "shadowed":…}
// No omitempty on any of the three: all three keys were emitted unconditionally, at 0 and
// at nil alike. The same-named fields on mcpreg.Registry do carry `omitempty`, but that is
// a different type on a different path and must not be copied here. Shadowed can be nil
// (i.e. `null`); normalizing it to an empty slice would emit `[]`, which is not the same
// value. watchSources was added later, as an omitempty pointer.
type mcpRegistryWire struct {
	Servers         []mcpServerWire `json:"servers"`
	TenantFetchedAt int64           `json:"tenantFetchedAt"`
	Shadowed        []string        `json:"shadowed"`
	// WatchSources is the tenant switch for member-added watch sources; absent until a tenant
	// snapshot exists, so the Console can tell "off" from "unknown".
	WatchSources *bool `json:"watchSources,omitempty"`
}
