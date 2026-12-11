package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// deletedFixture is the checker over acme (admin m-admin1, plus a member), beta (an admin, a
// removed admin, a definition of the same version) and gamma (an admin, definitions of the same
// name at another version and of the same version in another registry).
type deletedFixture struct {
	rg                           *statusRig
	member, beta, gamma, removed string
	betaID, gammaID              string
	def                          func(tenantID, id, label string)
}

func newDeletedFixture(t *testing.T, cat *fakeCatalog) *deletedFixture {
	t.Helper()
	ctx := context.Background()
	rg := newStatusRig(t, cat)
	f := &deletedFixture{rg: rg}
	join := func(tenantID, email, role string) string {
		t.Helper()
		id, err := rg.cp.st.UpsertIdentity(ctx, email, strings.SplitN(email, "@", 2)[0], "")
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
	f.betaID, f.gammaID = beta, gamma
	f.beta = join(beta, "beta-admin@example.com", "tenant_admin")
	f.gamma = join(gamma, "gamma-admin@example.com", "tenant_admin")
	f.removed = join(beta, "beta-removed@example.com", "tenant_admin")
	if err := rg.cp.st.SetMembershipStatus(ctx, f.removed, "removed"); err != nil {
		t.Fatal(err)
	}
	def(rg.cp.tenant.ID, "acme-notion", "Notion")
	def(beta, "beta-notion", "")
	// Near misses in gamma: the same name at another version, and the same version in another
	// registry.
	f.def = def
	if err := rg.cp.st.CreateMCPServer(ctx, store.MCPServerRow{ID: "gamma-v2", TenantID: gamma, Name: "gamma-v2",
		Transport: "http", URL: notionURL, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		Catalog: store.MCPServerCatalog{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "2.0.0",
			URL: notionURL, NoOAuth: true}}); err != nil {
		t.Fatal(err)
	}
	if err := rg.cp.st.CreateMCPServer(ctx, store.MCPServerRow{ID: "gamma-other", TenantID: gamma, Name: "gamma-other",
		Transport: "http", URL: notionURL, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		Catalog: store.MCPServerCatalog{Registry: "https://other-registry.example", Name: notionName, Version: "1.0.0",
			URL: notionURL, NoOAuth: true}}); err != nil {
		t.Fatal(err)
	}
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
		// gamma's definition of 2.0.0, which these catalogs do not hold, is told about on its own.
		if n.Kind == noticeKindDeleted && n.TargetID == notionName+"@1.0.0" {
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
	if n := len(f.notices(t, f.member)) + len(f.notices(t, f.gamma)) + len(f.notices(t, f.removed)); n != 0 {
		t.Fatalf("a member, a removed admin or an admin of a near-miss tenant was told: %d", n)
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

// failingTells refuses the first tells, as a database that went away would; block makes a tell
// wait for its context instead.
type failingTells struct {
	statusStore
	fail  int
	block bool
	// before runs between the recipients' lookup and the tell.
	before func()
	// recordFail refuses that many records of 1.0.0 offered again.
	recordFail int
	// tells counts the tells of 1.0.0 attempted, marks the attempts dated.
	tells, marks int
	// slowTenant and slowTenants make those tenants' tells wait for their context.
	slowTenant  string
	slowTenants map[string]bool
	// onBlock runs when a blocking tell is entered, onSlow when a slow tenant's is.
	onBlock, onSlow func()
}

func (s *failingTells) MarkMCPCatalogGoneAttempt(ctx context.Context, key store.MCPCatalogStatusKey, tenantID string, at int64) error {
	if key.Version == "1.0.0" {
		s.marks++
	}
	return s.statusStore.MarkMCPCatalogGoneAttempt(ctx, key, tenantID, at)
}

func (s *failingTells) RecordMCPCatalogCheck(ctx context.Context, key store.MCPCatalogStatusKey, c store.MCPCatalogCheck) error {
	// Rows are checked concurrently: only 1.0.0's check touches the counters.
	if key.Version == "1.0.0" && c.ResetGone && s.recordFail > 0 {
		s.recordFail--
		return errors.New("store unavailable")
	}
	return s.statusStore.RecordMCPCatalogCheck(ctx, key, c)
}

func (s *failingTells) MCPCatalogVersionUses(ctx context.Context, key store.MCPCatalogStatusKey, tenantIDs []string, perTenant int) ([]store.MCPCatalogVersionUse, error) {
	uses, err := s.statusStore.MCPCatalogVersionUses(ctx, key, tenantIDs, perTenant)
	if s.before != nil && key.Version == "1.0.0" {
		s.before()
	}
	return uses, err
}

func (s *failingTells) TellMCPCatalogVersionGone(ctx context.Context, key store.MCPCatalogStatusKey, tenantID string, at int64,
	note func(string) store.Notification) (int, error) {
	if key.Version != "1.0.0" {
		return s.statusStore.TellMCPCatalogVersionGone(ctx, key, tenantID, at, note)
	}
	s.tells++
	if tenantID == s.slowTenant {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	// A tenant whose telling times out at once; onSlow may end the check's notices.
	if s.slowTenants[tenantID] {
		if s.onSlow != nil {
			s.onSlow()
		}
		return 0, context.DeadlineExceeded
	}
	if s.block {
		if s.onBlock != nil {
			s.onBlock()
		}
		<-ctx.Done()
		return 0, ctx.Err()
	}
	if s.fail > 0 {
		s.fail--
		return 0, errors.New("notification store unavailable")
	}
	return s.statusStore.TellMCPCatalogVersionGone(ctx, key, tenantID, at, note)
}

// A tell that failed fails the check: the row is due at the retry. The recipients already told
// stay told, past the notices' retention: the retry tells only the others.
func TestDeletedVersionNoticeIsRetried(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	f := newDeletedFixture(t, fresh(sv))
	failing := &failingTells{statusStore: f.rg.cp.st, fail: 1}
	f.rg.chk.st = failing
	f.rg.check()
	told := len(f.notices(t, "m-admin1")) + len(f.notices(t, f.beta))
	r, ok := f.rg.row(notionName, "1.0.0")
	if !ok || told != 1 || r.Status != "" || r.Failures != 1 || r.NextAt != f.rg.clock.Add(statusRetry[0]).UnixMilli() {
		t.Fatalf("after a failed tell: told %d, row %+v", told, r)
	}
	if err := f.rg.cp.st.SweepNotifications(context.Background(), "9999-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	f.rg.clock = f.rg.clock.Add(statusRetry[0])
	f.rg.check()
	if total := len(f.notices(t, "m-admin1")) + len(f.notices(t, f.beta)); total != 1 {
		t.Fatalf("after the sweep and the retry: %d notices, want only the one not told before", total)
	}
	if r, _ := f.rg.row(notionName, "1.0.0"); r.Status != "deleted" || r.Failures != 0 {
		t.Fatalf("the retry's row: %+v", r)
	}
}

// A tell that runs out of its own time still lets the check be recorded, failed and due at the
// retry: the record does not share the notices' deadline.
func TestDeletedVersionNoticeDeadlineKeepsTheBackoff(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	f := newDeletedFixture(t, fresh(sv))
	cut := cutNotices(t)
	// The notices' deadline ends once the tell is entered, not on a timer that may run out before.
	blocking := &failingTells{statusStore: f.rg.cp.st, block: true, onBlock: cut}
	f.rg.chk.st = blocking
	f.rg.check()
	if blocking.tells != 1 || blocking.marks != 1 {
		t.Fatalf("%d tells, %d attempts, want none after the deadline", blocking.tells, blocking.marks)
	}
	if r, ok := f.rg.row(notionName, "1.0.0"); !ok || r.Failures != 1 || r.NextAt != f.rg.clock.Add(statusRetry[0]).UnixMilli() {
		t.Fatalf("after the notices' deadline: %+v", r)
	}
}

// Who is told is decided where it is recorded: an administrator demoted, a tenant disabled or a
// pin removed after the recipients were looked up is not told.
func TestDeletedVersionNoticeIsFencedAtTheWrite(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	f := newDeletedFixture(t, fresh(sv))
	ctx := context.Background()
	f.rg.chk.st = &failingTells{statusStore: f.rg.cp.st, before: func() {
		if err := f.rg.cp.st.SetMembershipRole(ctx, "m-admin1", "member"); err != nil {
			t.Error(err)
		}
		if err := f.rg.cp.st.DeleteMCPServer(ctx, f.betaID, "beta-notion"); err != nil {
			t.Error(err)
		}
	}}
	f.rg.check()
	if n := len(f.notices(t, "m-admin1")) + len(f.notices(t, f.beta)); n != 0 {
		t.Fatalf("told after the demotion or the pin's removal: %d", n)
	}
	f.rg.chk.st = &failingTells{statusStore: f.rg.cp.st, before: func() {
		if _, err := f.rg.cp.st.DB().Exec(`UPDATE tenant SET status='disabled' WHERE slug='acme'`); err != nil {
			t.Error(err)
		}
	}}
	if err := f.rg.cp.st.SetMembershipRole(ctx, "m-admin1", "tenant_admin"); err != nil {
		t.Fatal(err)
	}
	f.rg.clock = f.rg.clock.Add(statusCheckEvery)
	f.rg.check()
	if n := len(f.notices(t, "m-admin1")); n != 0 {
		t.Fatalf("told while the tenant was disabled: %d", n)
	}
}

// A tenant that pins the version after a check found it gone is told at the next check; those
// told before are not told again.
func TestDeletedVersionNoticeReachesALaterPin(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	f := newDeletedFixture(t, fresh(sv))
	f.rg.check()
	f.def(f.gammaID, "gamma-notion", "")
	f.rg.clock = f.rg.clock.Add(statusCheckEvery)
	f.rg.check()
	if a, b, g := len(f.notices(t, "m-admin1")), len(f.notices(t, f.beta)), len(f.notices(t, f.gamma)); a != 1 || b != 1 || g != 1 {
		t.Fatalf("acme %d, beta %d, gamma %d", a, b, g)
	}
}

// A version the Registry offers again ends its deletion: deleted once more, it is told again.
func TestDeletedVersionNoticeAfterTheVersionCameBack(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	cat := fresh(sv)
	f := newDeletedFixture(t, cat)
	f.rg.check()
	for _, st := range []mcpcatalog.RegistryStatus{mcpcatalog.StatusActive, mcpcatalog.StatusDeleted} {
		sv.Server.Status = st
		*cat = *fresh(sv)
		f.rg.clock = f.rg.clock.Add(statusCheckEvery)
		f.rg.check()
	}
	if n := len(f.notices(t, "m-admin1")); n != 2 {
		t.Fatalf("told %d times, want once per deletion", n)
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

// A recovery is recorded together with the reset of its deliveries. Its record failing leaves the
// deletion current, and a gone read that follows tells no one again. Once recorded, a deletion
// that follows is told.
func TestDeletedVersionNoticeRecoveryIsRecordedWithItsReset(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	cat := fresh(sv)
	f := newDeletedFixture(t, cat)
	f.rg.check()
	set := func(st mcpcatalog.RegistryStatus, after time.Duration) {
		sv.Server.Status = st
		*cat = *fresh(sv)
		f.rg.clock = f.rg.clock.Add(after)
		f.rg.check()
	}
	f.rg.chk.st = &failingTells{statusStore: f.rg.cp.st, recordFail: 1}
	set(mcpcatalog.StatusActive, statusCheckEvery)
	if r, _ := f.rg.row(notionName, "1.0.0"); r.Status != "deleted" {
		t.Fatalf("after the failed record: %+v", r)
	}
	set(mcpcatalog.StatusDeleted, statusCheckEvery)
	if n := len(f.notices(t, "m-admin1")); n != 1 {
		t.Fatalf("told %d times while the deletion stayed recorded", n)
	}
	set(mcpcatalog.StatusActive, statusCheckEvery)
	if r, _ := f.rg.row(notionName, "1.0.0"); r.Status != "active" {
		t.Fatalf("after the recorded recovery: %+v", r)
	}
	set(mcpcatalog.StatusDeleted, statusCheckEvery)
	if n := len(f.notices(t, "m-admin1")); n != 2 {
		t.Fatalf("told %d times, want the deletion after the recovery told too", n)
	}
}

// A check tells a bounded number of tenants. Tenants left over bring the next check forward
// without failing it, and it starts past the tenants told.
func TestDeletedVersionNoticeIsBoundedAndAdvances(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	f := newDeletedFixture(t, fresh(sv))
	defer func(n int) { noticeTenants = n }(noticeTenants)
	noticeTenants = 1
	f.rg.check()
	if a, b := len(f.notices(t, "m-admin1")), len(f.notices(t, f.beta)); a != 1 || b != 0 {
		t.Fatalf("first check: acme %d, beta %d", a, b)
	}
	if r, _ := f.rg.row(notionName, "1.0.0"); r.Status != "deleted" || r.Failures != 0 || r.NextAt != f.rg.clock.Add(noticeAgain).UnixMilli() {
		t.Fatalf("a check that left tenants untold: %+v", r)
	}
	f.rg.clock = f.rg.clock.Add(noticeAgain)
	f.rg.check()
	if a, b := len(f.notices(t, "m-admin1")), len(f.notices(t, f.beta)); a != 1 || b != 1 {
		t.Fatalf("the retry: acme %d, beta %d", a, b)
	}
	if r, _ := f.rg.row(notionName, "1.0.0"); r.Status != "deleted" || r.Failures != 0 {
		t.Fatalf("the retry's row: %+v", r)
	}
}

// A notice names at most noticeDeletedServers definitions and counts them all.
func TestDeletedVersionNoticeCountsEveryDefinition(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	f := newDeletedFixture(t, fresh(sv))
	for i := 0; i < noticeDeletedServers; i++ {
		f.def(f.betaID, fmt.Sprintf("beta-more-%02d", i), "")
	}
	f.rg.check()
	ns := f.notices(t, f.beta)
	if len(ns) != 1 {
		t.Fatalf("beta told %d times", len(ns))
	}
	var p struct {
		Servers     []deletedServer `json:"servers"`
		ServerCount int             `json:"serverCount"`
	}
	if err := json.Unmarshal([]byte(ns[0].Payload), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Servers) != noticeDeletedServers || p.ServerCount != noticeDeletedServers+1 {
		t.Fatalf("%d servers named, %d counted", len(p.Servers), p.ServerCount)
	}
}

// A tenant whose telling hangs spends its own bound, not the check's: the tenants after it are
// told in the same check.
func TestDeletedVersionNoticeSlowTenantDoesNotStarveTheRest(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	f := newDeletedFixture(t, fresh(sv))
	acme, ok, err := f.rg.cp.st.GetTenantBySlug(context.Background(), "acme")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	f.rg.chk.st = &failingTells{statusStore: f.rg.cp.st, slowTenant: acme.ID}
	defer func(b, tb time.Duration) { noticeBudget, noticeTenantBudget = b, tb }(noticeBudget, noticeTenantBudget)
	noticeBudget, noticeTenantBudget = 2*time.Second, 100*time.Millisecond
	f.rg.check()
	if a, b := len(f.notices(t, "m-admin1")), len(f.notices(t, f.beta)); a != 0 || b != 1 {
		t.Fatalf("acme %d, beta %d: want beta told past the slow acme", a, b)
	}
	if r, _ := f.rg.row(notionName, "1.0.0"); r.Failures != 1 {
		t.Fatalf("the slow tenant should fail the check for its retry: %+v", r)
	}
}

// Tenants whose tellings keep timing out go behind the others: a tenant after several of them is
// told within a few checks.
func TestDeletedVersionNoticeSlowTenantsDoNotStarveALaterOne(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	f := newDeletedFixture(t, fresh(sv))
	ctx := context.Background()
	slow := map[string]bool{}
	acme, _, err := f.rg.cp.st.GetTenantBySlug(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	slow[acme.ID] = true
	// Slugs that sort before beta's, each with an admin and a pin.
	for i, slug := range []string{"alpha", "amber", "apex"} {
		tn, err := f.rg.cp.st.CreateTenant(ctx, slug, slug)
		if err != nil {
			t.Fatal(err)
		}
		id, err := f.rg.cp.st.UpsertIdentity(ctx, slug+"@example.com", slug, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.rg.cp.st.EnsureMembership(ctx, id.ID, tn.ID, "tenant_admin"); err != nil {
			t.Fatal(err)
		}
		f.def(tn.ID, fmt.Sprintf("slow-%d", i), "")
		slow[tn.ID] = true
	}
	cut := cutNotices(t)
	// Each check reaches exactly two of the four slow tenants: the second one's timeout ends the
	// check's notices.
	slowInCheck := 0
	f.rg.chk.st = &failingTells{statusStore: f.rg.cp.st, slowTenants: slow, onSlow: func() {
		if slowInCheck++; slowInCheck == 2 {
			cut()
		}
	}}
	for i := 0; i < 4 && len(f.notices(t, f.beta)) == 0; i++ {
		slowInCheck = 0
		f.rg.check()
		r, _ := f.rg.row(notionName, "1.0.0")
		f.rg.clock = time.UnixMilli(r.NextAt)
	}
	if n := len(f.notices(t, f.beta)); n != 1 {
		t.Fatalf("beta told %d times after four checks behind slow tenants", n)
	}
}

// cutNotices makes 1.0.0's notices end when the returned function is called, rather than at a
// deadline, for the rest of the test.
func cutNotices(t *testing.T) func() {
	t.Helper()
	var mu sync.Mutex
	var cancel context.CancelFunc
	old := noticeContext
	t.Cleanup(func() { noticeContext = old })
	noticeContext = func(ctx context.Context, key store.MCPCatalogStatusKey) (context.Context, context.CancelFunc) {
		if key.Version != "1.0.0" {
			return old(ctx, key)
		}
		cctx, c := context.WithCancel(context.WithoutCancel(ctx))
		mu.Lock()
		cancel = c
		mu.Unlock()
		return cctx, c
	}
	return func() {
		mu.Lock()
		defer mu.Unlock()
		cancel()
	}
}
