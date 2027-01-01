package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestTenantAssistantSourcesSQLite(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkTenantAssistantSources(t, st)
}

func TestTenantAssistantSourcesPostgres(t *testing.T) {
	url, ok := migratedPostgres(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
	}
	st, err := OpenPostgres(url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkTenantAssistantSources(t, st)
}

// checkTenantAssistantSources: a tenant starts with the switch off, the switch is per tenant, and an unknown
// tenant is an error so a gate built on it fails closed.
func checkTenantAssistantSources(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ := st.CreateTenant(ctx, "sales", "Sales")
	b, _ := st.CreateTenant(ctx, "ops", "Ops")
	if on, err := st.GetTenantAssistantSources(ctx, a.ID); err != nil || on {
		t.Fatalf("new tenant = %v %v, want off", on, err)
	}
	audit := func(id string) AuditLog {
		return AuditLog{ID: id, TenantID: a.ID, Action: "tenant.assistant_sources", At: NowTS()}
	}
	if err := st.SetTenantAssistantSources(ctx, a.ID, true, audit("as-1")); err != nil {
		t.Fatal(err)
	}
	// The row cannot be written a second time under the same id: the switch stays as it was.
	if err := st.SetTenantAssistantSources(ctx, a.ID, false, audit("as-1")); err == nil {
		t.Fatal("a change whose audit row failed was accepted")
	}
	if on, _ := st.GetTenantAssistantSources(ctx, a.ID); !on {
		t.Error("switch on did not stick")
	}
	if on, _ := st.GetTenantAssistantSources(ctx, b.ID); on {
		t.Error("another tenant's switch changed")
	}
	if _, err := st.GetTenantAssistantSources(ctx, "nope"); err == nil {
		t.Error("an unknown tenant must be an error")
	}
}
