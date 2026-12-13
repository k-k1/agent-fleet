package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMCPFeaturedSQLite(t *testing.T) { checkMCPFeatured(t, openCatalogStatusSQLite(t)) }

func TestMCPFeaturedPostgres(t *testing.T) { checkMCPFeatured(t, openCatalogStatusPostgres(t)) }

func TestMCPShortlistFetchSQLite(t *testing.T) { checkMCPShortlistFetch(t, openCatalogStatusSQLite(t)) }

func TestMCPShortlistFetchPostgres(t *testing.T) {
	checkMCPShortlistFetch(t, openCatalogStatusPostgres(t))
}

func TestMCPFeaturedAutoSQLite(t *testing.T) { checkMCPFeaturedAuto(t, openCatalogStatusSQLite(t)) }

func TestMCPFeaturedAutoPostgres(t *testing.T) { checkMCPFeaturedAuto(t, openCatalogStatusPostgres(t)) }

func TestMCPFeaturedConcurrentApplySQLite(t *testing.T) {
	checkMCPFeaturedConcurrentApply(t, openCatalogStatusSQLite(t))
}

func TestMCPFeaturedConcurrentApplyPostgres(t *testing.T) {
	checkMCPFeaturedConcurrentApply(t, openCatalogStatusPostgres(t))
}

// setCopy makes the deployment's copy the publication digest, as a fetch would, without the
// fetch's ordering: the store tests apply publications in any order.
func setCopy(t *testing.T, st *SQL, digest string) {
	t.Helper()
	if _, err := st.db.ExecContext(context.Background(),
		`INSERT INTO mcp_shortlist_fetch (id, digest) VALUES(?, ?) ON CONFLICT(id) DO UPDATE SET digest=excluded.digest`,
		MCPShortlistSource, digest); err != nil {
		t.Fatal(err)
	}
}

func featuredAudit(tenantID, action string) AuditLog {
	return AuditLog{ID: NewID(), TenantID: tenantID, ActorKind: "user", ActorID: "a", Action: action, Target: "t", At: NowTS()}
}

func featuredRemoteRows(n int, tag string) []MCPFeaturedRemoteRow {
	out := make([]MCPFeaturedRemoteRow, n)
	for i := range out {
		out[i] = MCPFeaturedRemoteRow{
			Position: i, Name: fmt.Sprintf("com.example%d/mcp", i), Version: "1.0." + tag, Title: "T" + tag,
			RemoteIndex: i % 2, URL: "https://mcp.example/" + tag + "/…", URLUnchanged: i%2 == 0, Tier: "first-party",
			RelativeTo: `{"domain":"example.com"}`, IssuerHost: "auth.example.com", ReadAt: int64(1000 + i),
			ListedBy: `{"organisation":"example"}`,
		}
	}
	// Every column holds a value somewhere, so a column the store forgets reads back wrong; and
	// one remote mcporigin had not read, with no relativeTo, round-trips its zero values.
	out[0].Tier, out[0].RelativeTo, out[0].WarningBy = "warning", "", "lookalike"
	out[1].Tier, out[1].RelativeTo, out[1].UnconfirmedBy = "unconfirmed", "", "not-read"
	out[n-1].ReadAt, out[n-1].RelativeTo = 0, ""
	return out
}

func manual(h MCPFeaturedHead) MCPFeaturedHead {
	h.AppliedBy = "admin1"
	return h
}

func automatic(h MCPFeaturedHead) MCPFeaturedHead {
	h.AppliedBy = MCPFeaturedAuto
	return h
}

func featuredAuditCount(t *testing.T, st *SQL, tenantID, action string) int {
	t.Helper()
	logs, err := st.ListAuditByTenant(context.Background(), tenantID, 100)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range logs {
		if l.Action == action {
			n++
		}
	}
	return n
}

// checkMCPShortlistFetch: the copy is ordered by publication time and the outcome by the
// attempts' start, each on its own, whatever order the writes arrive in.
func checkMCPShortlistFetch(t *testing.T, st *SQL) {
	ctx := context.Background()
	get := func() MCPShortlistFetch {
		t.Helper()
		f, found, err := st.GetMCPShortlistFetch(ctx)
		if err != nil || !found {
			t.Fatalf("copy: %v %v", found, err)
		}
		return f
	}
	if _, found, err := st.GetMCPShortlistFetch(ctx); err != nil || found {
		t.Fatalf("empty copy: found %v, %v", found, err)
	}
	// A failure before any success: no body.
	if err := st.RecordMCPShortlistFetchFailure(ctx, 10, "unavailable"); err != nil {
		t.Fatal(err)
	}
	if f := get(); f.Body != "" || f.Digest != "" || f.LastError != "unavailable" || f.AttemptAt != 10 {
		t.Fatalf("after failure: %+v", f)
	}
	if out, err := st.RecordMCPShortlistFetch(ctx, `{"v":1}`, "d1", 100, 20, false); err != nil || out != MCPShortlistStored {
		t.Fatalf("first copy: %v %v", out, err)
	}
	if f := get(); f.Body != `{"v":1}` || f.Digest != "d1" || f.GeneratedAt != 100 || f.FetchedAt != 20 || f.AttemptAt != 20 || f.LastError != "" {
		t.Fatalf("first copy: %+v", f)
	}
	// The same publication again: normal, and it clears an earlier failure.
	if err := st.RecordMCPShortlistFetchFailure(ctx, 25, "boom"); err != nil {
		t.Fatal(err)
	}
	if out, err := st.RecordMCPShortlistFetch(ctx, `{"v":1}`, "d1", 100, 30, false); err != nil || out != MCPShortlistSame {
		t.Fatalf("same: %v %v", out, err)
	}
	if f := get(); f.Digest != "d1" || f.FetchedAt != 20 || f.AttemptAt != 30 || f.LastError != "" {
		t.Fatalf("after same: %+v", f)
	}
	// Same publication time, other content: the copy stays and the conflict is visible.
	if out, err := st.RecordMCPShortlistFetch(ctx, `{"v":"x"}`, "dx", 100, 40, false); err != nil || out != MCPShortlistConflict {
		t.Fatalf("conflict: %v %v", out, err)
	}
	if f := get(); f.Body != `{"v":1}` || f.Digest != "d1" || f.AttemptAt != 40 || f.LastError != MCPShortlistConflictCode {
		t.Fatalf("after conflict: %+v", f)
	}
	// An older publication: the copy stays, and the attempt did not confirm it.
	if out, err := st.RecordMCPShortlistFetch(ctx, `{"v":0}`, "d0", 50, 50, false); err != nil || out != MCPShortlistOlder {
		t.Fatalf("older: %v %v", out, err)
	}
	if f := get(); f.Digest != "d1" || f.AttemptAt != 50 || f.LastError != MCPShortlistNotNewerCode || f.FetchedAt != 20 {
		t.Fatalf("after older: %+v", f)
	}
	// Attempts finishing out of order. A failure of the attempt started at 70 lands first; the
	// attempt started at 60 then succeeds with a newer publication. The copy moves (its own
	// order), the outcome stays the later attempt's failure (the attempts' order).
	if err := st.RecordMCPShortlistFetchFailure(ctx, 70, "timeout"); err != nil {
		t.Fatal(err)
	}
	if out, err := st.RecordMCPShortlistFetch(ctx, `{"v":2}`, "d2", 200, 60, false); err != nil || out != MCPShortlistStored {
		t.Fatalf("late success: %v %v", out, err)
	}
	if f := get(); f.Body != `{"v":2}` || f.Digest != "d2" || f.GeneratedAt != 200 || f.FetchedAt != 60 || f.AttemptAt != 70 || f.LastError != "timeout" {
		t.Fatalf("after late success: %+v", f)
	}
	// A late failure of an earlier attempt does not hide a later success.
	if out, err := st.RecordMCPShortlistFetch(ctx, `{"v":2}`, "d2", 200, 90, false); err != nil || out != MCPShortlistSame {
		t.Fatalf("same: %v %v", out, err)
	}
	if err := st.RecordMCPShortlistFetchFailure(ctx, 80, "late"); err != nil {
		t.Fatal(err)
	}
	if f := get(); f.AttemptAt != 90 || f.LastError != "" || f.Digest != "d2" {
		t.Fatalf("after late failure: %+v", f)
	}
	// Only a code is kept: an error's text (it can carry a URL) is refused and nothing is
	// written.
	for _, bad := range notCodes() {
		if err := st.RecordMCPShortlistFetchFailure(ctx, 100, bad); !errors.Is(err, ErrMCPFailureCode) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if f := get(); f.AttemptAt != 90 || f.LastError != "" {
		t.Fatalf("after refused failures: %+v", f)
	}
	if err := st.RecordMCPShortlistFetchFailure(ctx, 100, "http-503"); err != nil {
		t.Fatal(err)
	}
	if f := get(); f.AttemptAt != 100 || f.LastError != "http-503" || f.Digest != "d2" {
		t.Fatalf("after code: %+v", f)
	}
	if out, err := st.RecordMCPShortlistFetch(ctx, `{"v":1}`, "d1", 100, 110, true); err != nil || out != MCPShortlistOlder {
		t.Fatalf("older verified publication: %v %v", out, err)
	}
	if f := get(); f.Digest != "d2" || f.GeneratedAt != 200 || f.FetchedAt != 60 || f.AttemptAt != 110 ||
		f.LastError != MCPShortlistNotNewerCode || f.CanApply(true) {
		t.Fatalf("older verified publication displaced the current copy: %+v", f)
	}
	if out, err := st.RecordMCPShortlistFetch(ctx, `{"v":"signed"}`, "d3", 200, 120, true); err != nil || out != MCPShortlistStored {
		t.Fatalf("verified publication of the same generation: %v %v", out, err)
	}
	if f := get(); f.Digest != "d3" || f.GeneratedAt != 200 || f.FetchedAt != 120 || f.AttemptAt != 120 || !f.CanApply(true) {
		t.Fatalf("verified publication did not replace the unsigned copy: %+v", f)
	}
}

// notCodes are failures that must never be recorded: an error's text, a URL, markup, too long.
func notCodes() []string {
	return []string{
		"", "timeout ", "Timeout", "a b", "-x", "x-", "x--y", strings.Repeat("a", 65),
		"malformed: source \"https://evil.example/?token=sk-live\"",
		"https://user:secret@mcp.example/mcp", "dial tcp 203.0.113.5:443: refused", "<b>x</b>", "é",
	}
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

	// A tenant holds nothing until an apply.
	if h, rows, err := st.GetTenantMCPFeatured(ctx, a.ID); err != nil || h.Held() || rows != nil {
		t.Fatalf("empty tenant: %+v %v %v", h, rows, err)
	}
	rows1 := featuredRemoteRows(4, "a")
	head1 := manual(MCPFeaturedHead{Digest: "h1", GeneratedAt: 100, SpecVersion: "0.24-draft", ProminenceList: "648YX", AppliedAt: 5,
		AutoApply: true, AutoError: "ignored"})
	// The copy must still be the publication applied, read in the apply's transaction.
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, false, head1, rows1, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedPublicationMoved) {
		t.Fatalf("apply with no copy: %v", err)
	}
	setCopy(t, st, "h9")
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, false, head1, rows1, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedPublicationMoved) {
		t.Fatalf("apply of another publication than the copy: %v", err)
	}
	setCopy(t, st, "h1")
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, true, head1, rows1, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedPublicationMoved) {
		t.Fatalf("apply required verification of the copy: %v", err)
	}
	if _, err := st.RecordMCPShortlistFetch(ctx, "{}", head1.Digest, head1.GeneratedAt, 101, true); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPShortlistFetchFailure(ctx, 102, "unverified"); err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, true, head1, rows1, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedPublicationMoved) {
		t.Fatalf("apply after a failed verification: %v", err)
	}
	// The base must be what is held: "" for none.
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h0", false, false, head1, rows1, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedBaseChanged) {
		t.Fatalf("apply against a list not held: %v", err)
	}
	// A manual apply names an identity, an automatic one "auto".
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, false, automatic(head1), rows1, featuredAudit(a.ID, "x")); err == nil {
		t.Fatal("manual apply by auto")
	}
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", true, false, head1, rows1, featuredAudit(a.ID, "x")); err == nil {
		t.Fatal("automatic apply by an identity")
	}
	// The audit row is bound to the tenant written.
	for _, tid := range []string{b.ID, ""} {
		if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, false, head1, rows1, featuredAudit(tid, "x")); !errors.Is(err, ErrMCPFeaturedAuditTenant) {
			t.Fatalf("audit for %q: %v", tid, err)
		}
	}
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, false, head1, rows1, featuredAudit(a.ID, "mcp.featured.apply")); err != nil {
		t.Fatal(err)
	}
	h, rows, err := st.GetTenantMCPFeatured(ctx, a.ID)
	want := head1
	want.AutoApply, want.AutoError = false, ""
	if err != nil || h != want || !reflect.DeepEqual(rows, rows1) {
		t.Fatalf("applied:\n head %+v\n want %+v\n rows %+v\n want %+v (%v)", h, want, rows, rows1, err)
	}
	// Tenant isolation: the other tenant holds nothing, and no audit row of a refused write
	// was left anywhere.
	if h, rows, _ := st.GetTenantMCPFeatured(ctx, b.ID); h.Held() || len(rows) != 0 {
		t.Fatalf("tenant b sees a's list: %+v %v", h, rows)
	}
	if n := featuredAuditCount(t, st, b.ID, "x") + featuredAuditCount(t, st, a.ID, "x"); n != 0 {
		t.Fatalf("%d audit rows of refused writes", n)
	}
	// Same or older publication: refused, list kept.
	older := head1
	older.Digest = "h0"
	setCopy(t, st, "h0")
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h1", false, false, older, rows1, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedNotNewer) {
		t.Fatalf("same generatedAt: %v", err)
	}
	// An approval computed against another list: refused, list kept.
	head2 := manual(MCPFeaturedHead{Digest: "h2", GeneratedAt: 200, SpecVersion: "0.25-draft", ProminenceList: "ZZZ", AppliedAt: 6})
	rows2 := featuredRemoteRows(2, "b")
	setCopy(t, st, "h2")
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, false, head2, rows2, featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedBaseChanged) {
		t.Fatalf("stale base: %v", err)
	}
	if h, rows, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.Digest != "h1" || len(rows) != 4 {
		t.Fatalf("refused apply changed the list: %+v", h)
	}
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h1", false, false, head2, rows2, featuredAudit(a.ID, "mcp.featured.apply")); err != nil {
		t.Fatal(err)
	}
	if h, rows, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.Digest != "h2" || !reflect.DeepEqual(rows, rows2) {
		t.Fatalf("second apply: %+v %+v", h, rows)
	}
	// A failed audit insert leaves the list as it was.
	logs, err := st.ListAuditByTenant(ctx, a.ID, 50)
	if err != nil || len(logs) == 0 {
		t.Fatal(logs, err)
	}
	bad := featuredAudit(a.ID, "mcp.featured.apply")
	bad.ID = logs[0].ID
	setCopy(t, st, "h3")
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h2", false, false, manual(MCPFeaturedHead{Digest: "h3", GeneratedAt: 300}), rows1, bad); err == nil {
		t.Fatal("apply with a duplicate audit id succeeded")
	}
	if h, rows, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.Digest != "h2" || len(rows) != 2 {
		t.Fatalf("failed audit changed the list: %+v", h)
	}
	if n := featuredAuditCount(t, st, a.ID, "mcp.featured.apply"); n != 2 {
		t.Fatalf("%d apply audit rows", n)
	}

	// An unknown tenant: no row is made.
	if err := st.ApplyTenantMCPFeatured(ctx, "nope", "", false, false, head1, rows1, featuredAudit("nope", "x")); !errors.Is(err, ErrMCPTenantNotFound) {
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

// checkMCPFeaturedAuto: the switch, and an automatic apply decided before the switch went off.
func checkMCPFeaturedAuto(t *testing.T, st *SQL) {
	ctx := context.Background()
	a, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateTenant(ctx, "ops", "Ops")
	if err != nil {
		t.Fatal(err)
	}
	var auditBefore []bool
	switchA := func(on bool) bool {
		t.Helper()
		before, err := st.SetTenantMCPFeaturedAuto(ctx, a.ID, on, func(before bool) AuditLog {
			auditBefore = append(auditBefore, before)
			return featuredAudit(a.ID, "mcp.featured.auto")
		})
		if err != nil {
			t.Fatal(err)
		}
		return before
	}
	if ids, err := st.ListTenantsMCPFeaturedAuto(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("auto list: %v %v", ids, err)
	}
	// The audit row is bound to the tenant written: refused, nothing changes.
	if _, err := st.SetTenantMCPFeaturedAuto(ctx, a.ID, true, func(bool) AuditLog { return featuredAudit(b.ID, "mcp.featured.auto") }); !errors.Is(err, ErrMCPFeaturedAuditTenant) {
		t.Fatalf("audit for b: %v", err)
	}
	if h, _, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.AutoApply {
		t.Fatal("refused switch turned it on")
	}
	if switchA(true) {
		t.Fatal("was on")
	}
	// On, but no list held: never listed, and the first list is never automatic.
	if ids, _ := st.ListTenantsMCPFeaturedAuto(ctx); len(ids) != 0 {
		t.Fatalf("auto list without a list held: %v", ids)
	}
	head1 := automatic(MCPFeaturedHead{Digest: "h1", GeneratedAt: 100})
	setCopy(t, st, "h1")
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", true, false, head1, featuredRemoteRows(3, "a"), featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedAutoOff) {
		t.Fatalf("automatic first list: %v", err)
	}
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, false, manual(head1), featuredRemoteRows(3, "a"), featuredAudit(a.ID, "mcp.featured.apply")); err != nil {
		t.Fatal(err)
	}
	ids, err := st.ListTenantsMCPFeaturedAuto(ctx)
	if err != nil || !reflect.DeepEqual(ids, []string{a.ID}) {
		t.Fatalf("auto list: %v %v", ids, err)
	}
	// The worker read the list and the held digest; the admin turns the switch off; the worker's
	// apply is then refused and the list stays.
	if !switchA(false) {
		t.Fatal("was off")
	}
	head2 := automatic(MCPFeaturedHead{Digest: "h2", GeneratedAt: 200})
	setCopy(t, st, "h2")
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h1", true, false, head2, featuredRemoteRows(2, "b"), featuredAudit(a.ID, "x")); !errors.Is(err, ErrMCPFeaturedAutoOff) {
		t.Fatalf("automatic apply after the switch went off: %v", err)
	}
	if h, _, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.Digest != "h1" {
		t.Fatalf("list replaced after the switch went off: %+v", h)
	}
	// Its failure is not recorded either: the switch is off.
	if ok, err := st.RecordTenantMCPFeaturedAutoError(ctx, a.ID, "h1", 7, "boom"); err != nil || ok {
		t.Fatalf("error recorded while off: %v %v", ok, err)
	}
	// On again: the automatic apply goes through, and clears a recorded failure.
	switchA(true)
	if ok, err := st.RecordTenantMCPFeaturedAutoError(ctx, a.ID, "h1", 7, "boom"); err != nil || !ok {
		t.Fatalf("error not recorded: %v %v", ok, err)
	}
	if h, _, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.AutoError != "boom" || h.AutoErrorAt != 7 || h.Digest != "h1" {
		t.Fatalf("auto error: %+v", h)
	}
	// Same list, still on: a later attempt's failure replaces it, and an earlier attempt's,
	// written late, does not hide it.
	if ok, err := st.RecordTenantMCPFeaturedAutoError(ctx, a.ID, "h1", 30, "timeout"); err != nil || !ok {
		t.Fatalf("later error: %v %v", ok, err)
	}
	if ok, err := st.RecordTenantMCPFeaturedAutoError(ctx, a.ID, "h1", 20, "late"); err != nil || ok {
		t.Fatalf("earlier error written late: %v %v", ok, err)
	}
	if h, _, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.AutoError != "timeout" || h.AutoErrorAt != 30 {
		t.Fatalf("after out-of-order errors: %+v", h)
	}
	// Only a code is kept.
	for _, bad := range notCodes() {
		if ok, err := st.RecordTenantMCPFeaturedAutoError(ctx, a.ID, "h1", 40, bad); !errors.Is(err, ErrMCPFailureCode) || ok {
			t.Fatalf("%q: %v %v", bad, ok, err)
		}
	}
	if h, _, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.AutoError != "timeout" || h.AutoErrorAt != 30 {
		t.Fatalf("after refused codes: %+v", h)
	}
	if err := st.ApplyTenantMCPFeatured(ctx, a.ID, "h1", true, false, head2, featuredRemoteRows(2, "b"), featuredAudit(a.ID, "mcp.featured.apply")); err != nil {
		t.Fatal(err)
	}
	h, _, _ := st.GetTenantMCPFeatured(ctx, a.ID)
	if h.Digest != "h2" || h.AppliedBy != MCPFeaturedAuto || !h.AutoApply || h.AutoError != "" || h.AutoErrorAt != 0 {
		t.Fatalf("after automatic apply: %+v", h)
	}
	// An older attempt's failure, against the list held before, never lands on the new one.
	if ok, err := st.RecordTenantMCPFeaturedAutoError(ctx, a.ID, "h1", 8, "stale"); err != nil || ok {
		t.Fatalf("stale error recorded: %v %v", ok, err)
	}
	if h, _, _ := st.GetTenantMCPFeatured(ctx, a.ID); h.AutoError != "" {
		t.Fatalf("stale error: %+v", h)
	}
	if !reflect.DeepEqual(auditBefore, []bool{false, true, false}) {
		t.Fatalf("audit saw %v", auditBefore)
	}
	if n := featuredAuditCount(t, st, a.ID, "mcp.featured.auto"); n != 3 {
		t.Fatalf("%d switch audit rows", n)
	}
	if n := featuredAuditCount(t, st, a.ID, "x") + featuredAuditCount(t, st, b.ID, "mcp.featured.auto"); n != 0 {
		t.Fatalf("%d audit rows of refused writes", n)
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
	setCopy(t, st, "h1")
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			head := manual(MCPFeaturedHead{Digest: "h1", GeneratedAt: 100})
			errs[i] = st.ApplyTenantMCPFeatured(ctx, a.ID, "", false, false, head, featuredRemoteRows(3+i, fmt.Sprint(i)), featuredAudit(a.ID, "mcp.featured.apply"))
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
	if err != nil || h.Digest != "h1" || !reflect.DeepEqual(rows, featuredRemoteRows(3+won, fmt.Sprint(won))) {
		t.Fatalf("list after the race: %+v %d rows (%v), winner %d", h, len(rows), err, won)
	}
}

// TestMCPFeaturedApplySharesTheCopyPostgres: an apply holds the copy's row with a shared lock.
// While one is held (here by a transaction standing in for a long apply), another tenant's apply
// goes ahead, and a fetch storing a newer publication waits for it.
func TestMCPFeaturedApplySharesTheCopyPostgres(t *testing.T) {
	st := openCatalogStatusPostgres(t)
	ctx := context.Background()
	b, err := st.CreateTenant(ctx, "ops", "Ops")
	if err != nil {
		t.Fatal(err)
	}
	setCopy(t, st, "h1")
	if _, err := st.db.ExecContext(ctx, `UPDATE mcp_shortlist_fetch SET generated_at=100 WHERE id=?`, MCPShortlistSource); err != nil {
		t.Fatal(err)
	}
	holder, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	var d string
	if err := holder.QueryRowContext(ctx, `SELECT digest FROM mcp_shortlist_fetch WHERE id=? FOR SHARE`, MCPShortlistSource).Scan(&d); err != nil {
		t.Fatal(err)
	}
	actx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := st.ApplyTenantMCPFeatured(actx, b.ID, "", false, false, manual(MCPFeaturedHead{Digest: "h1", GeneratedAt: 100}),
		featuredRemoteRows(2, "a"), featuredAudit(b.ID, "mcp.featured.apply")); err != nil {
		t.Fatalf("apply beside a held shared lock: %v", err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}

	// An apply holds the lock itself until its commit. It is held mid-transaction here by an
	// uncommitted audit row with the id the apply inserts, which it waits on after reading the
	// copy; a fetch meanwhile waits for the apply.
	c, err := st.CreateTenant(ctx, "dev", "Dev")
	if err != nil {
		t.Fatal(err)
	}
	audit := featuredAudit(c.ID, "mcp.featured.apply")
	blocker, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(ctx, `INSERT INTO audit_log(id, tenant_id, actor_kind, actor_id, action, target, detail, at, http_status)
		VALUES(?, ?, 'user', 'x', 'x', '', '', ?, 0)`, audit.ID, c.ID, audit.At); err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() {
		applied <- st.ApplyTenantMCPFeatured(ctx, c.ID, "", false, false, manual(MCPFeaturedHead{Digest: "h1", GeneratedAt: 100}),
			featuredRemoteRows(2, "c"), audit)
	}()
	time.Sleep(300 * time.Millisecond) // the apply reaches its audit insert
	stored := make(chan error, 1)
	go func() {
		_, err := st.RecordMCPShortlistFetch(ctx, `{"v":2}`, "h2", 200, 300, false)
		stored <- err
	}()
	select {
	case err := <-stored:
		t.Fatalf("a fetch stored while an apply held the copy: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatalf("the apply: %v", err)
	}
	if err := <-stored; err != nil {
		t.Fatal(err)
	}
}
