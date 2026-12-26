package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/usagehist"
)

func TestUsageHistorySQLite(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkUsageHistory(t, st)
}

func TestUsageHistoryPostgres(t *testing.T) {
	url, ok := pgtest.Schema(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
	}
	st, err := OpenPostgres(url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkUsageHistory(t, st)
}

func TestUsageLaunchWritersSerializePostgres(t *testing.T) {
	url, ok := pgtest.Schema(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
	}
	st, err := OpenPostgres(url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}

	for _, writers := range [][2]string{{"begin", "reopen"}, {"begin", "adopt"}, {"adopt", "adopt"}, {"reopen", "reopen"}} {
		t.Run(writers[0]+"-"+writers[1], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			membershipID := t.Name()
			old := Launch{ID: membershipID + "/old", WorkspaceID: "w", MembershipID: membershipID,
				TenantID: "t", StartedAt: 100, LastSeenAt: 200, Override: "boost"}
			if err := st.BeginLaunch(ctx, old); err != nil {
				t.Fatal(err)
			}
			if closed, err := st.InferLaunchStop(ctx, membershipID, time.Unix(201, 0)); err != nil || !closed {
				t.Fatalf("infer old launch stop: closed=%v, err=%v", closed, err)
			}

			gate, err := st.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback()
			if _, err := gate.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`,
				"af:usage-launch:"+membershipID); err != nil {
				t.Fatal(err)
			}
			var gatePID int
			if err := gate.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&gatePID); err != nil {
				t.Fatal(err)
			}

			ids := [2]string{membershipID + "/a", membershipID + "/b"}
			type result struct {
				opened bool
				err    error
			}
			results := make(chan result, len(writers))
			for i, writer := range writers {
				go func() {
					l := Launch{ID: ids[i], WorkspaceID: "w", MembershipID: membershipID,
						TenantID: "t", StartedAt: 300, Override: "boost"}
					switch writer {
					case "begin":
						err := st.BeginLaunch(ctx, l)
						results <- result{err == nil, err}
					case "reopen":
						_, reopened, err := st.ReopenLaunch(ctx, membershipID, 300, 150)
						results <- result{reopened, err}
					case "adopt":
						l.Override = "adopted"
						adopted, err := st.AdoptLaunch(ctx, l)
						results <- result{adopted, err}
					}
				}()
			}
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				var waiting int
				if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_stat_activity
					WHERE ? = ANY(pg_blocking_pids(pid))`, gatePID).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting == len(writers) {
					break
				}
				select {
				case got := <-results:
					t.Fatalf("a launch writer bypassed the membership lock: %+v", got)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-tick.C:
				}
			}
			if err := gate.Commit(); err != nil {
				t.Fatal(err)
			}
			successes := 0
			for range writers {
				got := <-results
				if got.err != nil {
					t.Fatal(got.err)
				}
				if got.opened {
					successes++
				}
			}
			var open int
			if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_launch
				WHERE membership_id=? AND stopped_at IS NULL`, membershipID).Scan(&open); err != nil || open != 1 {
				t.Fatalf("open launches = %d, want 1, err=%v", open, err)
			}
			l, ok, err := st.OpenLaunch(ctx, membershipID)
			if err != nil || !ok {
				t.Fatalf("open launch: %+v, ok=%v, err=%v", l, ok, err)
			}
			if writers[0] == "begin" && l.ID != ids[0] {
				t.Fatalf("sampler displaced the recorded launch: %+v", l)
			}
			if writers[0] == "reopen" && (successes != 1 || l.ID != old.ID) {
				t.Fatalf("%d successful reopenings, open launch = %+v, want one reopening of %s", successes, l, old.ID)
			}
			if writers[0] == "adopt" {
				var adopted int
				if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_launch
					WHERE membership_id=? AND override='adopted'`, membershipID).Scan(&adopted); err != nil || adopted != 1 {
					t.Fatalf("adopted launches = %d, want 1, err=%v", adopted, err)
				}
			}
		})
	}
}

func fp(v float64) *float64 { return &v }
func up(v uint64) *uint64   { return &v }

func checkUsageHistory(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tn, _ := st.EnsureDefaultTenant(ctx)
	ident, _ := st.UpsertIdentity(ctx, "a@x.com", "a-x-com", "")
	mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
	if err != nil {
		t.Fatal(err)
	}
	ident2, _ := st.UpsertIdentity(ctx, "b@x.com", "b-x-com", "")
	other, _ := st.EnsureMembership(ctx, ident2.ID, tn.ID, "member")

	day1 := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC).Unix()
	at := func(h, m int) int64 { return day1 + int64(h*3600+m*60) }
	days := func(member string) map[string]UsageDayLabelled {
		rows, err := st.ListUsageDays(ctx, "", member, "2026-11-01", "2026-11-30")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]UsageDayLabelled{}
		for _, r := range rows {
			out[r.Day+"/"+r.InstanceType+"/"+r.Override] = r
		}
		return out
	}

	// --- launch A on a rung that declares 2 vCPU and a 40% baseline, 23:00 -> 01:00 next day.
	a := Launch{ID: "LA", WorkspaceID: "w", MembershipID: mem.ID, TenantID: tn.ID, StartedAt: at(23, 0) - 24*3600,
		InstanceType: "t3.large", VCPU: 2, BaselinePct: 40}
	if err := st.BeginLaunch(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchLaunch(ctx, "LA", at(1, 0)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ { // folding again and again counts the seconds once
		if err := st.FoldRunning(ctx, mem.ID); err != nil {
			t.Fatal(err)
		}
	}
	d := days(mem.ID)
	if got := d["2026-11-09/t3.large/"].RunningSecs; got != 3600 {
		t.Fatalf("day before = %d s", got)
	}
	if got := d["2026-11-10/t3.large/"].RunningSecs; got != 3600 {
		t.Fatalf("day of = %d s (a launch over midnight splits at UTC midnight)", got)
	}
	if err := st.TouchLaunch(ctx, "LA", at(1, 30)); err != nil {
		t.Fatal(err)
	}
	_ = st.FoldRunning(ctx, mem.ID)
	if got := days(mem.ID)["2026-11-10/t3.large/"].RunningSecs; got != 5400 {
		t.Fatalf("after the next tick = %d s, want only the 1800 s delta added", got)
	}

	// Two folds that both read the launch before either wrote (a tick and a Stop, or two replicas)
	// hold the same stale view. Only the first may add seconds.
	if err := st.TouchLaunch(ctx, "LA", at(1, 45)); err != nil {
		t.Fatal(err)
	}
	fresh, _, _ := st.GetLaunch(ctx, "LA")
	for i := 0; i < 2; i++ {
		if err := st.foldLaunchRunning(ctx, fresh); err != nil {
			t.Fatal(err)
		}
	}
	if got := days(mem.ID)["2026-11-10/t3.large/"].RunningSecs; got != 6300 {
		t.Fatalf("two folds from the same starting point counted %d s, want 5400 + 900", got)
	}

	// --- windows: only the figures that were measured count, absent is not zero.
	ws := []UsageWindow{
		{T: at(0, 10), LID: "LA", CPUPct: fp(100), WorkingSet: up(4 << 30), Some10Max: fp(12), Full60: fp(1.5), RefaultRate: fp(3)},
		{T: at(0, 11), LID: "LA", CPUPct: fp(60), WorkingSet: up(5 << 30), Some10Max: fp(0.5), Full60: fp(0.1)},
		{T: at(0, 12), LID: "LA", WorkingSet: up(6 << 30)}, // CPU, PSI and refault unmeasured
		{T: at(0, 13), LID: "NOPE", CPUPct: fp(1)},         // unknown launch: dropped
	}
	if err := st.FoldWindows(ctx, mem.ID, 0, at(0, 13), ws); err != nil {
		t.Fatal(err)
	}
	r := days(mem.ID)["2026-11-10/t3.large/"]
	if r.CPUMeasuredMin != 2 || r.WSMeasuredMin != 3 || r.PSIMeasuredMin != 2 || r.RefaultMeasuredMin != 1 {
		t.Fatalf("measured minutes = cpu %d ws %d psi %d refault %d", r.CPUMeasuredMin, r.WSMeasuredMin, r.PSIMeasuredMin, r.RefaultMeasuredMin)
	}
	if r.PSIWarnMin != 1 || r.PSIFullMax == nil || *r.PSIFullMax != 1.5 || r.WSMax == nil || *r.WSMax != 6<<30 || r.CPUMax == nil || *r.CPUMax != 100 {
		t.Fatalf("row = %+v", r)
	}
	// 100% of a core on 2 vCPU is 50% of the box, above the 40% baseline. 60% is 30%, below.
	if r.BurstMin == nil || *r.BurstMin != 1 {
		t.Fatalf("burst minutes = %v", r.BurstMin)
	}
	if p, _ := r.CPUHist.Quantile(usagehist.CPU, 0.95); p < 60 || p > 125 {
		t.Fatalf("cpu p95 = %v", p)
	}
	// The same pull again (a second replica, a retried tick) must not count a minute twice.
	if err := st.FoldWindows(ctx, mem.ID, 0, at(0, 13), ws); !errors.Is(err, ErrUsageCursorMoved) {
		t.Fatalf("second fold from the same cursor = %v", err)
	}
	if err := st.FoldWindows(ctx, mem.ID, at(0, 12), at(0, 14), ws); !errors.Is(err, ErrUsageCursorMoved) {
		t.Fatalf("fold from a cursor that is not the stored one = %v", err)
	}
	if got := days(mem.ID)["2026-11-10/t3.large/"]; got.CPUMeasuredMin != 2 || got.WSMeasuredMin != 3 {
		t.Fatalf("a refused fold changed the row: %+v", got)
	}
	if c, _ := st.UsagePullCursor(ctx, mem.ID); c != at(0, 13) {
		t.Fatalf("cursor = %d", c)
	}

	// --- a resize: launch B on another box, and A's late minutes still go to A.
	if _, ok, err := st.EndOpenLaunch(ctx, mem.ID, at(2, 0)); err != nil || !ok {
		t.Fatalf("end A: %v %v", ok, err)
	}
	_ = st.FoldRunning(ctx, mem.ID)
	if got := days(mem.ID)["2026-11-10/t3.large/"].RunningSecs; got != 7200 {
		t.Fatalf("A through its stop = %d s", got)
	}
	b := Launch{ID: "LB", WorkspaceID: "w", MembershipID: mem.ID, TenantID: tn.ID, StartedAt: at(3, 0), InstanceType: "m7i.xlarge", Override: "boost"}
	if err := st.BeginLaunch(ctx, b); err != nil {
		t.Fatal(err)
	}
	adoption := Launch{ID: "adopt-B", WorkspaceID: b.WorkspaceID, MembershipID: b.MembershipID,
		TenantID: b.TenantID, StartedAt: at(3, 5), Override: "adopted"}
	if created, err := st.AdoptLaunch(ctx, adoption); err != nil || created {
		t.Fatalf("adopt with B open: created=%v, err=%v", created, err)
	}
	if open, ok, err := st.OpenLaunch(ctx, mem.ID); err != nil || !ok || open.ID != b.ID {
		t.Fatalf("adoption displaced B: %+v, open=%v, err=%v", open, ok, err)
	}
	_ = st.TouchLaunch(ctx, "LB", at(3, 10))
	_ = st.FoldRunning(ctx, mem.ID)
	late := []UsageWindow{
		{T: at(1, 50), LID: "LA", CPUPct: fp(10)}, // pulled after B started
		{T: at(3, 5), LID: "LB", CPUPct: fp(80), WorkingSet: up(2 << 30)},
		{T: at(3, 6), LID: "LB", CPUPct: fp(80), Full60: fp(1)}, // PSI half-read: not measured
		{T: at(3, 7), LID: other.ID + "x", CPUPct: fp(5)},
	}
	if err := st.FoldWindows(ctx, mem.ID, at(0, 13), at(3, 7), late); err != nil {
		t.Fatal(err)
	}
	d = days(mem.ID)
	if got := d["2026-11-10/t3.large/"]; got.CPUMeasuredMin != 3 || got.RunningSecs != 7200 {
		t.Fatalf("old box = %+v", got)
	}
	nb := d["2026-11-10/m7i.xlarge/boost"]
	if nb.RunningSecs != 600 || nb.CPUMeasuredMin != 2 || nb.PSIMeasuredMin != 0 {
		t.Fatalf("new box = %+v", nb)
	}
	// The new rung declared no vCPU or baseline: the burst column is NULL, not 0, and
	// normalisation has nothing to divide by.
	if nb.BurstMin != nil || nb.VCPU != 0 {
		t.Fatalf("undeclared rung: burst %v vcpu %d", nb.BurstMin, nb.VCPU)
	}
	if nb.PSIFullMax != nil {
		t.Fatalf("unmeasured pressure max = %v", *nb.PSIFullMax)
	}
	// A launch of another member cannot be folded into this one's rows.
	lo := Launch{ID: "LO", WorkspaceID: "w2", MembershipID: other.ID, TenantID: tn.ID, StartedAt: at(3, 0), InstanceType: "m7i.large"}
	_ = st.BeginLaunch(ctx, lo)
	if err := st.FoldWindows(ctx, mem.ID, at(3, 7), at(3, 9), []UsageWindow{{T: at(3, 8), LID: "LO", CPUPct: fp(9)}}); err != nil {
		t.Fatal(err)
	}
	if got := days(other.ID); len(got) != 0 {
		t.Fatalf("a window carrying someone else's launch id landed on %+v", got)
	}

	// Scoping: a tenant read sees both members, a member read only their own.
	all, _ := st.ListUsageDays(ctx, tn.ID, "", "2026-11-01", "2026-11-30")
	one, _ := st.ListUsageDays(ctx, "", other.ID, "2026-11-01", "2026-11-30")
	if len(all) < 3 || len(one) != 0 {
		t.Fatalf("all=%d one=%d", len(all), len(one))
	}

	// A new launch closes a stale open one where it was last seen.
	if l, ok, _ := st.OpenLaunch(ctx, mem.ID); !ok || l.ID != "LB" {
		t.Fatalf("open = %+v %v", l, ok)
	}
	c := Launch{ID: "LC", WorkspaceID: "w", MembershipID: mem.ID, TenantID: tn.ID, StartedAt: at(9, 0), InstanceType: "m7i.xlarge"}
	if err := st.BeginLaunch(ctx, c); err != nil {
		t.Fatal(err)
	}
	if l, _, _ := st.GetLaunch(ctx, "LB"); l.StoppedAt != at(3, 10) {
		t.Fatalf("stale launch closed at %d, want its last-seen %d", l.StoppedAt, at(3, 10))
	}
	_ = st.FoldRunning(ctx, mem.ID)
	if got := days(mem.ID)["2026-11-10/m7i.xlarge/boost"].RunningSecs; got != 600 {
		t.Fatalf("the gap between a vanished launch and the next start was counted: %d s", got)
	}
	t.Run("inferred stop", func(t *testing.T) {
		seen := at(9, 20)
		if err := st.TouchLaunch(ctx, c.ID, seen); err != nil {
			t.Fatal(err)
		}
		infer := func(observedAt time.Time, wantClosed bool) {
			t.Helper()
			closed, err := st.InferLaunchStop(ctx, c.MembershipID, observedAt)
			if err != nil || closed != wantClosed {
				t.Fatalf("infer stop at %v: closed=%v, want %v, err=%v", observedAt, closed, wantClosed, err)
			}
		}
		infer(time.Unix(seen-1, 0), false)
		infer(time.Unix(seen, 999999999), false)
		probe := time.Unix(at(9, 30), 250)
		until := probe.Add(time.Minute)
		if ok, err := st.AcquireSessionShareOwnerLease(ctx, c.MembershipID, "start",
			ownerLeaseTS(probe.Add(-time.Second)), ownerLeaseTS(until)); err != nil || !ok {
			t.Fatalf("acquire lease: ok=%v, err=%v", ok, err)
		}
		if active, err := st.SessionShareOwnerLeaseActive(ctx, c.MembershipID, probe); err != nil || !active {
			t.Fatalf("lease at probe: active=%v, err=%v", active, err)
		}
		infer(probe, false)
		if active, err := st.SessionShareOwnerLeaseActive(ctx, c.MembershipID, until); err != nil || active {
			t.Fatalf("lease at expiry: active=%v, err=%v", active, err)
		}
		infer(until, true)
		if l, ok, err := st.GetLaunch(ctx, c.ID); err != nil || !ok || l.StoppedAt != seen {
			t.Fatalf("inferred stop: launch=%+v, ok=%v, err=%v, want stop at %d", l, ok, err, seen)
		}
	})

	// Older writers can leave duplicate launches. Ending the membership's launch closes both,
	// each no earlier than it was last seen.
	for _, id := range []string{"LD1", "LD2"} {
		if _, err := st.db.ExecContext(ctx, `INSERT INTO workspace_launch(id, workspace_id, membership_id, tenant_id, started_at, last_seen_at, ran_through, instance_type)
			VALUES(?,?,?,?,?,?,?,?)`, id, "w", other.ID, tn.ID, at(5, 0), at(5, 10), at(5, 0), "m7i.large"); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := st.EndOpenLaunch(ctx, other.ID, at(5, 5)); err != nil || !ok {
		t.Fatalf("end both: %v %v", ok, err)
	}
	if _, open, _ := st.OpenLaunch(ctx, other.ID); open {
		t.Fatal("a duplicate open launch survived the end")
	}
	for _, id := range []string{"LD1", "LD2"} {
		if l, _, _ := st.GetLaunch(ctx, id); l.StoppedAt != at(5, 10) {
			t.Fatalf("%s stopped at %d, want its last-seen %d", id, l.StoppedAt, at(5, 10))
		}
	}

	// Retention.
	if err := st.PruneUsageHistory(ctx, "2026-11-10", at(0, 0)+1); err != nil {
		t.Fatal(err)
	}
	if len(days(mem.ID)) == 0 {
		t.Fatal("rows on the cutoff day were pruned")
	}
	if rows, _ := st.ListUsageDays(ctx, "", mem.ID, "2026-11-01", "2026-11-09"); len(rows) != 0 {
		t.Fatalf("rows before the cutoff survive: %d", len(rows))
	}
}

// tenantReader is the tenant-wide read, or one fixed shape of it.
type tenantReader func(ctx context.Context, tenantID, override string, from, to int64) ([]MemberRunningSecs, error)

var tenantReadShapes = []string{"chosen", "by-member", "by-launch"}

func tenantReaderOf(st *SQL, shape string) tenantReader {
	fixed := func(query string) tenantReader {
		return func(ctx context.Context, tenantID, override string, from, to int64) ([]MemberRunningSecs, error) {
			out, _, err := st.readTenantOverride(ctx, query, tenantID, override, from, to)
			return out, err
		}
	}
	switch shape {
	case "by-member":
		return fixed(tenantOverrideByMemberSQL)
	case "by-launch":
		return fixed(tenantOverrideByLaunchSQL)
	}
	return st.TenantOverrideRunningSecs
}

// Both shapes of the tenant-wide read, and the one the probe picks, give the same answer.
func TestOverrideRunningSecsSQLite(t *testing.T) {
	for _, shape := range tenantReadShapes {
		t.Run(shape, func(t *testing.T) {
			st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			checkOverrideRunningSecs(t, st, tenantReaderOf(st, shape))
		})
	}
}

// The by-member shape of the tenant-wide read starts from the tenant's memberships, so its rows
// follow that tenant's history and not the deployment's boosted launches. SQLite keeps the
// (override, started_at) launch index unless the join order is fixed, which is what this pins. It
// pins the plan of a database with no statistics (what a deployment has, since nothing runs
// ANALYZE), not every statistics state.
func TestTenantOverrideRunningSecsPlanSQLite(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := st.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+tenantOverrideByMemberSQL, "t", "boost", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, "\n")
	for _, want := range []string{
		"USING INDEX idx_membership_tenant (tenant_id=?)",
		"USING INDEX idx_workspace_launch_member_override (membership_id=? AND override=? AND started_at<?)",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("plan lacks %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "idx_workspace_launch_override ") {
		t.Fatalf("plan reads the launches of every tenant:\n%s", joined)
	}
}

// The read takes the by-launch shape while the deployment's boosted launches before the window's
// end are at most 3 times the tenant's memberships, and the by-member shape above that.
func TestTenantOverrideQueryChoice(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenantOf := func(slug string, members int) string {
		t.Helper()
		tn, err := st.CreateTenant(ctx, slug, slug)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < members; i++ {
			ident, err := st.UpsertIdentity(ctx, fmt.Sprintf("%s-%d@x.com", slug, i), fmt.Sprintf("%s-%d", slug, i), "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member"); err != nil {
				t.Fatal(err)
			}
		}
		return tn.ID
	}
	three, one, none := tenantOf("three", 3), tenantOf("one", 1), tenantOf("none", 0)
	begin := func(id, override string, start int64) {
		t.Helper()
		if err := st.BeginLaunch(ctx, Launch{ID: id, WorkspaceID: "w-" + id, MembershipID: "m-" + id, TenantID: "x",
			StartedAt: start, Override: override}); err != nil {
			t.Fatal(err)
		}
	}
	// A launch that started after the window's end, and one without the override, are not candidates.
	begin("late", "boost", 500)
	begin("plain", "", 100)
	for i := 0; i < 3; i++ {
		begin(fmt.Sprintf("B%d", i), "boost", int64(100+i))
	}
	check := func(label, tenant, override string, want string) {
		t.Helper()
		// Through the read itself, so a read that ignored the choice is caught.
		_, got, err := st.tenantOverrideRunningSecs(ctx, tenant, override, 0, 200)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s: wrong shape", label)
		}
	}
	check("3 candidates, 3 members", three, "boost", tenantOverrideByLaunchSQL)
	check("3 candidates, 1 member (limit 3)", one, "boost", tenantOverrideByLaunchSQL)
	check("3 candidates, no member", none, "boost", tenantOverrideByMemberSQL)
	check("no candidate, no member", none, "other", tenantOverrideByLaunchSQL)
	check("no candidate", three, "other", tenantOverrideByLaunchSQL)
	begin("B3", "boost", 103)
	check("4 candidates, 1 member (limit 3)", one, "boost", tenantOverrideByMemberSQL)
	check("4 candidates, 3 members (limit 9)", three, "boost", tenantOverrideByLaunchSQL)
	for i := 4; i < 9; i++ {
		begin(fmt.Sprintf("B%d", i), "boost", int64(100+i))
	}
	check("9 candidates, 3 members (limit 9)", three, "boost", tenantOverrideByLaunchSQL)
	begin("B9", "boost", 109)
	check("10 candidates, 3 members (limit 9)", three, "boost", tenantOverrideByMemberSQL)

	// The probe stops at the limit it is given, so it never reads the whole history.
	for _, c := range []struct{ limit, want int }{{2, 2}, {10, 10}, {11, 10}, {100, 10}} {
		if got, err := st.boostedLaunchesBefore(ctx, "boost", 200, c.limit); err != nil || got != c.want {
			t.Fatalf("probe at limit %d = %d (%v), want %d", c.limit, got, err, c.want)
		}
	}
}

// A tenant of 64 members or more is decided in steps: C <= 3 * 64 settles it at once, anything
// above is counted again against the exact M.
func TestTenantOverrideQueryChoiceLargeTenant(t *testing.T) {
	for _, shape := range []string{"sqlite", "postgres"} {
		t.Run(shape, func(t *testing.T) {
			var st *SQL
			var err error
			if shape == "sqlite" {
				st, err = openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
			} else {
				url, ok := pgtest.Schema(t)
				if !ok {
					t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
				}
				st, err = OpenPostgres(url)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			ctx := context.Background()
			if err := st.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			tn, err := st.CreateTenant(ctx, "big", "big")
			if err != nil {
				t.Fatal(err)
			}
			const members = 70
			for i := 0; i < members; i++ {
				ident, err := st.UpsertIdentity(ctx, fmt.Sprintf("big-%d@x.com", i), fmt.Sprintf("big-%d", i), "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member"); err != nil {
					t.Fatal(err)
				}
			}
			launched := 0
			launchTo := func(n int) {
				t.Helper()
				for ; launched < n; launched++ {
					if err := st.BeginLaunch(ctx, Launch{ID: fmt.Sprintf("B%d", launched), WorkspaceID: "w", MembershipID: fmt.Sprintf("m%d", launched),
						TenantID: "x", StartedAt: int64(100 + launched%50), Override: "boost"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			check := func(label string, want string) {
				t.Helper()
				_, got, err := st.tenantOverrideRunningSecs(ctx, tn.ID, "boost", 0, 200)
				if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Fatalf("%s: wrong shape", label)
				}
			}
			check("no candidate", tenantOverrideByLaunchSQL)
			launchTo(3)
			check("3 candidates", tenantOverrideByLaunchSQL)
			launchTo(3 * members)
			check("C = 3 M, settled only by the second step", tenantOverrideByLaunchSQL)
			launchTo(3*members + 1)
			check("C = 3 M + 1", tenantOverrideByMemberSQL)
			if n, err := st.membersOf(ctx, tn.ID, 10); err != nil || n != 10 {
				t.Fatalf("membersOf stops at its limit: %d (%v)", n, err)
			}
			if n, err := st.membersOf(ctx, tn.ID, 100); err != nil || n != members {
				t.Fatalf("membersOf = %d (%v), want %d", n, err, members)
			}
		})
	}
}

func TestOverrideRunningSecsPostgres(t *testing.T) {
	for _, shape := range tenantReadShapes {
		t.Run(shape, func(t *testing.T) {
			url, ok := pgtest.Schema(t)
			if !ok {
				t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
			}
			st, err := OpenPostgres(url)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			checkOverrideRunningSecs(t, st, tenantReaderOf(st, shape))
		})
	}
}

// checkOverrideRunningSecs: only launches with the override count, each clipped to the window,
// an open one up to its last sighting, and a launch that never ran adds nothing.
func checkOverrideRunningSecs(t *testing.T, st *SQL, read tenantReader) {
	t.Helper()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tn, _ := st.EnsureDefaultTenant(ctx)
	ident, _ := st.UpsertIdentity(ctx, "a@x.com", "a-x-com", "")
	mem, _ := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
	ident2, _ := st.UpsertIdentity(ctx, "b@x.com", "b-x-com", "")
	other, _ := st.EnsureMembership(ctx, ident2.ID, tn.ID, "member")

	month := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Unix()
	h := func(n float64) int64 { return month + int64(n*3600) }
	begin := func(id, membership, override string, start int64) {
		t.Helper()
		if err := st.BeginLaunch(ctx, Launch{ID: id, WorkspaceID: "w-" + membership, MembershipID: membership,
			TenantID: tn.ID, StartedAt: start, Override: override}); err != nil {
			t.Fatal(err)
		}
	}
	end := func(membership string, at int64) {
		t.Helper()
		if _, _, err := st.EndOpenLaunch(ctx, membership, at); err != nil {
			t.Fatal(err)
		}
	}
	// Straddles the start of the month: only its 2 hours inside count.
	begin("L1", mem.ID, "boost", h(-3))
	end(mem.ID, h(2))
	// Not boosted.
	begin("L2", mem.ID, "", h(10))
	end(mem.ID, h(20))
	// Boosted, never ran (a failed Start closes at its own start).
	begin("L3", mem.ID, "boost", h(30))
	end(mem.ID, h(30))
	// Another member's boost.
	begin("L4", other.ID, "boost", h(0))
	end(other.ID, h(50))
	// Open, last seen 1.5 hours in.
	begin("L5", mem.ID, "boost", h(40))
	if err := st.TouchLaunch(ctx, "L5", h(41.5)); err != nil {
		t.Fatal(err)
	}

	got, err := st.OverrideRunningSecs(ctx, mem.ID, "boost", month, h(100))
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(3.5 * 3600); got != want {
		t.Fatalf("boosted secs = %d, want %d", got, want)
	}
	// The window's end clips an open launch too.
	if got, _ := st.OverrideRunningSecs(ctx, mem.ID, "boost", month, h(41)); got != int64(3*3600) {
		t.Fatalf("clipped at the end = %d, want %d", got, 3*3600)
	}
	if got, _ := st.OverrideRunningSecs(ctx, mem.ID, "boost", h(100), h(200)); got != 0 {
		t.Fatalf("an empty window counted %d", got)
	}
	for _, w := range [][2]int64{{h(41), h(41)}, {h(41), h(40.5)}} {
		if got, err := st.OverrideRunningSecs(ctx, mem.ID, "boost", w[0], w[1]); err != nil || got != 0 {
			t.Fatalf("window %v counted %d (%v), want 0", w, got, err)
		}
	}

	// The tenant-wide read: the same rule per member, most first, members with nothing left out,
	// and a membership of another tenant is not in it even though it ran boosted.
	tn2, err := st.CreateTenant(ctx, "elsewhere", "Elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	outsider, _ := st.EnsureMembership(ctx, ident.ID, tn2.ID, "member")
	begin("L6", outsider.ID, "boost", h(0))
	end(outsider.ID, h(9))
	ident3, _ := st.UpsertIdentity(ctx, "c@x.com", "c-x-com", "")
	idle, _ := st.EnsureMembership(ctx, ident3.ID, tn.ID, "member")
	begin("L7", idle.ID, "", h(0))
	end(idle.ID, h(9))
	all, err := read(ctx, tn.ID, "boost", month, h(100))
	if err != nil {
		t.Fatal(err)
	}
	want := []MemberRunningSecs{
		{MembershipID: other.ID, UserKey: "b-x-com", Email: "b@x.com", Secs: 50 * 3600},
		{MembershipID: mem.ID, UserKey: "a-x-com", Email: "a@x.com", Secs: int64(3.5 * 3600)},
	}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("tenant boosted secs = %+v, want %+v", all, want)
	}
	if all, _ := read(ctx, tn.ID, "boost", month, h(41)); len(all) != 2 || all[1].Secs != 3*3600 || all[0].Secs != 41*3600 {
		t.Fatalf("clipped at the end = %+v", all)
	}
	if all, err := read(ctx, tn.ID, "boost", h(41), h(41)); err != nil || len(all) != 0 {
		t.Fatalf("an empty window = %+v (%v)", all, err)
	}
	if all, _ := read(ctx, tn2.ID, "boost", month, h(100)); len(all) != 1 || all[0].Secs != 9*3600 {
		t.Fatalf("the other tenant = %+v", all)
	}

	// ReopenLaunch takes back a recent inferred stop only when no launch is open.
	if _, ok, _ := st.ReopenLaunch(ctx, mem.ID, h(100), 0); ok {
		t.Fatal("reopened while L5 is open")
	}
	if closed, err := st.InferLaunchStop(ctx, mem.ID, time.Unix(h(41.55), 0)); err != nil || !closed {
		t.Fatalf("infer L5 stop: closed=%v, err=%v", closed, err)
	}
	if _, ok, _ := st.ReopenLaunch(ctx, mem.ID, h(100), h(42)); ok {
		t.Fatal("reopened a stop older than closedSince")
	}
	// A reading taken before the stop (or before the launch) cannot take it back.
	if _, ok, _ := st.ReopenLaunch(ctx, mem.ID, h(41.5), 0); ok {
		t.Fatal("reopened a stop made after the reading")
	}
	l, ok, err := st.ReopenLaunch(ctx, mem.ID, h(41.6), h(41))
	if err != nil || !ok || l.ID != "L5" || l.StoppedAt != 0 {
		t.Fatalf("reopen = %+v %v %v, want L5 open", l, ok, err)
	}
	var inferred int
	if err := st.db.QueryRowContext(ctx, `SELECT stop_inferred FROM workspace_launch WHERE id=?`, l.ID).Scan(&inferred); err != nil || inferred != 0 {
		t.Fatalf("stop_inferred after reopen = %d, err=%v, want 0", inferred, err)
	}
	if stopped, ok, err := st.EndOpenLaunch(ctx, mem.ID, h(41.5)); err != nil || !ok || stopped.StoppedAt != stopped.LastSeenAt {
		t.Fatalf("explicit stop at last sighting: %+v, ok=%v, err=%v", stopped, ok, err)
	}
	if _, ok, err := st.ReopenLaunch(ctx, mem.ID, h(41.6), h(41)); err != nil || ok {
		t.Fatalf("reopen after explicit stop: ok=%v, err=%v, want closed", ok, err)
	}

	// A writer without stop provenance can still insert a launch, but the default cannot reopen it.
	if _, err := st.db.ExecContext(ctx, `INSERT INTO workspace_launch(id, workspace_id, membership_id, tenant_id,
		started_at, stopped_at, last_seen_at, ran_through) VALUES(?,?,?,?,?,?,?,?)`,
		"legacy", "w-"+mem.ID, mem.ID, tn.ID, h(42), h(43), h(43), h(42)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.ReopenLaunch(ctx, mem.ID, h(44), h(42)); err != nil || ok {
		t.Fatalf("reopen without recorded provenance: ok=%v, err=%v, want closed", ok, err)
	}
}
