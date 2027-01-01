package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/inmemagent"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslease"
)

type wakeRetryRuntime struct {
	stubRuntime
	running  atomic.Bool
	starts   atomic.Int32
	startErr error
	homeTask bool
	onState  func()
}

func (r *wakeRetryRuntime) State(context.Context) string {
	if r.onState != nil {
		r.onState()
	}
	if r.running.Load() {
		return "running"
	}
	return "stopped"
}

func (r *wakeRetryRuntime) Start(context.Context) error {
	r.starts.Add(1)
	r.running.Store(true)
	return r.startErr
}

func (r *wakeRetryRuntime) Stop(context.Context) error {
	r.running.Store(false)
	return nil
}

func (r *wakeRetryRuntime) BindHomeTask(runtime.HomeTaskBinding) bool { return r.homeTask }

type wakeRetryFactory map[string]runtime.Runtime

func (f wakeRetryFactory) New(ws runtime.Workspace, _ runtime.SecretKeys, _ []string) runtime.Runtime {
	return f[ws.ID]
}

type wakeRetryFixture struct {
	t       *testing.T
	st      *store.SQL
	mgr     *manager
	rt      *wakeRetryRuntime
	blocker *wakeRetryRuntime
	ws      store.Workspace
	slot    time.Time
	wake    store.Schedule
}

func newWakeRetryFixture(t *testing.T, agent http.HandlerFunc) *wakeRetryFixture {
	t.Helper()
	ctx := t.Context()
	st, ws, mgr := reaperLifecycleFixture(t)
	if err := st.SetWorkspaceState(ctx, ws.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetTenantLimits(ctx, ws.TenantID, `{"max_workspaces":1}`); err != nil {
		t.Fatal(err)
	}
	id, err := st.UpsertIdentity(ctx, "wake-cap@example.com", "wake-cap", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.EnsureMembership(ctx, id.ID, ws.TenantID, "member")
	if err != nil {
		t.Fatal(err)
	}
	other := store.Workspace{ID: store.NewID(), MembershipID: mem.ID, TenantID: ws.TenantID,
		ContainerName: "wake-cap", AgentPort: "2", State: "running", CreatedAt: store.NowTS()}
	if err := st.CreateWorkspace(ctx, other); err != nil {
		t.Fatal(err)
	}
	if agent == nil {
		agent = func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/sessions" {
				_, _ = io.WriteString(w, `{"sessions":[]}`)
				return
			}
			http.NotFound(w, r)
		}
	}
	endpoint, closeAgent := inmemagent.Register(agent)
	t.Cleanup(closeAgent)
	rt := &wakeRetryRuntime{stubRuntime: stubRuntime{endpoint: endpoint}}
	blocker := &wakeRetryRuntime{}
	blocker.running.Store(true)
	mgr.rtFactory = wakeRetryFactory{ws.ID: rt, other.ID: blocker}
	mgr.rts = map[string]cachedRT{}
	slot := time.Now().UTC().Truncate(time.Second)
	wake := store.Schedule{ID: "sch_wake_retry", MembershipID: ws.MembershipID, TenantID: ws.TenantID,
		SpecKind: "once", Spec: slot.Format(time.RFC3339), NextRun: slot.Format(time.RFC3339),
		SessionMode: "wake", WakePolicy: "wake", Enabled: true,
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}
	if err := st.CreateSchedule(ctx, wake); err != nil {
		t.Fatal(err)
	}
	return &wakeRetryFixture{t: t, st: st, mgr: mgr, rt: rt, blocker: blocker, ws: ws, slot: slot, wake: wake}
}

func (e *wakeRetryFixture) scheduler(mgr *manager) *schedsrv.Scheduler {
	return e.schedulerOn(e.st, mgr)
}

func (e *wakeRetryFixture) schedulerOn(st schedsrv.Store, mgr *manager) *schedsrv.Scheduler {
	f := schedsrv.NewWakeFirer(newScheduleCP(mgr), time.Nanosecond, time.Second)
	e.t.Cleanup(f.WaitReleases)
	return schedsrv.New(st, f, time.Minute)
}

func (e *wakeRetryFixture) restart() *schedsrv.Scheduler {
	mgr := &manager{store: e.st, rtFactory: e.mgr.rtFactory, conns: newConnRegistry(), rts: map[string]cachedRT{}}
	return e.scheduler(mgr)
}

func (e *wakeRetryFixture) pending(next time.Duration, status string) store.Schedule {
	e.t.Helper()
	got, ok, err := e.st.GetSchedule(e.t.Context(), e.wake.ID)
	if err != nil || !ok || !got.Enabled || got.Spec != e.wake.Spec || got.LastStatus != status ||
		got.NextRun != e.slot.Add(next).Format(time.RFC3339) {
		e.t.Fatalf("wake pending at %v: %+v, found=%v, err=%v", next, got, ok, err)
	}
	return got
}

func (e *wakeRetryFixture) wantSpent() {
	e.t.Helper()
	if _, ok, err := e.st.GetSchedule(e.t.Context(), e.wake.ID); err != nil || ok {
		e.t.Fatalf("wake still booked: found=%v err=%v", ok, err)
	}
}

func (e *wakeRetryFixture) stop() {
	e.t.Helper()
	res := &resolved{rt: e.rt, ws: e.ws, mv: store.MembershipView{MembershipID: e.ws.MembershipID}}
	rec := httptest.NewRecorder()
	newWorkspaceAPI(e.mgr, false).stop(rec, httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, "/stop", nil), res)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("explicit stop: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestWakeRetryRecoversAfterQuotaClears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newWakeRetryFixture(t, nil)
		e.scheduler(e.mgr).TickAt(t.Context(), e.slot)
		e.pending(time.Minute, "skipped_quota")
		e.blocker.running.Store(false)

		sc := e.restart()
		sc.TickAt(t.Context(), e.slot.Add(time.Minute-time.Second))
		if e.rt.starts.Load() != 0 {
			t.Fatal("started before the persisted backoff elapsed")
		}
		sc.TickAt(t.Context(), e.slot.Add(time.Minute))
		e.wantSpent()
		assertWakeNotifications(t, e.st, e.wake)
		if e.rt.starts.Load() != 1 {
			t.Fatalf("starts = %d, want one after quota cleared", e.rt.starts.Load())
		}
		// Let the start's detached MCP usage pull see the fake Agent before cleanup.
		time.Sleep(mcpCallsAfterStartEvery + time.Second)
	})
}

func TestWakeRetryRecoversAfterLifecycleRefusal(t *testing.T) {
	for _, status := range []string{"skipped_stopped", "skipped_workspace_operation_in_progress", "skipped_" + errCodeHomeOperationInProgress} {
		t.Run(status, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newWakeRetryFixture(t, nil)
				e.blocker.running.Store(false)
				sc := e.scheduler(e.mgr)
				ctx := t.Context()
				if status == "skipped_"+errCodeHomeOperationInProgress {
					e.rt.homeTask = true
					op := store.HomeOperation{ID: store.NewID(), WorkspaceID: e.ws.ID, MembershipID: e.ws.MembershipID,
						Kind: store.HomeOpAdminErase, Op: string(runtime.HomeWipeClean)}
					if err := e.st.InsertHomeOperation(ctx, op); err != nil {
						t.Fatal(err)
					}
					sc.TickAt(ctx, e.slot)
					e.pending(time.Minute, status)
					if done, err := e.st.FinishHomeOperation(ctx, op.ID, store.HomeOperationFinish{}); err != nil || !done {
						t.Fatalf("finish home operation: done=%v err=%v", done, err)
					}
				} else {
					lease, err := wslease.Acquire(ctx, e.st, e.ws.MembershipID)
					if err != nil {
						t.Fatal(err)
					}
					defer lease.Close()
					if status == "skipped_stopped" {
						stamp := wslease.TS(e.slot)
						claimed, err := e.st.ClaimWorkspaceIdleStop(ctx, e.ws.ID, e.ws.MembershipID, lease.Token(), stamp, stamp)
						if err != nil || !claimed {
							t.Fatalf("claim idle stop: claimed=%v err=%v", claimed, err)
						}
					}
					sc.TickAt(ctx, e.slot)
					e.pending(time.Minute, status)
					if err := e.st.ReleaseWorkspaceIdleStop(ctx, e.ws.ID, lease.Token()); err != nil {
						t.Fatal(err)
					}
					lease.Close()
				}
				if e.rt.starts.Load() != 0 {
					t.Fatal("started before the lifecycle operation finished")
				}
				sc.TickAt(ctx, e.slot.Add(time.Minute))
				e.wantSpent()
				assertWakeNotifications(t, e.st, e.wake)
				if e.rt.starts.Load() != 1 {
					t.Fatal("did not start after the lifecycle operation finished")
				}
				time.Sleep(mcpCallsAfterStartEvery + time.Second)
			})
		})
	}
}

func TestWakeCatchesUpOnFirstAttemptAfterRetryWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newWakeRetryFixture(t, nil)
		e.blocker.running.Store(false)
		e.scheduler(e.mgr).TickAt(t.Context(), e.slot.Add(schedsrv.RetryWindow))
		e.wantSpent()
		assertWakeNotifications(t, e.st, e.wake)
		if e.rt.starts.Load() != 1 {
			t.Fatal("a late first attempt must still wake the workspace")
		}
		time.Sleep(mcpCallsAfterStartEvery + time.Second)
	})
}

func TestWakeRetryExhausts(t *testing.T) {
	e := newWakeRetryFixture(t, nil)
	sc := e.scheduler(e.mgr)
	attempts := []time.Duration{0, time.Minute, 3 * time.Minute, 7 * time.Minute, 11 * time.Minute}
	for i, attempt := range attempts {
		sc.TickAt(t.Context(), e.slot.Add(attempt))
		if i+1 < len(attempts) {
			e.pending(attempts[i+1], "skipped_quota")
			assertWakeNotifications(t, e.st, e.wake)
		}
	}
	e.wantSpent()
	e.blocker.running.Store(false)
	e.restart().TickAt(t.Context(), e.slot.Add(schedsrv.RetryWindow))
	assertWakeNotifications(t, e.st, e.wake, "quota")
	if e.rt.starts.Load() != 0 {
		t.Fatalf("starts = %d after exhausting the quota retries", e.rt.starts.Load())
	}
}

func TestWakeRetryExpiresWhileControlPlaneIsDown(t *testing.T) {
	e := newWakeRetryFixture(t, nil)
	e.scheduler(e.mgr).TickAt(t.Context(), e.slot)
	e.pending(time.Minute, "skipped_quota")
	e.blocker.running.Store(false)
	e.restart().TickAt(t.Context(), e.slot.Add(schedsrv.RetryWindow))
	e.wantSpent()
	assertWakeNotifications(t, e.st, e.wake, "quota")
	if e.rt.starts.Load() != 0 {
		t.Fatal("a restart after the deadline started an expired retry")
	}
}

func TestExplicitStopCancelsPendingWakeRetry(t *testing.T) {
	e := newWakeRetryFixture(t, nil)
	e.scheduler(e.mgr).TickAt(t.Context(), e.slot)
	stale := e.pending(time.Minute, "skipped_quota")
	future := e.wake
	future.ID = "sch_wake_future"
	future.Spec = e.slot.Add(time.Hour).Format(time.RFC3339)
	future.NextRun = future.Spec
	if err := e.st.CreateSchedule(t.Context(), future); err != nil {
		t.Fatal(err)
	}
	e.stop()
	e.wantSpent()
	if got, ok, err := e.st.GetSchedule(t.Context(), future.ID); err != nil || !ok || !got.Enabled {
		t.Fatalf("explicit stop cancelled a future timer: found=%v err=%v", ok, err)
	}

	e.blocker.running.Store(false)
	sc := e.restart()
	sc.TickAt(t.Context(), e.slot.Add(time.Minute))
	// A scheduler may already have listed this attempt before Stop acquired the fence.
	sc = e.schedulerOn(listedStore{e.st, stale}, e.mgr)
	sc.TickAt(t.Context(), e.slot.Add(time.Minute))
	sc.TickAt(t.Context(), e.slot.Add(schedsrv.RetryWindow))
	e.wantSpent()
	assertWakeNotifications(t, e.st, e.wake)
	if e.rt.starts.Load() != 0 {
		t.Fatal("a stale retry undid the explicit stop")
	}
}

func TestExplicitStopWinsDuringWakeRetryReadiness(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	probing, ready := make(chan struct{}), make(chan struct{})
	e := newWakeRetryFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sessions" {
			http.NotFound(w, r)
			return
		}
		close(probing)
		select {
		case <-ready:
			_, _ = io.WriteString(w, `{"sessions":[]}`)
		case <-r.Context().Done():
		}
	})
	sc := e.scheduler(e.mgr)
	sc.TickAt(ctx, e.slot)
	e.pending(time.Minute, "skipped_quota")
	e.blocker.running.Store(false)
	e.rt.startErr = errors.New("ambiguous runtime response")

	done := make(chan struct{})
	go func() {
		defer close(done)
		sc.TickAt(ctx, e.slot.Add(time.Minute))
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-probing:
	case <-ctx.Done():
		t.Fatal("retry never reached the readiness probe")
	}
	e.stop()
	e.wantSpent()
	close(ready)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("retry did not return")
	}
	e.restart().TickAt(ctx, e.slot.Add(3*time.Minute))
	assertWakeNotifications(t, e.st, e.wake)
	ws, ok, err := e.st.GetWorkspaceByMembership(ctx, e.ws.MembershipID)
	if err != nil || !ok || ws.State != "stopped" || e.rt.running.Load() || e.rt.starts.Load() != 1 {
		t.Fatalf("stop lost to retry: state=%s running=%v starts=%d err=%v", ws.State, e.rt.running.Load(), e.rt.starts.Load(), err)
	}
}
