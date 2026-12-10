package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestMCPFeaturedSQLite(t *testing.T) { checkMCPFeatured(t, openCatalogStatusSQLite(t)) }

func TestMCPFeaturedPostgres(t *testing.T) { checkMCPFeatured(t, openCatalogStatusPostgres(t)) }

func TestMCPFeaturedConcurrentApplySQLite(t *testing.T) {
	checkMCPFeaturedConcurrentApply(t, openCatalogStatusSQLite(t))
}

func TestMCPFeaturedConcurrentApplyPostgres(t *testing.T) {
	checkMCPFeaturedConcurrentApply(t, openCatalogStatusPostgres(t))
}

func featuredAudit(tenantID, action string) AuditLog {
	return AuditLog{ID: NewID(), TenantID: tenantID, ActorKind: "user", ActorID: "a", Action: action, Target: "t", At: NowTS()}
}

func featuredRemoteRows(n int, tag string) []MCPFeaturedRemoteRow {
	out := make([]MCPFeaturedRemoteRow, n)
	for i := range out {
		out[i] = MCPFeaturedRemoteRow{
			Position: i, Name: fmt.Sprintf("com.example%d/mcp", i), Version: "1.0." + tag, Title: "T" + tag,
			RemoteIndex: i % 2, URL: "https://mcp.example/" + tag + "/…", Tier: "first-party",
			RelativeTo: `{"domain":"example.com"}`, IssuerHost: "auth.example.com", ReadAt: int64(1000 + i),
			ListedBy: `{"organisation":"example"}`,
		}
	}
	// One remote mcporigin had not read, with no relativeTo: the zero values round-trip too.
	out[n-1].ReadAt, out[n-1].RelativeTo, out[n-1].WarningBy = 0, "", ""
	return out
}

func checkMCPFeatured(t *testing.T, st *SQL) {
	ctx := context.Background()
	a, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateTenant(ctx, "ops", "Ops")
	if err != nil {
		t.Fatal(err)
	}

	// The shortlist copy: none before any attempt; a failure before any success is recorded
	// with no body; a success stores; an older or equal publication keeps the copy and clears
	// the error; a later failure keeps the copy.
	if _, found, err := st.GetMCPShortlistFetch(ctx); err != nil || found {
		t.Fatalf("empty copy: found %v, %v", found, err)
	}
	if err := st.RecordMCPShortlistFetchFailure(ctx, 10, "unavailable"); err != nil {
		t.Fatal(err)
	}
	if f, found, err := st.GetMCPShortlistFetch(ctx); err != nil || !found || f.Body != "" || f.LastError != "unavailable" || f.AttemptAt != 10 {
		t.Fatalf("after failure: %+v %v %v", f, found, err)
	}
	if ok, err := st.RecordMCPShortlistFetch(ctx, `{"v":1}`, "d1", 100, 20); err != nil || !ok {
		t.Fatalf("first copy: %v %v", ok, err)
	}
	if ok, err := st.RecordMCPShortlistFetch(ctx, `{"v":0}`, "d0", 100, 30); err != nil || ok {
		t.Fatalf("equal publication stored: %v %v", ok, err)
	}
	if ok, err := st.RecordMCPShortlistFetch(ctx, `{"v":0}`, "d0", 50, 30); err != nil || ok {
		t.Fatalf("older publication stored: %v %v", ok, err)
	}
	f, _, err := st.GetMCPShortlistFetch(ctx)
	if err != nil || f.Body != `{"v":1}` || f.Digest != "d1" || f.GeneratedAt != 100 || f.FetchedAt != 20 || f.AttemptAt != 30 || f.LastError != "" {
		t.Fatalf("after older: %+v %v", f, err)
	}
	if err := st.RecordMCPShortlistFetchFailure(ctx, 40, "x"+strings.Repeat("é", 2000)); err != nil {
		t.Fatal(err)
	}
	f, _, _ = st.GetMCPShortlistFetch(ctx)
	if f.Digest != "d1" || f.AttemptAt != 40 || len(f.LastError) > maxMCPErrorBytes || !strings.HasPrefix(f.LastError, "xé") || !utf8.ValidString(f.LastError) {
		t.Fatalf("after failure: %+v", f)
	}
	if ok, err := st.RecordMCPShortlistFetch(ctx, `{"v":2}`, "d2", 200, 50); err != nil || !ok {
		t.Fatalf("newer copy: %v %v", ok, err)
	}

	// A tenant holds nothing until an apply.
	if h, rows, err := st.GetTenantMCPFeatured(ctx, a.ID); err != nil || h.Held() || rows != nil {
		t.Fatalf("empty tenant: %+v %v %v", h, rows, err)
	}
	rows1 := featuredRemoteRows(4, "a")
	head1 := MCPFeaturedHead{Digest: "h1", GeneratedAt: 100, SpecVersion: "0.24-draft", ProminenceList: "648YX", AppliedAt: 5, AppliedBy: "admin1",
		AutoApply: true, AutoError: "ignored"}
	// The base must be what is held: "" for none.
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h0", head1, rows1, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedBaseChanged) {
		t.Fatalf("apply against a list not held: %v", err)
	}
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", head1, rows1, featuredAudit(a.ID, "mcp.featured.apply")); err != nil {
		t.Fatal(err)
	}
	h, rows, err := st.GetTenantMCPFeatured(ctx, a.ID)
	want := head1
	want.AutoApply, want.AutoError = false, ""
	if err != nil || h != want || !reflect.DeepEqual(rows, rows1) {
		t.Fatalf("applied:\n head %+v\n want %+v\n rows %+v\n want %+v (%v)", h, want, rows, rows1, err)
	}
	// Tenant isolation: the other tenant holds nothing.
	if h, rows, _ := st.GetTenantMCPFeatured(ctx, b.ID); h.Held() || len(rows) != 0 {
		t.Fatalf("tenant b sees a's list: %+v %v", h, rows)
	}
	// Same or older publication: refused, list kept.
	older := head1
	older.Digest = "h0"
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h1", older, rows1, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedNotNewer) {
		t.Fatalf("same generatedAt: %v", err)
	}
	// An approval computed against another list: refused, list kept.
	head2 := MCPFeaturedHead{Digest: "h2", GeneratedAt: 200, SpecVersion: "0.25-draft", ProminenceList: "ZZZ", AppliedAt: 6, AppliedBy: "auto"}
	rows2 := featuredRemoteRows(2, "b")
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", head2, rows2, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedBaseChanged) {
		t.Fatalf("stale base: %v", err)
	}
	if h, rows, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.Digest != "h1" || len(rows) != 4 {
		t.Fatalf("refused apply changed the list: %+v", h)
	}
	// The automatic apply: off by default, toggled with an audit row of what it replaced.
	if ids, err := st.ListTenantsMCPFeaturedAuto(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("auto list: %v %v", ids, err)
	}
	var auditBefore []bool
	auditOf := func(before bool) AuditLog {
		auditBefore = append(auditBefore, before)
		return featuredAudit(a.ID, "mcp.featured.auto")
	}
	if before, err := st.SetTenantMCPFeaturedAuto(ctx, a.ID, true, auditOf); err != nil || before {
		t.Fatal(before, err)
	}
	// A tenant that holds no list may turn it on; it is not listed until it holds one.
	if _, err := st.SetTenantMCPFeaturedAuto(ctx, b.ID, true, func(bool) AuditLog { return featuredAudit(b.ID, "mcp.featured.auto") }); err != nil {
		t.Fatal(err)
	}
	if ids, err := st.ListTenantsMCPFeaturedAuto(ctx); err != nil || !reflect.DeepEqual(ids, []string{a.ID}) {
		t.Fatalf("auto list: %v %v", ids, err)
	}
	if h, _, _ := st.GetTenantMCPFeatured(ctx, b.ID); h.Held() || !h.AutoApply {
		t.Fatalf("b: %+v", h)
	}
	if err := st.RecordTenantMCPFeaturedAutoError(ctx, a.ID, 7, "boom"); err != nil {
		t.Fatal(err)
	}
	if h, _, _ := st.GetTenantMCPFeatured(ctx, a.ID); !h.AutoApply || h.AutoError != "boom" || h.AutoErrorAt != 7 || h.Digest != "h1" {
		t.Fatalf("auto error: %+v", h)
	}
	// A newer apply replaces the list whole, keeps the setting and clears the failure.
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h1", head2, rows2, featuredAudit(a.ID, "mcp.featured.apply")); err != nil {
		t.Fatal(err)
	}
	h, rows, _ = st.GetTenantMCPFeatured(ctx, a.ID)
	if h.Digest != "h2" || h.AppliedBy != "auto" || !h.AutoApply || h.AutoError != "" || h.AutoErrorAt != 0 || !reflect.DeepEqual(rows, rows2) {
		t.Fatalf("second apply: %+v %+v", h, rows)
	}
	if before, err := st.SetTenantMCPFeaturedAuto(ctx, a.ID, false, auditOf); err != nil || !before {
		t.Fatal(before, err)
	}
	if !reflect.DeepEqual(auditBefore, []bool{false, true}) {
		t.Fatalf("audit saw %v", auditBefore)
	}
	logs, err := st.ListAuditByTenant(ctx, a.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var applies, autos int
	for _, l := range logs {
		switch l.Action {
		case "mcp.featured.apply":
			applies++
		case "mcp.featured.auto":
			autos++
		case "x":
			t.Fatalf("a refused write left its audit row: %+v", l)
		}
	}
	if applies != 2 || autos != 2 {
		t.Fatalf("audit rows: %d applies, %d autos", applies, autos)
	}
	// A failed audit insert leaves the list as it was.
	bad := featuredAudit(a.ID, "mcp.featured.apply")
	bad.ID = logs[0].ID
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h2", MCPFeaturedHead{Digest: "h3", GeneratedAt: 300}, rows1, bad); err == nil {
		t.Fatal("apply with a duplicate audit id succeeded")
	}
	if h, rows, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.Digest != "h2" || len(rows) != 2 {
		t.Fatalf("failed audit changed the list: %+v", h)
	}

	// An unknown tenant: no row is made.
	if err := st.ApplyTenantMCPFeatured(ctx, "nope", "", head1, rows1, featuredAudit("nope", "x")); !errors.Is(err, ErrMCPTenantNotFound) {
		t.Fatalf("unknown tenant apply: %v", err)
	}
	if _, err := st.SetTenantMCPFeaturedAuto(ctx, "nope", true, func(bool) AuditLog { return featuredAudit("nope", "x") }); !errors.Is(err, ErrMCPTenantNotFound) {
		t.Fatalf("unknown tenant auto: %v", err)
	}
	// Deleting the tenant takes its list with it.
	if err := st.DeleteTenant(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM tenant_mcp_featured WHERE tenant_id=?) +
		(SELECT COUNT(*) FROM tenant_mcp_featured_remote WHERE tenant_id=?)`, a.ID, a.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows left after DeleteTenant: %d %v", n, err)
	}
}

// checkMCPFeaturedConcurrentApply: two admins applying against the same base at once. One
// wins; the other is told the base changed, and the list is the winner's, whole.
func checkMCPFeaturedConcurrentApply(t *testing.T, st *SQL) {
	ctx := context.Background()
	a, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	const n = 6
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			head := MCPFeaturedHead{Digest: fmt.Sprintf("h%d", i), GeneratedAt: 100, AppliedBy: "admin"}
			errs[i] = st.ApplyTenantMCPFeatured(ctx, a.ID, "", head, featuredRemoteRows(3+i, fmt.Sprint(i)), featuredAudit(a.ID, "mcp.featured.apply"))
		}(i)
	}
	wg.Wait()
	won := -1
	for i, err := range errs {
		switch {
		case err == nil:
			if won >= 0 {
				t.Fatalf("applies %d and %d both won", won, i)
			}
			won = i
		case !errors.Is(err, ErrMCPFeaturedBaseChanged):
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	if won < 0 {
		t.Fatal("no apply won")
	}
	h, rows, err := st.GetTenantMCPFeatured(ctx, a.ID)
	if err != nil || h.Digest != fmt.Sprintf("h%d", won) || !reflect.DeepEqual(rows, featuredRemoteRows(3+won, fmt.Sprint(won))) {
		t.Fatalf("list after the race: %+v %d rows (%v), winner %d", h, len(rows), err, won)
	}
}
