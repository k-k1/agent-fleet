package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	if _, _, err := st.TouchMCPCatalogClaims(ctx, "m6", nil, 2500, 2500); err != nil {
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
		if _, _, err := st.TouchMCPCatalogClaims(ctx, "m2", nil, now+1, now+1); err != nil {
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
	// was read at 12500, after a's claim was last seen, so a is released.
	listed := []MCPCatalogStatusKey{b, d}
	for i := 0; i < 10000; i++ {
		listed = append(listed, catalogKey(fmt.Sprintf("listed%d/s", i)))
	}
	n0 = st.db.stmts.Load()
	held, restored, err := st.TouchMCPCatalogClaims(ctx, "m4", listed, 13000, 12500)
	if err != nil || restored != 0 || len(held) != 1 || held[b].ClaimedAt != 12000 || held[b].Row.Failures != 2 || held[b].Row.NextAt != 6000 {
		t.Fatalf("touch: %+v %d %v", held, restored, err)
	}
	// One read of the claims, one statement per claim held, the list's generation, and the lock
	// on Postgres; the length of the list costs nothing.
	if n := st.db.stmts.Load() - n0; n > 5 {
		t.Errorf("touch with 10,002 listed keys and 2 claims took %d statements", n)
	}
	if _, ok := catalogRow(t, st, d); ok {
		t.Error("a listed key with no claim got a row")
	}
	if got, made, _ = st.ClaimMCPCatalogStatus(ctx, "m4", "t3", []MCPCatalogStatusKey{a}, 13100, 0, roomy); made != 1 || got[a] != 13100 {
		t.Errorf("a was not released from m4: %v %d", got, made)
	}
	// A claim made or renewed after the list was read is not released by it.
	if _, _, err := st.TouchMCPCatalogClaims(ctx, "m4", []MCPCatalogStatusKey{b}, 13200, 13000); err != nil {
		t.Fatal(err)
	}
	if held, _, _ = st.TouchMCPCatalogClaims(ctx, "m4", []MCPCatalogStatusKey{a, b}, 13300, 13300); len(held) != 2 {
		t.Errorf("a claim made after the list was read went: %+v", held)
	}

	// A claim whose row went has it made again, due at once, by the list and by the add.
	if _, err := st.db.ExecContext(ctx, `DELETE FROM mcp_catalog_status WHERE name=?`, "b/s"); err != nil {
		t.Fatal(err)
	}
	if held, restored, _ = st.TouchMCPCatalogClaims(ctx, "m4", []MCPCatalogStatusKey{a, b}, 14000, 14000); restored != 1 ||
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
	n, err := st.PruneMCPCatalogStatus(ctx, 13900)
	if err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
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

	// Two lists of one member at once: list A (older) read the claims, then list B (newer)
	// renewed both and committed. A neither releases what B renewed nor moves seen_at back.
	gone, kept := catalogKey("touch-gone/s"), catalogKey("touch-kept/s")
	if _, _, err := st.ClaimMCPCatalogStatus(ctx, "mt", "tt", []MCPCatalogStatusKey{gone, kept}, 50, 0, roomy); err != nil {
		t.Fatal(err)
	}
	bDone := false
	st.afterMCPCatalogTouchRead = func() {
		st.afterMCPCatalogTouchRead = nil
		done := make(chan struct{})
		go func() {
			defer close(done)
			if _, _, err := st.TouchMCPCatalogClaims(ctx, "mt", []MCPCatalogStatusKey{gone, kept}, 200, 200); err != nil {
				t.Error(err)
			}
		}()
		// SQLite has one connection: B waits for A, and the two run in order.
		select {
		case <-done:
			bDone = true
		case <-time.After(time.Second):
		}
		wg.Add(1)
		go func() { defer wg.Done(); <-done }()
	}
	if _, _, err := st.TouchMCPCatalogClaims(ctx, "mt", []MCPCatalogStatusKey{kept}, 100, 100); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if st.dialect == "postgres" && !bDone {
		t.Fatal("the second list did not run inside the first on Postgres")
	}
	if bDone {
		for _, k := range []MCPCatalogStatusKey{gone, kept} {
			var seen int64
			err := st.db.QueryRowContext(ctx, `SELECT seen_at FROM mcp_catalog_claim WHERE membership_id=? AND name=?`, "mt", k.Name).Scan(&seen)
			if err != nil || seen != 200 {
				t.Errorf("%s after the older list: seen_at %d %v", k.Name, seen, err)
			}
		}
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
		got, err := st.MCPCatalogAdded(ctx, "t1", "u1", keys)
		if err != nil || len(got) != mcpCatalogAddedChunk+25+1 || !got[a] || got[other] || got[catalogKey("k1/s")] || !got[catalogKey("k248/s")] {
			t.Fatalf("%s: %d found, a %v, other registry %v: %v", name, len(got), got[a], got[other], err)
		}
		if n := st.db.stmts.Load() - n0; n != 3 {
			t.Errorf("%s: %d keys took %d statements", name, len(keys), n)
		}
		for _, who := range [][2]string{{"t1", "u2"}, {"t2", "u1"}} {
			if got, _ := st.MCPCatalogAdded(ctx, who[0], who[1], []MCPCatalogStatusKey{a}); got[a] {
				t.Errorf("%s: %v's lookup found u1's add in t1", name, who)
			}
		}

		// A list asked for at 100 was acted on: a claim from a list asked for at 90 makes
		// nothing, one at 100 or later does, and the add (listedAt 0) always does.
		if _, _, err := st.TouchMCPCatalogClaims(ctx, "m1", nil, 150, 100); err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.TouchMCPCatalogClaims(ctx, "m1", nil, 160, 80); err != nil {
			t.Fatal(err)
		}
		if got, made, _ := st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{a}, 170, 90, roomy); made != 0 || len(got) != 0 {
			t.Errorf("%s: a list older than the newest acted on claimed %v", name, got)
		}
		if got, made, _ := st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{a}, 170, 100, roomy); made != 1 || got[a] != 170 {
			t.Errorf("%s: the newest list did not claim: %v", name, got)
		}
		var seen int64
		if err := st.db.QueryRowContext(ctx, `SELECT seen_at FROM mcp_catalog_claim WHERE membership_id=?`, "m1").Scan(&seen); err != nil || seen != 100 {
			t.Errorf("%s: a list's claim seen at %d, want the list's time 100 (%v)", name, seen, err)
		}
		b := catalogKey("b/s")
		if _, made, _ := st.ClaimMCPCatalogStatus(ctx, "m1", "t1", []MCPCatalogStatusKey{b}, 180, 0, roomy); made != 1 {
			t.Errorf("%s: the add did not claim past a list", name)
		}
		// A list asked for at 190 that renews a late (at 300) stamps the claim 190, so the list
		// asked for at 200 that no longer names a releases it.
		if _, _, err := st.TouchMCPCatalogClaims(ctx, "m1", []MCPCatalogStatusKey{a, b}, 300, 190); err != nil {
			t.Fatal(err)
		}
		if held, _, _ := st.TouchMCPCatalogClaims(ctx, "m1", []MCPCatalogStatusKey{b}, 310, 200); len(held) != 1 {
			t.Errorf("%s: %+v", name, held)
		}
		if held, _, _ := st.TouchMCPCatalogClaims(ctx, "m1", []MCPCatalogStatusKey{a, b}, 320, 210); len(held) != 1 {
			t.Errorf("%s: a survived the list that no longer named it: %+v", name, held)
		}
	}
}
