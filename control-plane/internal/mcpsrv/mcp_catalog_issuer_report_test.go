package mcpsrv

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// reportCall reports issuer at gen for id as membership mid of tenant, with body when it is set.
func reportCall(a ServerAPI, mid, tenant, id, body string) (*httptest.ResponseRecorder, bool) {
	r := httptest.NewRequest(http.MethodPost, "/internal/mcp-servers/"+id+"/catalog-issuer-changed", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+pinToken)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	a.CatalogIssuerChanged(w, r, store.MembershipView{MembershipID: mid, TenantID: tenant})
	var ans catalogIssuerReportAnswer
	_ = json.Unmarshal(w.Body.Bytes(), &ans)
	return w, ans.Pending
}

// reportBody is the Agent's body (mcpreg.postIssuerReport): {"issuer": …, "gen": …}.
func reportBody(issuer string, gen int64) string {
	b, _ := json.Marshal(map[string]any{"issuer": issuer, "gen": gen})
	return string(b)
}

// reportMember is an active membership of tenant with the role.
func reportMember(t *testing.T, st *store.SQL, tenant, key, role string) string {
	t.Helper()
	ctx := context.Background()
	id, err := st.UpsertIdentity(ctx, key+"@example.com", key, "")
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.EnsureMembership(ctx, id.ID, tenant, role)
	if err != nil {
		t.Fatal(err)
	}
	return m.ID
}

func newReportTest(t *testing.T) (ServerAPI, *store.SQL, string) {
	t.Helper()
	a, _ := newMCPServerAPITest(t, true)
	st := a.store.(*store.SQL)
	return a, st, reportMember(t, st, "tenant-a", "reporter", "member")
}

func pendingOf(t *testing.T, a ServerAPI, id string) string {
	t.Helper()
	row, _, err := a.store.GetMCPServer(context.Background(), "tenant-a", id)
	if err != nil {
		t.Fatal(err)
	}
	return row.Catalog.IssuerPending
}

func reportAudits(t *testing.T, st *store.SQL) []string {
	t.Helper()
	rows, err := st.DB().Query(`SELECT actor_kind || '/' || actor_id || '/' || detail FROM audit_log WHERE action='mcp.catalog.issuer_reported' ORDER BY at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// A member's workspace reports the issuer its refused sign-in found: the pinned definition holds it
// as pending, once. The same report again, or another issuer, changes nothing and writes no audit
// row until the generation ends. The revision and the pin do not move.
func TestCatalogIssuerReportSetsPendingOnce(t *testing.T) {
	a, st, mid := newReportTest(t)
	row := pinRow(t, a, "pinned", true, true)
	const moved = "https://as.moved.example/realm"
	for i := 0; i < 3; i++ {
		w, pending := reportCall(a, mid, "tenant-a", "pinned", reportBody(moved, row.Catalog.PinGen))
		if w.Code != http.StatusOK || !pending || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("report %d: %d %s", i, w.Code, w.Body)
		}
	}
	if p := pendingOf(t, a, "pinned"); p != moved {
		t.Fatalf("pending %q", p)
	}
	audits := reportAudits(t, st)
	if len(audits) != 1 || !strings.HasPrefix(audits[0], "user/") || strings.Contains(audits[0], mid) ||
		!strings.Contains(audits[0], "id=pinned") {
		t.Fatalf("audits %v", audits)
	}
	const again = "https://as.again.example"
	if _, pending := reportCall(a, mid, "tenant-a", "pinned", reportBody(again, row.Catalog.PinGen)); pending || pendingOf(t, a, "pinned") != moved {
		t.Fatal("another issuer replaced the first report of the generation")
	}
	if n := len(reportAudits(t, st)); n != 1 {
		t.Fatalf("%d audit rows", n)
	}
	now, _, _ := a.store.GetMCPServer(context.Background(), "tenant-a", "pinned")
	if now.Revision != row.Revision || now.Catalog.PinGen != row.Catalog.PinGen || now.Catalog.Issuer != row.Catalog.Issuer {
		t.Fatalf("the report moved the row: %+v -> %+v", row, now)
	}
}

// Only a definition the caller's poll gets, pinned to an OAuth issuer at its own URL and still at
// the generation reported, takes a report; the pinned issuer itself is no change. Each answers
// pending=false and writes nothing.
func TestCatalogIssuerReportOnlyForTheCallersPinnedRow(t *testing.T) {
	a, st, mid := newReportTest(t)
	row := pinRow(t, a, "pinned", true, true)
	pinRow(t, a, "unpinned", false, true)
	pinRow(t, a, "disabled", true, false)
	ctx := context.Background()
	noOAuth := store.MCPServerRow{ID: "open", TenantID: "tenant-a", Name: "open", Transport: "http", URL: "https://open.example/mcp",
		Enabled: true, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		Catalog: store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/open", Version: "1.0.0",
			URL: "https://open.example/mcp", NoOAuth: true}}
	if err := a.store.CreateMCPServer(ctx, noOAuth); err != nil {
		t.Fatal(err)
	}
	root := store.MCPServerRow{ID: "root", TenantID: "tenant-a", Name: "root", Transport: "http", URL: "https://root.example/mcp",
		Enabled: true, Auth: mcpAuthOAuth, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		Catalog: store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/root", Version: "1.0.0",
			URL: "https://root.example/mcp", Issuer: "https://as.example"}}
	if err := a.store.CreateMCPServer(ctx, root); err != nil {
		t.Fatal(err)
	}
	other := reportMember(t, st, "tenant-b", "other", "member")
	gone := reportMember(t, st, "tenant-a", "gone", "member")
	if err := st.SetMembershipStatus(ctx, gone, "removed"); err != nil {
		t.Fatal(err)
	}
	const moved = "https://as.moved.example"
	for name, c := range map[string]struct {
		mid, tenant, id, body string
	}{
		"another tenant's caller": {other, "tenant-b", "pinned", reportBody(moved, row.Catalog.PinGen)},
		"a removed member":        {gone, "tenant-a", "pinned", reportBody(moved, row.Catalog.PinGen)},
		"an unpinned row":         {mid, "tenant-a", "unpinned", reportBody(moved, 0)},
		"a disabled row":          {mid, "tenant-a", "disabled", reportBody(moved, 1)},
		"a row without OAuth":     {mid, "tenant-a", "open", reportBody(moved, 1)},
		"no such row":             {mid, "tenant-a", "nope", reportBody(moved, 1)},
		"another generation":      {mid, "tenant-a", "pinned", reportBody(moved, row.Catalog.PinGen+1)},
		"the pinned issuer":       {mid, "tenant-a", "pinned", reportBody(row.Catalog.Issuer, row.Catalog.PinGen)},
		"the pinned root with /":  {mid, "tenant-a", "root", reportBody("https://as.example/", 1)},
	} {
		w, pending := reportCall(a, c.mid, c.tenant, c.id, c.body)
		if w.Code != http.StatusOK || pending {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	for _, id := range []string{"pinned", "unpinned", "disabled", "open", "root"} {
		if p := pendingOf(t, a, id); p != "" {
			t.Errorf("%s: pending %q", id, p)
		}
	}
	if audits := reportAudits(t, st); len(audits) != 0 {
		t.Fatalf("audits %v", audits)
	}
}

// The body is the issuer and the generation and nothing else; the issuer is an https issuer
// identifier.
func TestCatalogIssuerReportTakesOnlyAnIssuerAndAGeneration(t *testing.T) {
	a, _, mid := newReportTest(t)
	pinRow(t, a, "pinned", true, true)
	for name, body := range map[string]string{
		"empty":           ``,
		"no issuer":       `{"gen":1}`,
		"no gen":          `{"issuer":"https://as.example"}`,
		"a null gen":      `{"issuer":"https://as.example","gen":null}`,
		"an empty host":   reportBody("https://:443/realm", 1),
		"http":            reportBody("http://as.example", 1),
		"no host":         reportBody("https://", 1),
		"user info":       reportBody("https://u@as.example", 1),
		"a query":         reportBody("https://as.example/?a=1", 1),
		"a fragment":      reportBody("https://as.example/#f", 1),
		"spaces":          reportBody(" https://as.example", 1),
		"too long":        reportBody("https://as.example/"+strings.Repeat("a", catalogIssuerMax), 1),
		"negative gen":    reportBody("https://as.example", -1),
		"another field":   `{"issuer":"https://as.example","gen":1,"id":"x"}`,
		"two values":      reportBody("https://as.example", 1) + reportBody("https://as.example", 1),
		"past the bound":  `{"issuer":"https://as.example","gen":1}` + strings.Repeat(" ", catalogIssuerReportBodyMax),
		"a string gen":    `{"issuer":"https://as.example","gen":"1"}`,
		"text after":      reportBody("https://as.example", 1) + `x`,
		"a brace after":   reportBody("https://as.example", 1) + `}`,
		"an array issuer": `{"issuer":["https://as.example"],"gen":1}`,
	} {
		if w, _ := reportCall(a, mid, "tenant-a", "pinned", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if p := pendingOf(t, a, "pinned"); p != "" {
		t.Fatalf("pending %q", p)
	}
}

// A definition whose headers do not open is one Distribute leaves out: it takes no report.
func TestCatalogIssuerReportHidesARowDistributeLeavesOut(t *testing.T) {
	a, _, mid := newReportTest(t)
	row := store.MCPServerRow{ID: "broken", TenantID: "tenant-a", Name: "broken", Transport: "http", URL: "https://broken.example/mcp",
		Enabled: true, Auth: mcpAuthOAuth, HeadersEnc: "bm90LWEtdmFsaWQtY2lwaGVydGV4dA==", KeyRef: "tenant-a",
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		Catalog: store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/broken", Version: "1.0.0",
			URL: "https://broken.example/mcp", Issuer: "https://as.example/realm"}}
	if err := a.store.CreateMCPServer(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	if w, pending := reportCall(a, mid, "tenant-a", "broken", reportBody("https://as.moved.example", 1)); w.Code != http.StatusOK || pending {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if p := pendingOf(t, a, "broken"); p != "" {
		t.Fatalf("pending %q", p)
	}
}

// The reports share the live pin check's bound per workspace.
func TestCatalogIssuerReportIsBoundedPerWorkspace(t *testing.T) {
	a, _, mid := newReportTest(t)
	row := pinRow(t, a, "pinned", true, true)
	old := catalogPinBounds
	catalogPinBounds = &pinBounds{by: map[string]int{}}
	t.Cleanup(func() { catalogPinBounds = old })
	var dones []func()
	for i := 0; i < catalogPinInFlight; i++ {
		done, _ := catalogPinBounds.enter(mid)
		dones = append(dones, done)
	}
	w, _ := reportCall(a, mid, "tenant-a", "pinned", reportBody("https://as.moved.example", row.Catalog.PinGen))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("over the bound: %d", w.Code)
	}
	for _, d := range dones {
		d()
	}
	if w, pending := reportCall(a, mid, "tenant-a", "pinned", reportBody("https://as.moved.example", row.Catalog.PinGen)); w.Code != http.StatusOK || !pending {
		t.Fatalf("after the slots came back: %d %s", w.Code, w.Body)
	}
}

// Only the root "/" is no change: an issuer that differs from the pinned one by a "/" after a path
// is another issuer (the Agent's issuerEquivalent), and its report is taken.
func TestCatalogIssuerReportTakesASlashAfterAPath(t *testing.T) {
	a, _, mid := newReportTest(t)
	row := pinRow(t, a, "pinned", true, true)
	if _, pending := reportCall(a, mid, "tenant-a", "pinned", reportBody(row.Catalog.Issuer+"/", row.Catalog.PinGen)); !pending ||
		pendingOf(t, a, "pinned") != row.Catalog.Issuer+"/" {
		t.Fatalf("pending %q", pendingOf(t, a, "pinned"))
	}
}

// savingStore saves the definition (a new revision) right before the first saves reports reach
// the store, as an administrator's save racing the report would; broken also makes its headers
// unreadable.
type savingStore struct {
	mcpServerStore
	st     *store.SQL
	saves  int
	broken bool
}

func (s *savingStore) ReportMCPServerCatalogIssuer(ctx context.Context, r store.MCPServerIssuerReport) (bool, error) {
	if s.saves > 0 {
		s.saves--
		set := `revision=revision+1`
		if s.broken {
			set += `, headers_enc='bm90LWEtdmFsaWQtY2lwaGVydGV4dA==', key_ref='tenant-a'`
		}
		if _, err := s.st.DB().ExecContext(ctx, `UPDATE mcp_server SET `+set+` WHERE tenant_id=? AND id=?`, r.TenantID, r.ID); err != nil {
			return false, err
		}
	}
	return s.mcpServerStore.ReportMCPServerCatalogIssuer(ctx, r)
}

// A save between the read and the write makes the report read the definition again: one save is
// absorbed, a definition whose headers stopped opening is no longer reported, and one that keeps
// changing answers 409 for the Agent to report again.
func TestCatalogIssuerReportReadsAgainAfterASave(t *testing.T) {
	const moved = "https://as.moved.example"
	t.Run("one save", func(t *testing.T) {
		a, st, mid := newReportTest(t)
		row := pinRow(t, a, "pinned", true, true)
		a.store = &savingStore{mcpServerStore: a.store, st: st, saves: 1}
		if w, pending := reportCall(a, mid, "tenant-a", "pinned", reportBody(moved, row.Catalog.PinGen)); w.Code != http.StatusOK || !pending {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
	t.Run("headers broken by the save", func(t *testing.T) {
		a, st, mid := newReportTest(t)
		row := pinRow(t, a, "pinned", true, true)
		a.store = &savingStore{mcpServerStore: a.store, st: st, saves: 1, broken: true}
		if w, pending := reportCall(a, mid, "tenant-a", "pinned", reportBody(moved, row.Catalog.PinGen)); w.Code != http.StatusOK || pending {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if p := pendingOf(t, a, "pinned"); p != "" {
			t.Fatalf("pending %q on a row Distribute leaves out", p)
		}
	})
	t.Run("always changing", func(t *testing.T) {
		a, st, mid := newReportTest(t)
		row := pinRow(t, a, "pinned", true, true)
		a.store = &savingStore{mcpServerStore: a.store, st: st, saves: catalogIssuerReportTries}
		if w, _ := reportCall(a, mid, "tenant-a", "pinned", reportBody(moved, row.Catalog.PinGen)); w.Code != http.StatusConflict {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if p := pendingOf(t, a, "pinned"); p != "" {
			t.Fatalf("pending %q", p)
		}
	})
}
