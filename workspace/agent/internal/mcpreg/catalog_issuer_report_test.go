package mcpreg

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// issuerReports is a Control Plane that distributes defs and records the changed-issuer reports,
// answering each with status.
type issuerReports struct {
	mu      sync.Mutex
	got     []map[string]any
	paths   []string
	status  int
	servers []ServerDef
}

func serveIssuerReports(t *testing.T, defs ...ServerDef) *issuerReports {
	t.Helper()
	rep := &issuerReports{status: http.StatusOK, servers: defs}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if id, ok := strings.CutPrefix(r.URL.Path, "/internal/mcp-servers/"); ok && strings.HasSuffix(id, "/catalog-issuer-changed") {
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			rep.mu.Lock()
			rep.got = append(rep.got, in)
			rep.paths = append(rep.paths, r.URL.Path)
			status := rep.status
			rep.mu.Unlock()
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"pending":true}`))
			return
		}
		if answerCatalogPin(w, r, rep.servers) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": rep.servers})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_MCP_TOKEN", "tok")
	// Reports run in the caller, so the test sees them when StartOAuth returns.
	old := catalogIssuerReportGo
	catalogIssuerReportGo = func(f func()) { f() }
	resetIssuerReports()
	t.Cleanup(func() { catalogIssuerReportGo = old; resetIssuerReports() })
	return rep
}

func (r *issuerReports) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.got)
}

// A sign-in to a pinned tenant definition refused for another issuer reports that issuer and the
// pin generation, once: the refusals after it send nothing again.
func TestTenantIssuerChangeIsReportedOnce(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	d := tenantCatalogDef(f.url(""), "https://as.other.example", false)
	d.CatalogRef.PinGen = 3
	rep := serveIssuerReports(t, d)
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		_, err := StartOAuth(context.Background(), "t-cat", startReq(nil))
		var oe *OAuthError
		if !errors.As(err, &oe) || oe.Code != OAuthErrCatalogIssuerChangedTenant {
			t.Fatalf("start %d = %v", i, err)
		}
	}
	if rep.count() != 1 || rep.paths[0] != "/internal/mcp-servers/t-cat/catalog-issuer-changed" ||
		rep.got[0]["issuer"] != f.url("") || rep.got[0]["gen"] != float64(3) {
		t.Fatalf("reports %v at %v", rep.got, rep.paths)
	}
}

// A report that did not reach the Control Plane is made again at the next refusal; an older
// Control Plane's 404 is an answer, and nothing is sent again.
func TestTenantIssuerReportRetriesOnlyAFailure(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	rep := serveIssuerReports(t, tenantCatalogDef(f.url(""), "https://as.other.example", false))
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	start := func() {
		t.Helper()
		if _, err := StartOAuth(context.Background(), "t-cat", startReq(nil)); err == nil {
			t.Fatal("the sign-in started")
		}
	}
	rep.status = http.StatusBadGateway
	start()
	start()
	if n := rep.count(); n != 2 {
		t.Fatalf("%d reports after two failed ones, want each refusal to try", n)
	}
	rep.status = http.StatusNotFound
	start()
	start()
	if n := rep.count(); n != 3 {
		t.Fatalf("%d reports, want none after an older Control Plane's 404", n)
	}
}

// Only a tenant definition pinned to an OAuth issuer is reported: not one the add found no OAuth
// for, and not a member's own catalog definition.
func TestTenantIssuerReportOnlyForAPinnedOAuthDefinition(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	rep := serveIssuerReports(t, tenantCatalogDef(f.url(""), "", true))
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	if _, err := StartOAuth(context.Background(), "t-cat", startReq(nil)); err == nil {
		t.Fatal("the sign-in started")
	}
	d := tenantCatalogDef(f.url(""), "https://as.other.example", false)
	d.Origin = OriginUser
	reportTenantIssuerChanged(d, &OAuthError{Code: OAuthErrCatalogIssuerChangedTenant, Issuer: f.url("")})
	reportTenantIssuerChanged(tenantCatalogDef(f.url(""), "https://as.other.example", false),
		&OAuthError{Code: OAuthErrCatalogIssuerChanged, Issuer: f.url("")})
	if n := rep.count(); n != 0 {
		t.Fatalf("%d reports, want none", n)
	}
}

// An older Control Plane's 404 holds the report for the cooldown only: once the Control Plane is
// upgraded, the next refusal after the cooldown reports.
func TestTenantIssuerReportAfterTheControlPlaneUpgrades(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	f := newASFake(t, nil)
	rep := serveIssuerReports(t, tenantCatalogDef(f.url(""), "https://as.other.example", false))
	if _, err := fetchTenant(); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	old := catalogIssuerNow
	catalogIssuerNow = func() time.Time { return now }
	t.Cleanup(func() { catalogIssuerNow = old })
	start := func() {
		t.Helper()
		if _, err := StartOAuth(context.Background(), "t-cat", startReq(nil)); err == nil {
			t.Fatal("the sign-in started")
		}
	}
	rep.status = http.StatusNotFound
	start()
	rep.status = http.StatusOK
	now = now.Add(reportOldCooldown - time.Second)
	start()
	if n := rep.count(); n != 1 {
		t.Fatalf("%d reports within the cooldown", n)
	}
	now = now.Add(2 * time.Second)
	start()
	start()
	if n := rep.count(); n != 2 {
		t.Fatalf("%d reports, want one more after the cooldown and none after it was taken", n)
	}
}

// The report runs in the background: refusals while it is out send nothing more, and the refused
// sign-in does not wait for it.
func TestTenantIssuerReportInFlightAbsorbsRefusals(t *testing.T) {
	withTempHome(t)
	resetOAuthState(t)
	release := make(chan struct{})
	var mu sync.Mutex
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		posts++
		mu.Unlock()
		<-release
		_, _ = w.Write([]byte(`{"pending":true}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_MCP_TOKEN", "tok")
	resetIssuerReports()
	t.Cleanup(resetIssuerReports)
	d := tenantCatalogDef("https://mcp.example", "https://as.other.example", false)
	e := &OAuthError{Code: OAuthErrCatalogIssuerChangedTenant, Issuer: "https://as.moved.example"}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reportTenantIssuerChanged(d, e)
		}()
	}
	wg.Wait() // every call returned while the report is held
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := posts
		mu.Unlock()
		if n == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	for time.Now().Before(deadline) {
		reportsMu.Lock()
		st, ok := reports[reportKey(d.ID, d.CatalogRef.PinGen, e.Issuer)]
		reportsMu.Unlock()
		if ok && !st.inFlight {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	reportTenantIssuerChanged(d, e)
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if posts != 1 {
		t.Fatalf("%d posts, want one", posts)
	}
}
