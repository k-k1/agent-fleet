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

			id, _ := st.UpsertIdentity(ctx, "w@acme.example", "w-acme-example", "")
			mem, err := st.EnsureMembership(ctx, id.ID, tn.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, []MCPAdoption{{ServerID: "s1", Revision: 2}, {ServerID: "s2", Revision: 1}}); err != nil {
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
			if err := st.RecordMCPAdoption(ctx, mem.ID, tn.ID, []MCPAdoption{{ServerID: "s1", Revision: 3}}); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, mem.ID); got[0].Revision != 3 || got[0].ReportedAt == old {
				t.Fatalf("a newer revision is taken, with its time: %+v", got)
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
			if err := st.DeleteMembership(ctx, mem.ID); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.ListMCPAdoption(ctx, tn.ID, ""); len(got) != 0 {
				t.Fatalf("a deleted membership's adoption remains: %+v", got)
			}
		})
	}
}
