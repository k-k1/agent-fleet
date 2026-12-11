package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// deletedFixture is the checker over acme (admin m-admin1, plus a member), beta (an admin, a
// definition of the same version) and gamma (an admin, no definition of it).
type deletedFixture struct {
	rg                    *statusRig
	member, beta, gamma   string
	acmeServer, betaToken string
}

func newDeletedFixture(t *testing.T, cat *fakeCatalog) *deletedFixture {
	t.Helper()
	ctx := context.Background()
	rg := newStatusRig(t, cat)
	f := &deletedFixture{rg: rg}
	join := func(tenantID, email, role string) string {
		t.Helper()
		id, err := rg.cp.st.UpsertIdentity(ctx, email, "", "")
		if err != nil {
			t.Fatal(err)
		}
		m, err := rg.cp.st.EnsureMembership(ctx, id.ID, tenantID, role)
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	tenant := func(slug string) string {
		t.Helper()
		tn, err := rg.cp.st.CreateTenant(ctx, slug, slug)
		if err != nil {
			t.Fatal(err)
		}
		return tn.ID
	}
	def := func(tenantID, id, label string) {
		t.Helper()
		if err := rg.cp.st.CreateMCPServer(ctx, store.MCPServerRow{ID: id, TenantID: tenantID, Name: id, Label: label,
			Transport: "http", URL: notionURL, Enabled: true, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
			Catalog: store.MCPServerCatalog{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0",
				URL: notionURL, NoOAuth: true}}); err != nil {
			t.Fatal(err)
		}
	}
	f.member = join(rg.cp.tenant.ID, "member@example.com", "member")
	beta, gamma := tenant("beta"), tenant("gamma")
	f.beta = join(beta, "beta-admin@example.com", "tenant_admin")
	f.gamma = join(gamma, "gamma-admin@example.com", "tenant_admin")
	def(rg.cp.tenant.ID, "acme-notion", "Notion")
	def(beta, "beta-notion", "")
	return f
}

func (f *deletedFixture) notices(t *testing.T, membershipID string) []store.Notification {
	t.Helper()
	ns, err := f.rg.cp.st.ListNotifications(context.Background(), membershipID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Notification
	for _, n := range ns {
		if n.Kind == noticeKindDeleted {
			out = append(out, n)
		}
	}
	return out
}

// The first check that finds a version deleted tells each tenant administrator of a tenant holding
// a definition of it, once; a member, and an administrator of a tenant without one, are not told,
// and the day's next checks of the same deletion tell no one again.
func TestDeletedVersionNoticeGoesToTheTenantsAdminsOnce(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	sv.Server.StatusMessage = "removed for impersonation"
	f := newDeletedFixture(t, fresh(sv))
	f.rg.check()
	acme := f.notices(t, "m-admin1")
	if len(acme) != 1 || len(f.notices(t, f.beta)) != 1 {
		t.Fatalf("acme %d, beta %d", len(acme), len(f.notices(t, f.beta)))
	}
	if n := len(f.notices(t, f.member)) + len(f.notices(t, f.gamma)); n != 0 {
		t.Fatalf("a member or another tenant's admin was told: %d", n)
	}
	var p struct {
		TenantSlug, Name, Version, Status, StatusMessage string
		Servers                                          []deletedServer
		ServerCount                                      int
	}
	if err := json.Unmarshal([]byte(acme[0].Payload), &p); err != nil {
		t.Fatal(err)
	}
	if p.TenantSlug != "acme" || p.Name != notionName || p.Version != "1.0.0" || p.Status != "deleted" ||
		p.StatusMessage != "removed for impersonation" || p.ServerCount != 1 || len(p.Servers) != 1 ||
		p.Servers[0] != (deletedServer{ID: "acme-notion", Name: "acme-notion", Label: "Notion"}) {
		t.Fatalf("payload %+v", p)
	}
	for i := 0; i < 3; i++ {
		f.rg.clock = f.rg.clock.Add(statusCheckEvery)
		f.rg.check()
	}
	if len(f.notices(t, "m-admin1")) != 1 || len(f.notices(t, f.beta)) != 1 {
		t.Fatal("the same deletion was told again")
	}
	// Once the notices are swept away by their retention, the event ids no longer stand in the
	// way: it is the recorded status that keeps the next checks from telling again.
	if err := f.rg.cp.st.SweepNotifications(context.Background(), "9999-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	f.rg.clock = f.rg.clock.Add(statusCheckEvery)
	f.rg.check()
	if n := len(f.notices(t, "m-admin1")) + len(f.notices(t, f.beta)); n != 0 {
		t.Fatalf("told again after the sweep: %d", n)
	}
}

// A version the Registry answers 404 for is gone the same way; a deprecated one is not.
func TestDeletedVersionNoticeOnAMissingVersionOnly(t *testing.T) {
	f := newDeletedFixture(t, fresh())
	f.rg.check()
	if n := f.notices(t, "m-admin1"); len(n) != 1 || !strings.Contains(n[0].Payload, `"status":"missing"`) {
		t.Fatalf("missing: %+v", n)
	}
	f = newDeletedFixture(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusDeprecated, official(), notionURL)))
	f.rg.check()
	if n := f.notices(t, "m-admin1"); len(n) != 0 {
		t.Fatalf("deprecated: %+v", n)
	}
}

// A version deleted after checks that found it active is told at the check that first finds it.
func TestDeletedVersionNoticeAtTheChange(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusActive, official(), notionURL)
	cat := fresh(sv)
	f := newDeletedFixture(t, cat)
	f.rg.check()
	if len(f.notices(t, "m-admin1")) != 0 {
		t.Fatal("told while active")
	}
	sv.Server.Status = mcpcatalog.StatusDeleted
	*cat = *fresh(sv)
	f.rg.clock = f.rg.clock.Add(statusCheckEvery)
	f.rg.check()
	if len(f.notices(t, "m-admin1")) != 1 {
		t.Fatal("not told at the change")
	}
}

// failingNotices refuses the first notice inserts, as a database that went away would.
type failingNotices struct {
	statusStore
	fail int
}

func (s *failingNotices) InsertNotification(ctx context.Context, n store.Notification) error {
	if s.fail > 0 {
		s.fail--
		return errors.New("notification store unavailable")
	}
	return s.statusStore.InsertNotification(ctx, n)
}

// A notice that could not be inserted leaves the version's status as it was and the row due at the
// retry, so the retry finds the deletion again and tells whoever was not told, no one twice.
func TestDeletedVersionNoticeIsRetried(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	f := newDeletedFixture(t, fresh(sv))
	failing := &failingNotices{statusStore: f.rg.cp.st, fail: 1}
	f.rg.chk.st = failing
	f.rg.check()
	told := len(f.notices(t, "m-admin1")) + len(f.notices(t, f.beta))
	r, ok := f.rg.row(notionName, "1.0.0")
	if !ok || told != 1 || r.Status != "" || r.Failures != 1 || r.NextAt != f.rg.clock.Add(statusRetry[0]).UnixMilli() {
		t.Fatalf("after a failed notice: told %d, row %+v", told, r)
	}
	f.rg.clock = f.rg.clock.Add(statusRetry[0])
	f.rg.check()
	if len(f.notices(t, "m-admin1")) != 1 || len(f.notices(t, f.beta)) != 1 {
		t.Fatalf("after the retry: acme %d, beta %d", len(f.notices(t, "m-admin1")), len(f.notices(t, f.beta)))
	}
	if r, _ := f.rg.row(notionName, "1.0.0"); r.Status != "deleted" || r.Failures != 0 {
		t.Fatalf("the retry's row: %+v", r)
	}
}

// A deleted version only members' definitions use tells no one: the notice is about tenant
// definitions.
func TestDeletedVersionNoticeIgnoresMembersDefinitions(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	rg := newStatusRig(t, fresh(sv))
	rg.add()
	rg.check()
	ns, err := rg.cp.st.ListNotifications(context.Background(), "m-admin1", "", 100)
	if err != nil || len(ns) != 0 {
		t.Fatalf("%v %+v", err, ns)
	}
	if r, ok := rg.row(notionName, "1.0.0"); !ok || r.Status != "deleted" {
		t.Fatalf("row %+v", r)
	}
}
