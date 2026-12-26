package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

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
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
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

// catalogRow reads key's row; ok is false when there is none.
func catalogRow(t *testing.T, st *SQL, k MCPCatalogStatusKey) (MCPCatalogStatus, bool) {
	t.Helper()
	r, err := scanMCPCatalogStatus(st.db.QueryRowContext(context.Background(),
		`SELECT `+mcpCatalogStatusCols+` FROM mcp_catalog_status WHERE registry=? AND name=? AND version=?`, k.Registry, k.Name, k.Version))
	if errors.Is(err, sql.ErrNoRows) {
		return r, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return r, true
}

// begin issues membership's next list generation.
func begin(t *testing.T, st *SQL, membershipID string) int64 {
	t.Helper()
	gen, err := st.BeginMCPCatalogList(context.Background(), membershipID, 1)
	if err != nil {
		t.Fatal(err)
	}
	return gen
}

func whole(started, at, next int64) MCPCatalogCheck {
	return MCPCatalogCheck{Version: &MCPCatalogVersionRead{Status: "active"}, Snapshot: `{"remotes":[]}`, StartedAt: started, At: at, NextAt: next}
}

// checkMCPCatalogStatus: claims within the budgets, refreshed or new, and what a new claim does
// to its row; a check recorded in one statement; the list's renewals and releases; due order and
// prune.
func checkMCPCatalogStatus(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	a, b, c, d := catalogKey("a/s"), catalogKey("b/s"), catalogKey("c/s"), catalogKey("d/s")

	got, made, err := st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{a, b, a}, 1000, 0, roomy)
	if err != nil || made != 2 || got[a] != 1000 || got[b] != 1000 {
		t.Fatalf("claim a, b, a: %v %d %v", got, made, err)
	}
	if r, ok := catalogRow(t, st, a); !ok || r.NextAt != 1000 || r.Snapshot != "" {
		t.Fatalf("a's row: %+v %v", r, ok)
	}
	if _, ok := catalogRow(t, st, c); ok {
		t.Fatal("a row for an unclaimed key")
	}
	// Claimed again: claimed_at stays.
	if got, made, err = st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{a}, 2000, 0, roomy); err != nil || made != 0 || got[a] != 1000 {
		t.Fatalf("claim a again: %v %d %v", got, made, err)
	}

	// The budgets: a membership's, a tenant's, and the rows', which refuses a key whose row
	// exists as one whose row does not.
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{c}, 2000, 0,
		MCPCatalogClaimBudget{PerMembership: 2, PerTenant: 100, Rows: 100}); made != 0 || len(got) != 0 {
		t.Errorf("past the membership's budget: %v", got)
	}
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m2", "t1", []MCPCatalogStatusKey{c}, 2000, 0,
		MCPCatalogClaimBudget{PerMembership: 100, PerTenant: 2, Rows: 100}); made != 0 || len(got) != 0 {
		t.Errorf("past the tenant's budget: %v", got)
	}
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m3", "t2", []MCPCatalogStatusKey{a}, 2000, 0,
		MCPCatalogClaimBudget{PerMembership: 100, PerTenant: 100, Rows: 2}); made != 0 || len(got) != 0 {
		t.Errorf("past the rows' budget, on a row that exists: %v", got)
	}
	// New rows made in one claim count against the rows' budget as they are made: with one
	// row left, one of two new keys is claimed.
	e, f := catalogKey("e/s"), catalogKey("f/s")
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m6", "t6", []MCPCatalogStatusKey{e, f}, 2000, 0,
		MCPCatalogClaimBudget{PerMembership: 100, PerTenant: 100, Rows: 3}); made != 1 || len(got) != 1 {
		t.Errorf("two new keys with one row left: %v", got)
	}
	if _, _, err := st.TouchMCPCatalogClaims(ctx, "m6", nil, 2500, begin(t, st, "m6")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 0); err != nil {
		t.Fatal(err)
	}

	// A check is one write: the version read, the snapshot and the schedule together (after
	// the claims' lock on Postgres).
	n0 := st.db.stmts.Load()
	if err := st.RecordMCPCatalogCheck(ctx, a, whole(3000, 3100, 90000)); err != nil {
		t.Fatal(err)
	}
	want := int64(1)
	if st.dialect == "postgres" {
		want++
	}
	if n := st.db.stmts.Load() - n0; n != want {
		t.Errorf("a whole check took %d statements; want %d", n, want)
	}
	r, _ := catalogRow(t, st, a)
	if r.Status != "active" || r.StatusAt != 3000 || r.CheckedAt != 3000 || r.AttemptAt != 3100 || r.NextAt != 90000 || r.Snapshot == "" {
		t.Errorf("a after a whole check: %+v", r)
	}
	// The version read alone (the other reads failed): the status moves, the whole check stays.
	if err := st.RecordMCPCatalogCheck(ctx, a, MCPCatalogCheck{Version: &MCPCatalogVersionRead{Status: "deleted", Message: "spam"},
		StartedAt: 9000, At: 9100, NextAt: 9500}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, b, MCPCatalogCheck{StartedAt: 3000, At: 3000, NextAt: 5000}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, b, MCPCatalogCheck{StartedAt: 5000, At: 5000, NextAt: 6000}); err != nil {
		t.Fatal(err)
	}
	if r, _ := catalogRow(t, st, a); r.Status != "deleted" || r.StatusMessage != "spam" || r.StatusAt != 9000 || r.Snapshot != `{"remotes":[]}` ||
		r.CheckedAt != 3000 || r.Failures != 1 || r.AttemptAt != 9100 || r.NextAt != 9500 {
		t.Errorf("a: %+v", r)
	}
	if r, _ := catalogRow(t, st, b); r.Snapshot != "" || r.CheckedAt != 0 || r.Failures != 2 || r.NextAt != 6000 || r.StatusAt != 0 {
		t.Errorf("b: %+v", r)
	}

	// Another membership's new claim keeps a failed row's wait and its failures, also when it
	// claims again after a release.
	for i, now := range []int64{9200, 9300} {
		if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m2", "t1", []MCPCatalogStatusKey{a}, now, 0, roomy); made != 1 || got[a] != now {
			t.Fatalf("m2 claims a (%d): %v", i, got)
		}
		if r, _ := catalogRow(t, st, a); r.NextAt != 9500 || r.Failures != 1 {
			t.Errorf("a after a new claim on a failed row (%d): %+v", i, r)
		}
		if _, _, err := st.TouchMCPCatalogClaims(ctx, "m2", nil, now+1, begin(t, st, "m2")); err != nil {
			t.Fatal(err)
		}
	}
	// On a row with no failures, a new claim brings the next read forward to now.
	if err := st.RecordMCPCatalogCheck(ctx, a, whole(9600, 9700, 90000)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m4", "t3", []MCPCatalogStatusKey{a}, 11000, 0, roomy); err != nil {
		t.Fatal(err)
	}
	if r, _ := catalogRow(t, st, a); r.NextAt != 11000 || r.Failures != 0 {
		t.Errorf("a after a new claim: %+v", r)
	}
	// A whole check started before a claim leaves the row due: the claimer cannot be shown it.
	if err := st.RecordMCPCatalogCheck(ctx, a, whole(10500, 11500, 90000)); err != nil {
		t.Fatal(err)
	}
	if r, _ := catalogRow(t, st, a); r.NextAt != 11500 {
		t.Errorf("a after a check started before m4's claim: %+v", r)
	}
	if err := st.RecordMCPCatalogCheck(ctx, a, whole(11600, 11700, 90000)); err != nil {
		t.Fatal(err)
	}
	if r, _ := catalogRow(t, st, a); r.NextAt != 90000 {
		t.Errorf("a after a check started after every claim: %+v", r)
	}
	// A row due earlier keeps its place.
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m4", "t3", []MCPCatalogStatusKey{b}, 12000, 0, roomy); err != nil {
		t.Fatal(err)
	}
	if r, _ := catalogRow(t, st, b); r.NextAt != 6000 {
		t.Errorf("b after a new claim: %+v", r)
	}

	// Due: the longest overdue first.
	due, err := st.DueMCPCatalogStatus(ctx, 100000, 10)
	if err != nil || len(due) != 2 || due[0].Name != "b/s" || due[1].Name != "a/s" {
		t.Fatalf("due at 100000: %+v %v", due, err)
	}
	if due, _ = st.DueMCPCatalogStatus(ctx, 10000, 10); len(due) != 1 || due[0].Name != "b/s" {
		t.Errorf("due at 10000: %+v", due)
	}
	if due, _ = st.DueMCPCatalogStatus(ctx, 100000, 1); len(due) != 1 {
		t.Errorf("limit 1: %+v", due)
	}

	// The list: m4 holds a and b. Its Agent lists b, d (never claimed) and many more; the list
	// was asked for after a's claim, so a is released.
	listed := []MCPCatalogStatusKey{b, d}
	for i := 0; i < 10000; i++ {
		listed = append(listed, catalogKey(fmt.Sprintf("listed%d/s", i)))
	}
	g := begin(t, st, "m4")
	n0 = st.db.stmts.Load()
	held, restored, err := st.TouchMCPCatalogClaims(ctx, "m4", listed, 13000, g)
	if err != nil || restored != 0 || len(held) != 1 || held[b].ClaimedAt != 12000 || held[b].Row.Failures != 2 || held[b].Row.NextAt != 6000 {
		t.Fatalf("touch: %+v %d %v", held, restored, err)
	}
	// The list's generation read and written, one read of the claims, one statement per claim
	// held, and the lock on Postgres; the length of the list costs nothing.
	if n := st.db.stmts.Load() - n0; n > 6 {
		t.Errorf("touch with 10,002 listed keys and 2 claims took %d statements", n)
	}
	if _, ok := catalogRow(t, st, d); ok {
		t.Error("a listed key with no claim got a row")
	}
	// A list asked for before an add finished does not release the add's claim.
	late := begin(t, st, "m4")
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m4", "t3", []MCPCatalogStatusKey{a}, 13100, 0, roomy); made != 1 || got[a] != 13100 {
		t.Errorf("a was not released from m4: %v %d", got, made)
	}
	if _, _, err := st.TouchMCPCatalogClaims(ctx, "m4", []MCPCatalogStatusKey{b}, 13200, late); err != nil {
		t.Fatal(err)
	}
	if held, _, _ = st.TouchMCPCatalogClaims(ctx, "m4", []MCPCatalogStatusKey{a, b}, 13300, begin(t, st, "m4")); len(held) != 2 {
		t.Errorf("a claim made after the list was asked for went: %+v", held)
	}

	// A claim whose row went has it made again, due at once, by the list and by the add.
	if _, err := st.db.ExecContext(ctx, `DELETE FROM mcp_catalog_status WHERE name=?`, "b/s"); err != nil {
		t.Fatal(err)
	}
	if held, restored, _ = st.TouchMCPCatalogClaims(ctx, "m4", []MCPCatalogStatusKey{a, b}, 14000, begin(t, st, "m4")); restored != 1 ||
		held[b].Row.NextAt != 14000 || held[b].ClaimedAt != 12000 {
		t.Errorf("touch with b's row gone: %+v %d", held[b], restored)
	}
	if r, ok := catalogRow(t, st, b); !ok || r.NextAt != 14000 {
		t.Errorf("b's row made again: %+v %v", r, ok)
	}
	if _, err := st.db.ExecContext(ctx, `DELETE FROM mcp_catalog_status WHERE name=?`, "b/s"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m4", "t3", []MCPCatalogStatusKey{b}, 14100, 0, roomy); err != nil {
		t.Fatal(err)
	}
	if r, ok := catalogRow(t, st, b); !ok || r.NextAt != 14100 {
		t.Errorf("b's row made again by the add: %+v %v", r, ok)
	}

	// Prune: claims unseen since 13900 go (all but m4's), then rows no claim names.
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m5", "t4", []MCPCatalogStatusKey{d}, 1200, 0, roomy); err != nil {
		t.Fatal(err)
	}
	// List rows long untouched: m4's stays while it holds claims, one with none goes.
	begin(t, st, "m4")
	begin(t, st, "m-none")
	n, err := st.PruneMCPCatalogStatus(ctx, 13900)
	if err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
	for m, want := range map[string]bool{"m4": true, "m-none": false} {
		var issued int64
		err := st.db.QueryRowContext(ctx, `SELECT issued FROM mcp_catalog_list WHERE membership_id=?`, m).Scan(&issued)
		if (err == nil) != want {
			t.Errorf("%s's list row after the prune: kept %v, want %v (%v)", m, err == nil, want, err)
		}
	}
	if _, ok := catalogRow(t, st, d); ok {
		t.Error("d's row outlived its claims")
	}
	if _, ok := catalogRow(t, st, a); !ok {
		t.Error("a's row went with a claim on it")
	}
}

// checkMCPCatalogClaimConcurrency: claims made at once on separate connections never pass a
// budget, for the rows as for one membership; a prune that runs while a claim on its row is not
// yet committed leaves the row.
func checkMCPCatalogClaimConcurrency(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m0", "t0", []MCPCatalogStatusKey{catalogKey("seed/s")}, 1, 0, roomy); err != nil {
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
					[]MCPCatalogStatusKey{catalogKey(fmt.Sprintf("%s%d/s", prefix, i))}, 2, 0, budget)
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

	// m0's claim on seed/s is past the window; m9 claims seed/s while a prune runs. Whichever
	// commits first, the row stays with m9's claim.
	var wg sync.WaitGroup
	st.afterMCPCatalogClaim = func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := st.PruneMCPCatalogStatus(ctx, 100); err != nil {
				t.Error(err)
			}
		}()
		time.Sleep(300 * time.Millisecond)
	}
	if _, made, err := st.ClaimMCPCatalogStatus(ctx, "m9", "t9", []MCPCatalogStatusKey{catalogKey("seed/s")}, 200, 0, roomy); err != nil || made != 1 {
		t.Fatalf("m9's claim: %d %v", made, err)
	}
	st.afterMCPCatalogClaim = nil
	wg.Wait()
	if _, ok := catalogRow(t, st, catalogKey("seed/s")); !ok {
		t.Error("a prune deleted the row of a claim made while it ran")
	}

	// A whole check of a due row, started before m8's claim, is recorded while that claim is not
	// yet committed: the row stays due for m8's own check.
	rec := catalogKey("rec/s")
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m0", "t0", []MCPCatalogStatusKey{rec}, 300, 0, roomy); err != nil {
		t.Fatal(err)
	}
	st.afterMCPCatalogClaim = func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := st.RecordMCPCatalogCheck(ctx, rec, whole(350, 500, 90000)); err != nil {
				t.Error(err)
			}
		}()
		time.Sleep(300 * time.Millisecond)
	}
	if _, made, err := st.ClaimMCPCatalogStatus(ctx, "m8", "t8", []MCPCatalogStatusKey{rec}, 400, 0, roomy); err != nil || made != 1 {
		t.Fatalf("m8's claim: %d %v", made, err)
	}
	st.afterMCPCatalogClaim = nil
	wg.Wait()
	if r, _ := catalogRow(t, st, rec); r.NextAt != 500 {
		t.Errorf("a check recorded during m8's claim scheduled the next read a day on: %+v", r)
	}

	// Two lists of one member: A asked for first, B second. Landing together, B waits for A;
	// A releases gone (it does not list it) and B renews kept. Landing in reverse, B acts first
	// and A, older than what was applied, changes nothing.
	gone, kept := catalogKey("touch-gone/s"), catalogKey("touch-kept/s")
	claim := func() {
		if _, _, err := st.ClaimMCPCatalogStatus(ctx, "mt", "tt", []MCPCatalogStatusKey{gone, kept}, 50, 0, roomy); err != nil {
			t.Fatal(err)
		}
	}
	seenGen := func(k MCPCatalogStatusKey) int64 {
		var g int64
		if err := st.db.QueryRowContext(ctx, `SELECT seen_gen FROM mcp_catalog_claim WHERE membership_id=? AND name=?`, "mt", k.Name).Scan(&g); err != nil {
			return -1
		}
		return g
	}
	claim()
	gA, gB := begin(t, st, "mt"), begin(t, st, "mt")
	bInside := false
	st.afterMCPCatalogTouchRead = func() {
		st.afterMCPCatalogTouchRead = nil
		done := make(chan struct{})
		go func() {
			defer close(done)
			if _, _, err := st.TouchMCPCatalogClaims(ctx, "mt", []MCPCatalogStatusKey{gone, kept}, 200, gB); err != nil {
				t.Error(err)
			}
		}()
		select {
		case <-done:
			bInside = true
		case <-time.After(300 * time.Millisecond):
		}
		wg.Add(1)
		go func() { defer wg.Done(); <-done }()
	}
	if _, _, err := st.TouchMCPCatalogClaims(ctx, "mt", []MCPCatalogStatusKey{kept}, 100, gA); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if bInside || seenGen(gone) != -1 || seenGen(kept) != gB {
		t.Errorf("together: B inside A %v, gone seen by %d, kept by %d (B is %d)", bInside, seenGen(gone), seenGen(kept), gB)
	}
	claim()
	gA, gB = begin(t, st, "mt"), begin(t, st, "mt")
	if _, _, err := st.TouchMCPCatalogClaims(ctx, "mt", []MCPCatalogStatusKey{gone, kept}, 300, gB); err != nil {
		t.Fatal(err)
	}
	if held, _, err := st.TouchMCPCatalogClaims(ctx, "mt", []MCPCatalogStatusKey{kept}, 400, gA); err != nil || len(held) != 1 {
		t.Fatalf("the late list: %+v %v", held, err)
	}
	if seenGen(gone) != gB || seenGen(kept) != gB {
		t.Errorf("in reverse: gone seen by %d, kept by %d (B is %d)", seenGen(gone), seenGen(kept), gB)
	}
	if got, made, _ := st.ClaimMCPCatalogStatus(ctx, "mt", "tt", []MCPCatalogStatusKey{catalogKey("touch-new/s")}, 500, gA, roomy); made != 0 || len(got) != 0 {
		t.Errorf("the late list claimed: %v", got)
	}
}

// The add evidence: each key looked up by its own registry, name and version, in chunks, and
// the list generation that keeps a late list from claiming what a newer one found gone.
func TestMCPCatalogAddedAndListGeneration(t *testing.T) {
	for name, st := range map[string]*SQL{"sqlite": openCatalogStatusSQLite(t), "postgres": nil} {
		if name == "postgres" {
			if os.Getenv("AF_TEST_DATABASE_URL") == "" {
				continue
			}
			st = openCatalogStatusPostgres(t)
		}
		ctx := context.Background()
		a := catalogKey("a/s")
		other := MCPCatalogStatusKey{Registry: "https://other.example", Name: "a/s", Version: "1"}
		if err := st.RecordMCPCatalogAdd(ctx, "t1", "u1", a, 10); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordMCPCatalogAdd(ctx, "t1", "u1", a, 20); err != nil {
			t.Fatal(err)
		}
		keys := []MCPCatalogStatusKey{other}
		for i := 0; i < 2*mcpCatalogAddedChunk+50; i++ {
			k := catalogKey(fmt.Sprintf("k%d/s", i))
			keys = append(keys, k)
			if i%2 == 0 {
				if err := st.RecordMCPCatalogAdd(ctx, "t1", "u1", k, 30); err != nil {
					t.Fatal(err)
				}
			}
		}
		keys = append(keys, a)
		n0 := st.db.stmts.Load()
		got, err := st.MCPCatalogAdded(ctx, "t1", "u1", keys, len(keys))
		if err != nil || len(got) != mcpCatalogAddedChunk+25+1 || !got[a] || got[other] || got[catalogKey("k1/s")] || !got[catalogKey("k248/s")] {
			t.Fatalf("%s: %d found, a %v, other registry %v: %v", name, len(got), got[a], got[other], err)
		}
		if n := st.db.stmts.Load() - n0; n != 3 {
			t.Errorf("%s: %d keys took %d statements", name, len(keys), n)
		}
		// Wanting fewer stops at the chunk that finds them.
		n0 = st.db.stmts.Load()
		if got, _ := st.MCPCatalogAdded(ctx, "t1", "u1", keys, 10); len(got) < 10 || st.db.stmts.Load()-n0 != 1 {
			t.Errorf("%s: wanting 10: %d found in %d statements", name, len(got), st.db.stmts.Load()-n0)
		}
		for _, who := range [][2]string{{"t1", "u2"}, {"t2", "u1"}} {
			if got, _ := st.MCPCatalogAdded(ctx, who[0], who[1], []MCPCatalogStatusKey{a}, 1); got[a] {
				t.Errorf("%s: %v's lookup found u1's add in t1", name, who)
			}
		}

		// Generations come from the database, not a clock: two lists begun at the same instant
		// are still ordered.
		g1, g2 := begin(t, st, "m1"), begin(t, st, "m1")
		if g2 <= g1 {
			t.Fatalf("%s: generations %d then %d", name, g1, g2)
		}
		// The newer list acted on first: the older one, acted on late, claims nothing.
		if _, _, err := st.TouchMCPCatalogClaims(ctx, "m1", nil, 150, g2); err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.TouchMCPCatalogClaims(ctx, "m1", nil, 160, g1); err != nil {
			t.Fatal(err)
		}
		if got, made, _ := st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{a}, 170, g1, roomy); made != 0 || len(got) != 0 {
			t.Errorf("%s: a list older than the newest acted on claimed %v", name, got)
		}
		if got, made, _ := st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{a}, 170, g2, roomy); made != 1 || got[a] != 170 {
			t.Errorf("%s: the newest list did not claim: %v", name, got)
		}
		var gen int64
		if err := st.db.QueryRowContext(ctx, `SELECT seen_gen FROM mcp_catalog_claim WHERE membership_id=?`, "m1").Scan(&gen); err != nil || gen != g2 {
			t.Errorf("%s: a list's claim seen by %d, want its generation %d (%v)", name, gen, g2, err)
		}
		// The add claims past any list, seen by the newest generation issued.
		g3 := begin(t, st, "m1")
		b := catalogKey("b/s")
		if _, made, _ := st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{b}, 180, 0, roomy); made != 1 {
			t.Errorf("%s: the add did not claim past a list", name)
		}
		// List g3, asked for before the add, does not release b; it renews a. List g4 no longer
		// names a and releases it.
		if held, _, _ := st.TouchMCPCatalogClaims(ctx, "m1", []MCPCatalogStatusKey{a}, 300, g3); len(held) != 1 {
			t.Errorf("%s: %+v", name, held)
		}
		if held, _, _ := st.TouchMCPCatalogClaims(ctx, "m1", []MCPCatalogStatusKey{a, b}, 310, begin(t, st, "m1")); len(held) != 2 {
			t.Errorf("%s: the add's claim went with a list asked for before it: %+v", name, held)
		}
		if held, _, _ := st.TouchMCPCatalogClaims(ctx, "m1", []MCPCatalogStatusKey{a, b}, 320, begin(t, st, "m1")); len(held) != 2 {
			t.Errorf("%s: %+v", name, held)
		}
		if held, _, _ := st.TouchMCPCatalogClaims(ctx, "m1", []MCPCatalogStatusKey{b}, 330, begin(t, st, "m1")); len(held) != 1 {
			t.Errorf("%s: %+v", name, held)
		}
		if held, _, _ := st.TouchMCPCatalogClaims(ctx, "m1", []MCPCatalogStatusKey{a, b}, 340, begin(t, st, "m1")); len(held) != 1 {
			t.Errorf("%s: a survived the list that no longer named it: %+v", name, held)
		}
	}
}

func TestMCPCatalogTenantTrackingSQLite(t *testing.T) {
	checkMCPCatalogTenantTracking(t, openCatalogStatusSQLite(t))
}

func TestMCPCatalogTenantTrackingPostgres(t *testing.T) {
	checkMCPCatalogTenantTracking(t, openCatalogStatusPostgres(t))
}

// Tenant definitions keep their versions' rows without claims, within their own bound, oldest
// definitions first; those rows take no member's slot, and go when no definition names them.
func checkMCPCatalogTenantTracking(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	a, err := st.CreateTenant(ctx, "track-a", "A")
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateTenant(ctx, "track-b", "B")
	if err != nil {
		t.Fatal(err)
	}
	def := func(tenantID, id, name, at string) {
		t.Helper()
		k := catalogKey(name)
		row := MCPServerRow{ID: id, TenantID: tenantID, Name: id, Transport: "http", URL: "https://" + name + ".example/mcp",
			CreatedAt: at, UpdatedAt: at, Catalog: MCPServerCatalog{Registry: k.Registry, Name: k.Name, Version: k.Version,
				URL: "https://" + name + ".example/mcp", NoOAuth: true}}
		if err := st.CreateMCPServer(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	def(a.ID, "a-old", "old", "2026-12-01T00:00:00Z")
	def(b.ID, "b-old", "old", "2026-12-05T00:00:00Z") // the same version in another tenant
	def(a.ID, "a-mid", "mid", "2026-12-02T00:00:00Z")
	def(a.ID, "a-new", "new", "2026-12-03T00:00:00Z")
	if err := st.CreateMCPServer(ctx, MCPServerRow{ID: "a-plain", TenantID: a.ID, Name: "plain", Transport: "http",
		URL: "https://plain.example/mcp", CreatedAt: "2026-11-01T00:00:00Z", UpdatedAt: "2026-11-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}

	// Two rows allowed: the two oldest definitions' versions, due at once.
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, catalogKey("").Registry, 1000, 2); err != nil || made != 2 || !full {
		t.Fatalf("made %d, full %v: %v", made, full, err)
	}
	for name, want := range map[string]bool{"old": true, "mid": true, "new": false} {
		r, ok := catalogRow(t, st, catalogKey(name))
		if ok != want || (ok && r.NextAt != 1000) {
			t.Errorf("%s: row %v %+v", name, ok, r)
		}
	}
	// A tenant's administrator reads the pool's rows of its own pins only: a's two admitted
	// versions, b's one, and nothing for a version the pool does not hold.
	held := func(tenantID string) []string {
		t.Helper()
		m, err := st.TenantMCPCatalogStatus(ctx, tenantID, catalogKey("").Registry)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for k := range m {
			out = append(out, k.Name)
		}
		sort.Strings(out)
		return out
	}
	if got := held(a.ID); !slices.Equal(got, []string{catalogKey("mid").Name, catalogKey("old").Name}) {
		t.Errorf("tenant a holds %v", got)
	}
	if got := held(b.ID); !slices.Equal(got, []string{catalogKey("old").Name}) {
		t.Errorf("tenant b holds %v", got)
	}
	if m, err := st.TenantMCPCatalogStatus(ctx, a.ID, "https://registry.other.example"); err != nil || len(m) != 0 {
		t.Errorf("another registry: %v %v", m, err)
	}
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, catalogKey("").Registry, 2000, 2); err != nil || made != 0 || !full {
		t.Fatalf("past the bound: made %d, full %v: %v", made, full, err)
	}
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, catalogKey("").Registry, 2000, 10); err != nil || made != 1 || full {
		t.Fatalf("room again: made %d, full %v: %v", made, full, err)
	}
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, catalogKey("").Registry, 2000, 3); err != nil || made != 0 || full {
		t.Fatalf("exactly full, nothing waiting: made %d, full %v: %v", made, full, err)
	}

	// Three rows only tenant definitions name: a member's one-row budget is still free.
	tight := MCPCatalogClaimBudget{PerMembership: 10, PerTenant: 10, Rows: 1}
	// The claim on it makes it a row a claim names, within the same call: the next key is over.
	got, made, err := st.ClaimMCPCatalogStatus(ctx, "m-1", a.ID,
		[]MCPCatalogStatusKey{catalogKey("old"), catalogKey("member-only")}, 3000, 0, tight)
	if err != nil || made != 1 || got[catalogKey("old")] != 3000 {
		t.Fatalf("a member's claim on a tenant-only row: %v %d %v", got, made, err)
	}
	// And in a later call too.
	if _, made, err := st.ClaimMCPCatalogStatus(ctx, "m-1", a.ID, []MCPCatalogStatusKey{catalogKey("member-only")}, 3000, 0, tight); err != nil || made != 0 {
		t.Fatalf("past the members' rows: made %d: %v", made, err)
	}

	// A prune keeps every row a definition names, claimed or not, whatever the claims' age.
	if _, err := st.PruneMCPCatalogStatus(ctx, 1<<60); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"old", "mid", "new"} {
		if _, ok := catalogRow(t, st, catalogKey(name)); !ok {
			t.Errorf("%s: pruned while a definition names it", name)
		}
	}
	// One of two definitions of a version goes: the row stays. The last goes: so does the row.
	if err := st.DeleteMCPServer(ctx, a.ID, "a-old"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteMCPServer(ctx, a.ID, "a-new"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 1<<60); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"old": true, "mid": true, "new": false} {
		if _, ok := catalogRow(t, st, catalogKey(name)); ok != want {
			t.Errorf("after the deletes, %s: row %v", name, ok)
		}
	}
	// A member's claim makes a row for a version tenant a pins that the pool does not hold: not the
	// tenant's to read.
	def(a.ID, "a-claimed", "claimed", "2026-12-09T00:00:00Z")
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m-track", a.ID, []MCPCatalogStatusKey{catalogKey("claimed")}, 1000, 0, roomy); err != nil {
		t.Fatal(err)
	}
	if _, ok := catalogRow(t, st, catalogKey("claimed")); !ok {
		t.Fatal("the claim made no row")
	}
	if m, err := st.TenantMCPCatalogStatus(ctx, a.ID, catalogKey("").Registry); err != nil {
		t.Fatal(err)
	} else if _, ok := m[catalogKey("claimed")]; ok {
		t.Error("the tenant reads a row only a member's claim made")
	}
}

func TestMCPCatalogTenantPoolsAreApartSQLite(t *testing.T) {
	checkMCPCatalogTenantPoolsAreApart(t, openCatalogStatusSQLite(t))
}

func TestMCPCatalogTenantPoolsAreApartPostgres(t *testing.T) {
	checkMCPCatalogTenantPoolsAreApart(t, openCatalogStatusPostgres(t))
}

// The tenants' pool holds only what it admitted, oldest definition first: a member's claim on a
// pinned version takes none of its slots, and leaves nothing it keeps once the claim goes. However
// often claims on other pinned versions come and go, the pool never passes its bound.
func checkMCPCatalogTenantPoolsAreApart(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "pools", "Pools")
	if err != nil {
		t.Fatal(err)
	}
	def := func(id, name, at string) {
		t.Helper()
		k := catalogKey(name)
		if err := st.CreateMCPServer(ctx, MCPServerRow{ID: id, TenantID: tn.ID, Name: id, Transport: "http",
			URL: "https://" + name + ".example/mcp", CreatedAt: at, UpdatedAt: at, Catalog: MCPServerCatalog{Registry: k.Registry,
				Name: k.Name, Version: k.Version, URL: "https://" + name + ".example/mcp", NoOAuth: true}}); err != nil {
			t.Fatal(err)
		}
	}
	admitted := func() (n int) {
		t.Helper()
		if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_status WHERE tenant_admitted=1`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	rows := func() (n int) {
		t.Helper()
		if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_status`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	def("a", "a", "2026-12-01T00:00:00Z")
	def("b", "b", "2026-12-02T00:00:00Z")
	def("c", "c", "2026-12-03T00:00:00Z")
	def("d", "d", "2026-12-04T00:00:00Z")
	// A member's claim made b's row before any admission: the oldest definition still goes first.
	if _, made, err := st.ClaimMCPCatalogStatus(ctx, "m-1", tn.ID, []MCPCatalogStatusKey{catalogKey("b")}, 10, 0, roomy); err != nil || made != 1 {
		t.Fatalf("the member's claim: %d %v", made, err)
	}
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, catalogKey("").Registry, 20, 1); err != nil || made != 1 || !full {
		t.Fatalf("bound 1: made %d, full %v: %v", made, full, err)
	}
	if admitted() != 1 {
		t.Fatalf("admitted %d", admitted())
	}
	var mark int
	if err := st.db.QueryRowContext(ctx, `SELECT tenant_admitted FROM mcp_catalog_status WHERE name=?`, "a").Scan(&mark); err != nil || mark != 1 {
		t.Fatalf("a is not the admitted row: %d %v", mark, err)
	}
	// One member slot, claimed and released in turn on every other pinned version.
	for i, name := range []string{"b", "c", "d", "b", "c", "d"} {
		at := int64(100 + i*10)
		if _, _, err := st.ClaimMCPCatalogStatus(ctx, "m-1", tn.ID, []MCPCatalogStatusKey{catalogKey(name)}, at, 0, roomy); err != nil {
			t.Fatal(err)
		}
		if _, err := st.PruneMCPCatalogStatus(ctx, at+1); err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.TrackTenantMCPCatalogVersions(ctx, catalogKey("").Registry, at+2, 1); err != nil {
			t.Fatal(err)
		}
		if admitted() != 1 || rows() != 1 {
			t.Fatalf("after releasing %s: admitted %d, rows %d", name, admitted(), rows())
		}
	}
	// The admitted row survives every prune while its definition stays; with the definition gone
	// the slot is free and the next oldest is admitted.
	if err := st.DeleteMCPServer(ctx, tn.ID, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 1<<60); err != nil {
		t.Fatal(err)
	}
	if rows() != 0 {
		t.Fatalf("a's row outlived its definition: %d", rows())
	}
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, catalogKey("").Registry, 1000, 1); err != nil || made != 1 || !full {
		t.Fatalf("a slot freed: made %d, full %v: %v", made, full, err)
	}
	if _, ok := catalogRow(t, st, catalogKey("b")); !ok {
		t.Fatal("the next oldest version was not admitted")
	}
	// A claim on a row the pool holds keeps it a member's row too; the definition going ends only
	// the admission, and the claim keeps the row.
	if _, made, err := st.ClaimMCPCatalogStatus(ctx, "m-2", tn.ID, []MCPCatalogStatusKey{catalogKey("b")}, 1<<61, 0, roomy); err != nil || made != 1 {
		t.Fatalf("a claim on an admitted row: %d %v", made, err)
	}
	if err := st.DeleteMCPServer(ctx, tn.ID, "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 1<<60); err != nil {
		t.Fatal(err)
	}
	if _, ok := catalogRow(t, st, catalogKey("b")); !ok || admitted() != 0 {
		t.Fatalf("after b's definition went: row %v, admitted %d", ok, admitted())
	}
}

// The status rows' questions about definitions are index lookups on SQLite, not a read of every
// definition per row: the store's one connection would otherwise be held for the whole scan.
func TestMCPCatalogTenantQueriesUseTheIndexSQLite(t *testing.T) {
	st := openCatalogStatusSQLite(t)
	for name, q := range map[string]string{
		"unadmit": mcpCatalogUnadmitSQL,
	} {
		rows, err := st.db.QueryContext(context.Background(), `EXPLAIN QUERY PLAN `+q)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		searched := false
		for _, d := range plan {
			if d == "SCAN m" || strings.HasPrefix(d, "SCAN m ") || strings.HasPrefix(d, "SCAN mcp_server") {
				t.Errorf("%s reads every definition: %q", name, plan)
			}
			searched = searched || (strings.HasPrefix(d, "SEARCH m ") && strings.Contains(d, "mcp_server_catalog_key"))
		}
		if !searched {
			t.Errorf("%s does not look definitions up by the index: %q", name, plan)
		}
	}
}

func TestMCPCatalogTenantAdmitsAMembersRowSQLite(t *testing.T) {
	checkMCPCatalogTenantAdmitsAMembersRow(t, openCatalogStatusSQLite(t))
}

func TestMCPCatalogTenantAdmitsAMembersRowPostgres(t *testing.T) {
	checkMCPCatalogTenantAdmitsAMembersRow(t, openCatalogStatusPostgres(t))
}

// A version a member's claim already has a row for is admitted like any other, keeping that row's
// schedule, and the row then outlives the claim.
func checkMCPCatalogTenantAdmitsAMembersRow(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "admits", "Admits")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ name, at string }{{"x", "2026-12-01T00:00:00Z"}, {"y", "2026-12-02T00:00:00Z"}} {
		k := catalogKey(d.name)
		if err := st.CreateMCPServer(ctx, MCPServerRow{ID: d.name, TenantID: tn.ID, Name: d.name, Transport: "http",
			URL: "https://" + d.name + ".example/mcp", CreatedAt: d.at, UpdatedAt: d.at, Catalog: MCPServerCatalog{Registry: k.Registry,
				Name: k.Name, Version: k.Version, URL: "https://" + d.name + ".example/mcp", NoOAuth: true}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, made, err := st.ClaimMCPCatalogStatus(ctx, "m-1", tn.ID, []MCPCatalogStatusKey{catalogKey("x")}, 10, 0, roomy); err != nil || made != 1 {
		t.Fatalf("the member's claim: %d %v", made, err)
	}
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, catalogKey("").Registry, 20, 1); err != nil || made != 1 || !full {
		t.Fatalf("made %d, full %v: %v", made, full, err)
	}
	if r, ok := catalogRow(t, st, catalogKey("x")); !ok || r.NextAt != 10 {
		t.Fatalf("x's row: %v %+v", ok, r)
	}
	if _, ok := catalogRow(t, st, catalogKey("y")); ok {
		t.Fatal("y was admitted past the bound")
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 1<<60); err != nil {
		t.Fatal(err)
	}
	if _, ok := catalogRow(t, st, catalogKey("x")); !ok {
		t.Fatal("the admitted row went with the member's claim")
	}
}

func TestMCPCatalogTenantPoolFollowsTheRegistrySQLite(t *testing.T) {
	checkMCPCatalogTenantPoolFollowsTheRegistry(t, openCatalogStatusSQLite(t))
}

func TestMCPCatalogTenantPoolFollowsTheRegistryPostgres(t *testing.T) {
	checkMCPCatalogTenantPoolFollowsTheRegistry(t, openCatalogStatusPostgres(t))
}

// The deployment's registry moves from A to B: the pool admits only B's versions, its A rows give
// their slots up at once and go at the next prune, and a member's claim on an A version keeps that
// row as it was.
func checkMCPCatalogTenantPoolFollowsTheRegistry(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "registries", "Registries")
	if err != nil {
		t.Fatal(err)
	}
	const regA, regB = "https://a.registry.example", "https://b.registry.example"
	key := func(reg, name string) MCPCatalogStatusKey {
		return MCPCatalogStatusKey{Registry: reg, Name: name, Version: "1"}
	}
	def := func(id string, k MCPCatalogStatusKey, at string) {
		t.Helper()
		if err := st.CreateMCPServer(ctx, MCPServerRow{ID: id, TenantID: tn.ID, Name: id, Transport: "http",
			URL: "https://" + id + ".example/mcp", CreatedAt: at, UpdatedAt: at, Catalog: MCPServerCatalog{Registry: k.Registry,
				Name: k.Name, Version: k.Version, URL: "https://" + id + ".example/mcp", NoOAuth: true}}); err != nil {
			t.Fatal(err)
		}
	}
	def("a1", key(regA, "a1"), "2026-12-01T00:00:00Z")
	def("a2", key(regA, "a2"), "2026-12-02T00:00:00Z")
	def("b1", key(regB, "b1"), "2026-12-03T00:00:00Z")
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, regA, 10, 1); err != nil || made != 1 || !full {
		t.Fatalf("under A: made %d, full %v: %v", made, full, err)
	}
	if _, made, err := st.ClaimMCPCatalogStatus(ctx, "m-1", tn.ID, []MCPCatalogStatusKey{key(regA, "a2")}, 20, 0, roomy); err != nil || made != 1 {
		t.Fatalf("a member's claim on an A version: %d %v", made, err)
	}
	// Under B, with one slot: B's definition takes it, though A's admitted row came first.
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, regB, 30, 1); err != nil || made != 1 || full {
		t.Fatalf("under B: made %d, full %v: %v", made, full, err)
	}
	if _, ok := catalogRow(t, st, key(regB, "b1")); !ok {
		t.Fatal("B's definition has no row")
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, ok := catalogRow(t, st, key(regA, "a1")); ok {
		t.Error("an A row no claim names outlived the move")
	}
	if r, ok := catalogRow(t, st, key(regA, "a2")); !ok || r.NextAt != 20 {
		t.Errorf("the member's A row: %v %+v", ok, r)
	}
	if made, full, err := st.TrackTenantMCPCatalogVersions(ctx, regB, 40, 1); err != nil || made != 0 || full {
		t.Fatalf("again under B: made %d, full %v: %v", made, full, err)
	}
}

func TestMCPCatalogVersionUsesSQLite(t *testing.T) {
	checkMCPCatalogVersionUses(t, openCatalogStatusSQLite(t))
}

func TestMCPCatalogVersionUsesPostgres(t *testing.T) {
	checkMCPCatalogVersionUses(t, openCatalogStatusPostgres(t))
}

// The definitions pinned to a version, of active tenants only, by tenant slug then name.
func checkMCPCatalogVersionUses(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	k := catalogKey("used")
	def := func(slug, id, label string, key MCPCatalogStatusKey) string {
		t.Helper()
		tn, ok, err := st.GetTenantBySlug(ctx, slug)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			if tn, err = st.CreateTenant(ctx, slug, slug); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.CreateMCPServer(ctx, MCPServerRow{ID: id, TenantID: tn.ID, Name: id, Label: label, Transport: "http",
			URL: "https://u.example/mcp", CreatedAt: "2026-12-01T00:00:00Z", UpdatedAt: "2026-12-01T00:00:00Z",
			Catalog: MCPServerCatalog{Registry: key.Registry, Name: key.Name, Version: key.Version, URL: "https://u.example/mcp", NoOAuth: true}}); err != nil {
			t.Fatal(err)
		}
		return tn.ID
	}
	b := def("uses-b", "z", "", k)
	def("uses-b", "z2", "", k)
	def("uses-b", "z3", "", k)
	a := def("uses-a", "y", "Y", k)
	def("uses-a", "x", "", k)
	def("uses-a", "other", "", catalogKey("other"))
	def("uses-a", "near-version", "", MCPCatalogStatusKey{Registry: k.Registry, Name: k.Name, Version: "2"})
	def("uses-a", "near-registry", "", MCPCatalogStatusKey{Registry: "https://other.example", Name: k.Name, Version: k.Version})
	gone := def("uses-c", "w", "", k)
	if _, err := st.db.ExecContext(ctx, `UPDATE tenant SET status='disabled' WHERE id=?`, gone); err != nil {
		t.Fatal(err)
	}
	uses := func(tenants []string, per int) string {
		t.Helper()
		got, err := st.MCPCatalogVersionUses(ctx, k, tenants, per)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, u := range got {
			ids = append(ids, fmt.Sprintf("%s/%s/%s/%d", u.TenantSlug, u.ServerID, u.Label, u.Count))
		}
		return strings.Join(ids, ",")
	}
	if got := uses([]string{a, b, gone}, 2); got != "uses-a/x//2,uses-a/y/Y/2,uses-b/z//3,uses-b/z2//3" {
		t.Fatalf("uses %v", got)
	}
	// Only the tenants asked for.
	if got := uses([]string{b}, 1); got != "uses-b/z//3" {
		t.Fatalf("uses of one tenant %v", got)
	}
	if got := uses(nil, 5); got != "" {
		t.Fatalf("uses of no tenant %v", got)
	}
}

func TestMCPCatalogVersionGoneDeliverySQLite(t *testing.T) {
	checkMCPCatalogVersionGoneDelivery(t, openCatalogStatusSQLite(t))
}

func TestMCPCatalogVersionGoneDeliveryPostgres(t *testing.T) {
	checkMCPCatalogVersionGoneDelivery(t, openCatalogStatusPostgres(t))
}

// A gone version's delivery: active tenant admins of an active tenant pinning the exact key, each
// once while the tenant pins it, whatever happens to the status row or the notices; forgotten when
// the version comes back, or the pin or the membership goes.
func checkMCPCatalogVersionGoneDelivery(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "gone", "Gone")
	if err != nil {
		t.Fatal(err)
	}
	member := func(key, role, status string) string {
		t.Helper()
		id, err := st.UpsertIdentity(ctx, key+"@example.com", key, "")
		if err != nil {
			t.Fatal(err)
		}
		m, err := st.EnsureMembership(ctx, id.ID, tn.ID, role)
		if err != nil {
			t.Fatal(err)
		}
		if status != "active" {
			if err := st.SetMembershipStatus(ctx, m.ID, status); err != nil {
				t.Fatal(err)
			}
		}
		return m.ID
	}
	admin := member("gone-admin", "tenant_admin", "active")
	member("gone-member", "member", "active")
	member("gone-removed", "tenant_admin", "removed")
	k := catalogKey("gone")
	pin := func(id string, key MCPCatalogStatusKey) {
		t.Helper()
		if err := st.CreateMCPServer(ctx, MCPServerRow{ID: id, TenantID: tn.ID, Name: id, Transport: "http", URL: "https://g.example/mcp",
			CreatedAt: "2026-12-01T00:00:00Z", UpdatedAt: "2026-12-01T00:00:00Z", Catalog: MCPServerCatalog{Registry: key.Registry,
				Name: key.Name, Version: key.Version, URL: "https://g.example/mcp", NoOAuth: true}}); err != nil {
			t.Fatal(err)
		}
	}
	tell := func(at int64) []string {
		t.Helper()
		var to []string
		// A production-sized Unix millisecond time: told_at is 64-bit on both dialects.
		n, err := st.TellMCPCatalogVersionGone(ctx, k, tn.ID, time.Now().UnixMilli()+at, func(id string) Notification {
			to = append(to, id)
			return Notification{EventID: fmt.Sprintf("gone:%d", at), Kind: "k", CreatedAt: NowTS()}
		})
		if err != nil || n != len(to) {
			t.Fatalf("tell: %d %v", n, err)
		}
		return to
	}
	// Near misses only: another version, another registry.
	pin("near-version", MCPCatalogStatusKey{Registry: k.Registry, Name: k.Name, Version: "2"})
	pin("near-registry", MCPCatalogStatusKey{Registry: "https://other.example", Name: k.Name, Version: k.Version})
	if to := tell(1); len(to) != 0 {
		t.Fatalf("told without the exact pin: %v", to)
	}
	untold := func() []string {
		t.Helper()
		ids, err := st.MCPCatalogVersionUntoldTenants(ctx, k, 10)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if ids := untold(); len(ids) != 0 {
		t.Fatalf("untold without the exact pin: %v", ids)
	}
	pin("exact", k)
	if ids := untold(); len(ids) != 1 || ids[0] != tn.ID {
		t.Fatalf("untold before the tell: %v", ids)
	}
	if to := tell(2); len(to) != 1 || to[0] != admin {
		t.Fatalf("first tell: %v", to)
	}
	if to := tell(3); len(to) != 0 {
		t.Fatalf("told twice: %v", to)
	}
	if ids := untold(); len(ids) != 0 {
		t.Fatalf("untold after the tell: %v", ids)
	}
	// The notices' retention and the status row going (a registry move) change nothing.
	if err := st.SweepNotifications(ctx, "9999-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 1<<60); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordMCPCatalogCheck(ctx, k, MCPCatalogCheck{Version: &MCPCatalogVersionRead{Status: "deleted"},
		At: 1, NextAt: 2}); err != nil {
		t.Fatal(err)
	}
	if to := tell(4); len(to) != 0 {
		t.Fatalf("told again after the sweep, the prune or a record without the reset: %v", to)
	}
	// The version came back: a later deletion is told again.
	if err := st.RecordMCPCatalogCheck(ctx, k, MCPCatalogCheck{Version: &MCPCatalogVersionRead{Status: "active"},
		At: 1, NextAt: 2, ResetGone: true}); err != nil {
		t.Fatal(err)
	}
	if to := tell(5); len(to) != 1 {
		t.Fatalf("after the version came back: %v", to)
	}
	// The pin goes and comes back: the prune forgot the delivery, so the new pin is told.
	if err := st.DeleteMCPServer(ctx, tn.ID, "exact"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 1<<60); err != nil {
		t.Fatal(err)
	}
	pin("exact-again", k)
	if to := tell(6); len(to) != 1 {
		t.Fatalf("a new pin after the old went: %v", to)
	}
	// A notice is inserted for each one told, in the same transaction.
	ns, err := st.ListNotifications(ctx, admin, "", 10)
	if err != nil || len(ns) != 2 {
		t.Fatalf("notices %d %v", len(ns), err)
	}
}

// On Postgres a change to who is eligible that is under way when the telling starts is waited
// for and read back: an admin demoted, or a pin removed, in a transaction that commits while the
// telling waits is not told.
func TestMCPCatalogVersionGoneIsSerializedPostgres(t *testing.T) {
	for _, change := range []struct{ name, sql string }{
		{"demotion", `UPDATE membership SET role='member' WHERE id=$1`},
		{"offboarding", `DELETE FROM membership WHERE id=$1`},
		{"pin removal", `DELETE FROM mcp_server WHERE tenant_id=(SELECT tenant_id FROM membership WHERE id=$1)`},
		{"tenant disabled", `UPDATE tenant SET status='disabled' WHERE id=(SELECT tenant_id FROM membership WHERE id=$1)`},
	} {
		t.Run(change.name, func(t *testing.T) {
			st := openCatalogStatusPostgres(t)
			ctx := context.Background()
			tn, err := st.CreateTenant(ctx, "serial", "Serial")
			if err != nil {
				t.Fatal(err)
			}
			id, err := st.UpsertIdentity(ctx, "serial-admin@example.com", "serial-admin", "")
			if err != nil {
				t.Fatal(err)
			}
			m, err := st.EnsureMembership(ctx, id.ID, tn.ID, "tenant_admin")
			if err != nil {
				t.Fatal(err)
			}
			k := catalogKey("serial")
			if err := st.CreateMCPServer(ctx, MCPServerRow{ID: "s", TenantID: tn.ID, Name: "s", Transport: "http", URL: "https://s.example/mcp",
				CreatedAt: "2026-12-01T00:00:00Z", UpdatedAt: "2026-12-01T00:00:00Z", Catalog: MCPServerCatalog{Registry: k.Registry,
					Name: k.Name, Version: k.Version, URL: "https://s.example/mcp", NoOAuth: true}}); err != nil {
				t.Fatal(err)
			}
			// The change runs first and holds its row locks; the telling starts while it is open.
			raw := st.DB()
			other, err := raw.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Rollback()
			if _, err := other.ExecContext(ctx, change.sql, m.ID); err != nil {
				t.Fatal(err)
			}
			type result struct {
				n   int
				err error
			}
			done := make(chan result, 1)
			go func() {
				n, err := st.TellMCPCatalogVersionGone(ctx, k, tn.ID, time.Now().UnixMilli(), func(string) Notification {
					return Notification{EventID: "serial", Kind: "k", CreatedAt: NowTS()}
				})
				done <- result{n, err}
			}()
			// Wait until the telling is blocked on the change's locks; without them it finishes at
			// once, told from its snapshot, which the assertion below catches.
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				var waiting int
				if err := raw.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%FOR SHARE%'`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting > 0 {
					break
				}
				select {
				case r := <-done:
					done <- r
					deadline = time.Now()
				case <-time.After(20 * time.Millisecond):
				}
			}
			if err := other.Commit(); err != nil {
				t.Fatal(err)
			}
			r := <-done
			if r.err != nil {
				t.Fatal(r.err)
			}
			var notices int
			if err := raw.QueryRowContext(ctx, `SELECT count(*) FROM notification WHERE event_id='serial'`).Scan(&notices); err != nil {
				t.Fatal(err)
			}
			if r.n != 0 || notices != 0 {
				t.Fatalf("told %d, %d notices, after the %s committed", r.n, notices, change.name)
			}
		})
	}
}

// On Postgres an admin made while the telling waits on its locks is not told: the telling records
// only the memberships it locked, not those a later statement's snapshot sees.
func TestMCPCatalogVersionGoneSnapshotGapPostgres(t *testing.T) {
	st := openCatalogStatusPostgres(t)
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "gap", "Gap")
	if err != nil {
		t.Fatal(err)
	}
	join := func(key, role string) string {
		t.Helper()
		id, err := st.UpsertIdentity(ctx, key+"@example.com", key, "")
		if err != nil {
			t.Fatal(err)
		}
		m, err := st.EnsureMembership(ctx, id.ID, tn.ID, role)
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	admin, later := join("gap-admin", "tenant_admin"), join("gap-later", "member")
	k := catalogKey("gap")
	if err := st.CreateMCPServer(ctx, MCPServerRow{ID: "g", TenantID: tn.ID, Name: "g", Transport: "http", URL: "https://g.example/mcp",
		CreatedAt: "2026-12-01T00:00:00Z", UpdatedAt: "2026-12-01T00:00:00Z", Catalog: MCPServerCatalog{Registry: k.Registry,
			Name: k.Name, Version: k.Version, URL: "https://g.example/mcp", NoOAuth: true}}); err != nil {
		t.Fatal(err)
	}
	raw := st.DB()
	// Hold the existing admin's row, so the telling's membership lock waits on it.
	hold, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	if _, err := hold.ExecContext(ctx, `UPDATE membership SET role=role WHERE id=$1`, admin); err != nil {
		t.Fatal(err)
	}
	type result struct {
		to  []string
		err error
	}
	done := make(chan result, 1)
	go func() {
		var to []string
		_, err := st.TellMCPCatalogVersionGone(ctx, k, tn.ID, time.Now().UnixMilli(), func(id string) Notification {
			to = append(to, id)
			return Notification{EventID: "gap", Kind: "k", CreatedAt: NowTS()}
		})
		done <- result{to, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for blocked := false; !blocked && time.Now().Before(deadline); {
		if err := raw.QueryRowContext(ctx, `SELECT count(*) > 0 FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%FROM membership%FOR SHARE%'`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Made an admin while the lock waits, committed before it is released.
	if _, err := raw.ExecContext(ctx, `UPDATE membership SET role='tenant_admin' WHERE id=$1`, later); err != nil {
		t.Fatal(err)
	}
	if err := hold.Commit(); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if len(r.to) != 1 || r.to[0] != admin {
		t.Fatalf("told %v, want only the admin whose row was locked (%s)", r.to, admin)
	}
	// The one made meanwhile is told by the next telling.
	n, err := st.TellMCPCatalogVersionGone(ctx, k, tn.ID, time.Now().UnixMilli(), func(string) Notification {
		return Notification{EventID: "gap-2", Kind: "k", CreatedAt: NowTS()}
	})
	if err != nil || n != 1 {
		t.Fatalf("the next telling: %d %v", n, err)
	}
}

func TestMCPCatalogGoneAttemptOrderSQLite(t *testing.T) {
	checkMCPCatalogGoneAttemptOrder(t, openCatalogStatusSQLite(t))
}

func TestMCPCatalogGoneAttemptOrderPostgres(t *testing.T) {
	checkMCPCatalogGoneAttemptOrder(t, openCatalogStatusPostgres(t))
}

// The untold tenants come attempted longest ago first, never attempted before any, then by slug;
// a recorded recovery and a pin's removal forget the attempts.
func checkMCPCatalogGoneAttemptOrder(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	k := catalogKey("order")
	tenant := func(slug string) string {
		t.Helper()
		tn, err := st.CreateTenant(ctx, slug, slug)
		if err != nil {
			t.Fatal(err)
		}
		id, err := st.UpsertIdentity(ctx, slug+"@example.com", slug, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.EnsureMembership(ctx, id.ID, tn.ID, "tenant_admin"); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateMCPServer(ctx, MCPServerRow{ID: slug + "-pin", TenantID: tn.ID, Name: slug + "-pin", Transport: "http",
			URL: "https://o.example/mcp", CreatedAt: "2026-12-01T00:00:00Z", UpdatedAt: "2026-12-01T00:00:00Z",
			Catalog: MCPServerCatalog{Registry: k.Registry, Name: k.Name, Version: k.Version, URL: "https://o.example/mcp", NoOAuth: true}}); err != nil {
			t.Fatal(err)
		}
		return tn.ID
	}
	a, b, c := tenant("order-a"), tenant("order-b"), tenant("order-c")
	names := map[string]string{a: "a", b: "b", c: "c"}
	order := func() string {
		t.Helper()
		ids, err := st.MCPCatalogVersionUntoldTenants(ctx, k, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, id := range ids {
			out = append(out, names[id])
		}
		return strings.Join(out, "")
	}
	mark := func(id string, at int64) {
		t.Helper()
		if err := st.MarkMCPCatalogGoneAttempt(ctx, k, id, time.Now().UnixMilli()+at); err != nil {
			t.Fatal(err)
		}
	}
	if got := order(); got != "abc" {
		t.Fatalf("never attempted: %s", got)
	}
	mark(a, 1)
	mark(b, 2)
	if got := order(); got != "cab" {
		t.Fatalf("after attempts on a then b: %s", got)
	}
	mark(a, 3)
	if got := order(); got != "cba" {
		t.Fatalf("after a again: %s", got)
	}
	if err := st.RecordMCPCatalogCheck(ctx, k, MCPCatalogCheck{Version: &MCPCatalogVersionRead{Status: "active"},
		At: 1, NextAt: 2, ResetGone: true}); err != nil {
		t.Fatal(err)
	}
	if got := order(); got != "abc" {
		t.Fatalf("after the recovery: %s", got)
	}
	mark(a, 4)
	if err := st.DeleteMCPServer(ctx, a, "order-a-pin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneMCPCatalogStatus(ctx, 1<<60); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_gone_attempt WHERE tenant_id=?`, a).Scan(&left); err != nil || left != 0 {
		t.Fatalf("attempts of a tenant that no longer pins the version: %d %v", left, err)
	}
}
