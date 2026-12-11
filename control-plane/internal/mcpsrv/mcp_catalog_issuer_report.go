package mcpsrv

// A workspace's report that a sign-in to a catalog-pinned tenant definition was refused because the
// authorization server it found is not the pinned one (ADR 0150 decision 5, #6081 phase 4 part 5c).
// It sets the definition's pending issuer, which the tenant's administrator sees.
//
// Rules that must not erode:
//
//   - Only this report sets a pending issuer (the owner's decision, Q7): not the daily status
//     check, and not an issuer on another host than mcporigin observed.
//   - The pending issuer is a hint, never a gate. Any active member's workspace can report, and
//     nothing here verifies the issuer, so it decides nothing: the administrator's confirmation
//     trusts the administrator's own connection test (mcpcatalogsrv issuer_confirm.go). Nothing
//     else reads it: not the poll, not a sign-in, not an exchange or renewal, not an adoption.
//   - The caller is a workspace by its MCP token, and the definition one its own poll gets (its
//     tenant's, with headers that open, as Distribute serves), as read at a revision the store's
//     write checks again. The store also checks that it is enabled, pinned to an OAuth issuer at
//     its own URL, at the generation the refused sign-in saw, and the caller an active member.
//     Anything else answers pending=false, never an error, as the live pin check does.
//   - The first report stands. A different one later changes nothing until an administrator ends
//     it: a confirmation (a new pin generation) or an adoption (which clears it, even when the pin
//     and its generation stay). So each definition takes at most one write and one audit row per
//     generation and per adoption in it, whoever reports and whatever they report; no member's
//     action lets another report in.
//     Each workspace also has the live pin check's bound on requests in flight.
//   - The answer is not signed and the request carries no nonce: no operation is allowed from the
//     answer (the Agent acts on nothing in it), and a replay can only be another report, bounded
//     like any other.

import (
	"encoding/json"
	"errors"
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
	// catalogIssuerReportTries bounds the reads of a definition that saves keep changing under the
	// report.
	catalogIssuerReportTries = 3
)

// catalogIssuerReport is POST /internal/mcp-servers/{id}/catalog-issuer-changed.
type catalogIssuerReport struct {
	// Issuer is the authorization server the refused sign-in found.
	Issuer string `json:"issuer"`
	// Gen is the pin generation the sign-in was made under (MCPServerCatalog.PinGen). Required: a
	// pointer, so that a missing or null one is not taken for 0.
	Gen *int64 `json:"gen"`
}

// catalogIssuerReportAnswer says whether the definition now holds the issuer as pending.
type catalogIssuerReportAnswer struct {
	Pending bool `json:"pending"`
}

// reportableIssuer reports whether issuer can be an authorization server's issuer identifier
// (RFC 8414 section 2): https, a host name, no user information, query or fragment.
func reportableIssuer(issuer string) bool {
	if issuer == "" || len(issuer) > catalogIssuerMax || strings.TrimSpace(issuer) != issuer {
		return false
	}
	u, err := url.Parse(issuer)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" &&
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
	if err := dec.Decode(&in); err != nil || dec.Decode(&extra) != io.EOF || !reportableIssuer(in.Issuer) || in.Gen == nil || *in.Gen < 0 {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request",
			"the body is {\"issuer\": <an https issuer>, \"gen\": <the pin generation>}"})
		return
	}
	id := r.PathValue("id")
	var out catalogIssuerReportAnswer
	for try := 0; ; try++ {
		row, found, err := a.store.GetMCPServer(r.Context(), mv.TenantID, id)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		// The headers are checked on the row as read; the store's write requires that revision, so
		// a save since makes this read again.
		if !found || catalogIssuerEquivalent(row.Catalog.Issuer, in.Issuer) || !a.headersOpen(r.Context(), row) {
			break
		}
		c := row.Catalog
		at := store.NowTS()
		out.Pending, err = a.store.ReportMCPServerCatalogIssuer(r.Context(), store.MCPServerIssuerReport{
			TenantID: mv.TenantID, ID: id, MembershipID: mv.MembershipID, Revision: row.Revision, Gen: *in.Gen,
			Issuer: in.Issuer, UpdatedAt: at,
			Audit: store.AuditLog{ID: store.NewID(), TenantID: mv.TenantID, ActorKind: "user",
				Action: "mcp.catalog.issuer_reported", Target: c.Name,
				Detail:     "id=" + id + " version=" + c.Version + " from " + mcpcatalog.AuditIssuer(c.Issuer) + " to " + mcpcatalog.AuditIssuer(in.Issuer),
				HTTPStatus: http.StatusOK, At: at}})
		if errors.Is(err, store.ErrMCPServerChanged) {
			if try+1 < catalogIssuerReportTries {
				continue
			}
			// The Agent reports again at the next refusal.
			writeAPIErr(w, &APIError{http.StatusConflict, "mcp_changed_meanwhile", "the server was changed meanwhile; report again"})
			return
		}
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		break
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
