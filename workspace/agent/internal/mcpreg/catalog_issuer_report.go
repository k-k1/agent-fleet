package mcpreg

// The report of a refused sign-in to a catalog-pinned tenant definition (ADR 0150 decision 5,
// #6081 phase 4 part 5c). When discovery selects another issuer than the pin's, the sign-in stops
// with catalog_issuer_changed_tenant: the tenant's administrator confirms the new issuer, not the
// member. This tells the Control Plane which issuer the sign-in found, so the administrator sees
// it as pending (POST /internal/mcp-servers/{id}/catalog-issuer-changed).
//
// Rules that must not erode:
//
//   - Best effort: the sign-in is refused whatever the report does, and nothing waits on it. A
//     Control Plane without the route (an older one answers 404) or one that cannot be reached
//     costs a log line.
//   - Once per definition, pin generation and issuer in this process; a report that did not reach
//     the Control Plane is tried again at the next refusal.
//   - Only a tenant definition pinned to an OAuth issuer (tenantPinned) is reported: the
//     Control Plane holds a pending issuer for no other.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
)

var (
	// catalogIssuerReportTimeout bounds one report; a var so a test can shorten it.
	catalogIssuerReportTimeout = 5 * time.Second
	// catalogIssuerReported holds the reports made, by reportKey.
	catalogIssuerReported sync.Map
	// catalogIssuerReportGo runs a report; a test replaces it to wait for the report.
	catalogIssuerReportGo = func(f func()) { go f() }
)

func reportKey(id string, gen int64, issuer string) string {
	return id + "\n" + strconv.FormatInt(gen, 10) + "\n" + issuer
}

// reportTenantIssuerChanged reports, in the background, the issuer a sign-in to d found when e
// refused it as catalog_issuer_changed_tenant.
func reportTenantIssuerChanged(d ServerDef, e *OAuthError) {
	if e == nil || e.Code != OAuthErrCatalogIssuerChangedTenant || !tenantPinned(d) || e.Issuer == "" {
		return
	}
	gen := d.CatalogRef.PinGen
	key := reportKey(d.ID, gen, e.Issuer)
	if _, done := catalogIssuerReported.LoadOrStore(key, true); done {
		return
	}
	issuer := e.Issuer
	catalogIssuerReportGo(func() {
		ctx, cancel := context.WithTimeout(context.Background(), catalogIssuerReportTimeout)
		defer cancel()
		if err := postIssuerReport(ctx, d.ID, gen, issuer); err != nil {
			catalogIssuerReported.Delete(key)
			log.Printf("mcp oauth: %s: the changed issuer could not be reported: %v", d.ID, err)
		}
	})
}

// postIssuerReport sends one report. An older Control Plane's 404 is an answer, not a failure to
// retry: it has nowhere to hold the issuer.
func postIssuerReport(ctx context.Context, id string, gen int64, issuer string) error {
	base := cpurl.Request()
	token := os.Getenv("AF_MCP_TOKEN")
	if base == "" || token == "" {
		return nil
	}
	body, _ := json.Marshal(map[string]any{"issuer": issuer, "gen": gen})
	target := base + "/internal/mcp-servers/" + url.PathEscape(id) + "/catalog-issuer-changed"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := redirectpolicy.Client(catalogIssuerReportTimeout).Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		log.Printf("mcp oauth: %s: the Control Plane does not take changed-issuer reports (%d)", id, resp.StatusCode)
		return nil
	default:
		return fmt.Errorf("the Control Plane answered %d", resp.StatusCode)
	}
}
