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
	dialects(t, func(t *testing.T, st *SQL, pg bool) {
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
		jorg, err := st.UpsertIdentity(ctx, "Jörg.Müller@acme.example", "jorg-acme", "user")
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
		// Rows that only a correct tenant scope, escape handling or fold rule tells apart.
		ins(32, tn.ID, "", "fs.read", "/docs/Ångström.txt")
		ins(33, tn.ID, "", "fs.read", "/home/xa1")
		ins(34, tn.ID, "actor-only-77", "fs.read", "/n/a")
		ins(35, tn.ID, "", "fs.read", "/bang!bang")
		// The same target and actor text in another tenant: a search scoped to tn must not see it,
		// even when only the target / actor / slug OR-branches match (an unparenthesised OR would).
		ins(36, other.ID, "", "fs.read", "/shared/target")
		ins(37, tn.ID, "", "fs.read", "/shared/target")
		ins(38, other.ID, "actor-only-77", "fs.read", "/n/b")
		ins(39, tn.ID, "", "fs.read", "/docs/ΟΣ")
		ins(40, other.ID, "", "fs.read", "/docs/Ångström-other.txt")
		ins(41, tn.ID, "", "fs.read", "/docs/Ångström-newer.txt")
		ins(42, tn.ID, "", "fs.read", "/docs/İstanbul.txt")
		ins(43, tn.ID, jorg.ID, "fs.read", "/plain/ascii-target")
		ins(44, tn.ID, "", "fs.read", "/docs/FILE.txt")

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
		for q, want := range map[string]int{"dana@acme": 1, "ACME": 41, "i-0abc": 1} {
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
		// U+0130 lower-cases to "i" + U+0307 in JavaScript, which the old filter relied on.
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "i\u0307stanbul", 10); len(got) != 1 || got[0].ID != "a0042" {
			t.Errorf("dotted-I search = %+v, want a0042", got)
		}
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "İSTANBUL", 10); len(got) != 1 || got[0].ID != "a0042" {
			t.Errorf("capital dotted-I search = %+v, want a0042", got)
		}
		// Only the actor's e-mail (a non-ASCII local part) matches: the row's own fields are ASCII.
		for _, q := range []string{"jörg", "JÖRG.MÜLLER", "müller@ACME"} {
			if got, _ = st.SearchAuditByTenant(ctx, tn.ID, q, 10); len(got) != 1 || got[0].ID != "a0043" {
				t.Errorf("non-ASCII e-mail search %q = %+v, want a0043", q, got)
			}
		}
		// Non-ASCII: SQLite's own LOWER leaves "Å" alone, so the fold must be ours on both sides.
		for _, q := range []string{"ÅNGSTRÖM", "ångström", "Ångström"} {
			if got, _ = st.SearchAuditByTenant(ctx, tn.ID, q, 10); len(got) != 2 || got[1].ID != "a0032" {
				t.Errorf("non-ASCII search %q = %+v, want a0041, a0032", q, got)
			}
		}
		// Greek: a capital sigma is the same letter as σ and as the word-final ς.
		for _, q := range []string{"ος", "οσ", "ΟΣ", "Ος"} {
			if got, _ = st.SearchAuditByTenant(ctx, tn.ID, q, 10); len(got) != 1 || got[0].ID != "a0039" {
				t.Errorf("sigma search %q = %+v, want a0039", q, got)
			}
		}
		// The non-ASCII path keeps tenant scope, newest-first order and the limit.
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "ångström", 10); len(got) != 2 || got[0].ID != "a0041" || got[1].ID != "a0032" {
			t.Errorf("tenant-scoped non-ASCII search = %+v, want a0041 then a0032", got)
		}
		if got, _ = st.SearchAuditByTenant(ctx, "", "ångström", 10); len(got) != 3 {
			t.Errorf("deployment-wide non-ASCII search = %d rows, want 3", len(got))
		}
		if got, _ = st.SearchAuditByTenant(ctx, "", "ångström", 2); len(got) != 2 || got[0].ID != "a0041" || got[1].ID != "a0040" {
			t.Errorf("non-ASCII search with limit 2 = %+v, want a0041, a0040", got)
		}
		// Tenant scope holds on branches other than the action one: both tenants have the target
		// and the actor id, only tn's rows come back; the deployment-wide view sees both.
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "/shared/target", 10); len(got) != 1 || got[0].TenantID != tn.ID {
			t.Errorf("target search leaked across tenants: %+v", got)
		}
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "actor-only-77", 10); len(got) != 1 || got[0].ID != "a0034" {
			t.Errorf("actor id search = %+v, want a0034 only", got)
		}
		if got, _ = st.SearchAuditByTenant(ctx, "", "actor-only-77", 10); len(got) != 2 {
			t.Errorf("deployment-wide actor id search = %d rows, want 2", len(got))
		}
		// The escape character itself is literal.
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "bang!!bang", 10); len(got) != 0 {
			t.Errorf("'!' must not act as an escape: %+v", got)
		}
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "bang!bang", 10); len(got) != 1 {
			t.Errorf("literal '!' search = %d rows, want 1", len(got))
		}
		// Blank query is the plain newest-first list.
		if got, _ = st.SearchAuditByTenant(ctx, tn.ID, "  ", 5); len(got) != 5 || got[0].ID != "a0044" {
			t.Errorf("blank query = %+v", got)
		}
		// Postgres lower-cases by the column's collation; under a Turkish one "I" becomes "ı".
		// The ASCII path must not depend on it.
		if pg {
			var haveTR bool
			if err := st.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_collation WHERE collname = 'tr-TR-x-icu' AND pg_collation_is_visible(oid))`).Scan(&haveTR); err != nil {
				t.Fatalf("looking up the tr-TR-x-icu collation: %v", err)
			}
			if !haveTR {
				t.Skip("tr-TR-x-icu collation unavailable, skipping the Turkish check")
			}
			for _, col := range []string{"action", "target", "actor_id"} {
				if _, err := st.db.ExecContext(ctx, `ALTER TABLE audit_log ALTER COLUMN `+col+` TYPE text COLLATE "tr-TR-x-icu"`); err != nil {
					t.Fatalf("ALTER %s to tr-TR-x-icu: %v", col, err)
				}
			}
			// The ALTER changes the result type of statements the driver has already cached.
			st.db.SetMaxIdleConns(0)
			if got, err = st.SearchAuditByTenant(ctx, tn.ID, "file", 10); err != nil || len(got) != 1 || got[0].ID != "a0044" {
				t.Errorf("ASCII search under a Turkish collation = %+v, %v, want a0044", got, err)
			}
		}
	})
}
