package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func withScheduler(t *testing.T, on bool) {
	t.Helper()
	prev := schedulerRunning
	schedulerRunning = on
	t.Cleanup(func() { schedulerRunning = prev })
}

func TestRunningWakeHoldsAgainstIdleStopButNotExplicitStop(t *testing.T) {
	ctx := context.Background()
	_, ws, mgr := reaperLifecycleFixture(t)
	rt := newReaperFenceRuntime(t)
	rp := &reaper{mgr: mgr}
	done := make(chan struct{})
	go func() {
		rp.stopWorkspace(ctx, rt, ws, time.Second, 0)
		close(done)
	}()
	select {
	case <-rt.fenceEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("idle stop did not reach its fence")
	}
	f := &wakeFirer{cp: newScheduleCP(mgr), settle: 2 * time.Second}
	t.Cleanup(f.waitReleases)
	res := &resolved{ws: ws, rt: rt, mv: store.MembershipView{MembershipID: ws.MembershipID}}
	status, session, err := f.fireResolved(ctx, scheduleWorkspaceOf(res), store.Schedule{WakePolicy: "wake"}, time.Now(), true)
	if err != nil || status != statusWakeRunning || session != "" {
		t.Fatalf("wake = %q, %q, %v", status, session, err)
	}
	close(rt.fenceRelease)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("idle stop did not finish")
	}
	if rt.stops.Load() != 0 {
		t.Fatal("idle stop interrupted the wake")
	}
	manualRT := newReaperFenceRuntime(t)
	close(manualRT.fenceRelease)
	res.rt = manualRT
	rec := httptest.NewRecorder()
	workspaceAPI{mgr: mgr}.stop(rec, httptest.NewRequest(http.MethodPost, "/stop", nil), res)
	if rec.Code != http.StatusOK || manualRT.stops.Load() != 1 {
		t.Fatalf("explicit stop: status=%d stops=%d body=%s", rec.Code, manualRT.stops.Load(), rec.Body.String())
	}
}

func wakeAt(d time.Duration) string {
	return `{"at":"` + time.Now().UTC().Add(d).Format(time.RFC3339) + `"}`
}

func createWakeID(t *testing.T, api scheduleAPI, mv store.MembershipView, d time.Duration) string {
	t.Helper()
	rec := doJSON(api.createWake, mv, "POST", wakeAt(d), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("createWake -> %d %s", rec.Code, rec.Body.String())
	}
	var out struct{ ID string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.ID == "" {
		t.Fatalf("no id in %s", rec.Body.String())
	}
	return out.ID
}

// ADR 0133 §7: where the scheduler does not run, a wake is refused and nothing is stored.
func TestCreateWakeRefusedWithoutScheduler(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	withScheduler(t, false)
	rec := doJSON(api.createWake, mv, "POST", wakeAt(time.Hour), "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "scheduler_disabled") {
		t.Fatalf("createWake without a scheduler -> %d %s, want 409 scheduler_disabled", rec.Code, rec.Body.String())
	}
	if rows, _ := api.store.ListSchedules(ctx, mv.MembershipID); len(rows) != 0 {
		t.Fatalf("a refused wake left %d rows", len(rows))
	}
}

func TestCreateWakeValidatesInstant(t *testing.T) {
	api, _, mv := newSchedAPITest(t)
	withScheduler(t, true)
	for name, body := range map[string]string{
		"past":   wakeAt(-time.Minute),
		"far":    wakeAt(40 * 24 * time.Hour),
		"edge":   wakeAt(30*24*time.Hour + time.Hour), // the engine's own limit is 30 days
		"empty":  `{}`,
		"junk":   `{"at":"tomorrow"}`,
		"notobj": `[]`,
	} {
		if rec := doJSON(api.createWake, mv, "POST", body, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s -> %d, want 400", name, rec.Code)
		}
	}
}

// The hidden target must not reach the member: not the list, and no by-id handler.
func TestWakeTargetIsHiddenFromTheScheduleAPI(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	withScheduler(t, true)
	id := createWakeID(t, api, mv, time.Hour)
	if rows, _ := api.store.ListSchedules(ctx, mv.MembershipID); len(rows) != 1 {
		t.Fatalf("the wake row should be stored, got %d rows", len(rows))
	}

	visible := doJSON(api.create, mv, "POST", `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"p"}`, "")
	if visible.Code != http.StatusCreated {
		t.Fatalf("create -> %d", visible.Code)
	}
	lr := doJSON(api.list, mv, "GET", "", "")
	var got []scheduleDTO
	_ = json.Unmarshal(lr.Body.Bytes(), &got)
	if len(got) != 1 || got[0].ID == id || strings.Contains(lr.Body.String(), id) {
		t.Fatalf("list leaks the wake target: %s", lr.Body.String())
	}

	handlers := map[string]func(http.ResponseWriter, *http.Request, store.MembershipView){
		"update": api.update, "delete": api.delete, "pause": api.pause, "resume": api.resume,
		"runNow": api.runNow, "runs": api.runs, "runNotExecuted": api.runNotExecuted, "runSilent": api.runSilent,
	}
	for name, h := range handlers {
		if rec := doJSON(h, mv, "POST", `{"prompt":"x","session":"s","slot":"2026-01-01T00:00:00Z"}`, id); rec.Code != http.StatusNotFound {
			t.Errorf("%s on a wake id -> %d, want 404", name, rec.Code)
		}
	}
	if row, ok, _ := api.store.GetSchedule(ctx, id); !ok || !row.Enabled {
		t.Fatal("a refused by-id call changed the wake row")
	}
}

// A member cannot make or convert a schedule into the hidden target.
func TestScheduleAPIRefusesWakeSessionMode(t *testing.T) {
	api, _, mv := newSchedAPITest(t)
	rec := doJSON(api.create, mv, "POST", `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"p","session_mode":"wake"}`, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("create with session_mode wake -> %d %s", rec.Code, rec.Body.String())
	}
	ok := doJSON(api.create, mv, "POST", `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"p"}`, "")
	var dto scheduleDTO
	_ = json.Unmarshal(ok.Body.Bytes(), &dto)
	if up := consolePatch(api, mv, `{"session_mode":"wake"}`, dto.ID); up.Code != http.StatusBadRequest {
		t.Fatalf("patching a schedule into wake -> %d %s", up.Code, up.Body.String())
	}
}

func TestDeleteWakeIsIdempotentAndScoped(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	withScheduler(t, true)
	id := createWakeID(t, api, mv, time.Hour)

	other := store.MembershipView{MembershipID: "m2", TenantID: "default"}
	if rec := doJSON(api.deleteWake, other, "DELETE", "", id); rec.Code != http.StatusNotFound {
		t.Fatalf("another member deleting the wake -> %d, want 404", rec.Code)
	}
	if rec := doJSON(api.deleteWake, mv, "DELETE", "", id); rec.Code != http.StatusOK {
		t.Fatalf("delete -> %d", rec.Code)
	}
	if rec := doJSON(api.deleteWake, mv, "DELETE", "", id); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete -> %d, want 404 (the Agent reads it as already gone)", rec.Code)
	}

	// The wake route cannot be used to delete an ordinary schedule.
	vis := doJSON(api.create, mv, "POST", `{"spec_kind":"cron","spec":"0 9 * * *","prompt":"p"}`, "")
	var dto scheduleDTO
	_ = json.Unmarshal(vis.Body.Bytes(), &dto)
	if rec := doJSON(api.deleteWake, mv, "DELETE", "", dto.ID); rec.Code != http.StatusNotFound {
		t.Fatalf("deleteWake on an ordinary schedule -> %d, want 404", rec.Code)
	}
	if _, ok, _ := api.store.GetSchedule(ctx, dto.ID); !ok {
		t.Fatal("deleteWake removed an ordinary schedule")
	}
}

func TestCreateWakeLimit(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	withScheduler(t, true)
	now := time.Now().UTC()
	future := now.Add(time.Hour).Format(time.RFC3339)
	wake := store.Schedule{
		MembershipID: mv.MembershipID, TenantID: mv.TenantID, SpecKind: "once", Spec: future,
		TZ: "UTC", SessionMode: scheduleModeWake, Enabled: true, NextRun: future,
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}
	for i := 0; i < maxWakesPerMembership-2; i++ {
		wake.ID = fmt.Sprintf("wake-%d", i)
		if err := api.store.CreateSchedule(ctx, wake); err != nil {
			t.Fatal(err)
		}
	}

	wake.Spec = now.Add(-time.Minute).Format(time.RFC3339)
	wake.NextRun = wake.Spec
	for _, attempt := range []struct{ id, status, nextRun string }{
		{id: "spent", status: statusWakeFired},
		{id: "retry", status: "skipped_quota", nextRun: now.Add(time.Minute).Format(time.RFC3339)},
	} {
		wake.ID = attempt.id
		if err := api.store.CreateSchedule(ctx, wake); err != nil {
			t.Fatal(err)
		}
		// Leave the disarmed row in place as if cleanup after recording the attempt failed.
		if ok, err := api.store.RecordWakeAttempt(ctx, wake, now.Format(time.RFC3339), attempt.status, attempt.nextRun, nil); err != nil || !ok {
			t.Fatalf("record %s attempt: updated=%v err=%v", attempt.id, ok, err)
		}
	}
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	body := wakeAt(time.Hour)
	for range 2 {
		go func() {
			<-start
			results <- doJSON(api.createWake, mv, "POST", body, "")
		}()
	}
	close(start)
	created, refused := <-results, <-results
	if created.Code != http.StatusCreated {
		created, refused = refused, created
	}
	if created.Code != http.StatusCreated || refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "too_many_wakes") {
		t.Fatalf("concurrent registrations with one slot left -> %d %s and %d %s, want 201 and 409 too_many_wakes",
			created.Code, created.Body.String(), refused.Code, refused.Body.String())
	}
}

func TestSchedulerFiresWakeOnceAndDeletesIt(t *testing.T) {
	for _, tc := range []struct {
		status string
		notify bool
		reason string
	}{
		{status: statusWakeFired},
		{status: statusWakeRunning},
		{status: statusWakeCancelled},
		{status: statusMembershipInactive},
		{status: "error: runtime details", notify: true},
		{status: "skipped_quota", notify: true, reason: "quota"},
		{status: "skipped_stopped", notify: true, reason: "workspace_busy"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			st, ctx := newSchedTestStore(t)
			mid := realMembership(t, st, ctx)
			sc := store.Schedule{
				ID: "sch_w", MembershipID: mid, TenantID: "default", SpecKind: "once", Spec: "2000-01-01T00:00:00Z",
				TZ: "UTC", SessionMode: scheduleModeWake, WakePolicy: "wake", Enabled: true,
				NextRun: "2000-01-01T00:00:00Z", CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
			}
			if err := st.CreateSchedule(ctx, sc); err != nil {
				t.Fatal(err)
			}
			ff := &fakeFirer{status: tc.status}
			sched := newScheduler(st, ff, time.Minute)
			sched.tick(ctx)
			sched.tick(ctx)
			if len(ff.fired) != 1 {
				t.Fatalf("fired %v, want exactly once", ff.fired)
			}
			if _, ok, _ := st.GetSchedule(ctx, "sch_w"); ok {
				t.Fatal("the spent wake row was not deleted")
			}
			if runs, err := st.ListScheduleRuns(ctx, "sch_w", mid, 10); err != nil || len(runs) != 0 {
				t.Fatalf("wake run history: %+v, err=%v", runs, err)
			}
			if tc.notify {
				assertWakeNotifications(t, st, sc, tc.reason)
			} else {
				assertWakeNotifications(t, st, sc)
			}
		})
	}
}

func assertWakeNotifications(t *testing.T, st *store.SQL, wake store.Schedule, reasons ...string) {
	t.Helper()
	notes, err := st.ListNotifications(t.Context(), wake.MembershipID, "", 10)
	if err != nil || len(notes) != len(reasons) {
		t.Fatalf("wake notifications = %+v, want %d, err=%v", notes, len(reasons), err)
	}
	for i, want := range reasons {
		n := notes[i]
		if n.Kind != "watch-wake-failed" || n.TargetType != "workspace" || n.TargetID != "" ||
			n.EventID != "watch-wake-failed:"+wake.ID {
			t.Fatalf("unexpected notification: %+v", n)
		}
		var payload map[string]string
		if err := json.Unmarshal([]byte(n.Payload), &payload); err != nil || len(payload) != 2 ||
			payload["at"] != wake.Spec || payload["reason"] != want {
			t.Fatalf("wake notification payload = %s, want original time %s and reason %q, err=%v", n.Payload, wake.Spec, want, err)
		}
	}
}

// The firer must not judge a wake row by the kind or route a session schedule carries, nor
// start a session for it: the row of a removed member is refused as inactive, not as a bad kind.
func TestWakeFireSkipsSessionChecks(t *testing.T) {
	st, ctx := newSchedTestStore(t)
	f := &wakeFirer{cp: scheduleCPOn(st)}
	status, session, err := f.fire(ctx, store.Schedule{ID: "s", MembershipID: "m_gone", SessionMode: scheduleModeWake,
		WakePolicy: "wake", AgentKind: "no-such-kind", Route: "vertex", RouteConnection: "c1"}, time.Now())
	if err != nil || status != statusMembershipInactive || session != "" {
		t.Fatalf("fire = %q, %q, %v; want %q with no error", status, session, err, statusMembershipInactive)
	}
}
