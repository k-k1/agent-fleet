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

// The run history wins over last_status for the same fire: the Agent's not-executed report turns a
// fired run into a failure after the fact, and only the run row records it.
func TestScheduleOutcomeReadsANotExecutedRun(t *testing.T) {
	st, ctx := newSchedTestStore(t)
	mid := realMembership(t, st, ctx)
	api := newScheduleAPI(&manager{store: st})
	mv := store.MembershipView{MembershipID: mid, TenantID: "default"}
	slot := time.Now().Add(-time.Minute).UTC().Truncate(time.Second).Format(time.RFC3339)
	firedAt := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	sch := store.Schedule{ID: "sch_ne", MembershipID: mid, TenantID: "default", SpecKind: "once", Spec: slot,
		SessionMode: "reuse", ReuseTarget: "s1", Prompt: "p", CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		LastRun: firedAt, LastStatus: "fired"}
	if err := st.CreateSchedule(ctx, sch); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendScheduleRun(ctx, store.ScheduleRun{ID: store.NewID(), ScheduleID: sch.ID, MembershipID: mid,
		FiredAt: firedAt, Slot: slot, Status: "fired", Session: "s1"}, 50); err != nil {
		t.Fatal(err)
	}
	if o := readOutcome(t, api, mv, sch.ID); o.Outcome != scheduleOutcomeFired {
		t.Fatalf("before the report: %+v", o)
	}
	rec := doJSON(api.runNotExecuted, mv, "POST", `{"session":"s1","slot":"`+slot+`","reason":"archived"}`, sch.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("not-executed: %d %s", rec.Code, rec.Body.String())
	}
	if o := readOutcome(t, api, mv, sch.ID); o.Outcome != scheduleOutcomeFailed {
		t.Fatalf("after the report: %+v", o)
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
	const ran, earlier = "2026-12-03T10:00:00Z", "2026-12-03T09:00:00Z"
	run := func(at, status string) *store.ScheduleRun { return &store.ScheduleRun{FiredAt: at, Status: status} }
	for _, c := range []struct {
		name string
		sch  store.Schedule
		last *store.ScheduleRun
		want string
	}{
		{"armed", store.Schedule{Enabled: true, NextRun: ran}, nil, scheduleOutcomePending},
		{"armed again after a fire", store.Schedule{Enabled: true, NextRun: ran, LastRun: earlier, LastStatus: "fired"}, run(earlier, "fired"), scheduleOutcomePending},
		{"paused before its fire", store.Schedule{}, nil, scheduleOutcomePaused},
		{"held for approval", store.Schedule{Enabled: true, NextRun: ran, ApprovalPending: true}, nil, scheduleOutcomePaused},
		{"fired", store.Schedule{LastRun: ran, LastStatus: "fired"}, run(ran, "fired"), scheduleOutcomeFired},
		{"fired, no run row yet", store.Schedule{LastRun: ran, LastStatus: "fired"}, nil, scheduleOutcomeFired},
		{"fired silent", store.Schedule{LastRun: ran, LastStatus: "fired"}, run(ran, store.ScheduleStatusFiredSilent), scheduleOutcomeFired},
		{"fired into a recreated session", store.Schedule{LastRun: ran, LastStatus: "fired_recreated"}, nil, scheduleOutcomeFired},
		{"not executed after the fire", store.Schedule{LastRun: ran, LastStatus: "fired"}, run(ran, "error:not executed: dropped"), scheduleOutcomeFailed},
		{"an older run row does not speak for the last fire", store.Schedule{LastRun: ran, LastStatus: "skipped_overlap"}, run(earlier, "fired"), scheduleOutcomeSkipped},
		{"no real firer", store.Schedule{LastRun: ran, LastStatus: "fired_noop"}, nil, scheduleOutcomeSkipped},
		{"stopped workspace, no wake", store.Schedule{LastRun: ran, LastStatus: "skipped_stopped"}, nil, scheduleOutcomeSkipped},
		{"held for a removed owner", store.Schedule{LastRun: ran, LastStatus: statusMembershipInactive}, nil, scheduleOutcomeSkipped},
		{"error", store.Schedule{LastRun: ran, LastStatus: "error:target missing"}, nil, scheduleOutcomeFailed},
		{"unknown status", store.Schedule{LastRun: ran, LastStatus: "something_new"}, nil, scheduleOutcomeFailed},
	} {
		if got := scheduleOutcomeOf(c.sch, c.last).Outcome; got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
