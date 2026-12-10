package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

func TestMCPCatalogStatusSQLite(t *testing.T) {
	checkMCPCatalogStatus(t, openCatalogStatusSQLite(t))
}

func TestMCPCatalogStatusPostgres(t *testing.T) {
	checkMCPCatalogStatus(t, openCatalogStatusPostgres(t))
}

func TestMCPCatalogClaimBudgetsUnderConcurrencySQLite(t *testing.T) {
	checkMCPCatalogClaimConcurrency(t, openCatalogStatusSQLite(t))
}

func TestMCPCatalogClaimBudgetsUnderConcurrencyPostgres(t *testing.T) {
	checkMCPCatalogClaimConcurrency(t, openCatalogStatusPostgres(t))
}

func openCatalogStatusSQLite(t *testing.T) *SQL {
	t.Helper()
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return st
}

func openCatalogStatusPostgres(t *testing.T) *SQL {
	t.Helper()
	url, ok := pgtest.Schema(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
	}
	st, err := OpenPostgres(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return st
}

func catalogKey(name string) MCPCatalogStatusKey {
	return MCPCatalogStatusKey{Registry: "https://registry.example", Name: name, Version: "1"}
}

var roomy = MCPCatalogClaimBudget{PerMembership: 100, PerTenant: 100, Rows: 100}

// checkMCPCatalogStatus: claims within the budgets, refreshed or new, and what a new claim does
// to its row; the version read and the check recorded apart; due order; release and prune.
func checkMCPCatalogStatus(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	a, b, c, d := catalogKey("a/s"), catalogKey("b/s"), catalogKey("c/s"), catalogKey("d/s")

	got, made, err := st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{a, b, a}, 1000, roomy)
	if err != nil || made != 2 || got[a] != 1000 || got[b] != 1000 {
		t.Fatalf("claim a, b, a: %v %d %v", got, made, err)
	}
	rows, err := st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a, b, c})
	if err != nil || len(rows) != 2 || rows[a].NextAt != 1000 || rows[a].Snapshot != "" {
		t.Fatalf("rows %+v %v", rows, err)
	}
	// Claimed again: claimed_at stays.
	if got, made, err = st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{a}, 2000, roomy); err != nil || made != 0 || got[a] != 1000 {
		t.Fatalf("claim a again: %v %d %v", got, made, err)
	}

	// The budgets: a membership's, a tenant's, and the rows', which refuses a key whose row
	// exists as one whose row does not.
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{c}, 2000,
		MCPCatalogClaimBudget{PerMembership: 2, PerTenant: 100, Rows: 100}); made != 0 || len(got) != 0 {
		t.Errorf("past the membership's budget: %v", got)
	}
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m2", "t1", []MCPCatalogStatusKey{c}, 2000,
		MCPCatalogClaimBudget{PerMembership: 100, PerTenant: 2, Rows: 100}); made != 0 || len(got) != 0 {
		t.Errorf("past the tenant's budget: %v", got)
	}
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m3", "t2", []MCPCatalogStatusKey{a}, 2000,
		MCPCatalogClaimBudget{PerMembership: 100, PerTenant: 100, Rows: 2}); made != 0 || len(got) != 0 {
		t.Errorf("past the rows' budget, on a row that exists: %v", got)
	}

	// New rows made in one claim count against the rows' budget as they are made: with one
	// row left, one of two new keys is claimed.
	e, f := catalogKey("e/s"), catalogKey("f/s")
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m6", "t6", []MCPCatalogStatusKey{e, f}, 2000,
		MCPCatalogClaimBudget{PerMembership: 100, PerTenant: 100, Rows: 3}); made != 1 || len(got) != 1 {
		t.Errorf("two new keys with one row left: %v", got)
	}
	if err := st.ReleaseMCPCatalogClaims(ctx, "m6", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 0); err != nil {
		t.Fatal(err)
	}

	// The version read and the check are recorded apart.
	if err := st.RecordMCPCatalogVersion(ctx, a, "deleted", "spam", 3000); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, a, `{"remotes":[]}`, 3000, 90000); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, b, "", 3000, 5000); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, b, "", 5000, 6000); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, a, "", 9000, 9500); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a, b})
	if r := rows[a]; r.Status != "deleted" || r.StatusMessage != "spam" || r.StatusAt != 3000 || r.Snapshot != `{"remotes":[]}` ||
		r.CheckedAt != 3000 || r.Failures != 1 || r.AttemptAt != 9000 || r.NextAt != 9500 {
		t.Errorf("a: %+v", r)
	}
	if r := rows[b]; r.Snapshot != "" || r.CheckedAt != 0 || r.Failures != 2 || r.NextAt != 6000 || r.StatusAt != 0 {
		t.Errorf("b: %+v", r)
	}
	if err := st.RecordMCPCatalogCheck(ctx, a, `{"remotes":[{}]}`, 9600, 90000); err != nil {
		t.Fatal(err)
	}
	if rows, _ = st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a}); rows[a].Failures != 0 || rows[a].CheckedAt != 9600 {
		t.Errorf("a after a whole check: %+v", rows[a])
	}

	// Another membership's new claim on a row: due at once, failures cleared, as a new row.
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m2", "t1", []MCPCatalogStatusKey{a}, 10000, roomy); made != 1 || got[a] != 10000 {
		t.Fatalf("m2 claims a: %v", got)
	}
	if err := st.RecordMCPCatalogCheck(ctx, a, "", 10001, 90000); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m4", "t3", []MCPCatalogStatusKey{a}, 11000, roomy); err != nil {
		t.Fatal(err)
	}
	if rows, _ = st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a}); rows[a].NextAt != 11000 || rows[a].Failures != 0 {
		t.Errorf("a after a new claim: %+v", rows[a])
	}
	// A row due earlier keeps its place.
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m4", "t3", []MCPCatalogStatusKey{b}, 12000, roomy); err != nil {
		t.Fatal(err)
	}
	if rows, _ = st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{b}); rows[b].NextAt != 6000 {
		t.Errorf("b after a new claim: %+v", rows[b])
	}

	// Due: the longest overdue first.
	due, err := st.DueMCPCatalogStatus(ctx, 20000, 10)
	if err != nil || len(due) != 2 || due[0].Name != "b/s" || due[1].Name != "a/s" {
		t.Fatalf("due at 20000: %+v %v", due, err)
	}
	if due, _ = st.DueMCPCatalogStatus(ctx, 10000, 10); len(due) != 1 || due[0].Name != "b/s" {
		t.Errorf("due at 10000: %+v", due)
	}
	if due, _ = st.DueMCPCatalogStatus(ctx, 20000, 1); len(due) != 1 {
		t.Errorf("limit 1: %+v", due)
	}

	// Release: m4 holds a and b, its Agent now lists b only.
	if err := st.ReleaseMCPCatalogClaims(ctx, "m4", []MCPCatalogStatusKey{b, d}); err != nil {
		t.Fatal(err)
	}
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m4", "t3", []MCPCatalogStatusKey{a}, 13000, roomy); made != 1 || got[a] != 13000 {
		t.Errorf("a was not released from m4: %v %d", got, made)
	}
	// Prune: claims unseen since 1500 go (m1's on b; m1's on a was seen at 2000), then rows no
	// claim names.
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m5", "t4", []MCPCatalogStatusKey{d}, 1200, roomy); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneMCPCatalogStatus(ctx, 1500)
	if err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if rows, _ = st.ReadMCPCatalogStatus(ctx, []MCPCatalogStatusKey{a, b, d}); len(rows) != 2 || rows[d].Name != "" {
		t.Errorf("after prune: %+v", rows)
	}
}

// checkMCPCatalogClaimConcurrency: claims made at once on separate connections never pass a
// budget, for the rows as for one membership.
func checkMCPCatalogClaimConcurrency(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m0", "t0", []MCPCatalogStatusKey{catalogKey("seed/s")}, 1, roomy); err != nil {
		t.Fatal(err)
	}
	race := func(membership func(i int) string, budget MCPCatalogClaimBudget, prefix string) int {
		var wg sync.WaitGroup
		var mu sync.Mutex
		total := 0
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, made, err := st.ClaimMCPCatalogStatus(ctx, membership(i), fmt.Sprintf("t%d", i),
					[]MCPCatalogStatusKey{catalogKey(fmt.Sprintf("%s%d/s", prefix, i))}, 2, budget)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				total += made
				mu.Unlock()
			}(i)
		}
		wg.Wait()
		return total
	}
	// One row left: eight memberships of eight tenants claim eight new versions.
	if got := race(func(i int) string { return fmt.Sprintf("r%d", i) }, MCPCatalogClaimBudget{PerMembership: 9, PerTenant: 9, Rows: 2}, "row"); got != 1 {
		t.Errorf("rows budget: %d claims made with one row left", got)
	}
	// One claim left for a membership: it claims eight versions at once.
	if got := race(func(int) string { return "solo" }, MCPCatalogClaimBudget{PerMembership: 1, PerTenant: 99, Rows: 99}, "solo"); got != 1 {
		t.Errorf("membership budget: %d claims made with one left", got)
	}
}
