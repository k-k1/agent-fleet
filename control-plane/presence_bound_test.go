package main

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslease"
)

// A bounded connection is unconditional presence before its instant and none from it on, while
// the other connections of the workspace keep their own rules.
func TestConnRegistryBoundedConnection(t *testing.T) {
	const ws = "ws1"
	grace := 30 * time.Minute
	now := time.Now()
	end := now.Add(time.Hour)

	r := newConnRegistry()
	done := r.addConnUntil(ws, end)
	if !r.watched(ws, grace, end.Add(-time.Nanosecond)) {
		t.Error("not held before the bound")
	}
	if r.watched(ws, grace, end) || r.watched(ws, 0, end) {
		t.Error("still held at the bound")
	}

	// An expired connection must not turn a terminal into unconditional presence, nor hide it.
	r.addConn(ws, "s1", true)
	if r.watched(ws, grace, end) {
		t.Error("an expired connection makes an untouched terminal count as presence")
	}
	r.mu.Lock()
	r.lastInput[ws] = end
	r.mu.Unlock()
	if !r.watched(ws, grace, end.Add(time.Minute)) {
		t.Error("an expired connection hides a terminal being typed into")
	}
	r.doneConn(ws, "s1", true)

	// Nor may it hide an unbounded connection, before or after it is unregistered.
	r.addConn(ws, "", false)
	if !r.watched(ws, grace, end.Add(time.Hour)) {
		t.Error("an expired connection hides an unbounded one")
	}
	done()
	if !r.watched(ws, grace, end.Add(time.Hour)) {
		t.Error("unregistering the expired connection dropped the unbounded one")
	}
	r.doneConn(ws, "", false)
	if n, _, _ := r.snapshot(ws); n != 0 || len(r.bounded) != 0 || r.watched(ws, 0, now) {
		t.Errorf("%d connections and %d bounded entries left behind", n, len(r.bounded))
	}
}

// remotelyHeld is what another replica reads of the lease: the cutoff lies in the future, so
// that last_seen_at, which feeds the ordinary idle clock, does not answer for it.
func remotelyHeld(t *testing.T, st store.Store, wsID string, now time.Time) bool {
	t.Helper()
	held, err := st.WorkspaceHasRecentActivity(context.Background(), wsID, wslease.TS(now.Add(24*time.Hour)), wslease.TS(now))
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func connectedUntil(t *testing.T, st *store.SQL, wsID string) string {
	t.Helper()
	var v string
	if err := st.DB().QueryRow(`SELECT connected_until FROM workspace_activity WHERE workspace_id=?`, wsID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// A registration whose write is stuck past the bound: from the bound on, the reaper of the
// replica that serves the stream and the reaper of another one both stop the workspace.
func TestReaperStopsPastTheBoundOfAStuckRegistration(t *testing.T) {
	t.Parallel()
	for _, where := range []string{"the serving replica", "another replica"} {
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			st, ws, serving := reaperLifecycleFixture(t)
			entered, unblock := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			serving.store = activityStore{Store: st, onActivity: func(context.Context) {
				if calls.Add(1) == 1 {
					close(entered)
					<-unblock
				}
			}}
			notAfter := time.Now().Add(700 * time.Millisecond)
			type held struct {
				release func()
				err     error
			}
			got := make(chan held, 1)
			go func() {
				release, err := serving.trackWorkspaceConnectionUntil(context.Background(), ws.ID, notAfter)
				got <- held{release, err}
			}()
			<-entered
			if !serving.conns.watched(ws.ID, presenceGrace, notAfter.Add(-time.Millisecond)) {
				t.Error("the connection does not hold the workspace before its bound")
			}

			judge := serving
			if where == "another replica" {
				// The write lands only now, after the bound.
				time.Sleep(time.Until(notAfter))
				close(unblock)
				res := <-got
				if res.err != nil {
					t.Fatal(res.err)
				}
				defer res.release()
				judge = &manager{store: st, conns: newConnRegistry()}
			} else {
				defer func() {
					close(unblock)
					if res := <-got; res.release != nil {
						res.release()
					}
				}()
				time.Sleep(time.Until(notAfter))
			}
			// The timeout is as short as it gets, so that only a hold can keep the workspace up.
			rt := newReaperFenceRuntime(t)
			close(rt.fenceRelease)
			(&reaper{mgr: judge}).stopWorkspace(context.Background(), rt, ws, time.Nanosecond, 0)
			if rt.stops.Load() != 1 {
				t.Error("the workspace is still held after the bound")
			}
		})
	}
}

// A heartbeat that is stuck past the bound, with the release waiting behind it, extends nothing:
// neither the local count nor the shared row outlives the bound, then or once it comes unstuck.
func TestPresenceBoundOutlivesAStuckHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, ws, m := reaperLifecycleFixture(t)
		unblock := make(chan struct{})
		var calls atomic.Int32
		m.store = activityStore{Store: st, onActivity: func(context.Context) {
			if calls.Add(1) == 3 { // the registration, the heartbeat at 5 s, the one at 10 s
				<-unblock
			}
		}}
		start := time.Now()
		notAfter := start.Add(12 * time.Second)
		release, err := m.trackWorkspaceConnectionUntil(context.Background(), ws.ID, notAfter)
		if err != nil {
			t.Fatal(err)
		}
		held := func() (local, remote bool) {
			return m.conns.watched(ws.ID, presenceGrace, time.Now()), remotelyHeld(t, st, ws.ID, time.Now())
		}
		time.Sleep(11 * time.Second)
		if calls.Load() != 3 {
			t.Fatalf("%d presence writes by 11 s, want the third one stuck", calls.Load())
		}
		if local, remote := held(); !local || !remote {
			t.Errorf("before the bound: local=%v remote=%v, want both held", local, remote)
		}
		time.Sleep(time.Until(notAfter))
		released := make(chan struct{})
		go func() { release(); close(released) }()
		synctest.Wait()
		if local, remote := held(); local || remote {
			t.Errorf("at the bound, the release stuck: local=%v remote=%v, want neither held", local, remote)
		}
		time.Sleep(10 * time.Second)
		close(unblock)
		<-released
		if local, remote := held(); local || remote {
			t.Errorf("after the late release: local=%v remote=%v, want neither held", local, remote)
		}
		if got := connectedUntil(t, st, ws.ID); got != wslease.TS(notAfter) {
			t.Errorf("connected_until = %s, want the bound %s", got, wslease.TS(notAfter))
		}
		if n, _, _ := m.conns.snapshot(ws.ID); n != 0 {
			t.Errorf("%d connections registered after the release", n)
		}
	})
}

// Past the bound the lease is no longer renewed, even when nobody releases it; the release then
// writes its one activity record.
func TestPresenceBoundEndsTheHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, ws, m := reaperLifecycleFixture(t)
		var writes atomic.Int32
		m.store = activityStore{Store: st, activity: &writes}
		release, err := m.trackWorkspaceConnectionUntil(context.Background(), ws.ID, time.Now().Add(7*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if n := writes.Load(); n != 2 {
			t.Errorf("%d presence writes in a minute, want the registration and the heartbeat at 5 s", n)
		}
		release()
		if n := writes.Load(); n != 3 {
			t.Errorf("%d presence writes after the release, want 3", n)
		}
	})
}

// The bound is one connection's own: an unbounded connection beside it keeps its full lease, and
// a request that comes after the bound is not swallowed by the coalescing of the bounded write.
func TestPresenceBoundLeavesOtherActivityAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, ws, m := reaperLifecycleFixture(t)
		ctx := context.Background()
		release, err := m.trackWorkspaceConnectionUntil(ctx, ws.ID, time.Now().Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		time.Sleep(2 * time.Second)
		if err := m.touchWorkspace(ctx, ws.ID); err != nil {
			t.Fatal(err)
		}
		if got, want := connectedUntil(t, st, ws.ID), wslease.TS(time.Now().Add(workspacePresenceTTL)); got != want {
			t.Errorf("a request after the bound: connected_until = %s, want %s", got, want)
		}

		other, err := m.trackWorkspaceConnection(ctx, ws.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		defer other()
		again, err := m.trackWorkspaceConnectionUntil(ctx, ws.ID, time.Now().Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		defer again()
		time.Sleep(20 * time.Second)
		if !m.conns.watched(ws.ID, presenceGrace, time.Now()) || !remotelyHeld(t, st, ws.ID, time.Now()) {
			t.Error("the bound of one connection ended the hold of another")
		}
	})
}

// activityStore counts the writes of a Workspace's presence, or makes them wait.
type activityStore struct {
	store.Store
	activity *atomic.Int32
	// onActivity runs before the write and may wait.
	onActivity func(ctx context.Context)
}

func (s activityStore) RecordWorkspaceActivity(ctx context.Context, ws, lastSeen, connectedUntil, now string) (bool, error) {
	if s.activity != nil {
		s.activity.Add(1)
	}
	if s.onActivity != nil {
		s.onActivity(ctx)
	}
	return s.Store.RecordWorkspaceActivity(ctx, ws, lastSeen, connectedUntil, now)
}
