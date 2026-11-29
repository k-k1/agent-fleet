package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A search must look through the whole ledger: an action older than the newest `limit`
// rows is found, and a term that matches nothing answers empty (not "outside the window").
func TestSearchAuditReachesPastTheNewestRows(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := context.Background()
		tn, err := st.CreateTenant(ctx, "acme", "Acme")
		if err != nil {
			t.Fatal(err)
		}
		other, err := st.CreateTenant(ctx, "other", "Other")
		if err != nil {
			t.Fatal(err)
		}
		id, err := st.UpsertIdentity(ctx, "Dana@acme.example", "dana-acme", "user")
		if err != nil {
			t.Fatal(err)
		}
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		ins := func(i int, tenantID, actor, action, target string) {
			t.Helper()
			err := st.InsertAudit(ctx, AuditLog{
				ID: fmt.Sprintf("a%04d", i), TenantID: tenantID, ActorKind: "user", ActorID: actor,
				Action: action, Target: target, At: base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		// The oldest row is the one searched for; 30 newer rows bury it.
		ins(0, tn.ID, id.ID, "pool.slot_dark_detected", "i-0abc")
		for i := 1; i <= 30; i++ {
			ins(i, tn.ID, "", "fs.write", fmt.Sprintf("/home/x_%d", i))
		}
		ins(31, other.ID, "", "pool.slot_dark_detected", "i-other")

		// The old behaviour: the newest 10 rows do not contain it.
		newest, err := st.ListAuditByTenant(ctx, tn.ID, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range newest {
			if r.Action == "pool.slot_dark_detected" {
				t.Fatal("fixture: the target row is not buried under the newest rows")
			}
		}

		got, err := st.SearchAuditByTenant(ctx, tn.ID, "SLOT_DARK", 10)
		if err != nil || len(got) != 1 || got[0].ID != "a0000" {
			t.Fatalf("action search = %+v, %v; want the oldest row only (tenant-scoped, case-insensitive)", got, err)
		}
		// Deployment-wide (tenantID "") sees both tenants' rows.
		if got, _ = st.SearchAuditByTenant(ctx, "", "slot_dark", 10); len(got) != 2 {
			t.Fatalf("deployment-wide search = %d rows, want 2", len(got))
		}
		// Actor email, tenant slug and target are searched too.
		for q, want := range map[string]int{"dana@acme": 1, "ACME": 31, "i-0abc": 1} {
			if got, _ = st.SearchAuditByTenant(ctx, tn.ID, q, 100); len(got) != want {
				t.Errorf("search %q = %d rows, want %d", q, len(got), want)
			}
		}
		// LIKE wildcards are literals: "x_1" matches x_1, x_10..x_19, never "x" + any char.
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "x_1", 100); len(got) != 11 {
			t.Errorf("underscore search = %d rows, want 11", len(got))
		}
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "%", 100); len(got) != 0 {
			t.Errorf("percent search = %d rows, want 0", len(got))
		}
		if got, err = st.SearchAuditByTenant(ctx, tn.ID, "never.happened", 10); err != nil || len(got) != 0 {
			t.Errorf("no-match search = %+v, %v", got, err)
		}
		// Blank query is the plain newest-first list.
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "  ", 5); len(got) != 5 || got[0].ID != "a0030" {
			t.Errorf("blank query = %+v", got)
		}
	})
}
