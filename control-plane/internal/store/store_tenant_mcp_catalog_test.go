package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

func TestTenantMCPCatalogPolicySQLite(t *testing.T) {
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkTenantMCPCatalogPolicy(t, st)
}

func TestTenantMCPCatalogPolicyPostgres(t *testing.T) {
	url, ok := pgtest.Schema(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
	}
	st, err := OpenPostgres(url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkTenantMCPCatalogPolicy(t, st)
}

// checkTenantMCPCatalogPolicy: a tenant starts with "" (the default, official only), the value
// is per tenant, and an unknown tenant is an error on both read and write.
func checkTenantMCPCatalogPolicy(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ := st.CreateTenant(ctx, "sales", "Sales")
	b, _ := st.CreateTenant(ctx, "ops", "Ops")
	if p, err := st.GetTenantMCPCatalogPolicy(ctx, a.ID); err != nil || p != "" {
		t.Fatalf("new tenant = %q %v, want \"\"", p, err)
	}
	if err := st.SetTenantMCPCatalogPolicy(ctx, a.ID, "own-domain"); err != nil {
		t.Fatal(err)
	}
	if p, _ := st.GetTenantMCPCatalogPolicy(ctx, a.ID); p != "own-domain" {
		t.Errorf("policy = %q, want own-domain", p)
	}
	if p, _ := st.GetTenantMCPCatalogPolicy(ctx, b.ID); p != "" {
		t.Errorf("another tenant's policy changed to %q", p)
	}
	if _, err := st.GetTenantMCPCatalogPolicy(ctx, "nope"); err == nil {
		t.Error("reading an unknown tenant must be an error")
	}
	if err := st.SetTenantMCPCatalogPolicy(ctx, "nope", "official"); err == nil {
		t.Error("writing an unknown tenant must be an error")
	}
}
