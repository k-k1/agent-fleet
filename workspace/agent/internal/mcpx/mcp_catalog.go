package mcpx

// The Agent half of adding from the MCP catalog (ADR 0150 decision 5). Both routes are for the
// Control Plane alone, acting for the member: it picks and judges the catalog entry, then asks
// this Agent to test and store it, or to record an issuer the member confirmed. AGENT_TOKEN is not
// enough, since every session's shell holds it: routes.go wraps both in memberorigin.Require, so
// only a request the CP signed for this member (ADR 0113) reaches them, and a session cannot store
// a catalog reference of its own making or move a definition's issuer without the member.

import (
	"errors"
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
)

// The bodies memberorigin.Require buffers for the two routes: a definition with its headers and
// the catalog reference, and an issuer URL.
const (
	CatalogAddMaxRequest    = 256 << 10
	CatalogIssuerMaxRequest = 4 << 10
)

// catalogAddWire is the answer to a catalog add: the stored definition (masked), the
// connection test, and the hosts the workspace dials for it.
type catalogAddWire struct {
	Server      mcpServerWire      `json:"server"`
	Probe       mcpreg.ProbeResult `json:"probe"`
	EgressHosts []string           `json:"egressHosts"`
}

// catalogErrWire is httpx.WriteErr's envelope with the connection test and the selected issuer
// of a refused add.
type catalogErrWire struct {
	Error struct {
		Code    string              `json:"code"`
		Message string              `json:"message"`
		Issuer  string              `json:"issuer,omitempty"`
		Probe   *mcpreg.ProbeResult `json:"probe,omitempty"`
	} `json:"error"`
}

// HandleServerCatalogCreate (POST /mcp-servers/catalog) tests and stores a definition the
// Control Plane built from a catalog entry.
func HandleServerCatalogCreate(w http.ResponseWriter, r *http.Request) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in mcpreg.CatalogRequest
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	res, err := mcpreg.CreateFromCatalog(r.Context(), in)
	if err != nil {
		var ce *mcpreg.CatalogError
		if errors.As(err, &ce) {
			var body catalogErrWire
			body.Error.Code, body.Error.Message, body.Error.Issuer, body.Error.Probe = ce.Code, ce.Message, ce.Issuer, ce.Probe
			httpx.WriteJSON(w, ce.Status, body)
			return
		}
		writeMCPErr(w, err)
		return
	}
	MaterializeAll()
	httpx.WriteJSON(w, http.StatusOK, catalogAddWire{Server: wireMCPServer(res.Server), Probe: res.Probe, EgressHosts: res.EgressHosts})
}

type catalogIssuerReq struct {
	ID     string `json:"id"`
	Issuer string `json:"issuer"`
}

// HandleCatalogIssuer (POST /mcp-servers/catalog-issuer, {id, issuer}) records the issuer the member
// confirmed after a sign-in stopped with catalog_issuer_changed.
func HandleCatalogIssuer(w http.ResponseWriter, r *http.Request) {
	if !memberorigin.RefuseUnverified(w, r) {
		return
	}
	var in catalogIssuerReq
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	out, err := mcpreg.ConfirmCatalogIssuer(r.Context(), in.ID, in.Issuer)
	if err != nil {
		writeOAuthErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wireMCPServer(out))
}
