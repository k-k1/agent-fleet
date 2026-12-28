package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslease"
)

type reaperFenceRuntime struct {
	stops        atomic.Int32
	fenceEntered chan struct{}
	fenceRelease chan struct{}
	endpoint     string
	busy         atomic.Bool
	repoJobs     atomic.Int32
	imageJobs    atomic.Int32
	// jobOnDrain queues an image job the moment the reaper drains the outbox — the last step
	// before Stop, and one that can take seconds.
	jobOnDrain atomic.Bool
}

type operationFenceGateStore struct {
	store.Store
	mu sync.Mutex
}

func (s *operationFenceGateStore) AcquireWorkspaceOperationFence(context.Context, string) (func(), error) {
	s.mu.Lock()
	var once sync.Once
	return func() { once.Do(s.mu.Unlock) }, nil
}

func (r *reaperFenceRuntime) Start(context.Context) error  { return nil }
func (r *reaperFenceRuntime) Stop(context.Context) error   { r.stops.Add(1); return nil }
func (r *reaperFenceRuntime) State(context.Context) string { return "running" }
func (r *reaperFenceRuntime) Endpoint() string             { return r.endpoint }
func (r *reaperFenceRuntime) Token() string                { return "" }
func (r *reaperFenceRuntime) Name() string                 { return "reaper-fence" }
func (r *reaperFenceRuntime) AcquireOperationFence(ctx context.Context) (func(), error) {
	close(r.fenceEntered)
	select {
	case <-r.fenceRelease:
		return func() {}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func newReaperFenceRuntime(t *testing.T) *reaperFenceRuntime {
	t.Helper()
	r := &reaperFenceRuntime{fenceEntered: make(chan struct{}), fenceRelease: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/notifications" {
			if r.jobOnDrain.Load() {
				r.imageJobs.Store(1)
			}
			http.NotFound(w, req)
			return
		}
		state := "idle"
		if r.busy.Load() {
			state = "working"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sessions":  []map[string]any{{"name": "s", "alive": true, "state": state}},
			"repoJobs":  r.repoJobs.Load(),
			"imageJobs": r.imageJobs.Load(),
		})
	}))
	r.endpoint = srv.URL
	t.Cleanup(srv.Close)
	return r
}

func reaperLifecycleFixture(t *testing.T) (*store.SQL, store.Workspace, *manager) {
	t.Helper()
	ctx := context.Background()
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, _ := st.EnsureDefaultTenant(ctx)
	identity, _ := st.UpsertIdentity(ctx, "reaper-fence@example.com", "reaper-fence", "")
	membership, _ := st.EnsureMembership(ctx, identity.ID, tenant.ID, "member")
	ws := store.Workspace{ID: store.NewID(), TenantID: tenant.ID, MembershipID: membership.ID,
		ContainerName: "reaper-fence", Network: "n", DataDir: "d", AgentPort: "1", AgentToken: "t",
		State: "running", CreatedAt: store.NowTS()}
	if err := st.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	return st, ws, &manager{store: st, conns: newConnRegistry()}
}

func TestReaperStopUsesLifecycleLeaseAndRuntimeFence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, ws, mgr := reaperLifecycleFixture(t)
	rp := &reaper{mgr: mgr}

	// An approved share operation owns the same distributed lease. The reaper
	// must skip this sweep without reaching Runtime.Stop.
	op := store.NewID()
	now := time.Now().UTC()
	acquired, err := st.AcquireSessionShareOwnerLease(ctx, ws.MembershipID, op, wslease.TS(now), wslease.TS(now.Add(time.Minute)))
	if err != nil || !acquired {
		t.Fatalf("acquire share lease: acquired=%v err=%v", acquired, err)
	}
	blockedRT := newReaperFenceRuntime(t)
	rp.stopWorkspace(ctx, blockedRT, ws, time.Second, 0)
	if blockedRT.stops.Load() != 0 {
		t.Fatal("reaper stopped workspace while share owner lease was active")
	}
	select {
	case <-blockedRT.fenceEntered:
		t.Fatal("reaper reached runtime fence before acquiring the DB lease")
	default:
	}
	if err := st.ReleaseSessionShareOwnerLease(ctx, ws.MembershipID, op); err != nil {
		t.Fatal(err)
	}

	// Once the DB lease is available, Stop must still wait behind the host fence
	// held by an old native lifecycle operation.
	rt := newReaperFenceRuntime(t)
	done := make(chan struct{})
	go func() {
		rp.stopWorkspace(ctx, rt, ws, time.Second, 0)
		close(done)
	}()
	select {
	case <-rt.fenceEntered:
	case <-time.After(time.Second):
		t.Fatal("reaper did not reach runtime fence")
	}
	if rt.stops.Load() != 0 {
		t.Fatal("reaper crossed the native runtime fence")
	}
	close(rt.fenceRelease)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reaper did not finish after runtime fence release")
	}
	if rt.stops.Load() != 1 {
		t.Fatalf("Stop calls = %d, want 1", rt.stops.Load())
	}
}

func TestReaperStopWaitsForLocalWorkspaceOperation(t *testing.T) {
	t.Parallel()
	_, ws, mgr := reaperLifecycleFixture(t)
	rp := &reaper{mgr: mgr}
	rt := newReaperFenceRuntime(t)
	lock := mgr.startLockFor(ws.ID)
	lock.Lock() // same-CP shared approval/recreate owns this before its side effect
	done := make(chan struct{})
	go func() {
		rp.stopWorkspace(context.Background(), rt, ws, time.Second, 0)
		close(done)
	}()
	select {
	case <-rt.fenceEntered:
		t.Fatal("reaper crossed the local workspace mutex")
	case <-time.After(50 * time.Millisecond):
	}
	lock.Unlock()
	select {
	case <-rt.fenceEntered:
	case <-time.After(time.Second):
		t.Fatal("reaper did not proceed after local operation completed")
	}
	close(rt.fenceRelease)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reaper did not finish after all fences released")
	}
}

func TestReaperRevalidatesActivityAfterFenceWait(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		activate  func(*manager, *reaperFenceRuntime, store.Workspace) error
		wantStops int32
	}{
		// The control: with nothing happening during the wait, the same sweep does stop.
		{name: "no activity", activate: func(*manager, *reaperFenceRuntime, store.Workspace) error {
			return nil
		}, wantStops: 1},
		{name: "connection resumed", activate: func(m *manager, _ *reaperFenceRuntime, ws store.Workspace) error {
			m.conns.addConn(ws.ID, "", false)
			return nil
		}},
		{name: "request touched workspace", activate: func(m *manager, _ *reaperFenceRuntime, ws store.Workspace) error {
			m.conns.touch(ws.ID)
			return nil
		}},
		{name: "database activity refreshed", activate: func(m *manager, _ *reaperFenceRuntime, ws store.Workspace) error {
			return m.store.SetWorkspaceState(context.Background(), ws.ID, "running")
		}},
		{name: "agent became busy", activate: func(_ *manager, rt *reaperFenceRuntime, _ store.Workspace) error {
			rt.busy.Store(true)
			return nil
		}},
		{name: "repository import started", activate: func(_ *manager, rt *reaperFenceRuntime, _ store.Workspace) error {
			rt.repoJobs.Store(1)
			return nil
		}},
		{name: "image job queued", activate: func(_ *manager, rt *reaperFenceRuntime, _ store.Workspace) error {
			rt.imageJobs.Store(1)
			return nil
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, ws, mgr := reaperLifecycleFixture(t)
			rp := &reaper{mgr: mgr}
			rt := newReaperFenceRuntime(t)
			done := make(chan struct{})
			go func() {
				// The workspace has never been active (no LastActiveAt, no connection, zero
				// bootTime), so it is idle under any timeout, while activity stamped during the
				// fence wait stays fresh under this one however long a loaded host takes to
				// reach the re-check (1 s went red under load).
				rp.stopWorkspace(context.Background(), rt, ws, time.Hour, 0)
				close(done)
			}()
			select {
			case <-rt.fenceEntered:
			case <-time.After(10 * time.Second):
				t.Fatal("reaper did not wait at runtime fence")
			}
			if err := tc.activate(mgr, rt, ws); err != nil {
				t.Fatal(err)
			}
			close(rt.fenceRelease)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("reaper did not finish activity revalidation")
			}
			if got := rt.stops.Load(); got != tc.wantStops {
				t.Fatalf("Stop calls = %d, want %d", got, tc.wantStops)
			}
		})
	}
}

func TestReaperObservesActivityFromAnotherControlPlane(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		activate func(context.Context, *manager, store.Workspace) func()
	}{
		{name: "remote request", activate: func(ctx context.Context, m *manager, ws store.Workspace) func() {
			if err := m.touchWorkspace(ctx, ws.ID); err != nil {
				panic(err)
			}
			return func() {}
		}},
		{name: "remote live connection", activate: func(ctx context.Context, m *manager, ws store.Workspace) func() {
			release, err := m.trackWorkspaceConnection(ctx, ws.ID, "session-a")
			if err != nil {
				panic(err)
			}
			return release
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, ws, managerB := reaperLifecycleFixture(t)
			managerA := &manager{store: st, conns: newConnRegistry()}
			releaseActivity := tc.activate(context.Background(), managerA, ws)
			defer releaseActivity()

			rt := newReaperFenceRuntime(t)
			close(rt.fenceRelease) // no lifecycle conflict; test shared activity only
			(&reaper{mgr: managerB}).stopWorkspace(context.Background(), rt, ws, time.Minute, 0)
			if rt.stops.Load() != 0 {
				t.Fatal("reaper stopped activity served by another CP replica")
			}
		})
	}
}

func TestWorkspaceActivityMergeNeverShortensRemotePresence(t *testing.T) {
	t.Parallel()
	st, ws, _ := reaperLifecycleFixture(t)
	now := time.Now().UTC()
	if ok, err := st.RecordWorkspaceActivity(context.Background(), ws.ID, wslease.TS(now), wslease.TS(now.Add(time.Minute)), wslease.TS(now)); err != nil || !ok {
		t.Fatal(err)
	}
	// An inactive replica reports connectedUntil=now. The existing future lease
	// from another replica must remain authoritative.
	if ok, err := st.RecordWorkspaceActivity(context.Background(), ws.ID, wslease.TS(now.Add(time.Second)), wslease.TS(now), wslease.TS(now)); err != nil || !ok {
		t.Fatal(err)
	}
	active, err := st.WorkspaceHasRecentActivity(context.Background(), ws.ID, wslease.TS(now.Add(time.Hour)), wslease.TS(now.Add(30*time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	if !active {
		t.Fatal("later inactive report shortened another replica's connection lease")
	}
}

func TestWorkspaceIdleStopClaimRejectsLaterActivity(t *testing.T) {
	t.Parallel()
	st, ws, _ := reaperLifecycleFixture(t)
	ctx := context.Background()
	lease, err := wslease.Acquire(ctx, st, ws.MembershipID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	now := time.Now().UTC()
	claimed, err := st.ClaimWorkspaceIdleStop(ctx, ws.ID, ws.MembershipID, lease.Token(),
		wslease.TS(now.Add(time.Hour)), wslease.TS(now))
	if err != nil || !claimed {
		t.Fatalf("claim=%v err=%v", claimed, err)
	}
	managerA := &manager{store: st, conns: newConnRegistry()}
	if err := managerA.touchWorkspace(ctx, ws.ID); !errors.Is(err, agentsession.ErrWorkspaceStopping) {
		t.Fatalf("activity after stop claim error=%v, want workspace stopping", err)
	}
	if err := st.ReleaseWorkspaceIdleStop(ctx, ws.ID, lease.Token()); err != nil {
		t.Fatal(err)
	}
	if err := managerA.touchWorkspace(ctx, ws.ID); err != nil {
		t.Fatalf("activity after intent release: %v", err)
	}
}

func TestWorkspaceActivityCoalescesWithinProtectedLease(t *testing.T) {
	t.Parallel()
	st, ws, _ := reaperLifecycleFixture(t)
	m := &manager{store: st, conns: newConnRegistry()}
	ctx := context.Background()
	if err := m.touchWorkspace(ctx, ws.ID); err != nil {
		t.Fatal(err)
	}
	var first string
	if err := st.DB().QueryRowContext(ctx, `SELECT updated_at FROM workspace_activity WHERE workspace_id=?`, ws.ID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := m.touchWorkspace(ctx, ws.ID); err != nil {
		t.Fatal(err)
	}
	var second string
	if err := st.DB().QueryRowContext(ctx, `SELECT updated_at FROM workspace_activity WHERE workspace_id=?`, ws.ID).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("coalesced request performed another DB write: first=%s second=%s", first, second)
	}
}

func TestExplicitStartClearsOrphanedIdleStopIntentWhileRunning(t *testing.T) {
	t.Parallel()
	st, ws, mgr := reaperLifecycleFixture(t)
	ctx := context.Background()
	old, err := wslease.Acquire(ctx, st, ws.MembershipID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	claimed, err := st.ClaimWorkspaceIdleStop(ctx, ws.ID, ws.MembershipID, old.Token(),
		wslease.TS(now.Add(time.Hour)), wslease.TS(now))
	if err != nil || !claimed {
		t.Fatalf("claim=%v err=%v", claimed, err)
	}
	old.Close() // simulate the crashed holder's owner lease eventually disappearing

	rt := newReaperFenceRuntime(t)
	close(rt.fenceRelease)
	res := &resolved{rt: rt, ws: ws, mv: store.MembershipView{MembershipID: ws.MembershipID, TenantID: ws.TenantID}}
	if aerr := newWorkspaceAPI(mgr, false).ensureWorkspaceStartedRT(ctx, res, rt); aerr != nil {
		t.Fatalf("explicit Start reconciliation: %+v", aerr)
	}
	var intents int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_stop_intent WHERE workspace_id=?`, ws.ID).Scan(&intents); err != nil {
		t.Fatal(err)
	}
	if intents != 0 {
		t.Fatalf("orphaned stop intents after running Start = %d", intents)
	}
	if err := mgr.touchWorkspace(ctx, ws.ID); err != nil {
		t.Fatalf("activity remained blocked after explicit Start: %v", err)
	}
}

func TestWorkspaceOperationFenceBlocksSecondControlPlaneWithoutAdapterFence(t *testing.T) {
	t.Parallel()
	st, ws, _ := reaperLifecycleFixture(t)
	gate := &operationFenceGateStore{Store: st}
	mgrA := &manager{store: gate}
	mgrB := &manager{store: gate}
	rt := &shareLifecycleRuntime{} // Docker/ECS-like: no runtimeOperationFencer
	releaseA, err := mgrA.acquireWorkspaceOperationFence(context.Background(), ws.ID, rt)
	if err != nil {
		t.Fatal(err)
	}
	acquiredB := make(chan func(), 1)
	go func() {
		release, err := mgrB.acquireWorkspaceOperationFence(context.Background(), ws.ID, rt)
		if err == nil {
			acquiredB <- release
		}
	}()
	select {
	case release := <-acquiredB:
		release()
		t.Fatal("second CP crossed the distributed operation fence")
	case <-time.After(50 * time.Millisecond):
	}
	releaseA()
	select {
	case release := <-acquiredB:
		release()
	case <-time.After(time.Second):
		t.Fatal("second CP did not proceed after old holder quiesced")
	}
}

// TestIdleBase pins the tier-2 idle clock's start to the LATEST of the three
// activity signals (boot time / in-memory lastSeen / DB last_active_at). The
// headline case is the regression that made a just-started workspace stop right
// after coming up: a stale in-memory lastSeen must NOT mask a fresh DB
// last_active_at written by the Start.
func TestIdleBase(t *testing.T) {
	t.Parallel()
	boot := time.Date(2026, 7, 12, 4, 10, 0, 0, time.UTC)
	rp := &reaper{bootTime: boot}
	rfc := func(h, m int) string {
		return time.Date(2026, 7, 12, h, m, 0, 0, time.UTC).Format(time.RFC3339)
	}
	ts := func(h, m int) time.Time {
		return time.Date(2026, 7, 12, h, m, 0, 0, time.UTC)
	}

	cases := []struct {
		name         string
		seen         bool
		lastSeen     time.Time
		dbLastActive string
		want         time.Time
	}{
		{
			// The bug: an old terminal left an in-memory lastSeen (05:00), the user
			// then Start-ed hours later (DB last_active_at bumped to 07:41). base must
			// follow the fresh DB stamp, not the stale in-memory one.
			name:         "fresh DB start wins over stale in-memory lastSeen",
			seen:         true,
			lastSeen:     ts(5, 0),
			dbLastActive: rfc(7, 41),
			want:         ts(7, 41),
		},
		{
			// No in-memory record and a stale DB stamp: fall back to boot time so a CP
			// restart grants a fresh grace window.
			name:         "boot floor when nothing newer",
			seen:         false,
			lastSeen:     time.Time{},
			dbLastActive: rfc(3, 0),
			want:         boot,
		},
		{
			// Live proxy/preview traffic (recent lastSeen) beats an older DB stamp.
			name:         "recent in-memory lastSeen wins",
			seen:         true,
			lastSeen:     ts(6, 30),
			dbLastActive: rfc(5, 0),
			want:         ts(6, 30),
		},
		{
			// Unparseable/empty DB value is ignored, not treated as zero-time.
			name:         "empty DB last_active ignored",
			seen:         true,
			lastSeen:     ts(6, 0),
			dbLastActive: "",
			want:         ts(6, 0),
		},
		{
			// seen==false must still consult the DB (this is the branch the old
			// `if !seen` guard covered — kept working).
			name:         "DB consulted when unseen",
			seen:         false,
			lastSeen:     time.Time{},
			dbLastActive: rfc(7, 41),
			want:         ts(7, 41),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rp.idleBase(tc.seen, tc.lastSeen, tc.dbLastActive)
			if !got.Equal(tc.want) {
				t.Fatalf("idleBase = %s, want %s", got, tc.want)
			}
		})
	}
}

// --- Tier 3: home hibernation (ADR 0045 decision 13-2) ---

// hibernateStub is a runtime that CAN put its home away. Everything tier 3 decides is
// decided against this: it never actually goes to AWS.
type hibernateStub struct {
	state  string
	begins atomic.Int32
	err    error
}

func (r *hibernateStub) Start(context.Context) error  { return nil }
func (r *hibernateStub) Stop(context.Context) error   { return nil }
func (r *hibernateStub) State(context.Context) string { return r.state }
func (r *hibernateStub) Endpoint() string             { return "" }
func (r *hibernateStub) Token() string                { return "" }
func (r *hibernateStub) Name() string                 { return "hib-stub" }
func (r *hibernateStub) BeginHibernate(context.Context) error {
	r.begins.Add(1)
	return r.err
}

// plainStub is every other runtime: no cheaper place to put a home, so tier 3 must be
// absent rather than half-working.
type plainStub struct{ state string }

func (r *plainStub) Start(context.Context) error  { return nil }
func (r *plainStub) Stop(context.Context) error   { return nil }
func (r *plainStub) State(context.Context) string { return r.state }
func (r *plainStub) Endpoint() string             { return "" }
func (r *plainStub) Token() string                { return "" }
func (r *plainStub) Name() string                 { return "plain-stub" }

func setLastActive(t *testing.T, st *store.SQL, wsID string, at time.Time) string {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339)
	if _, err := st.DB().Exec(`UPDATE workspace SET last_active_at=? WHERE id=?`, ts, wsID); err != nil {
		t.Fatal(err)
	}
	return ts
}

func TestReaperHibernatesOnlyAColdHome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	month := 30 * 24 * time.Hour

	t.Run("a home nobody has opened for two months", func(t *testing.T) {
		st, ws, mgr := reaperLifecycleFixture(t)
		ws.LastActiveAt = setLastActive(t, st, ws.ID, time.Now().Add(-60*24*time.Hour))
		rt := &hibernateStub{state: "stopped"}
		(&reaper{mgr: mgr, bootTime: time.Now()}).hibernateHome(ctx, rt, ws, month)
		if rt.begins.Load() != 1 {
			t.Fatalf("BeginHibernate calls = %d, want 1", rt.begins.Load())
		}
	})

	t.Run("a CP restart does not push the deadline out", func(t *testing.T) {
		// The regression this guards: tier 2's idleBase starts its clock at the reaper's
		// boot time, which is right for minutes and fatal for weeks — a CP that restarts
		// more often than the window would leave the setting enabled and never firing.
		st, ws, mgr := reaperLifecycleFixture(t)
		ws.LastActiveAt = setLastActive(t, st, ws.ID, time.Now().Add(-60*24*time.Hour))
		rt := &hibernateStub{state: "stopped"}
		rp := &reaper{mgr: mgr, bootTime: time.Now()} // just booted
		rp.hibernateHome(ctx, rt, ws, month)
		if rt.begins.Load() != 1 {
			t.Fatalf("a fresh CP boot suppressed hibernation entirely (calls = %d)", rt.begins.Load())
		}
	})

	t.Run("not before the window", func(t *testing.T) {
		st, ws, mgr := reaperLifecycleFixture(t)
		ws.LastActiveAt = setLastActive(t, st, ws.ID, time.Now().Add(-2*time.Hour))
		rt := &hibernateStub{state: "stopped"}
		(&reaper{mgr: mgr, bootTime: time.Now()}).hibernateHome(ctx, rt, ws, month)
		if rt.begins.Load() != 0 {
			t.Fatal("put away a home that was used two hours ago")
		}
	})

	t.Run("an unreadable last_active_at means leave it alone", func(t *testing.T) {
		_, ws, mgr := reaperLifecycleFixture(t) // last_active_at never written
		rt := &hibernateStub{state: "stopped"}
		(&reaper{mgr: mgr, bootTime: time.Now()}).hibernateHome(ctx, rt, ws, month)
		if rt.begins.Load() != 0 {
			t.Fatal("an empty timestamp was read as 'idle forever' — that is a home, deleted")
		}
	})

	t.Run("the owner came back while we waited for the fences", func(t *testing.T) {
		st, ws, mgr := reaperLifecycleFixture(t)
		ws.LastActiveAt = setLastActive(t, st, ws.ID, time.Now().Add(-60*24*time.Hour))
		rt := &hibernateStub{state: "running"} // re-read under the lease
		(&reaper{mgr: mgr, bootTime: time.Now()}).hibernateHome(ctx, rt, ws, month)
		if rt.begins.Load() != 0 {
			t.Fatal("released the slot of a workspace that had come back up")
		}
	})

	t.Run("a runtime with nowhere to put a home", func(t *testing.T) {
		st, ws, mgr := reaperLifecycleFixture(t)
		ws.LastActiveAt = setLastActive(t, st, ws.ID, time.Now().Add(-60*24*time.Hour))
		// Nothing to assert but "does not panic and does not stop the sweep": on docker,
		// native and Fargate the home stays exactly where it is.
		(&reaper{mgr: mgr, bootTime: time.Now()}).hibernateHome(ctx, &plainStub{state: "stopped"}, ws, month)
	})
}

// The tenant's setting is what decides, and "0" has to mean never — this is the only
// automatic path in the product that takes a user's home off the disk it was on.
func TestHomeHibernateAfterResolution(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		tenant  string
		def     time.Duration
		want    time.Duration
		enabled bool
	}{
		{"deployment default when unset", "", 30 * 24 * time.Hour, 30 * 24 * time.Hour, true},
		{"off by default", "", 0, 0, false},
		{"tenant opts in on a deployment that did not", "720h", 0, 720 * time.Hour, true},
		{"tenant opts out of a deployment that did", "0", 30 * 24 * time.Hour, 0, false},
		{"garbage falls back rather than silently disabling", "soon", 24 * time.Hour, 24 * time.Hour, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lim := parseLimits(`{"home_hibernate_after":` + jsonQuote(tc.tenant) + `}`)
			got, on := idleTimeout(lim.HomeHibernateAfter, tc.def)
			if got != tc.want || on != tc.enabled {
				t.Fatalf("= (%s, %v), want (%s, %v)", got, on, tc.want, tc.enabled)
			}
		})
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

type stubFactory struct{ rt runtime.Runtime }

func (f stubFactory) New(runtime.Workspace, runtime.SecretKeys, []string) runtime.Runtime {
	return f.rt
}

// The wiring, not the decision: a STOPPED workspace never reaches tiers 1–2 (they return
// on anything that is not running), so tier 3 has to be reached from the other side of
// that return. This is the branch that would silently do nothing if it were misplaced.
func TestReaperSweepReachesTier3OnAStoppedWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, ws, mgr := reaperLifecycleFixture(t)
	ws.LastActiveAt = setLastActive(t, st, ws.ID, time.Now().Add(-60*24*time.Hour))
	rt := &hibernateStub{state: "stopped"}
	mgr.rtFactory = stubFactory{rt: rt}
	rp := &reaper{mgr: mgr, bootTime: time.Now()}

	// Tiers 1 and 2 on, tier 3 off: nothing may happen to a stopped workspace's home.
	rp.sweepWorkspace(ctx, ws, tierClocks{session: time.Minute, sessionOn: true, ws: time.Minute, wsOn: true}, map[string]bool{})
	if rt.begins.Load() != 0 {
		t.Fatal("hibernated a home although the tenant never asked for it")
	}
	rp.sweepWorkspace(ctx, ws, tierClocks{session: time.Minute, sessionOn: true, ws: time.Minute, wsOn: true, hibernate: 30 * 24 * time.Hour, hibernateOn: true}, map[string]bool{})
	if rt.begins.Load() != 1 {
		t.Fatalf("tier 3 was never reached from sweepWorkspace (calls = %d)", rt.begins.Load())
	}

	// "starting" is a launch converging, and "none" has no home left to put away.
	for _, state := range []string{"starting", "none", "running"} {
		rt.state = state
		before := rt.begins.Load()
		rp.sweepWorkspace(ctx, ws, tierClocks{session: time.Minute, sessionOn: true, ws: time.Minute, wsOn: true, hibernate: 30 * 24 * time.Hour, hibernateOn: true}, map[string]bool{})
		if rt.begins.Load() != before {
			t.Errorf("state %q was hibernated", state)
		}
	}
}

// Tier 2 must not stop a workspace whose only work is an image job: no session is busy and
// nobody is watching, yet the queue — which lives in the Agent process — would be lost with
// the container. Once the queue is empty the same workspace does stop, so the test cannot
// pass by never stopping anything.
func TestReaperSweepKeepsAWorkspaceWithAnImageJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, ws, mgr := reaperLifecycleFixture(t)
	ws.LastActiveAt = setLastActive(t, st, ws.ID, time.Now().Add(-time.Hour))
	rt := newReaperFenceRuntime(t)
	close(rt.fenceRelease)
	rt.imageJobs.Store(1)
	mgr.rtFactory = stubFactory{rt: rt}
	rp := &reaper{mgr: mgr, bootTime: time.Now().Add(-time.Hour)}
	clocks := tierClocks{ws: time.Minute, wsOn: true}

	rp.sweepWorkspace(ctx, ws, clocks, map[string]bool{})
	if n := rt.stops.Load(); n != 0 {
		t.Fatalf("Stop calls = %d with an image job in flight, want 0", n)
	}
	f, ok := mgr.idleForecastFor(ws.ID)
	if !ok || len(f.Holders) != 1 || f.Holders[0].Kind != "imagejob" {
		t.Errorf("forecast = %+v, want the image job as the one holder", f)
	}

	rt.imageJobs.Store(0)
	rp.sweepWorkspace(ctx, ws, clocks, map[string]bool{})
	if n := rt.stops.Load(); n != 1 {
		t.Fatalf("Stop calls = %d once the queue is empty, want 1", n)
	}
}

// Work that starts while the outbox drains must still cancel the stop: the drain is the one
// wait left after the re-check, and nothing inside the workspace reports to the CP's
// activity ledger on its own.
func TestReaperStopRechecksAfterOutboxDrain(t *testing.T) {
	t.Parallel()
	_, ws, mgr := reaperLifecycleFixture(t)
	rt := newReaperFenceRuntime(t)
	close(rt.fenceRelease)
	rt.jobOnDrain.Store(true)
	(&reaper{mgr: mgr}).stopWorkspace(context.Background(), rt, ws, time.Second, 0)
	if n := rt.stops.Load(); n != 0 {
		t.Fatalf("Stop calls = %d after an image job was queued during the drain, want 0", n)
	}
}

// The deployment defaults. They were 0 (off) until 2026-08-17, which read as "safe by
// default" and was not: a real deployment sat 9.4h with a workspace nobody had touched,
// holding an m7i.large slot (docs/log/64 §64.26). Now they are on, so this test guards the
// two things that make that safe: a tenant can still turn them off, and an operator can
// still turn them off deployment-wide with an explicit "0".
func TestIdleTimeoutDefaultsAndOverrides(t *testing.T) {
	t.Parallel()
	const (
		sessDefault = time.Hour
		wsDefault   = 2 * time.Hour
	)
	t.Run("a tenant that says nothing gets the deployment default", func(t *testing.T) {
		d, on := idleTimeout("", wsDefault)
		if !on || d != wsDefault {
			t.Errorf("idleTimeout(\"\", 2h) = %s/%v, want 2h/true", d, on)
		}
	})
	t.Run("a tenant can raise, lower, or switch it off", func(t *testing.T) {
		if d, on := idleTimeout("30m", wsDefault); !on || d != 30*time.Minute {
			t.Errorf("tenant 30m = %s/%v", d, on)
		}
		if d, on := idleTimeout("0", wsDefault); on || d != 0 {
			t.Errorf("tenant \"0\" = %s/%v, want off — a tenant that opts out must stay out", d, on)
		}
	})
	t.Run("an operator turns it off deployment-wide with an explicit 0", func(t *testing.T) {
		// intervalOff, not parseDurationOr: the latter reads any non-positive value as
		// "use the default", which would turn the off switch back on.
		if got := intervalOff("0", sessDefault); got != 0 {
			t.Errorf("AF_SESSION_IDLE_TIMEOUT=0 resolved to %s, want off", got)
		}
		if got := intervalOff("", sessDefault); got != sessDefault {
			t.Errorf("unset resolved to %s, want the 1h default", got)
		}
		if got := intervalOff("nonsense", wsDefault); got != wsDefault {
			t.Errorf("a typo resolved to %s, want the default (a typo must not silently disable it)", got)
		}
	})
}

// failingSessionInputStore makes the shared per-session lookup fail, as a DB outage would.
type failingSessionInputStore struct{ store.Store }

func (failingSessionInputStore) SessionHasRecentInput(context.Context, string, string, string) (bool, error) {
	return false, errors.New("db down")
}

// Tier 1 on replica B must not halt a session whose terminal (and keystrokes) live on
// replica A. Two managers with separate connRegistries share one store, so a pass here
// cannot come from a shared in-memory registry.
func TestReaperTier1SparesSessionTypedAtOnAnotherReplica(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		typeOnA   bool // a terminal is attached on A and a keystroke arrives
		attachOnA bool // a terminal is attached on A but nobody types
		breakLook bool // the shared lookup errors
		wantHalt  bool
	}{
		{name: "typing on another replica", typeOnA: true},
		{name: "nobody anywhere", wantHalt: true},
		{name: "attached but silent on another replica", attachOnA: true, wantHalt: true},
		{name: "shared lookup fails", breakLook: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, ws, managerB := reaperLifecycleFixture(t)
			managerA := &manager{store: st, conns: newConnRegistry()}
			if tc.typeOnA || tc.attachOnA {
				release, noteInput, err := managerA.trackWorkspaceTerminal(context.Background(), ws.ID, "s", false)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				if tc.typeOnA {
					noteInput()
					// The publish runs off the keystroke path: wait for the keystroke
					// itself to move the shared stamp (nothing else has written it).
					waitSessionStamp(t, st, ws.ID, "s", true)
				}
			}
			if tc.breakLook {
				managerB.store = failingSessionInputStore{Store: st}
			}
			var halts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/sessions/s/halt" {
					halts.Add(1)
					return
				}
				_, _ = w.Write([]byte(`{"sessions":[{"name":"s","kind":"claude","alive":true,"state":"idle"}]}`))
			}))
			defer srv.Close()
			managerB.rtFactory = stubFactory{rt: &limitSweepRuntime{endpoint: srv.URL}}
			rp := &reaper{mgr: managerB, idleSince: map[string]time.Time{ws.ID + "|s": time.Now().Add(-2 * time.Hour)}}
			rp.sweepWorkspace(context.Background(), ws, tierClocks{sessionOn: true, session: time.Hour}, map[string]bool{})
			if got := halts.Load() == 1; got != tc.wantHalt {
				t.Fatalf("halted=%v (%d posts), want %v", got, halts.Load(), tc.wantHalt)
			}
			if !tc.wantHalt && !tc.breakLook {
				if _, ok := rp.idleSince[ws.ID+"|s"]; ok {
					t.Fatal("idle clock was not restarted after remote input")
				}
			}
		})
	}
}

func TestSessionInputWatermarkIsMonotonic(t *testing.T) {
	t.Parallel()
	st, ws, _ := reaperLifecycleFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := st.RecordSessionInput(ctx, ws.ID, "s", wslease.TS(now)); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordSessionInput(ctx, ws.ID, "s", wslease.TS(now.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SessionHasRecentInput(ctx, ws.ID, "s", wslease.TS(now.Add(-time.Minute))); err != nil || !ok {
		t.Fatalf("older report lowered the stamp: ok=%v err=%v", ok, err)
	}
	if ok, _ := st.SessionHasRecentInput(ctx, ws.ID, "other", wslease.TS(now.Add(-time.Minute))); ok {
		t.Fatal("stamp leaked to another session")
	}
}

func waitSessionStamp(t *testing.T, st store.Store, wsID, session string, want bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ok, err := st.SessionHasRecentInput(context.Background(), wsID, session, wslease.TS(time.Now().Add(-time.Minute)))
		if err != nil {
			t.Fatal(err)
		}
		if ok == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("shared session stamp recent=%v never became %v", ok, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A keystroke that lands inside the publish interval must still reach the shared stamp
// once the interval ends, even if the user then goes quiet.
func TestTerminalInputInsideThrottleIsPublishedLater(t *testing.T) {
	old := sessionInputPublishInterval
	sessionInputPublishInterval = 400 * time.Millisecond
	defer func() { sessionInputPublishInterval = old }()
	st, ws, _ := reaperLifecycleFixture(t)
	m := &manager{store: st, conns: newConnRegistry()}
	release, noteInput, err := m.trackWorkspaceTerminal(context.Background(), ws.ID, "s", false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	noteInput() // published at once
	waitSessionStamp(t, st, ws.ID, "s", true)
	first := time.Now()
	// Age the stored stamp so only a second publish can make it recent again.
	if _, err := st.DB().ExecContext(context.Background(),
		`UPDATE workspace_session_input SET last_input_at=? WHERE workspace_id=?`,
		wslease.TS(first.Add(-time.Hour)), ws.ID); err != nil {
		t.Fatal(err)
	}
	waitSessionStamp(t, st, ws.ID, "s", false)
	noteInput() // inside the interval, then silence
	waitSessionStamp(t, st, ws.ID, "s", true)
}
