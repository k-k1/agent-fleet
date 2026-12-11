package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Wire codes of the tenant issuer confirmation. Declared in control-plane/errcodes.go too.
const (
	// codeNotPinnedOAuth: the definition is not pinned to an OAuth issuer at its own URL.
	codeNotPinnedOAuth = "mcp_catalog_not_pinned_oauth"
	// codeIssuerNotPending: the issuer named is not the one the definition holds as changed.
	codeIssuerNotPending = "mcp_catalog_issuer_not_pending"
	// codeIssuerStale: the administrator's own connection test selected another issuer than the one
	// being confirmed (or none), so the report is not what the server does now.
	codeIssuerStale = "mcp_catalog_issuer_stale"
	// codeAdoptClient: the definition's registered client is at another issuer (internal/mcpsrv
	// answers the same code for an adoption).
	codeAdoptClient = "mcp_catalog_adopt_client"
)

// issuerConfirmRequest is POST /api/admin/tenants/{slug}/mcp-servers/{id}/catalog-issuer.
type issuerConfirmRequest struct {
	// Issuer is the full issuer being confirmed: the definition's pending one.
	Issuer string `json:"issuer"`
	// Confirm is the token a 409 mcp_catalog_confirm answered.
	Confirm string `json:"confirm,omitempty"`
}

// issuerConfirmWire is the confirmation's answer: the definition as stored, and the test.
type issuerConfirmWire struct {
	Server distributedServer `json:"server"`
	Probe  json.RawMessage   `json:"probe"`
}

// confirmIssuer is POST /api/admin/tenants/{slug}/mcp-servers/{id}/catalog-issuer: an administrator
// accepts the issuer a pinned tenant definition was reported to have moved to (ADR 0150 decision 5,
// "the tenant's admin confirms the new issuer"). In order, each step refusing before the next runs:
//
//  1. a tenant administrator; a definition of the tenant pinned to an OAuth issuer at its own URL,
//     holding exactly this issuer as pending, with no client registered at another issuer;
//  2. the administrator's own membership with a workspace, and a slot among distributeFlights;
//  3. the connection test in that workspace: it must select exactly the pending issuer, or the
//     report is stale (409, nothing written);
//  4. the administrator's role again, after the test;
//  5. the confirmation: always needed, the token a 409 answered for this definition, its revision,
//     the old pin and the new issuer;
//  6. one store write moving the pin and ending the pending change, at the revision read in 1;
//  7. the audit row.
func (a api) confirmIssuer(w http.ResponseWriter, r *http.Request) {
	ident, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	var in issuerConfirmRequest
	if !decodeBody(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Issuer) == "" {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "issuer is required"})
		return
	}
	id := r.PathValue("id")
	row, found, err := a.cp.Store().GetMCPServer(r.Context(), t.ID, id)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found {
		writeAPIErr(w, &APIError{http.StatusNotFound, "mcp_not_found", "unknown MCP server"})
		return
	}
	if aerr := issuerConfirmable(row, in.Issuer); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	mv, found, err := a.cp.AdminMembership(r.Context(), ident, t.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found {
		writeAPIErr(w, &APIError{http.StatusConflict, codeNoWorkspace,
			"confirm from your own workspace in this tenant: the connection test runs there"})
		return
	}
	select {
	case a.distSlots <- struct{}{}:
		defer func() { <-a.distSlots }()
	default:
		writeAPIErr(w, &APIError{http.StatusServiceUnavailable, codeBusy, "too many catalog distributions are running; try again shortly"})
		return
	}
	judge := func(context.Context) ([]byte, bool) {
		body, err := json.Marshal(agentProbeRequest{URL: row.URL})
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return nil, false
		}
		return body, true
	}
	a.cp.ProbeInWorkspace(w, r, ident, mv, judge, func(ctx context.Context, ans AgentAnswer) {
		p, ok := probeAnswerOf(w, ans)
		if !ok {
			return
		}
		if p.NoOAuth || p.Issuer != in.Issuer {
			writeJSON(w, http.StatusConflict, struct {
				Error  errorDetail     `json:"error"`
				Issuer string          `json:"issuer,omitempty"`
				Probe  json.RawMessage `json:"probe"`
			}{errorDetail{Code: codeIssuerStale,
				Message: "your connection test selected another authorization server than the one reported; nothing was changed"},
				p.Issuer, p.Probe})
			return
		}
		if !a.cp.IsTenantAdmin(ctx, ident, t.ID) {
			writeAPIErr(w, &APIError{http.StatusForbidden, "forbidden", "tenant admin required"})
			return
		}
		c := row.Catalog
		reason := "issuer-moved:" + reasonIssuer(c.Issuer, false) + ">" + reasonIssuer(p.Issuer, false)
		subj := confirmSubject{Tenant: t.ID, Admin: ident.ID, Mode: "issuer", Target: row.ID, Revision: row.Revision,
			Registry: c.Registry, Name: c.Name, Version: c.Version, Index: c.RemoteIndex, URL: row.URL, Reason: reason,
			Issuer: p.Issuer, PrevIssuer: c.Issuer}
		if !a.confirmValid(in.Confirm, subj) {
			target := catalogRef{Registry: c.Registry, Name: c.Name, Version: c.Version, RemoteIndex: c.RemoteIndex,
				URL: row.URL, Issuer: p.Issuer, VerdictAt: c.VerdictAt}
			writeJSON(w, http.StatusConflict, confirmAnswer{
				Error:   errorDetail{Code: codeConfirm, Message: "confirm the new authorization server: send the token back"},
				Confirm: confirmWire{Reason: reason, Token: a.confirmToken(subj, a.clock())},
				Issuer:  p.Issuer, Probe: p.Probe, Target: target, Pinned: pinnedOf(true, c),
				IssuerCheck: issuerCheckWire{Comparison: string(mcpcatalog.IssuerNotCompared)}})
			return
		}
		next, err := a.cp.Store().ConfirmMCPServerCatalogIssuer(ctx, store.MCPServerIssuerConfirm{TenantID: t.ID, ID: row.ID,
			Revision: row.Revision, Issuer: p.Issuer, UpdatedAt: store.NowTS()})
		if aerr := issuerConfirmErr(err); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		detail := "id=" + row.ID + " version=" + c.Version + " from " + mcpcatalog.AuditIssuer(c.Issuer) +
			" to " + mcpcatalog.AuditIssuer(p.Issuer)
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditBudget)
		defer cancel()
		if err := a.cp.Store().InsertAudit(actx, store.AuditLog{ID: store.NewID(), TenantID: t.ID, ActorKind: "user",
			ActorID: ident.ID, Action: "mcp.catalog.issuer_confirm", Target: c.Name, Detail: detail,
			HTTPStatus: http.StatusOK, At: store.NowTS()}); err != nil {
			log.Printf("mcp catalog: audit of the issuer confirmation of %s: %v", row.ID, err)
		}
		c.Issuer, c.IssuerPending = p.Issuer, ""
		writeJSON(w, http.StatusOK, issuerConfirmWire{Probe: p.Probe, Server: distributedServer{ID: row.ID, Name: row.Name,
			Revision: next, URL: row.URL, Auth: row.Auth, CatalogRef: catalogRef{Registry: c.Registry, Name: c.Name,
				Version: c.Version, RemoteIndex: c.RemoteIndex, URL: c.URL, Issuer: c.Issuer, VerdictAt: c.VerdictAt}}})
	})
}

// issuerConfirmable refuses a confirmation of issuer for row before anything runs, as the store's
// write would (store.ConfirmMCPServerCatalogIssuer checks again inside its transaction).
func issuerConfirmable(row store.MCPServerRow, issuer string) *APIError {
	c := row.Catalog
	switch {
	case c.Registry == "" || c.NoOAuth || row.Auth != "oauth" || c.URL != row.URL:
		return &APIError{http.StatusConflict, codeNotPinnedOAuth,
			"this server was not added from the MCP catalog with sign-in at this address; there is no issuer to confirm"}
	case c.IssuerPending == "" || c.IssuerPending != issuer:
		return &APIError{http.StatusConflict, codeIssuerNotPending,
			"this server has no change to this authorization server waiting for confirmation; read it again"}
	case row.OAuthClientID != "" && row.OAuthIssuer != issuer:
		return &APIError{http.StatusConflict, codeAdoptClient,
			"the server's registered client is at the old authorization server; remove the client first"}
	}
	return nil
}

func issuerConfirmErr(err error) *APIError {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrMCPServerNotFound):
		return &APIError{http.StatusNotFound, "mcp_not_found", "unknown MCP server"}
	case errors.Is(err, store.ErrMCPServerChanged):
		return &APIError{http.StatusConflict, "mcp_changed_meanwhile", "the server was changed meanwhile; read it again and retry"}
	case errors.Is(err, store.ErrMCPServerNotPinnedOAuth):
		return &APIError{http.StatusConflict, codeNotPinnedOAuth, "this server has no catalog issuer to confirm"}
	case errors.Is(err, store.ErrMCPServerIssuerNotPending):
		return &APIError{http.StatusConflict, codeIssuerNotPending, "this server has no change to this authorization server waiting"}
	case errors.Is(err, store.ErrMCPServerAdoptClient):
		return &APIError{http.StatusConflict, codeAdoptClient, "the server's registered client is at the old authorization server"}
	}
	return internalErr(err)
}
