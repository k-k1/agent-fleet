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
//   - Once per definition, pin generation and issuer in this process. Refusals while a report is out
//     send nothing more. A report that did not reach the Control Plane is tried again at the next
//     refusal. An older Control Plane's 404 holds the key for reportOldCooldown only: the Control
//     Plane may be upgraded while this Agent runs.
//   - Only a tenant definition pinned to an OAuth issuer (tenantPinned) is reported: the
//     Control Plane holds a pending issuer for no other.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	// reportOldCooldown is how long an older Control Plane's 404 holds a key.
	reportOldCooldown = time.Hour
	// catalogIssuerNow is the clock of the cooldown; a test replaces it.
	catalogIssuerNow = time.Now
	// catalogIssuerReportGo runs a report; a test replaces it to wait for the report.
	catalogIssuerReportGo = func(f func()) { go f() }

	reportsMu sync.Mutex
	// reports holds, by reportKey, the reports out (zero until, inFlight) or made: until is zero
	// for one the Control Plane took, the end of the cooldown for an older Control Plane's 404.
	reports = map[string]reportState{}
)

type reportState struct {
	inFlight bool
	until    time.Time
}

// errOldControlPlane is an older Control Plane's answer: it has no route for the report.
var errOldControlPlane = errors.New("the Control Plane does not take changed-issuer reports")

// resetIssuerReports forgets every report; for tests.
func resetIssuerReports() {
	reportsMu.Lock()
	defer reportsMu.Unlock()
	reports = map[string]reportState{}
}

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
	reportsMu.Lock()
	if st, ok := reports[key]; ok && (st.inFlight || st.until.IsZero() || catalogIssuerNow().Before(st.until)) {
		reportsMu.Unlock()
		return
	}
	reports[key] = reportState{inFlight: true}
	reportsMu.Unlock()
	issuer := e.Issuer
	catalogIssuerReportGo(func() {
		ctx, cancel := context.WithTimeout(context.Background(), catalogIssuerReportTimeout)
		defer cancel()
		err := postIssuerReport(ctx, d.ID, gen, issuer)
		old := errors.Is(err, errOldControlPlane)
		reportsMu.Lock()
		switch {
		case err == nil:
			reports[key] = reportState{}
		case old:
			reports[key] = reportState{until: catalogIssuerNow().Add(reportOldCooldown)}
		default:
			delete(reports, key)
		}
		// Logged after the unlock: a slow log sink must not hold up a sign-in waiting on reportsMu.
		reportsMu.Unlock()
		switch {
		case old:
			log.Printf("mcp oauth: %s: %v; asking again in %s", d.ID, err, reportOldCooldown)
		case err != nil:
			log.Printf("mcp oauth: %s: the changed issuer could not be reported: %v", d.ID, err)
		}
	})
}

// postIssuerReport sends one report. An older Control Plane's 404 (or 405) is errOldControlPlane.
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
		return fmt.Errorf("%w (%d)", errOldControlPlane, resp.StatusCode)
	default:
		return fmt.Errorf("the Control Plane answered %d", resp.StatusCode)
	}
}
