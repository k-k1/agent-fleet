package store

import (
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestIngestJobsAreNarrowedToTheCallersTenant — the job list is what somebody watches for the
// ten minutes before a catalogue row exists, so it has to be the caller's own.
//
// 🔴 The case that matters is the OPERATOR's jobs, which carry no tenant at all. A filter
// written as "narrow when a tenant was resolved" hands exactly those to a tenant_admin, and the
// list still looks plausible — which is why the empty-tenant job is in this fixture.
func TestIngestJobsAreNarrowedToTheCallersTenant(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := t.Context()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	put := func(id, tenant string) {
		t.Helper()
		if err := st.PutEngineIngestJob(ctx, EngineIngestJob{
			ID: id, Role: "image", ModelID: id, S3Key: "image/" + id,
			State: EngineIngestDone, TenantID: tenant,
		}); err != nil {
			t.Fatalf("put %s: %v", id, err)
		}
	}
	put("j-acme", "t-acme")
	put("j-beta", "t-beta")
	put("j-operator", "") // started by a super_admin: no tenant to be acting for

	ids := func(js []EngineIngestJob) []string {
		out := []string{}
		for _, j := range js {
			out = append(out, j.ID)
		}
		sort.Strings(out)
		return out
	}

	// Positive control: the operator sees all three, INCLUDING the untenanted one — which is
	// the only place those are visible at all.
	all, err := st.ListEngineIngestJobs(ctx, "image", 20)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if got := ids(all); strings.Join(got, ",") != "j-acme,j-beta,j-operator" {
		t.Fatalf("the operator's list = %v, want all three", got)
	}
	mine, err := st.ListEngineIngestJobsByTenant(ctx, "image", "t-acme", 20)
	if err != nil {
		t.Fatalf("by tenant: %v", err)
	}
	if got := ids(mine); strings.Join(got, ",") != "j-acme" {
		t.Fatalf("acme's list = %v, want [j-acme] only", got)
	}
	// A tenant with nothing of its own gets nothing — not the operator's.
	if got, err := st.ListEngineIngestJobsByTenant(ctx, "image", "t-gamma", 20); err != nil || len(got) != 0 {
		t.Fatalf("a tenant that started nothing = %v (err %v), want empty", ids(got), err)
	}
	// 🔴 And the empty tenant is a VALUE, not "no filter". This is the assertion that fails if
	// the narrowing is ever written as "filter when the tenant is not empty": that version
	// answers this call with all three rows, and a caller whose tenant did not resolve would be
	// handed the whole deployment's downloads while the list still looked plausible.
	if got, err := st.ListEngineIngestJobsByTenant(ctx, "image", "", 20); err != nil ||
		strings.Join(ids(got), ",") != "j-operator" {
		t.Fatalf("the empty tenant = %v (err %v), want [j-operator] only", ids(got), err)
	}
}
