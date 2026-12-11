package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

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
	// codeIssuerConfirmClosed: moving a pin to another issuer (issuerMoveOpen) is not open yet.
	codeIssuerConfirmClosed = "mcp_catalog_issuer_confirm_closed"
)

// issuerMoveOpen gates every write that moves a pinned tenant definition to another authorization
// server: this confirmation, and an adoption whose test selects another issuer (or none) than the
// pin. Closed by default and opened only in code. Moving the Control Plane's pin is not yet a
// cutover across workspaces: each Agent keeps its cached pin, and the grants made under it, until
// its next successful poll, and a member-registered client never passes the Control Plane's
// bridge. Opening it before that boundary is closed would let the old and new issuers serve the
// definition at once. A setting would make the guarantee depend on the order deployments, part 5's
// pending writer and the Console arrive in; a constant does not. Tests open it (openIssuerMove).
var issuerMoveOpen = false

// issuerConfirmRequest is POST /api/admin/tenants/{slug}/mcp-servers/{id}/catalog-issuer.
type issuerConfirmRequest struct {
	// Issuer is the full issuer being confirmed: the definition's pending one.
	Issuer string `json:"issuer"`
	// Confirm is the token a 409 mcp_catalog_confirm answered.
	Confirm string `json:"confirm,omitempty"`
}

// issuerConfirmWire is the confirmation's answer: the definition as stored, and the test.
type issuerConfirmWire struct {
	Server      distributedServer `json:"server"`
	Probe       json.RawMessage   `json:"probe"`
	Badge       badgeWire         `json:"badge"`
	IssuerCheck issuerCheckWire   `json:"issuerCheck"`
}

// confirmIssuer is POST /api/admin/tenants/{slug}/mcp-servers/{id}/catalog-issuer: an administrator
// accepts the issuer a pinned tenant definition was reported to have moved to (ADR 0150 decision 5,
// "the tenant's admin confirms the new issuer"). In order, each step refusing before the next runs:
//
//  1. a tenant administrator; a definition of the tenant pinned to an OAuth issuer at its own URL,
//     holding exactly this issuer as pending, with no client registered at another issuer;
//  2. the administrator's own membership with a workspace, and a slot among distributeFlights;
//  3. the pinned version and mcporigin's verdict for its remote, read fresh (note H: the current
//     verdict, Warning included, is what the administrator confirms against). A version the
//     Registry no longer has, or a remote now at another URL, is shown Not judged; an unreadable
//     Registry is 503, since nothing is confirmed without the evidence;
//  4. the connection test in that workspace, given mcporigin's observed issuer: it must select
//     exactly the pending issuer, or the report is stale (409, nothing written). An issuer on
//     another host than observed shows the entry as a Warning, advisory only: the member policy
//     does not apply and the confirmation stays possible;
//  5. the administrator's role again, after the test;
//  6. the confirmation: always needed, the token a 409 answered for this definition, its revision,
//     the old pin and the new issuer, the verdict and the comparison shown;
//  7. one store write that checks the role once more under a lock a demotion waits for, moves the
//     pin, ends the pending change and writes the audit row, at the revision read in 1.
//
// This moves the Control Plane's pin only, so the route refuses before step 1 while
// issuerMoveOpen is false.
func (a api) confirmIssuer(w http.ResponseWriter, r *http.Request) {
	ident, t, ok := a.cp.TenantAdminFor(w, r, r.PathValue("slug"))
	if !ok {
		return
	}
	if !issuerMoveOpen {
		writeAPIErr(w, &APIError{http.StatusServiceUnavailable, codeIssuerConfirmClosed,
			"confirming a new authorization server is not available yet: it waits for the issuer cutover across workspaces"})
		return
	}
	if a.cat == nil {
		writeOff(w)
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
	c := row.Catalog
	v, info, status, aerr := a.currentVerdict(r.Context(), c, row.URL)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	b := mcpcatalog.BadgeShown(status, v)
	judged := v != nil && b.Badge != mcpcatalog.BadgeNotJudged
	probeReq := agentProbeRequest{URL: row.URL}
	if v != nil {
		probeReq.ObservedIssuer = v.Auth.Issuer
	}
	judge := func(context.Context) ([]byte, bool) {
		body, err := json.Marshal(probeReq)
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
		hostDiffers := p.IssuerCompared && !p.IssuerHostAgrees
		shown := b
		if hostDiffers {
			shown = mcpcatalog.BadgeInfo{Badge: mcpcatalog.BadgeWarning}
		}
		bw := badgeOf(b, v)
		bw.Kind = string(shown.Badge)
		check := issuerCheckOf(v, p)
		_, reason := confirmationFor(b, v, p, hostDiffers, true, c)
		subj := confirmSubject{Tenant: t.ID, Admin: ident.ID, Mode: "issuer", Target: row.ID, Revision: row.Revision,
			Registry: c.Registry, Name: c.Name, Version: c.Version, Index: c.RemoteIndex, URL: row.URL,
			Badge: string(shown.Badge), Reason: reason, Issuer: p.Issuer, PrevIssuer: c.Issuer, IssuerCheck: check}
		var verdictAt, readAt string
		if v != nil {
			subj.Reasons = v.Reasons
			if v.ReadAt != nil {
				readAt = v.ReadAt.UTC().Format(time.RFC3339)
				subj.ReadAt = v.ReadAt.UTC().Format(time.RFC3339Nano)
			}
		}
		if judged {
			verdictAt = info.GeneratedAt.UTC().Format(time.RFC3339)
			subj.VerdictAt = info.GeneratedAt.UTC().Format(time.RFC3339Nano)
		}
		if !a.confirmValid(in.Confirm, subj) {
			target := catalogRef{Registry: c.Registry, Name: c.Name, Version: c.Version, RemoteIndex: c.RemoteIndex,
				URL: row.URL, Issuer: p.Issuer, VerdictAt: c.VerdictAt}
			writeJSON(w, http.StatusConflict, confirmAnswer{
				Error:   errorDetail{Code: codeConfirm, Message: "confirm the new authorization server: send the token back"},
				Confirm: confirmWire{Badge: string(shown.Badge), Reason: reason, Token: a.confirmToken(subj, a.clock())},
				Badge:   bw, Issuer: p.Issuer, Probe: p.Probe, Target: target, Pinned: pinnedOf(true, c), IssuerCheck: check})
			return
		}
		detail := "id=" + row.ID + " version=" + c.Version + " from " + mcpcatalog.AuditIssuer(c.Issuer) +
			" to " + mcpcatalog.AuditIssuer(p.Issuer) + " badge=" + string(shown.Badge) + " comparison=" + check.Comparison
		if verdictAt != "" {
			detail += " verdictAt=" + verdictAt
		}
		if readAt != "" {
			detail += " readAt=" + readAt
		}
		detail += " confirmed=" + reason
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditBudget)
		defer cancel()
		next, err := a.cp.Store().ConfirmMCPServerCatalogIssuer(wctx, store.MCPServerIssuerConfirm{TenantID: t.ID, ID: row.ID,
			Revision: row.Revision, Issuer: p.Issuer, ActorID: ident.ID, UpdatedAt: store.NowTS(),
			Audit: store.AuditLog{ID: store.NewID(), TenantID: t.ID, ActorKind: "user", ActorID: ident.ID,
				Action: "mcp.catalog.issuer_confirm", Target: c.Name, Detail: detail, HTTPStatus: http.StatusOK, At: store.NowTS()}})
		if aerr := issuerConfirmErr(err); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		c.Issuer, c.IssuerPending = p.Issuer, ""
		writeJSON(w, http.StatusOK, issuerConfirmWire{Probe: p.Probe, Badge: bw, IssuerCheck: check,
			Server: distributedServer{ID: row.ID, Name: row.Name, Revision: next, URL: row.URL, Auth: row.Auth,
				CatalogRef: catalogRef{Registry: c.Registry, Name: c.Name, Version: c.Version, RemoteIndex: c.RemoteIndex,
					URL: c.URL, Issuer: c.Issuer, VerdictAt: c.VerdictAt}}})
	})
}

// currentVerdict reads the pinned version and mcporigin's verdict for the remote at c's index,
// fresh. It answers no verdict for a definition pinned to another registry than this Control
// Plane's, a version the Registry no longer has, a remote that is not at url any more, or a
// verdict mcporigin gave for another address; status is "" when the version was not found.
func (a api) currentVerdict(ctx context.Context, c store.MCPServerCatalog, url string) (*mcpcatalog.Verdict,
	mcpcatalog.OriginInfo, mcpcatalog.RegistryStatus, *APIError) {
	if c.Registry != a.cat.Registry() {
		return nil, mcpcatalog.OriginInfo{}, "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, addDeadline)
	defer cancel()
	s, aerr := a.readVersion(ctx, c.Name, c.Version)
	switch {
	case aerr != nil && aerr.Code == codeRefused:
		return nil, mcpcatalog.OriginInfo{}, "", nil
	case aerr != nil:
		return nil, mcpcatalog.OriginInfo{}, "", aerr
	}
	for _, rem := range s.Remotes {
		if rem.Index != c.RemoteIndex || rem.URL != url {
			continue
		}
		info, entry := a.freshOrigin(ctx, s)
		if mcpcatalog.VerdictURLDiffers(s, rem, entry) {
			return nil, info, s.Status, nil
		}
		return mcpcatalog.Join(s, rem, entry), info, s.Status, nil
	}
	return nil, mcpcatalog.OriginInfo{}, s.Status, nil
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
	case errors.Is(err, store.ErrMCPServerNotTenantAdmin):
		return &APIError{http.StatusForbidden, "forbidden", "tenant admin required"}
	case errors.Is(err, store.ErrMCPServerAdoptClient):
		return &APIError{http.StatusConflict, codeAdoptClient, "the server's registered client is at the old authorization server"}
	}
	return internalErr(err)
}
