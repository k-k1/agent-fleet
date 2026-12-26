package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

// The fold keeps the higher of each count and keeps a set flag set, on both dialects (the merge
// is a CASE written once for both), and deleting a membership takes its rows and cursor.
// Run against Postgres too when AF_TEST_DATABASE_URL is set.
func TestMCPCallFoldKeepsTheHigher(t *testing.T) {
	sqlite, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlite.Close() })
	stores := map[string]*SQL{"sqlite": sqlite}
	if url, ok := pgtest.Schema(t); ok {
		pg, err := OpenPostgres(url)
		if err != nil {
			t.Fatalf("open postgres: %v", err)
		}
		t.Cleanup(func() { pg.Close() })
		stores["postgres"] = pg
	}
	for name, st := range stores {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if err := st.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			tn, err := st.CreateTenant(ctx, "sales", "Sales")
			if err != nil {
				t.Fatal(err)
			}
			id, _ := st.UpsertIdentity(ctx, "w@acme.example", "w-acme-example", "")
			mem, err := st.EnsureMembership(ctx, id.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			// rowsOf counts a table's rows directly: ListMCPCalls starts from mcp_call_day, so a
			// count row left behind by a lost foreign key would not show through it.
			rowsOf := func(table string) int {
				t.Helper()
				var n int
				if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE tenant_id=?`, tn.ID).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			fold := func(closed, partial bool, sent, assumed, limited int64, cpartial bool, fromSince, fromRun, since, run string) {
				t.Helper()
				if err := st.FoldMCPCalls(ctx, mem.ID, tn.ID,
					[]MCPCallDay{{Day: "2027-01-10", Closed: closed, Partial: partial}},
					[]MCPCallCount{{Day: "2027-01-10", ServerID: "gmail", Sent: sent, Assumed: assumed, Limited: limited, Partial: cpartial}},
					fromSince, fromRun, since, run); err != nil {
					t.Fatal(err)
				}
			}
			fold(false, true, 5, 1, 0, false, "", "", "2027-01-10", "r1")
			first, _, _ := st.ListMCPCalls(ctx, tn.ID, "", "2027-01-01", "2027-01-31")
			fold(true, false, 3, 2, 4, true, "2027-01-10", "r1", "2027-01-11", "r2")
			// A slower pull that read the cursor before the one above: its totals merge, its
			// cursor does not replace the newer one.
			fold(false, false, 4, 0, 0, false, "2027-01-10", "r1", "2027-01-10", "r1")
			fold(false, false, 0, 0, 0, false, "", "", "2027-01-09", "r0")
			days, counts, err := st.ListMCPCalls(ctx, tn.ID, "", "2027-01-01", "2027-01-31")
			if err != nil {
				t.Fatal(err)
			}
			if len(days) != 1 || !days[0].Closed || !days[0].Partial || days[0].UserKey != "w-acme-example" {
				t.Fatalf("days %+v", days)
			}
			if len(counts) != 1 || counts[0].Sent != 5 || counts[0].Assumed != 2 || counts[0].Limited != 4 || !counts[0].Partial {
				t.Fatalf("counts %+v", counts)
			}
			if since, run, _ := st.MCPCallCursor(ctx, mem.ID); since != "2027-01-11" || run != "r2" {
				t.Fatalf("cursor %q %q", since, run)
			}
			if days[0].CollectedAt < first[0].CollectedAt {
				t.Fatalf("the collection time went back: %s then %s", first[0].CollectedAt, days[0].CollectedAt)
			}
			if days, _, _ := st.ListMCPCalls(ctx, tn.ID, "", "2027-01-11", "2027-01-31"); len(days) != 0 {
				t.Fatalf("the range bounds the read: %+v", days)
			}
			// A membership filter reads that member alone; "" reads the whole tenant.
			id2, _ := st.UpsertIdentity(ctx, "v@acme.example", "v-acme-example", "")
			mem2, err := st.EnsureMembership(ctx, id2.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			// A fold that keeps the cursor where it was stores the totals and writes no cursor, so
			// the move after it still starts from "never pulled".
			if err := st.FoldMCPCalls(ctx, mem2.ID, tn.ID, []MCPCallDay{{Day: "2027-01-10"}},
				[]MCPCallCount{{Day: "2027-01-10", ServerID: "gmail", Sent: 9}}, "", "", "", ""); err != nil {
				t.Fatal(err)
			}
			if since, run, _ := st.MCPCallCursor(ctx, mem2.ID); since != "" || run != "" {
				t.Fatalf("a totals-only fold moved the cursor: %q %q", since, run)
			}
			if err := st.FoldMCPCalls(ctx, mem2.ID, tn.ID, nil, nil, "", "", "2027-01-10", "x"); err != nil {
				t.Fatal(err)
			}
			if since, run, _ := st.MCPCallCursor(ctx, mem2.ID); since != "2027-01-10" || run != "x" {
				t.Fatalf("the cursor after a totals-only fold: %q %q", since, run)
			}
			if days, counts, _ := st.ListMCPCalls(ctx, tn.ID, mem.ID, "2027-01-01", "2027-01-31"); len(days) != 1 || days[0].MembershipID != mem.ID ||
				len(counts) != 1 || counts[0].Sent != 5 {
				t.Fatalf("one member: %+v %+v", days, counts)
			}
			if days, _, _ := st.ListMCPCalls(ctx, tn.ID, "", "2027-01-01", "2027-01-31"); len(days) != 2 {
				t.Fatalf("the whole tenant: %+v", days)
			}
			if err := st.DeleteMembership(ctx, mem2.ID); err != nil {
				t.Fatal(err)
			}
			if err := st.PruneMCPCalls(ctx, "2027-01-11"); err != nil {
				t.Fatal(err)
			}
			if days, counts, _ := st.ListMCPCalls(ctx, tn.ID, "", "2027-01-01", "2027-01-31"); len(days)+len(counts) != 0 {
				t.Fatalf("pruned rows remain: %+v %+v", days, counts)
			}
			if n := rowsOf("mcp_call_count"); n != 0 {
				t.Fatalf("the prune left %d count rows", n)
			}
			fold(false, false, 1, 0, 0, false, "2027-01-11", "r2", "2027-01-10", "r3")
			if err := st.DeleteMembership(ctx, mem.ID); err != nil {
				t.Fatal(err)
			}
			if days, counts, _ := st.ListMCPCalls(ctx, tn.ID, "", "2027-01-01", "2027-01-31"); len(days)+len(counts) != 0 {
				t.Fatalf("a deleted membership's rows remain: %+v %+v", days, counts)
			}
			if d, c := rowsOf("mcp_call_day"), rowsOf("mcp_call_count"); d+c != 0 {
				t.Fatalf("a deleted membership left %d day and %d count rows", d, c)
			}
			if since, _, _ := st.MCPCallCursor(ctx, mem.ID); since != "" {
				t.Fatalf("a deleted membership's cursor remains: %q", since)
			}
		})
	}
}

// A full first pull (91 days x 130 definitions) folds in one call well within a pull's budget, on
// both dialects.
func TestMCPCallFoldOfAFullWindow(t *testing.T) {
	sqlite, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlite.Close() })
	stores := map[string]*SQL{"sqlite": sqlite}
	if url, ok := pgtest.Schema(t); ok {
		pg, err := OpenPostgres(url)
		if err != nil {
			t.Fatalf("open postgres: %v", err)
		}
		t.Cleanup(func() { pg.Close() })
		stores["postgres"] = pg
	}
	for name, st := range stores {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if err := st.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			tn, _ := st.CreateTenant(ctx, "sales", "Sales")
			id, _ := st.UpsertIdentity(ctx, "w@acme.example", "w-acme-example", "")
			mem, err := st.EnsureMembership(ctx, id.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			var days []MCPCallDay
			var counts []MCPCallCount
			for d := 1; d <= 91; d++ {
				day := fmt.Sprintf("2027-%02d-%02d", 1+(d-1)/28, 1+(d-1)%28)
				days = append(days, MCPCallDay{Day: day, Closed: true})
				for j := 0; j < 130; j++ {
					counts = append(counts, MCPCallCount{Day: day, ServerID: fmt.Sprintf("%032d", j), Sent: int64(j)})
				}
			}
			fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			begin := time.Now()
			for pass := 0; pass < 2; pass++ { // a first pull, then the same again as updates
				if err := st.FoldMCPCalls(fctx, mem.ID, tn.ID, days, counts, "", "", "2027-04-07", "r"); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("two folds of %d counts: %v", len(counts), time.Since(begin))
			_, got, err := st.ListMCPCalls(ctx, tn.ID, "", "2027-01-01", "2027-12-31")
			if err != nil || len(got) != len(counts) {
				t.Fatalf("read %d counts: %v", len(got), err)
			}
		})
	}
}
