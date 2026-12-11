package mcpsrv

// A workspace's report that a sign-in to a catalog-pinned tenant definition was refused because the
// authorization server it found is not the pinned one (ADR 0150 decision 5, #6081 phase 4 part 5c).
// It sets the definition's pending issuer, which the tenant's administrator then confirms
// (mcpcatalogsrv's issuer confirmation runs its own connection test, which must select exactly
// this issuer).
//
// Rules that must not erode:
//
//   - Only this report sets a pending issuer (the owner's decision, Q7): not the daily status
//     check, and not an issuer on another host than mcporigin observed.
//   - The caller is a workspace by its MCP token, and the definition one its own poll gets (the
//     rows Distribute serves: its tenant's, enabled, headers that open), pinned to an OAuth issuer
//     at its own URL, at the generation the refused sign-in saw. Anything else answers
//     pending=false, never an error, as the live pin check does.
//   - It is idempotent: the pending issuer reported again changes nothing and writes no audit row.
//     A different issuer replaces it: the latest refusal is what the server does now, and the
//     administrator's own test decides.
//   - The answer is not signed: the Agent acts on nothing in it. The report needs no nonce either,
//     since replaying it sets the same pending issuer again, which changes nothing.
//   - A report is advisory. It moves nothing a sign-in uses: the pin, its generation and the
//     revision stay as they are until an administrator confirms.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// catalogIssuerReportBodyMax bounds the request: an issuer of catalogIssuerMax and the generation.
	catalogIssuerReportBodyMax = 4 << 10
	// catalogIssuerMax bounds the issuer reported.
	catalogIssuerMax = 2048
)

// catalogIssuerReport is POST /internal/mcp-servers/{id}/catalog-issuer-changed.
type catalogIssuerReport struct {
	// Issuer is the authorization server the refused sign-in found.
	Issuer string `json:"issuer"`
	// Gen is the pin generation the sign-in was made under (MCPServerCatalog.PinGen).
	Gen int64 `json:"gen"`
}

// catalogIssuerReportAnswer says whether the definition now holds the issuer as pending.
type catalogIssuerReportAnswer struct {
	Pending bool `json:"pending"`
}

// reportableIssuer reports whether issuer can be an authorization server's issuer identifier
// (RFC 8414 section 2): https, a host, no user information, query or fragment.
func reportableIssuer(issuer string) bool {
	if issuer == "" || len(issuer) > catalogIssuerMax || strings.TrimSpace(issuer) != issuer {
		return false
	}
	u, err := url.Parse(issuer)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" &&
		!u.ForceQuery && u.Fragment == "" && !strings.Contains(issuer, "#")
}

// CatalogIssuerChanged (POST /internal/mcp-servers/{id}/catalog-issuer-changed) records the issuer a
// refused sign-in found as the pending issuer of one of the caller's tenant's distributed,
// catalog-pinned definitions.
func (a ServerAPI) CatalogIssuerChanged(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	// The live pin check's bound: both are a workspace's sign-in traffic, once per attempt.
	done, ok := catalogPinBounds.enter(mv.MembershipID)
	if !ok {
		w.Header().Set("Retry-After", "1")
		writeAPIErr(w, &APIError{http.StatusTooManyRequests, "rate_limited", "too many catalog reports in flight from this workspace"})
		return
	}
	defer done()
	r.Body = http.MaxBytesReader(w, r.Body, catalogIssuerReportBodyMax)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var in catalogIssuerReport
	var extra json.RawMessage
	if err := dec.Decode(&in); err != nil || dec.Decode(&extra) != io.EOF || !reportableIssuer(in.Issuer) || in.Gen < 0 {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request",
			"the body is {\"issuer\": <an https issuer>, \"gen\": <the pin generation>}"})
		return
	}
	id := r.PathValue("id")
	row, found, err := a.store.GetMCPServer(r.Context(), mv.TenantID, id)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	var out catalogIssuerReportAnswer
	// The rows Distribute serves and no others, as the live pin check: the headers are checked
	// here, and the rest (enabled, pinned to an OAuth issuer at its URL, the generation, the
	// caller's membership) by the store inside its transaction. The pinned issuer, with or without
	// a trailing "/", is no change.
	if found && !sameIssuer(row.Catalog.Issuer, in.Issuer) && a.headersOpen(r.Context(), row) {
		c := row.Catalog
		at := store.NowTS()
		out.Pending, err = a.store.ReportMCPServerCatalogIssuer(r.Context(), store.MCPServerIssuerReport{
			TenantID: mv.TenantID, ID: id, MembershipID: mv.MembershipID, Gen: in.Gen, Issuer: in.Issuer, UpdatedAt: at,
			Audit: store.AuditLog{ID: store.NewID(), TenantID: mv.TenantID, ActorKind: "user",
				Action: "mcp.catalog.issuer_reported", Target: c.Name,
				Detail:     "id=" + id + " version=" + c.Version + " from " + mcpcatalog.AuditIssuer(c.Issuer) + " to " + mcpcatalog.AuditIssuer(in.Issuer),
				HTTPStatus: http.StatusOK, At: at}})
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
