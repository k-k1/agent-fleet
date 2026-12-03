package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

// The daily call limit and revision of a tenant MCP definition, and the revisions members' Agents
// adopted (ADR 0149 decision 5), on both dialects. Run against Postgres too when
// AF_TEST_DATABASE_URL is set.
func TestMCPCallLimitRevisionAndAdoption(t *testing.T) {
	sqlite, err := OpenSQLite(filepath.Join(t.TempDir(), "cp.db"))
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
			if err != nil || got.DailyCallLimit != 5 || got.Revision != 1 {
				t.Fatalf("created %+v %v", got, err)
			}
			row.DailyCallLimit = 9
			if err := st.UpdateMCPServer(ctx, row); err != nil {
				t.Fatal(err)
			}
			if ok, err := st.LabelMCPServers(ctx, tn.ID, []MCPGroupLabelTarget{{ID: "s1", Name: "gmail", URL: row.URL, Label: "G"}}); err != nil || !ok {
				t.Fatalf("label: %v %v", ok, err)
			}
			if got, _, _ := st.GetMCPServer(ctx, tn.ID, "s1"); got.DailyCallLimit != 9 || got.Revision != 3 {
				t.Fatalf("an update and a label each raise the revision: %+v", got)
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

			id, _ := st.UpsertIdentity(ctx, "w@acme.example", "w-acme-example", "")
			mem, err := st.EnsureMembership(ctx, id.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			// Only a definition of the tenant, at a revision it has reached.
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, []MCPAdoption{{ServerID: "s1", Revision: 2}, {ServerID: "s2", Revision: 1},
				{ServerID: "ghost", Revision: 1}}); err != nil {
				t.Fatal(err)
			}
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, []MCPAdoption{{ServerID: "s2", Revision: 99}}); err != nil {
				t.Fatal(err)
			}
			const old = "2000-01-01T00:00:00Z"
			if _, err := st.DB().ExecContext(ctx, `UPDATE mcp_call_adoption SET reported_at=?`, old); err != nil {
				t.Fatal(err)
			}
			// A slower pull with an older revision, or the same one, moves neither it nor its time.
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, []MCPAdoption{{ServerID: "s1", Revision: 1}, {ServerID: "s2", Revision: 1}}); err != nil {
				t.Fatal(err)
			}
			got2, err := st.ListMCPAdoption(ctx, tn.ID, "")
			if err != nil || len(got2) != 2 || got2[0].ServerID != "s1" || got2[0].Revision != 2 || got2[0].ReportedAt != old ||
				got2[1].ReportedAt != old || got2[0].MembershipID != mem.ID {
				t.Fatalf("adoption %+v %v", got2, err)
			}
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, []MCPAdoption{{ServerID: "s1", Revision: 3}, {ServerID: "s2", Revision: 5}}); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, mem.ID); got[0].Revision != 3 || got[0].ReportedAt == old || got[1].Revision != 5 {
				t.Fatalf("a newer revision is taken, with its time, after one ahead of the CP was not: %+v", got)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, "other"); len(got) != 0 {
				t.Fatalf("another membership: %+v", got)
			}
			if err := st.DeleteMCPServer(ctx, tn.ID, "s1"); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, ""); len(got) != 1 || got[0].ServerID != "s2" {
				t.Fatalf("a deleted definition's adoption remains: %+v", got)
			}
			// A pull that read the definitions before s1 was deleted records nothing for it.
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, []MCPAdoption{{ServerID: "s1", Revision: 3}}); err != nil {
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
			if err := st.DeleteMembership(ctx, mem.ID); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, ""); len(got) != 0 {
				t.Fatalf("a deleted membership's adoption remains: %+v", got)
			}
		})
	}
}
