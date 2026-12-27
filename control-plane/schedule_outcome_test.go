package main

import (
	"context"
	"encoding/json"
	"fmt"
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
	// The fire's stamp is no earlier than the person's writes below: compared by time, they would
	// read as older than the fire.
	newScheduler(st, &fakeFirer{status: "skipped_overlap"}, time.Minute).fireOne(ctx, row, time.Now().Add(time.Second))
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

// An edit that arms nothing leaves a finished booking's result: an empty token PATCH, a member's
// new label, and a token edit the member then approves, all after the fire. The later ones
// move updated_at past last_run, which is what a time comparison would have read as paused; the
// empty one leaves it, because it changes nothing that runs.
func TestScheduleOutcomeKeepsTheResultAcrossAnEditThatArmsNothing(t *testing.T) {
	st, ctx := newSchedTestStore(t)
	mid := realMembership(t, st, ctx)
	api := newScheduleAPI(&manager{store: st})
	mv := store.MembershipView{MembershipID: mid, TenantID: "default"}
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	b, _ := json.Marshal(limitResumeIn{Session: "s1", ResumeAt: at.Format(time.RFC3339), AgentKind: "claude", Locale: "en"})
	rec := doTokenJSON(api.createLimitResume, mv, "POST", string(b), "")
	var d scheduleDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	row, _, _ := st.GetSchedule(ctx, d.ID)
	newScheduler(st, &fakeFirer{status: "skipped_overlap"}, time.Minute).fireOne(ctx, row, time.Now().Add(-time.Minute))
	stillSkipped := func(step string, moved bool) {
		t.Helper()
		got, _, _ := st.GetSchedule(ctx, d.ID)
		if (got.UpdatedAt > got.LastRun) != moved {
			t.Fatalf("%s: updated_at %s, last_run %s: past it = %v, want %v", step, got.UpdatedAt, got.LastRun, !moved, moved)
		}
		if o := readOutcome(t, api, mv, d.ID); o.Outcome != scheduleOutcomeSkipped {
			t.Fatalf("%s: %+v", step, o)
		}
	}
	if rec := doTokenJSON(api.update, mv, "PATCH", `{}`, d.ID); rec.Code != http.StatusOK {
		t.Fatalf("empty token PATCH: %d %s", rec.Code, rec.Body.String())
	}
	stillSkipped("an empty token PATCH", false)
	if rec := consolePatch(api, mv, `{"spec_label":"mine"}`, d.ID); rec.Code != http.StatusOK {
		t.Fatalf("label edit: %d %s", rec.Code, rec.Body.String())
	}
	stillSkipped("a label edit", true)
	if rec := doTokenJSON(api.update, mv, "PATCH", `{"spec_label":"theirs"}`, d.ID); rec.Code != http.StatusOK {
		t.Fatalf("token label edit: %d %s", rec.Code, rec.Body.String())
	}
	if got, _, _ := st.GetSchedule(ctx, d.ID); !got.ApprovalPending || got.Enabled {
		t.Fatalf("the token edit is not held, or armed the row: %+v", got)
	}
	stillSkipped("a held token edit", true)
	if rec := approveCurrent(api, mv, d.ID); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	stillSkipped("its approval", true)
}

// The same instant for the fire, the resume and the pause, through the store: a comparison of time
// stamps cannot order them, the flag does.
func TestScheduleOutcomeSameSecondRearmAndPause(t *testing.T) {
	st, ctx := newSchedTestStore(t)
	const ts = "2026-12-03T10:00:00Z"
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	sch := store.Schedule{ID: "sch_same", MembershipID: "m1", TenantID: "default", SpecKind: "once", Spec: future,
		SessionMode: "reuse", ReuseTarget: "s1", Prompt: "p", Enabled: true, NextRun: ts, CreatedAt: ts, UpdatedAt: ts}
	if err := st.CreateSchedule(ctx, sch); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordScheduleFire(ctx, sch.ID, sch.Arm(), ts, "skipped_overlap", "", false, ts); err != nil {
		t.Fatal(err)
	}
	got, _, _ := st.GetSchedule(ctx, sch.ID)
	if o := scheduleOutcomeOf(got); o.Outcome != scheduleOutcomeSkipped {
		t.Fatalf("after the fire: %+v", o)
	}
	_ = st.SetScheduleEnabled(ctx, sch.ID, "m1", true, future, ts)
	_ = st.SetScheduleEnabled(ctx, sch.ID, "m1", false, "", ts)
	got, _, _ = st.GetSchedule(ctx, sch.ID)
	if got.UpdatedAt != got.LastRun {
		t.Fatalf("stamps differ: %s %s", got.UpdatedAt, got.LastRun)
	}
	if o := scheduleOutcomeOf(got); o.Outcome != scheduleOutcomePaused {
		t.Fatalf("re-armed and paused in the fire's second: %+v", o)
	}
}

// Every write that arms a row sets rearmed_after_run, a disarming or neutral write leaves it, and
// the scheduler's record of a run (or of a hold for a removed owner) clears it.
// On both dialects (archiveDialects).
func TestScheduleRearmedAfterRunWrites(t *testing.T) {
	eachStoreDialect(t, testScheduleRearmedAfterRunWrites)
}

func testScheduleRearmedAfterRunWrites(t *testing.T, st *store.SQL) {
	ctx := context.Background()
	const mid = "m1"
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	ran := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	n := 0
	fresh := func(mut func(*store.Schedule)) store.Schedule {
		t.Helper()
		n++
		sc := store.Schedule{ID: fmt.Sprintf("sch_%d", n), MembershipID: mid, TenantID: "default", SpecKind: "once", Spec: future,
			SessionMode: "reuse", ReuseTarget: "s1", Prompt: "p", CreatedAt: ran, UpdatedAt: ran, LastRun: ran, LastStatus: "fired"}
		if mut != nil {
			mut(&sc)
		}
		if err := st.CreateSchedule(ctx, sc); err != nil {
			t.Fatal(err)
		}
		got, _, _ := st.GetSchedule(ctx, sc.ID)
		return got
	}
	flag := func(id string) bool {
		t.Helper()
		got, _, _ := st.GetSchedule(ctx, id)
		return got.RearmedAfterRun
	}
	check := func(name, id string, want bool) {
		t.Helper()
		if got := flag(id); got != want {
			t.Errorf("%s: rearmed_after_run=%v, want %v", name, got, want)
		}
	}
	now := store.NowTS()

	sc := fresh(nil)
	_ = st.SetScheduleEnabled(ctx, sc.ID, mid, false, "", now)
	check("pause of a finished row", sc.ID, false)
	_ = st.SetScheduleEnabled(ctx, sc.ID, mid, true, future, now)
	check("resume", sc.ID, true)
	_ = st.SetScheduleEnabled(ctx, sc.ID, mid, false, "", now)
	check("pause after the resume", sc.ID, true)
	cur, _, _ := st.GetSchedule(ctx, sc.ID)
	_, _ = st.RecordScheduleFire(ctx, sc.ID, cur.Arm(), now, "fired", "", false, now)
	check("a recorded run", sc.ID, false)

	sc = fresh(nil)
	_ = st.MarkManualFirePending(ctx, sc.ID, mid, store.ScheduleOriginConsole, now, now)
	check("run-now", sc.ID, true)

	sc = fresh(func(s *store.Schedule) { s.Enabled, s.NextRun = true, future })
	_ = st.SetScheduleEnabled(ctx, sc.ID, mid, true, future, now)
	check("a resume that keeps an armed row's next run", sc.ID, false)
	armed, _, _ := st.GetSchedule(ctx, sc.ID)
	armed.UpdatedAt = now
	if err := st.UpdateSchedule(ctx, armed, armed.Arm()); err != nil {
		t.Fatal(err)
	}
	check("an edit that keeps an armed row's next run", sc.ID, false)
	armed, _, _ = st.GetSchedule(ctx, sc.ID)
	from := armed.Arm()
	armed.NextRun = time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339)
	if err := st.UpdateSchedule(ctx, armed, from); err != nil {
		t.Fatal(err)
	}
	check("an edit that moves an armed row's next run", sc.ID, true)

	sc = fresh(func(s *store.Schedule) { s.ApprovalPending = true })
	if ok, err := st.ApproveSchedule(ctx, sc.ID, mid, sc.Generation, "", now); !ok || err != nil {
		t.Fatalf("approve disabled: %v %v", ok, err)
	}
	check("an approval that leaves it disabled", sc.ID, false)

	sc = fresh(func(s *store.Schedule) { s.Enabled, s.NextRun, s.ApprovalPending = true, future, true })
	if ok, err := st.ApproveSchedule(ctx, sc.ID, mid, sc.Generation, future, now); !ok || err != nil {
		t.Fatalf("approve: %v %v", ok, err)
	}
	check("approval", sc.ID, true)

	sc = fresh(func(s *store.Schedule) { s.Enabled, s.NextRun = true, future })
	later := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	moved := sc
	moved.ID, moved.Spec, moved.NextRun = "sch_new", later, later
	got, created, err := st.BookLimitResume(ctx, moved, func(s store.Schedule) bool { return s.ID == sc.ID }, nil)
	if err != nil || created || got.ID != sc.ID || got.NextRun != later {
		t.Fatalf("move: id=%q next_run=%q created=%v err=%v", got.ID, got.NextRun, created, err)
	}
	check("a moved time", sc.ID, true)

	sc = fresh(nil)
	edit := sc
	edit.SpecLabel, edit.UpdatedAt = "renamed", now
	if err := st.UpdateSchedule(ctx, edit, edit.Arm()); err != nil {
		t.Fatal(err)
	}
	check("an edit that arms nothing", sc.ID, false)
	edit, _, _ = st.GetSchedule(ctx, sc.ID)
	from = edit.Arm()
	edit.Enabled, edit.NextRun, edit.UpdatedAt = true, future, now
	if err := st.UpdateSchedule(ctx, edit, from); err != nil {
		t.Fatal(err)
	}
	check("an edit that arms it", sc.ID, true)

	sc = fresh(func(s *store.Schedule) { s.LastRun, s.LastStatus = "", "" })
	_ = st.SetScheduleEnabled(ctx, sc.ID, mid, true, ran, now)
	check("armed before any run", sc.ID, true)
	if held, err := st.HoldScheduleForRemoval(ctx, sc.ID, ran, now, statusMembershipInactive, now); err != nil || !held {
		t.Fatalf("hold: %v %v", held, err)
	}
	check("a hold for a removed owner", sc.ID, false)
	if ok, err := st.ResumeScheduleHeldByRemoval(ctx, sc.ID, mid, future, now); err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	check("a restore", sc.ID, true)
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
		{"armed again and stopped after its fire", store.Schedule{LastRun: ran, LastStatus: "fired", RearmedAfterRun: true}, scheduleOutcomePaused},
		{"edited after its fire, nothing armed", store.Schedule{LastRun: ran, LastStatus: "fired", UpdatedAt: later}, scheduleOutcomeFired},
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
