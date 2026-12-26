package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

func TestTenantMCPCatalogPolicySQLite(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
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

func policyAudit(tenantID, policy string) func(string) AuditLog {
	return func(before string) AuditLog {
		return AuditLog{ID: NewID(), TenantID: tenantID, ActorKind: "user", ActorID: "a",
			Action: "tenant.mcp_catalog_policy", Target: "t", Detail: "from=" + before + " to=" + policy, At: NowTS()}
	}
}

// checkTenantMCPCatalogPolicy: a tenant starts with "" (the default, official only), the value is
// per tenant, an unknown tenant is an error, a failed audit insert leaves the policy unchanged, and
// concurrent writers are serialised so the audit rows chain.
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
	before, err := st.PutTenantMCPCatalogPolicy(ctx, a.ID, "own-domain", policyAudit(a.ID, "own-domain"))
	if err != nil || before != "" {
		t.Fatalf("put = %q %v, want the empty default replaced", before, err)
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
	if _, err := st.PutTenantMCPCatalogPolicy(ctx, "nope", "official", policyAudit("nope", "official")); err == nil {
		t.Error("writing an unknown tenant must be an error")
	}

	// An audit row that cannot be inserted (its id is taken) rolls the change back.
	rows, err := st.ListAuditByTenant(ctx, a.ID, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("audit rows = %+v %v", rows, err)
	}
	taken := rows[0].ID
	if _, err := st.PutTenantMCPCatalogPolicy(ctx, a.ID, "not-warning", func(before string) AuditLog {
		al := policyAudit(a.ID, "not-warning")(before)
		al.ID = taken
		return al
	}); err == nil {
		t.Fatal("a failed audit insert must fail the put")
	}
	if p, _ := st.GetTenantMCPCatalogPolicy(ctx, a.ID); p != "own-domain" {
		t.Errorf("policy after a failed audit = %q, want own-domain kept", p)
	}

	// Concurrent writers: every audit row's "from" is the value the previous write left, so the
	// rows form one chain from "" to the stored value.
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v := fmt.Sprintf("p%d", i)
			_, err := st.PutTenantMCPCatalogPolicy(ctx, b.ID, v, policyAudit(b.ID, v))
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	rows, err = st.ListAuditByTenant(ctx, b.ID, 100)
	if err != nil || len(rows) != n {
		t.Fatalf("audit rows = %d %v, want %d", len(rows), err, n)
	}
	next := map[string]string{}
	for _, r := range rows {
		from, to, ok := strings.Cut(strings.TrimPrefix(r.Detail, "from="), " to=")
		if !ok {
			t.Fatalf("detail %q", r.Detail)
		}
		if _, dup := next[from]; dup {
			t.Fatalf("two writes replaced %q: %+v", from, rows)
		}
		next[from] = to
	}
	cur, steps := "", 0
	for {
		to, ok := next[cur]
		if !ok {
			break
		}
		cur, steps = to, steps+1
	}
	if stored, _ := st.GetTenantMCPCatalogPolicy(ctx, b.ID); steps != n || stored != cur {
		t.Errorf("chain from \"\" has %d of %d steps and ends at %q; stored %q", steps, n, cur, stored)
	}
}
