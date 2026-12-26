package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

// The daily call limit and revision of a tenant MCP definition, and the revisions members' Agents
// adopted (ADR 0149 decision 5), on both dialects. Run against Postgres too when
// AF_TEST_DATABASE_URL is set.
func TestMCPCallLimitRevisionAndAdoption(t *testing.T) {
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
			row := MCPServerRow{ID: "s1", TenantID: tn.ID, Name: "gmail", Transport: "http", URL: "https://g.example/mcp",
				Auth: "oauth", Targets: "session", Enabled: true, DailyCallLimit: 5, CreatedAt: NowTS(), UpdatedAt: NowTS()}
			if err := st.CreateMCPServer(ctx, row); err != nil {
				t.Fatal(err)
			}
			got, _, err := st.GetMCPServer(ctx, tn.ID, "s1")
			if err != nil || got.DailyCallLimit != 5 || got.Revision != 1 || got.LimitRevision != 1 {
				t.Fatalf("created %+v %v", got, err)
			}
			row.DailyCallLimit = 9
			if err := st.UpdateMCPServer(ctx, row); err != nil {
				t.Fatal(err)
			}
			if ok, err := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{{ID: "s1", Name: "gmail", URL: row.URL, Label: "G"}}); err != nil || !ok {
				t.Fatalf("label: %v %v", ok, err)
			}
			if got, _, _ := st.GetMCPServer(ctx, tn.ID, "s1"); got.DailyCallLimit != 9 || got.Revision != 3 || got.LimitRevision != 2 {
				t.Fatalf("an update and a label each raise the revision, the limit's only the first: %+v", got)
			}
			// Disabling a limited row takes its limit out of force, and enabling it again with the
			// same value puts it back: each is a change an Agent has to take.
			row.Enabled = false
			if err := st.UpdateMCPServer(ctx, row); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := st.GetMCPServer(ctx, tn.ID, "s1"); got.Revision != 4 || got.LimitRevision != 4 {
				t.Fatalf("disabled: %+v", got)
			}
			row.Enabled = true
			if err := st.UpdateMCPServer(ctx, row); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := st.GetMCPServer(ctx, tn.ID, "s1"); got.Revision != 5 || got.LimitRevision != 5 || got.DailyCallLimit != 9 {
				t.Fatalf("enabled again with the same limit: %+v", got)
			}
			if err := st.CreateMCPServer(ctx, MCPServerRow{ID: "s0", TenantID: tn.ID, Name: "off", Transport: "http", URL: "https://o.example/mcp",
				Auth: "oauth", Targets: "session", DailyCallLimit: 5, CreatedAt: NowTS(), UpdatedAt: NowTS()}); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := st.GetMCPServer(ctx, tn.ID, "s0"); got.LimitRevision != 0 {
				t.Fatalf("created disabled, no limit is in force: %+v", got)
			}

			// A save that omits the limit keeps it only when the row is OAuth at the moment of the
			// write: a client that read the row while it was static, saving it as OAuth after another
			// admin made it OAuth with a limit, keeps that limit, and the answer says so.
			st2 := MCPServerRow{ID: "s2", TenantID: tn.ID, Name: "wiki", Transport: "http", URL: "https://w.example/mcp",
				Targets: "session", Enabled: true, CreatedAt: NowTS(), UpdatedAt: NowTS()}
			if err := st.CreateMCPServer(ctx, st2); err != nil {
				t.Fatal(err)
			}
			other := st2
			other.Auth, other.DailyCallLimit = "oauth", 7
			if _, err := st.UpdateMCPServerSaved(ctx, other); err != nil {
				t.Fatal(err)
			}
			stale := st2
			stale.Auth, stale.KeepDailyCallLimit = "oauth", true
			saved, err := st.UpdateMCPServerSaved(ctx, stale)
			if err != nil || saved.DailyCallLimit != 7 || saved.Revision != 3 {
				t.Fatalf("a save that omits the limit after another admin set one: %+v %v", saved, err)
			}
			if got, _, _ := st.GetMCPServer(ctx, tn.ID, "s2"); got.LimitRevision != 2 {
				t.Fatalf("a save that keeps the limit does not change it: %+v", got)
			}
			// A static row may still hold a limit (left in the table, never distributed): it is not
			// kept when the row is saved as OAuth with the field left out.
			toStatic := st2
			toStatic.KeepDailyCallLimit, toStatic.DailyCallLimit = false, 7
			if _, err := st.UpdateMCPServerSaved(ctx, toStatic); err != nil {
				t.Fatal(err)
			}
			saved, err = st.UpdateMCPServerSaved(ctx, stale)
			if err != nil || saved.DailyCallLimit != 0 || saved.Revision != 5 {
				t.Fatalf("a row that was static has no limit to keep: %+v %v", saved, err)
			}
			// The limit set at revision 2 went out of force at 4, when the row became static (the
			// leftover 7 is not distributed), and saving it as OAuth without one changes nothing.
			if got, _, _ := st.GetMCPServer(ctx, tn.ID, "s2"); got.LimitRevision != 4 {
				t.Fatalf("a removed limit is a change of the limit: %+v", got)
			}

			id, _ := st.UpsertIdentity(ctx, "w@acme.example", "w-acme-example", "")
			mem, err := st.EnsureMembership(ctx, id.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			// Only a definition of the tenant, at a revision it has reached.
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r1", []MCPAdoption{{ServerID: "s1", Revision: 2}, {ServerID: "s2", Revision: 1},
				{ServerID: "ghost", Revision: 1}}); err != nil {
				t.Fatal(err)
			}
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r1", []MCPAdoption{{ServerID: "s2", Revision: 99}}); err != nil {
				t.Fatal(err)
			}
			const old = "2000-01-01T00:00:00Z"
			if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_call_adoption SET reported_at=?`, old); err != nil {
				t.Fatal(err)
			}
			// A slower pull with an older revision, or the same one, moves neither it nor its time.
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r1", []MCPAdoption{{ServerID: "s1", Revision: 1}, {ServerID: "s2", Revision: 1}}); err != nil {
				t.Fatal(err)
			}
			got2, err := st.ListMCPAdoption(ctx, tn.ID, "")
			if err != nil || len(got2) != 2 || got2[0].ServerID != "s1" || got2[0].Revision != 2 || got2[0].ReportedAt != old ||
				got2[1].ReportedAt != old || got2[0].MembershipID != mem.ID {
				t.Fatalf("adoption %+v %v", got2, err)
			}
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r1", []MCPAdoption{{ServerID: "s1", Revision: 3}, {ServerID: "s2", Revision: 5}}); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, mem.ID); got[0].Revision != 3 || got[0].ReportedAt == old || got[1].Revision != 5 {
				t.Fatalf("a newer revision is taken, with its time, after one ahead of the CP was not: %+v", got)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, "other"); len(got) != 0 {
				t.Fatalf("another membership: %+v", got)
			}
			// A report of another Agent run replaces what the earlier run stored, a lower revision
			// included, and keeps the time of a revision that did not change.
			if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_call_adoption SET reported_at=?`, old); err != nil {
				t.Fatal(err)
			}
			before, _ := st.ListMCPAdoption(ctx, tn.ID, mem.ID)
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r2", []MCPAdoption{{ServerID: "s1", Revision: 3}, {ServerID: "s2", Revision: 2}}); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, mem.ID); len(got) != 2 || got[0].Revision != 3 || got[0].ReportedAt != before[0].ReportedAt ||
				got[1].Revision != 2 || got[1].ReportedAt == before[1].ReportedAt {
				t.Fatalf("a new run's report replaces the revisions (s2 5 -> 2, time moves): %+v from %+v", got, before)
			}
			// A report of the earlier run is another run again, not a higher revision of this one.
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r2", []MCPAdoption{{ServerID: "s2", Revision: 1}}); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, mem.ID); len(got) != 2 || got[1].Revision != 2 {
				t.Fatalf("within a run the highest revision holds: %+v", got)
			}
			// A run that reports nothing (an Agent rolled back to one that adopts no revision)
			// ends what the earlier run adopted, for this membership only.
			oid, _ := st.UpsertIdentity(ctx, "o@acme.example", "o-acme-example", "")
			omem, err := st.EnsureMembership(ctx, oid.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordMCPAdoption(ctx, omem.ID, tn.ID, "o1", []MCPAdoption{{ServerID: "s2", Revision: 2}}); err != nil {
				t.Fatal(err)
			}
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r3", nil); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, mem.ID); len(got) != 0 {
				t.Fatalf("a run that reports no revision adopted none: %+v", got)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, omem.ID); len(got) != 1 {
				t.Fatalf("another membership's adoption is not touched: %+v", got)
			}
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r3", []MCPAdoption{{ServerID: "s1", Revision: 3}, {ServerID: "s2", Revision: 5}}); err != nil {
				t.Fatal(err)
			}
			// A run's first report that names only some definitions drops the others.
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r4", []MCPAdoption{{ServerID: "s1", Revision: 3}}); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, mem.ID); len(got) != 1 || got[0].ServerID != "s1" {
				t.Fatalf("a definition the new run did not report: %+v", got)
			}
			if err := st.DeleteMCPServer(ctx, tn.ID, "s1"); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, ""); len(got) != 1 || got[0].ServerID != "s2" {
				t.Fatalf("a deleted definition's adoption remains: %+v", got)
			}
			// A pull that read the definitions before s1 was deleted records nothing for it.
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r1", []MCPAdoption{{ServerID: "s1", Revision: 3}}); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, ""); len(got) != 1 {
				t.Fatalf("a deleted definition's adoption came back: %+v", got)
			}

			// A date stored complete except for its write-ahead definitions leaves every other row
			// of it partial, one an earlier pull stored for a definition deleted since included.
			fold := func(days []MCPCallDay, counts []MCPCallCount) {
				t.Helper()
				if err := st.FoldMCPCalls(ctx, mem.ID, tn.ID, days, counts, "", "", "2027-01-10", "r"); err != nil {
					t.Fatal(err)
				}
			}
			fold([]MCPCallDay{{Day: "2027-01-10"}}, []MCPCallCount{{Day: "2027-01-10", ServerID: "a", Sent: 2}, {Day: "2027-01-10", ServerID: "gone", Sent: 3}})
			fold([]MCPCallDay{{Day: "2027-01-10", Exact: []string{"a"}}}, []MCPCallCount{{Day: "2027-01-10", ServerID: "a", Sent: 2}})
			days, counts, err := st.ListMCPCalls(ctx, tn.ID, mem.ID, "2027-01-10", "2027-01-10")
			if err != nil || len(days) != 1 || days[0].Partial || len(counts) != 2 || counts[0].Partial || !counts[1].Partial || counts[1].Sent != 3 {
				t.Fatalf("days %+v counts %+v %v", days, counts, err)
			}
			// A coverage row stays one until a report names it, and is a reported row for good then.
			coverage := func(rows ...MCPCallCount) bool {
				t.Helper()
				if err := st.FoldMCPCalls(ctx, mem.ID, tn.ID, []MCPCallDay{{Day: "2027-01-05"}}, rows, "", "", "", ""); err != nil {
					t.Fatal(err)
				}
				_, got, err := st.ListMCPCalls(ctx, tn.ID, mem.ID, "2027-01-05", "2027-01-05")
				if err != nil || len(got) != 1 {
					t.Fatalf("%+v %v", got, err)
				}
				return got[0].Coverage
			}
			cov := MCPCallCount{Day: "2027-01-05", ServerID: "s1", Partial: true, Coverage: true}
			if !coverage(cov) {
				t.Fatal("a coverage row reads as one")
			}
			if coverage(MCPCallCount{Day: "2027-01-05", ServerID: "s1"}) || coverage(cov) {
				t.Fatal("a row a report named stays reported")
			}

			// The marks of a hand-back the Agent took whole, as a pull folds them with the cursor: one
			// date partial and more definitions than one batch, each named once.
			var lostRows []MCPCallCount
			for i := 0; i < 2*mcpCallFoldBatch+5; i++ {
				lostRows = append(lostRows, MCPCallCount{Day: "2027-01-06", ServerID: fmt.Sprintf("x%03d", i), Sent: 1})
			}
			if err := st.FoldMCPCalls(ctx, mem.ID, tn.ID, []MCPCallDay{{Day: "2027-01-06", Closed: true}}, lostRows, "", "", "", ""); err != nil {
				t.Fatal(err)
			}
			for i := range lostRows {
				lostRows[i].Partial = true
			}
			curSince, curRun, err := st.MCPCallCursor(ctx, mem.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.FoldMCPCalls(ctx, mem.ID, tn.ID, []MCPCallDay{{Day: "2027-01-06", Partial: true}}, lostRows, curSince, curRun, "2027-01-07", "r9"); err != nil {
				t.Fatalf("the marks of a date lost whole: %v", err)
			}
			if since, run, _ := st.MCPCallCursor(ctx, mem.ID); since != "2027-01-07" || run != "r9" {
				t.Fatalf("the cursor moves with the marks: %q %q", since, run)
			}
			if days, rows, _ := st.ListMCPCalls(ctx, tn.ID, mem.ID, "2027-01-06", "2027-01-06"); len(days) != 1 || !days[0].Partial || !days[0].Closed ||
				len(rows) != len(lostRows) || !rows[0].Partial {
				t.Fatalf("the date reads partial with every row: %+v %d", days, len(rows))
			}

			// Many definitions at once, as a pull of a large tenant sends them: up to the tenant's
			// bound, several fold batches.
			have, err := st.ListMCPServers(ctx, tn.ID)
			if err != nil {
				t.Fatal(err)
			}
			var many []MCPServerRow
			var adoptMany []MCPAdoption
			for i := 0; i < MaxTenantMCPServers-len(have); i++ {
				id := fmt.Sprintf("m%03d", i)
				many = append(many, MCPServerRow{ID: id, Name: id, Transport: "http", URL: "https://" + id + ".example/mcp",
					Targets: "session", Enabled: true, CreatedAt: NowTS(), UpdatedAt: NowTS()})
				adoptMany = append(adoptMany, MCPAdoption{ServerID: id, Revision: 1})
			}
			if name, err := st.CreateMCPServers(ctx, tn.ID, many); err != nil || name != "" {
				t.Fatalf("create: %q %v", name, err)
			}
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, "r1", adoptMany); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, mem.ID); len(got) != len(many) {
				t.Fatalf("adopted %d, want %d (the earlier run's definitions are gone)", len(got), len(many))
			}
			if err := st.DeleteMembership(ctx, omem.ID); err != nil {
				t.Fatal(err)
			}
			if err := st.DeleteMembership(ctx, mem.ID); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, ""); len(got) != 0 {
				t.Fatalf("a deleted membership's adoption remains: %+v", got)
			}
		})
	}
}
