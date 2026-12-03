package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func readOutcome(t *testing.T, api scheduleAPI, mv store.MembershipView, id string) scheduleOutcomeDTO {
	t.Helper()
	rec := doTokenJSON(api.outcome, mv, "GET", "", id)
	if rec.Code != http.StatusOK {
		t.Fatalf("outcome %s: %d %s", id, rec.Code, rec.Body.String())
	}
	var d scheduleOutcomeDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("outcome body: %v %s", err, rec.Body.String())
	}
	return d
}

// A usage-limit booking reads pending until the scheduler has recorded its fire, also once its time
// has passed and while a fire is inside the retry window, and then carries the run's result (#5693).
func TestScheduleOutcomeFollowsALimitResumeBooking(t *testing.T) {
	st, ctx := newSchedTestStore(t)
	mid := realMembership(t, st, ctx)
	api := newScheduleAPI(&manager{store: st})
	mv := store.MembershipView{MembershipID: mid, TenantID: "default"}
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)

	book := func(session string) string {
		t.Helper()
		b, _ := json.Marshal(limitResumeIn{Session: session, ResumeAt: at.Format(time.RFC3339), AgentKind: "claude", Locale: "en"})
		rec := doTokenJSON(api.createLimitResume, mv, "POST", string(b), "")
		if rec.Code != http.StatusCreated {
			t.Fatalf("book %s: %d %s", session, rec.Code, rec.Body.String())
		}
		var d scheduleDTO
		_ = json.Unmarshal(rec.Body.Bytes(), &d)
		return d.ID
	}
	fired, skipped, failed := book("s1"), book("s2"), book("s3")

	if o := readOutcome(t, api, mv, fired); o.Outcome != scheduleOutcomePending || o.NextRun != at.Format(time.RFC3339) || o.Status != "" {
		t.Fatalf("before its time: %+v", o)
	}
	// Past its time inside the retry window (the fire was attempted, nothing recorded): still pending.
	ff := &fakeFirer{err: retryableFireErr(errTest("agent not ready"))}
	newScheduler(st, ff, time.Minute).tickAt(ctx, at.Add(30*time.Second))
	if len(ff.fired) != 3 {
		t.Fatalf("fired %v, want all three attempted", ff.fired)
	}
	for _, id := range []string{fired, skipped, failed} {
		if o := readOutcome(t, api, mv, id); o.Outcome != scheduleOutcomePending {
			t.Fatalf("in flight %s: %+v", id, o)
		}
	}

	// One fire per row, each with its own result.
	for id, status := range map[string]string{fired: "fired", skipped: "skipped_overlap", failed: "error:tmux_failed"} {
		row, _, _ := st.GetSchedule(ctx, id)
		newScheduler(st, &fakeFirer{status: status}, time.Minute).fireOne(ctx, row, at.Add(90*time.Second))
	}
	want := map[string]string{fired: scheduleOutcomeFired, skipped: scheduleOutcomeSkipped, failed: scheduleOutcomeFailed}
	for id, w := range want {
		o := readOutcome(t, api, mv, id)
		if o.Outcome != w || o.FiredAt == "" || o.NextRun != "" {
			t.Fatalf("%s after its fire: %+v, want %s", id, o, w)
		}
	}
	if o := readOutcome(t, api, mv, fired); o.Status != "fired" {
		t.Fatalf("status of the fired run: %+v", o)
	}
}

// The run history does not move the outcome: a not-executed report (the Agent's own) rewrites only
// the run row, and the outcome stays the CP's account of the fire.
func TestScheduleOutcomeIgnoresTheRunHistory(t *testing.T) {
	st, ctx := newSchedTestStore(t)
	mid := realMembership(t, st, ctx)
	api := newScheduleAPI(&manager{store: st})
	mv := store.MembershipView{MembershipID: mid, TenantID: "default"}
	slot := time.Now().Add(-time.Minute).UTC().Truncate(time.Second).Format(time.RFC3339)
	firedAt := time.Now().Add(-30 * time.Second).UTC().Truncate(time.Second).Format(time.RFC3339)
	sch := store.Schedule{ID: "sch_ne", MembershipID: mid, TenantID: "default", SpecKind: "once", Spec: slot,
		SessionMode: "reuse", ReuseTarget: "s1", Prompt: "p", CreatedAt: firedAt, UpdatedAt: firedAt,
		LastRun: firedAt, LastStatus: "fired"}
	if err := st.CreateSchedule(ctx, sch); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendScheduleRun(ctx, store.ScheduleRun{ID: store.NewID(), ScheduleID: sch.ID, MembershipID: mid,
		FiredAt: firedAt, Slot: slot, Status: "fired", Session: "s1"}, 50); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(api.runNotExecuted, mv, "POST", `{"session":"s1","slot":"`+slot+`","reason":"archived"}`, sch.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("not-executed: %d %s", rec.Code, rec.Body.String())
	}
	if o := readOutcome(t, api, mv, sch.ID); o.Outcome != scheduleOutcomeFired || o.Status != "fired" || o.FiredAt != firedAt {
		t.Fatalf("after the report: %+v", o)
	}
}

// A booking a person fired early (run-now), re-armed and then paused is paused, not the early
// fire's result: the row changed after that run.
func TestScheduleOutcomeRearmedThenPaused(t *testing.T) {
	st, ctx := newSchedTestStore(t)
	mid := realMembership(t, st, ctx)
	api := newScheduleAPI(&manager{store: st})
	mv := store.MembershipView{MembershipID: mid, TenantID: "default"}
	b, _ := json.Marshal(limitResumeIn{Session: "s1", ResumeAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), AgentKind: "claude", Locale: "en"})
	rec := doTokenJSON(api.createLimitResume, mv, "POST", string(b), "")
	var d scheduleDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	if rec := doJSON(api.runNow, mv, "POST", "", d.ID); rec.Code != http.StatusOK {
		t.Fatalf("run-now: %d %s", rec.Code, rec.Body.String())
	}
	row, _, _ := st.GetSchedule(ctx, d.ID)
	// Fired a few seconds back, so the person's writes below land in a later second.
	newScheduler(st, &fakeFirer{status: "skipped_overlap"}, time.Minute).fireOne(ctx, row, time.Now().Add(-5*time.Second))
	if o := readOutcome(t, api, mv, d.ID); o.Outcome != scheduleOutcomeSkipped {
		t.Fatalf("after the early fire: %+v", o)
	}
	if rec := doJSON(api.resume, mv, "POST", "", d.ID); rec.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body.String())
	}
	if o := readOutcome(t, api, mv, d.ID); o.Outcome != scheduleOutcomePending {
		t.Fatalf("re-armed: %+v", o)
	}
	if rec := doJSON(api.pause, mv, "POST", "", d.ID); rec.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", rec.Code, rec.Body.String())
	}
	if o := readOutcome(t, api, mv, d.ID); o.Outcome != scheduleOutcomePaused || o.Status != "" {
		t.Fatalf("paused after the re-arm: %+v", o)
	}
}

// A CP with no scheduler says so next to a pending row, which would otherwise wait forever.
func TestScheduleOutcomeSchedulerOff(t *testing.T) {
	api, _, mv := newSchedAPITest(t)
	old := schedulerRunning
	t.Cleanup(func() { schedulerRunning = old })
	b, _ := json.Marshal(limitResumeIn{Session: "s1", ResumeAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339), AgentKind: "claude"})
	rec := doTokenJSON(api.createLimitResume, mv, "POST", string(b), "")
	var d scheduleDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	for _, on := range []bool{false, true} {
		schedulerRunning = on
		if o := readOutcome(t, api, mv, d.ID); o.Outcome != scheduleOutcomePending || o.SchedulerOff == on {
			t.Fatalf("scheduler running=%v: %+v", on, o)
		}
	}
}

// Someone else's schedule, a missing one and the watch engine's hidden wake row all answer 404
// not_found, the code the Agent tells apart from a CP that lacks the route.
func TestScheduleOutcomeNotFound(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	now := store.NowTS()
	for _, s := range []store.Schedule{
		{ID: "sch_other", MembershipID: "m2", TenantID: "default", SpecKind: "once", Spec: now, SessionMode: "reuse", ReuseTarget: "s1", Prompt: "p", Enabled: true, NextRun: now, CreatedAt: now, UpdatedAt: now},
		{ID: "sch_wake", MembershipID: mv.MembershipID, TenantID: "default", SpecKind: "once", Spec: now, SessionMode: scheduleModeWake, Enabled: true, NextRun: now, CreatedAt: now, UpdatedAt: now},
	} {
		if err := api.store.CreateSchedule(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"sch_other", "sch_wake", "sch_missing"} {
		rec := doTokenJSON(api.outcome, mv, "GET", "", id)
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusNotFound || body.Error.Code != "not_found" {
			t.Fatalf("%s: %d %s", id, rec.Code, rec.Body.String())
		}
	}
}

func TestScheduleOutcomeOf(t *testing.T) {
	const ran, earlier, later = "2026-12-03T10:00:00Z", "2026-12-03T09:00:00Z", "2026-12-03T10:00:05Z"
	done := func(status string) store.Schedule {
		return store.Schedule{LastRun: ran, LastStatus: status, UpdatedAt: ran}
	}
	for _, c := range []struct {
		name string
		sch  store.Schedule
		want string
	}{
		{"armed", store.Schedule{Enabled: true, NextRun: ran}, scheduleOutcomePending},
		{"armed again after a fire", store.Schedule{Enabled: true, NextRun: ran, LastRun: earlier, LastStatus: "fired", UpdatedAt: later}, scheduleOutcomePending},
		{"paused before its fire", store.Schedule{UpdatedAt: later}, scheduleOutcomePaused},
		{"held for approval", store.Schedule{Enabled: true, NextRun: ran, ApprovalPending: true}, scheduleOutcomePaused},
		{"changed by a person after its fire", store.Schedule{LastRun: ran, LastStatus: "fired", UpdatedAt: later}, scheduleOutcomePaused},
		{"fired", done("fired"), scheduleOutcomeFired},
		{"fired into a recreated session", done("fired_recreated"), scheduleOutcomeFired},
		{"no real firer", done("fired_noop"), scheduleOutcomeSkipped},
		{"stopped workspace, no wake", done("skipped_stopped"), scheduleOutcomeSkipped},
		{"held for a removed owner", done(statusMembershipInactive), scheduleOutcomeSkipped},
		{"error", done("error:target missing"), scheduleOutcomeFailed},
		{"unknown status", done("something_new"), scheduleOutcomeFailed},
	} {
		if got := scheduleOutcomeOf(c.sch).Outcome; got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
