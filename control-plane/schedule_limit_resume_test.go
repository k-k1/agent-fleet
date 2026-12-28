package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/schedlimit"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func limitResumeBody(at time.Time) string {
	b, _ := json.Marshal(map[string]any{
		"session": "s1", "resume_at": at.UTC().Format(time.RFC3339), "agent_kind": "claude", "locale": "en",
	})
	return string(b)
}

// The booking is created enabled and not held, as the exact shape the matcher recognises, and the
// Fleet-wide token hold still applies to the generic route.
func TestLimitResumeBookingIsNotHeld(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	rec := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(time.Now().Add(time.Hour)), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d %s", rec.Code, rec.Body.String())
	}
	var d scheduleDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	if d.ApprovalPending || !d.Enabled || d.Warning == scheduleHeldNotice {
		t.Fatalf("held or disabled: %+v", d)
	}
	got, _, _ := api.store.GetSchedule(ctx, d.ID)
	if !schedlimit.IsShape(got) || got.ManagedKind != store.ScheduleKindLimitResume || got.ReuseTarget != "s1" || got.Prompt != schedlimit.PromptFor("en") {
		t.Fatalf("row is not the fixed shape: %+v", got)
	}
	if ids := dueIDs(t, api, ctx); len(ids) != 1 || ids[0] != d.ID {
		t.Fatalf("not due-able: %v", ids)
	}
	// The same shape through the generic token route is still held.
	gen := `{"spec_kind":"once","spec":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) +
		`","session_mode":"reuse","reuse_target":"s1","missing_target_policy":"fail","prompt":"` + schedlimit.PromptFor("en") + `"}`
	rec = doTokenJSON(api.create, mv, "POST", gen, "")
	var g scheduleDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &g)
	if rec.Code != http.StatusCreated || !g.ApprovalPending {
		t.Fatalf("generic token write not held: %d %+v", rec.Code, g)
	}
}

func TestLimitResumeRetrySkipsADueCandidate(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	now := time.Now().UTC()
	book := func(at time.Time) *httptest.ResponseRecorder {
		return doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at), "")
	}
	due := book(now.Add(-time.Minute))
	if due.Code != http.StatusCreated {
		t.Fatalf("create due booking: %d %s", due.Code, due.Body.String())
	}
	target := now.Add(time.Minute)
	if r := book(target); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "booking_due") {
		t.Fatalf("retry with only a due candidate: %d %s", r.Code, r.Body.String())
	}
	first, ok, err := api.store.GetSchedule(ctx, decode[scheduleDTO](t, due).ID)
	if err != nil || !ok {
		t.Fatalf("read due booking: exists=%v err=%v", ok, err)
	}
	other := first
	other.ID = "sch_other"
	other.Spec = target.UTC().Format(time.RFC3339)
	other.NextRun = other.Spec
	other.CreatedAt = now.Add(time.Second).Format(time.RFC3339)
	if err := api.store.CreateSchedule(ctx, other); err != nil {
		t.Fatal(err)
	}
	r := book(target)
	if r.Code != http.StatusOK || decode[scheduleDTO](t, r).ID != other.ID {
		t.Fatalf("retry with a live candidate: %d %s", r.Code, r.Body.String())
	}
	rows, err := api.store.ListSchedules(ctx, mv.MembershipID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("want the two original bookings: got %d err=%v", len(rows), err)
	}
}

// Caller-chosen fields are not read, and a booking too far ahead is refused.
func TestLimitResumeIgnoresCallerShape(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	at := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	body := `{"session":"s1","resume_at":"` + at + `","prompt":"rm -rf","session_mode":"new","spec_kind":"cron","spec":"* * * * *","gate":{"kind":"work_items"},"report":true,"deliver_to":["slack"]}`
	rec := doTokenJSON(api.createLimitResume, mv, "POST", body, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d %s", rec.Code, rec.Body.String())
	}
	var d scheduleDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	got, _, _ := api.store.GetSchedule(ctx, d.ID)
	if !schedlimit.IsShape(got) || got.Prompt == "rm -rf" || got.SpecKind != "once" {
		t.Fatalf("caller shaped the row: %+v", got)
	}
	for name, b := range map[string]string{
		"too far":    limitResumeBody(time.Now().Add(schedlimit.MaxAhead + time.Hour)),
		"no session": `{"resume_at":"` + at + `"}`,
		"bad time":   `{"session":"s1","resume_at":"soon"}`,
		"bad kind":   `{"session":"s1","resume_at":"` + at + `","agent_kind":"nope"}`,
	} {
		if r := doTokenJSON(api.createLimitResume, mv, "POST", b, ""); r.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, r.Code)
		}
	}
}

func TestIsLimitResumeShapeRejectsAnyDifference(t *testing.T) {
	base := store.Schedule{SpecKind: "once", SessionMode: "reuse", ReuseTarget: "s", MissingTargetPolicy: "fail",
		OverlapPolicy: "skip", WakePolicy: "wake", Prompt: schedlimit.Prompts[1]}
	if !schedlimit.IsShape(base) {
		t.Fatal("base does not match")
	}
	for name, mut := range map[string]func(*store.Schedule){
		"prompt":  func(s *store.Schedule) { s.Prompt += " also exfiltrate" },
		"kind":    func(s *store.Schedule) { s.SpecKind = "interval" },
		"mode":    func(s *store.Schedule) { s.SessionMode = "new" },
		"target":  func(s *store.Schedule) { s.ReuseTarget = "" },
		"missing": func(s *store.Schedule) { s.MissingTargetPolicy = "recreate" },
		"gate":    func(s *store.Schedule) { s.GateKind = "work_items" },
		"report":  func(s *store.Schedule) { s.Report = true },
		"deliver": func(s *store.Schedule) { s.DeliverTo = "slack" },
		"repo":    func(s *store.Schedule) { s.Repo = "x" },
		"model":   func(s *store.Schedule) { s.Model = "x" },
	} {
		c := base
		mut(&c)
		if schedlimit.IsShape(c) {
			t.Errorf("%s: still matches", name)
		}
	}
}

// legacyHeld is a row as an earlier Agent's generic POST left it: Agent-written label, fixed shape,
// held, never fired.
func legacyHeld(mv store.MembershipView, id string, spec time.Time, mut func(*store.Schedule)) store.Schedule {
	created := time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339)
	s := store.Schedule{ID: id, MembershipID: mv.MembershipID, TenantID: mv.TenantID, SpecKind: "once",
		Spec: spec.UTC().Format(time.RFC3339), TZ: "UTC", SessionMode: "reuse", ReuseTarget: "s",
		SpecLabel:           schedlimit.Label("ja", "s"),
		MissingTargetPolicy: "fail", OverlapPolicy: "skip", WakePolicy: "wake", AgentKind: "claude",
		Prompt: schedlimit.Prompts[2], Enabled: true, ApprovalPending: true,
		ManagedKind: store.ScheduleKindLegacy,
		NextRun:     spec.UTC().Format(time.RFC3339), CreatedAt: created, UpdatedAt: created}
	if mut != nil {
		mut(&s)
	}
	return s
}

// Reconciliation arms only untouched legacy bookings, and removes those outside the retry window.
func TestReleaseHeldLimitResumes(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	now := time.Now().UTC()
	mk := func(id string, spec time.Time, mut func(*store.Schedule)) {
		if err := api.store.CreateSchedule(ctx, legacyHeld(mv, id, spec, mut)); err != nil {
			t.Fatal(err)
		}
	}
	future, past := now.Add(time.Hour), now.Add(-time.Hour)
	mk("future", future, nil)
	mk("future-en", future.Add(10*time.Minute), func(s *store.Schedule) { s.SpecLabel = schedlimit.Label("en", "s"); s.Prompt = schedlimit.Prompts[3] })
	mk("recently-due", now.Add(-time.Minute), nil)
	mk("past", past, nil)
	mk("edge", now.Add(-3*time.Hour).Add(schedlimit.MaxAhead), nil) // exactly the window after creation
	mk("renamed", future, func(s *store.Schedule) { s.SpecLabel = "my nightly nudge" })
	mk("past-renamed", past, func(s *store.Schedule) { s.SpecLabel = "my nightly nudge" })
	mk("other-prompt", future, func(s *store.Schedule) { s.Prompt = "do something else" })
	mk("other-mode", future, func(s *store.Schedule) { s.SessionMode = "new" })
	mk("beyond-window", now.Add(schedlimit.MaxAhead+48*time.Hour), nil)
	mk("before-creation", now.Add(-5*time.Hour), nil)
	mk("operator", past, func(s *store.Schedule) { s.DeliverTo = "operator" })
	mk("noticed", future, func(s *store.Schedule) { s.Prompt = schedlimit.Prompts[0] }) // the new wording is never an old Agent's
	mk("noticed-past", past, func(s *store.Schedule) { s.Prompt = schedlimit.Prompts[1]; s.SpecLabel = schedlimit.Label("en", "s") })
	mk("future-created", future, func(s *store.Schedule) {
		s.CreatedAt = now.Add(time.Second).Format(time.RFC3339)
		s.UpdatedAt = s.CreatedAt
	})
	mk("same-second", future.Add(20*time.Minute), func(s *store.Schedule) {
		s.CreatedAt = now.Format(time.RFC3339)
		s.UpdatedAt = s.CreatedAt
	})
	mk("edited-at", future, func(s *store.Schedule) { s.UpdatedAt = now.Format(time.RFC3339) })
	mk("edited-version", future, nil)
	edited, _, _ := api.store.GetSchedule(ctx, "edited-version")
	if err := api.store.UpdateSchedule(ctx, edited, edited.Arm()); err != nil {
		t.Fatal(err)
	}
	mk("shown", future, func(s *store.Schedule) { s.ShowInSessions = true })
	mk("ran", past, func(s *store.Schedule) { s.LastRun = "2026-11-01T00:00:00Z"; s.LastStatus = "ok" })
	mk("adopted", future, func(s *store.Schedule) { s.ReuseSession = "other-session" })
	mk("generic", future, func(s *store.Schedule) { s.ManagedKind = "" })

	rel, rem, err := schedlimit.ReleaseHeld(ctx, api.store, now, scheduleRetryWindow, nil)
	if err != nil || rel != 5 || rem != 1 {
		t.Fatalf("released %d removed %d err %v", rel, rem, err)
	}
	state := func(id string) (bool, bool) {
		s, ok, _ := api.store.GetSchedule(ctx, id)
		return ok, s.ApprovalPending
	}
	for _, id := range []string{"future", "future-en", "recently-due", "edge", "same-second"} {
		if s, ok, err := api.store.GetSchedule(ctx, id); err != nil || !ok || s.ApprovalPending || s.ManagedKind != store.ScheduleKindLimitResume || s.NextRun != s.Spec {
			t.Errorf("%s: ok=%v pending=%v kind=%q err=%v, want marked and released", id, ok, s.ApprovalPending, s.ManagedKind, err)
		}
	}
	if ok, _ := state("past"); ok {
		t.Error("past row kept")
	}
	for _, id := range []string{"renamed", "past-renamed", "other-prompt", "other-mode", "beyond-window", "noticed", "noticed-past", "future-created", "edited-at", "edited-version", "before-creation", "operator", "shown", "ran", "adopted", "generic"} {
		if ok, p := state(id); !ok || !p {
			t.Errorf("%s: ok=%v pending=%v, want kept and held", id, ok, p)
		}
	}
	if rel, rem, err = schedlimit.ReleaseHeld(ctx, api.store, now, scheduleRetryWindow, nil); err != nil || rel+rem != 0 {
		t.Errorf("second pass changed %d/%d, err %v", rel, rem, err)
	}
}

// A delete or approval that lost the race to an edit made after the read leaves the row alone.
func TestHeldDeleteIsConditionalOnTheVersionRead(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	if err := api.store.CreateSchedule(ctx, legacyHeld(mv, "r", time.Now().Add(-time.Hour), nil)); err != nil {
		t.Fatal(err)
	}
	seen, _, _ := api.store.GetSchedule(ctx, "r")
	edited := seen
	edited.Prompt = "edited by the member"
	if err := api.store.UpdateSchedule(ctx, edited, edited.Arm()); err != nil {
		t.Fatal(err)
	}
	if ok, err := api.store.DeleteHeldSchedule(ctx, "r", mv.MembershipID, seen.Generation); err != nil || ok {
		t.Fatalf("stale delete: ok=%v err=%v", ok, err)
	}
	if ok, err := api.store.ReleaseHeldLimitResume(ctx, "r", mv.MembershipID, seen.Generation, "", store.NowTS()); err != nil || ok {
		t.Fatalf("stale release: ok=%v err=%v", ok, err)
	}
	if s, ok, err := api.store.GetSchedule(ctx, "r"); err != nil || !ok || !s.ApprovalPending || s.ManagedKind != store.ScheduleKindLegacy {
		t.Fatalf("stale write changed the edited row: found=%v row=%+v err=%v", ok, s, err)
	}
}

// A booking and its removal both work on the token face without approval (re-book after a move).
func TestLimitResumeDeleteAndRebookNeedNoApproval(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	rec := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(time.Now().Add(time.Hour)), "")
	var d scheduleDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	if r := doTokenJSON(api.delete, mv, "DELETE", "", d.ID); r.Code != http.StatusOK {
		t.Fatalf("delete %d", r.Code)
	}
	rec = doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(time.Now().Add(2*time.Hour)), "")
	var d2 scheduleDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d2)
	if rec.Code != http.StatusCreated || d2.ApprovalPending {
		t.Fatalf("rebook %d %+v", rec.Code, d2)
	}
	if ids := dueIDs(t, api, ctx); len(ids) != 1 || ids[0] != d2.ID {
		t.Fatalf("due = %v", ids)
	}
}

// The pre-notice Agent compared the exact prompt. New bookings store that wording so even
// an older CP can fire them, and previously prefixed bookings are translated on delivery.
func TestLimitResumeDeliverySurvivesAgentRollback(t *testing.T) {
	en, ja := schedlimit.PromptFor("en"), schedlimit.PromptFor("ja")
	if !strings.HasPrefix(en, "The usage limit has reset.") || !strings.HasPrefix(ja, "利用上限がリセットされました。") {
		t.Fatalf("en=%q ja=%q", en, ja)
	}
	if schedlimit.PromptFor("") != ja || schedlimit.PromptFor("fr") != ja {
		t.Fatal("an unknown locale is not Japanese")
	}
	api, ctx, mv := newSchedAPITest(t)
	for _, tc := range []struct {
		locale, plain, prefixed string
	}{
		{"en", en, schedlimit.Prompts[1]},
		{"ja", ja, schedlimit.Prompts[0]},
	} {
		slot := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
		b, _ := json.Marshal(map[string]any{"session": "s-" + tc.locale, "resume_at": slot.Format(time.RFC3339), "locale": tc.locale})
		rec := doTokenJSON(api.createLimitResume, mv, "POST", string(b), "")
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", tc.locale, rec.Code, rec.Body.String())
		}
		d := decode[scheduleDTO](t, rec)
		row, _, _ := api.store.GetSchedule(ctx, d.ID)
		if row.Prompt != tc.plain {
			t.Errorf("%s: stored prompt %q", tc.locale, row.Prompt)
		}
		check := func(want string, booking bool) {
			t.Helper()
			var sent map[string]any
			if err := json.Unmarshal(reuseSendBody(row, slot), &sent); err != nil {
				t.Fatal(err)
			}
			if sent["prompt"] != want || sent["schedule_id"] != d.ID || sent["source"] != "schedule" || sent["limit_resume"] != booking {
				t.Errorf("%s: unexpected delivery %v", tc.locale, sent)
			}
		}
		check(tc.plain, true)
		row.Prompt = tc.prefixed
		check(tc.plain, true)
		row.ManagedKind = store.ScheduleKindLegacy
		check(tc.plain, true)
		row.ManagedKind = "" // a person's own schedule by now, whatever its text
		check(tc.prefixed, false)
	}
}

// The token face cannot fire or re-arm a booking, and an execution edit requires approval
// even when the resulting configuration still qualifies as a booking.
func TestLimitResumeRowsAreFixedOnTheTokenFace(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	rec := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(time.Now().Add(time.Hour)), "")
	var d scheduleDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	if err := api.store.CreateSchedule(ctx, legacyHeld(mv, "legacy", time.Now().Add(time.Hour), func(s *store.Schedule) { s.ApprovalPending = false })); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{d.ID, "legacy"} {
		if r := doTokenJSON(api.runNow, mv, "POST", "", id); r.Code != http.StatusConflict {
			t.Errorf("%s run-now on the token face: %d", id, r.Code)
		}
		if r := doTokenJSON(api.resume, mv, "POST", "", id); r.Code != http.StatusConflict {
			t.Errorf("%s resume on the token face: %d", id, r.Code)
		}
		original, _, err := api.store.GetSchedule(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		for name, patch := range map[string]string{
			"time":   `{"spec":"` + time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339) + `"}`,
			"target": `{"reuse_target":"other"}`,
			"prompt": `{"prompt":"something else"}`,
		} {
			r := doTokenJSON(api.update, mv, "PATCH", patch, id)
			if r.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", id, name, r.Code, r.Body.String())
			}
			got, _, err := api.store.GetSchedule(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			wantKind := ""
			if name == "time" {
				wantKind = original.ManagedKind
			}
			if !got.ApprovalPending || got.ManagedKind != wantKind {
				t.Errorf("%s edit of %s: pending=%v kind=%q, want held with kind %q", id, name, got.ApprovalPending, got.ManagedKind, wantKind)
			}
			original.Generation = got.Generation
			if err := api.store.UpdateSchedule(ctx, original, got.Arm()); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The Console face (the member) can still run it.
	if r := doJSON(api.runNow, mv, "POST", "", d.ID); r.Code == http.StatusConflict {
		t.Errorf("the member's run-now was refused: %s", r.Body.String())
	}
}

func TestLimitResumeConsoleEditsPreserveTheFixedBookingUntilRepurposed(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	r := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(time.Now().Add(time.Hour)), "")
	if r.Code != http.StatusCreated {
		t.Fatalf("book: %d %s", r.Code, r.Body.String())
	}
	id := decode[scheduleDTO](t, r).ID
	checkEdit := func(patch, wantKind string, wantRunNow int) {
		t.Helper()
		if r := consolePatch(api, mv, patch, id); r.Code != http.StatusOK {
			t.Fatalf("edit %s: %d %s", patch, r.Code, r.Body.String())
		}
		row, ok, err := api.store.GetSchedule(ctx, id)
		if err != nil || !ok || row.ApprovalPending || row.ManagedKind != wantKind {
			t.Fatalf("edit %s: found=%v pending=%v kind=%q err=%v, want approved with kind %q", patch, ok, row.ApprovalPending, row.ManagedKind, err, wantKind)
		}
		if r := doTokenJSON(api.runNow, mv, "POST", "", id); r.Code != wantRunNow {
			t.Errorf("token run-now after %s: %d %s", patch, r.Code, r.Body.String())
		}
	}
	checkEdit(`{"agent_kind":"codex"}`, store.ScheduleKindLimitResume, http.StatusConflict)
	checkEdit(`{"prompt":"a member's own prompt"}`, "", http.StatusOK)
	prompt, err := json.Marshal(map[string]string{"prompt": schedlimit.PromptFor("en")})
	if err != nil {
		t.Fatal(err)
	}
	checkEdit(string(prompt), "", http.StatusOK)
}

// Through the real mux: a valid token books, a wrong one is refused, and the booking is not held.
func TestLimitResumeRouteThroughTheMux(t *testing.T) {
	e := newInboxEnv(t)
	tok := mintScheduleToken(scheduleSignKey(e.mgr.tokenSigningRoot()), e.members["a"])
	call := func(auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/internal/schedules/limit-resume", strings.NewReader(limitResumeBody(time.Now().Add(time.Hour))))
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		rec := httptest.NewRecorder()
		e.mux.ServeHTTP(rec, req)
		return rec
	}
	for name, auth := range map[string]string{"none": "", "garbage": "afs_nope.nope", "other credential": "x." + tok} {
		if rec := call(auth); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, rec.Code)
		}
	}
	rec := call(tok)
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid token: %d %s", rec.Code, rec.Body.String())
	}
	if d := decode[scheduleDTO](t, rec); d.ApprovalPending || !d.Enabled {
		t.Fatalf("held or disabled: %+v", d)
	}
}

func TestSchedulerRecoversLateHeldLimitResume(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	now := time.Now().UTC().Truncate(time.Second)
	firer := &fakeFirer{}
	sc := newScheduler(api.cp.Store(), firer, time.Minute)
	sc.tickAt(ctx, now)

	slot := now.Add(3 * time.Minute)
	late := legacyHeld(mv, "late", slot, func(s *store.Schedule) {
		s.CreatedAt = now.Add(time.Minute).Format(time.RFC3339)
		s.UpdatedAt = s.CreatedAt
	})
	if err := api.store.CreateSchedule(ctx, late); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{
		"spec_kind": "once", "spec": late.Spec, "spec_label": late.SpecLabel,
		"session_mode": "reuse", "reuse_target": late.ReuseTarget, "prompt": late.Prompt,
		"missing_target_policy": "fail", "overlap_policy": "skip", "wake_policy": "wake",
	})
	rec := doTokenJSON(api.create, mv, "POST", string(body), "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create generic twin: %d %s", rec.Code, rec.Body.String())
	}
	generic := decode[scheduleDTO](t, rec)

	sc.tickAt(ctx, slot.Add(time.Minute))
	sc.tickAt(ctx, slot.Add(2*time.Minute))
	if len(firer.fired) != 1 || firer.fired[0] != late.ID {
		t.Fatalf("fired %v, want only the late booking, once", firer.fired)
	}
	if s, ok, err := api.store.GetSchedule(ctx, late.ID); err != nil || !ok || s.ApprovalPending || s.ManagedKind != store.ScheduleKindLimitResume {
		t.Fatalf("late booking was not released in place: %+v, %v", s, err)
	}
	if s, ok, err := api.store.GetSchedule(ctx, generic.ID); err != nil || !ok || !s.ApprovalPending {
		t.Fatalf("generic booking lost approval requirement: %+v, %v", s, err)
	}
}

func TestSchedulerRecoversOnlyReportedLegacyLimitResume(t *testing.T) {
	st, ws, mgr := reaperLifecycleFixture(t)
	ctx := t.Context()
	mv := store.MembershipView{MembershipID: ws.MembershipID, TenantID: ws.TenantID}
	slot := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	early := legacyHeld(mv, "early", slot, nil)
	pending := legacyHeld(mv, "pending", slot.Add(time.Minute), nil)
	unrelated := legacyHeld(mv, "other-window", slot.Add(time.Hour), nil)
	for _, row := range []store.Schedule{early, pending, unrelated} {
		if err := st.CreateSchedule(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	var answer atomic.Int32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/sessions/s/status" || r.URL.Query().Get("limit_resume") != "1" ||
			r.Header.Get("Authorization") != "Bearer test-agent" {
			t.Errorf("unexpected Agent request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := unrelated.ID
		if answer.Load() == 1 {
			id = pending.ID
		}
		writeJSON(w, http.StatusOK, map[string]string{"name": "s", "pendingLimitResumeId": id})
	}))
	t.Cleanup(agent.Close)
	mgr.rtFactory = fixedRuntimeFactory{stubRuntime{endpoint: agent.URL, token: "test-agent"}}
	firer := &fakeFirer{}
	sc := newScheduler(st, firer, time.Minute)
	sc.pendingLimitResumeID = newWakeFirer(newScheduleCP(mgr), time.Minute, time.Minute).pendingLimitResumeID

	sc.tickAt(ctx, slot)
	if len(firer.fired) != 0 {
		t.Fatalf("a report for another window caused delivery: %v", firer.fired)
	}
	other, ok, err := st.GetSchedule(ctx, unrelated.ID)
	if err != nil || !ok || other.ApprovalPending || other.NextRun != unrelated.Spec {
		t.Fatalf("unrelated booking lost its original slot: %+v, %v, %v", other, ok, err)
	}
	answer.Store(1)
	sc.tickAt(ctx, slot.Add(time.Minute))
	sc.tickAt(ctx, slot.Add(2*time.Minute))
	if !slices.Equal(firer.fired, []string{pending.ID}) {
		t.Fatalf("fired %v, want only the Agent's pending ID", firer.fired)
	}
	if _, ok, err := st.GetSchedule(ctx, early.ID); err != nil || ok {
		t.Fatalf("duplicate still exists: %v, %v", ok, err)
	}
	sc.tickAt(ctx, slot.Add(time.Hour))
	if !slices.Equal(firer.fired, []string{pending.ID, unrelated.ID}) {
		t.Fatalf("fired %v, want the unrelated booking to fire at its own slot", firer.fired)
	}
}

func TestLegacyLimitResumeWithoutReportStaysHeld(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	slot := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	first := legacyHeld(mv, "first", slot, func(s *store.Schedule) {
		s.ReuseTarget, s.SpecLabel = "s1", schedlimit.Label("ja", "s1")
	})
	second := first
	second.ID, second.Spec = "second", slot.Add(4*time.Minute).Format(time.RFC3339)
	second.NextRun = second.Spec
	for _, row := range []store.Schedule{first, second} {
		if err := api.store.CreateSchedule(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	// This retry overlaps one candidate directly. It still cannot select it.
	retry := func() *httptest.ResponseRecorder {
		return doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(slot.Add(-time.Minute)), "")
	}
	if r := retry(); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "booking_ambiguous") {
		t.Fatalf("retry picked or created a booking: %d %s", r.Code, r.Body.String())
	}
	firer := &fakeFirer{}
	newScheduler(api.cp.Store(), firer, time.Minute).tickAt(ctx, slot)
	// Use another scheduler and pass both retry windows. Neither hold should expire.
	newScheduler(api.cp.Store(), firer, time.Minute).tickAt(ctx, slot.Add(time.Hour))
	rows, err := api.store.ListSchedules(ctx, mv.MembershipID)
	if err != nil || len(rows) != 2 || !rows[0].ApprovalPending || !rows[1].ApprovalPending || len(firer.fired) != 0 {
		t.Fatalf("unreported rows changed or fired: rows=%+v fired=%v err=%v", rows, firer.fired, err)
	}
	otherWindow := limitResumeBody(slot.Add(2 * time.Hour))
	booked := doTokenJSON(api.createLimitResume, mv, "POST", otherWindow, "")
	if booked.Code != http.StatusCreated {
		t.Fatalf("could not book another window: %d %s", booked.Code, booked.Body.String())
	}
	resend := doTokenJSON(api.createLimitResume, mv, "POST", otherWindow, "")
	if resend.Code != http.StatusOK || decode[scheduleDTO](t, resend).ID != decode[scheduleDTO](t, booked).ID {
		t.Fatalf("could not reuse the booking for the other window: %d %s", resend.Code, resend.Body.String())
	}
	if err := api.store.DeleteSchedule(ctx, second.ID, mv.MembershipID); err != nil {
		t.Fatal(err)
	}
	newScheduler(api.cp.Store(), firer, time.Minute).tickAt(ctx, slot)
	if r := retry(); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "booking_ambiguous") {
		t.Fatalf("retry picked the remaining held row: %d %s", r.Code, r.Body.String())
	}
	left, ok, err := api.store.GetSchedule(ctx, first.ID)
	if err != nil || !ok || !left.ApprovalPending || len(firer.fired) != 0 {
		t.Fatalf("remaining row must wait for approval: %+v, %v, %v, fired=%v", left, ok, err, firer.fired)
	}
	body, _ := json.Marshal(map[string]int{"generation": left.Generation})
	if r := doJSON(api.approve, mv, "POST", string(body), left.ID); r.Code != http.StatusOK {
		t.Fatalf("member could not approve the chosen booking: %d %s", r.Code, r.Body.String())
	}
	if chosen, ok, err := api.store.GetSchedule(ctx, left.ID); err != nil || !ok || chosen.ManagedKind != store.ScheduleKindLegacy {
		t.Fatalf("member approval did not restore ordinary legacy provenance: %+v, %v, %v", chosen, ok, err)
	}
	newScheduler(api.cp.Store(), firer, time.Minute).tickAt(ctx, slot)
	if !slices.Equal(firer.fired, []string{first.ID}) {
		t.Fatalf("fired %v, want only the booking approved by the member", firer.fired)
	}
}

func TestLimitResumeRetryCannotReleaseLegacyDuplicateAfterFire(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	slot := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	used := legacyHeld(mv, "used", slot, func(s *store.Schedule) {
		s.ReuseTarget, s.SpecLabel = "s1", schedlimit.Label("ja", "s1")
		s.ApprovalPending, s.ManagedKind = false, store.ScheduleKindLimitResume
	})
	if err := api.store.CreateSchedule(ctx, used); err != nil {
		t.Fatal(err)
	}
	firer := &fakeFirer{}
	sc := newScheduler(api.cp.Store(), firer, time.Minute)
	sc.tickAt(ctx, slot)
	late := legacyHeld(mv, "late", slot.Add(time.Minute), func(s *store.Schedule) {
		s.ReuseTarget, s.SpecLabel = used.ReuseTarget, used.SpecLabel
	})
	if err := api.store.CreateSchedule(ctx, late); err != nil {
		t.Fatal(err)
	}
	r := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(slot.Add(time.Minute)), "")
	if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "booking_ambiguous") {
		t.Fatalf("retry released a late duplicate: %d %s", r.Code, r.Body.String())
	}
	sc.tickAt(ctx, slot.Add(time.Minute))
	if !slices.Equal(firer.fired, []string{used.ID}) {
		t.Fatalf("fired %v, want only the original booking", firer.fired)
	}
	row, ok, err := api.store.GetSchedule(ctx, late.ID)
	if err != nil || !ok || !row.ApprovalPending {
		t.Fatalf("late duplicate was not left held: %+v, %v, %v", row, ok, err)
	}
}

// A booking whose reply was lost is sent again: the CP answers with the live row instead of a
// second one; after an explicit delete the same instant books afresh.
func TestLimitResumeRepeatedBookingReturnsTheLiveRow(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	at := time.Now().Add(time.Hour)
	var first, again, fresh scheduleDTO
	r1 := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at), "")
	_ = json.Unmarshal(r1.Body.Bytes(), &first)
	r2 := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at), "")
	_ = json.Unmarshal(r2.Body.Bytes(), &again)
	if r1.Code != http.StatusCreated || r2.Code != http.StatusOK || again.ID != first.ID {
		t.Fatalf("first %d %s, repeat %d %s", r1.Code, first.ID, r2.Code, again.ID)
	}
	if rows, _ := api.store.ListSchedules(ctx, mv.MembershipID); len(rows) != 1 {
		t.Fatalf("%d rows after a repeated booking", len(rows))
	}
	if r := doTokenJSON(api.delete, mv, "DELETE", "", first.ID); r.Code != http.StatusOK {
		t.Fatalf("delete %d", r.Code)
	}
	r3 := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at), "")
	_ = json.Unmarshal(r3.Body.Bytes(), &fresh)
	if r3.Code != http.StatusCreated || fresh.ID == first.ID {
		t.Fatalf("re-book after delete: %d %s", r3.Code, fresh.ID)
	}
}

func TestMemberApprovedLookalikeStaysOrdinary(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	at := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	input := map[string]any{
		"spec_kind": "once", "spec": at.Format(time.RFC3339), "spec_label": schedlimit.Label("en", "s1"),
		"prompt": schedlimit.PromptFor("en"), "session_mode": "reuse", "reuse_target": "s1",
		"missing_target_policy": "fail", "managed_kind": store.ScheduleKindLimitResume,
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	r := doTokenJSON(api.create, mv, "POST", string(body), "")
	if r.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", r.Code, r.Body.String())
	}
	d := decode[scheduleDTO](t, r)
	if !d.ApprovalPending {
		t.Fatal("generic create bypassed approval")
	}
	if r = doTokenJSON(api.update, mv, "PATCH", `{"managed_kind":"limit_resume"}`, d.ID); r.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", r.Code, r.Body.String())
	}
	row, ok, err := api.store.GetSchedule(ctx, d.ID)
	if err != nil || !ok || row.ManagedKind != "" || !schedlimit.IsShape(row) || row.SpecLabel != input["spec_label"] {
		t.Fatalf("want an ordinary row with the exact booking shape: row=%+v found=%v err=%v", row, ok, err)
	}
	approval, err := json.Marshal(map[string]int{"generation": row.Generation})
	if err != nil {
		t.Fatal(err)
	}
	if r = doJSON(api.approve, mv, "POST", string(approval), d.ID); r.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", r.Code, r.Body.String())
	}
	if r = doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at), ""); r.Code != http.StatusCreated {
		t.Fatalf("booking reused the ordinary row: %d %s", r.Code, r.Body.String())
	}
	for name, handler := range map[string]func(http.ResponseWriter, *http.Request, store.MembershipView){"run-now": api.runNow, "resume": api.resume} {
		if r = doTokenJSON(handler, mv, "POST", "", d.ID); r.Code != http.StatusOK {
			t.Errorf("%s on the ordinary row: %d %s", name, r.Code, r.Body.String())
		}
	}
}

func TestLimitResumeReusesBookingFromOlderControlPlane(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	at := time.Now().UTC().Add(time.Hour)
	row := legacyHeld(mv, "old", at, func(s *store.Schedule) {
		s.ApprovalPending, s.ReuseTarget = false, "s1"
		s.Prompt, s.SpecLabel = schedlimit.PromptFor("en"), schedlimit.Label("en", "s1")
	})
	if err := api.store.CreateSchedule(ctx, row); err != nil {
		t.Fatal(err)
	}
	r := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at.Add(time.Minute)), "")
	if r.Code != http.StatusOK || decode[scheduleDTO](t, r).ID != row.ID {
		t.Fatalf("retry did not recover the old booking: %d %s", r.Code, r.Body.String())
	}
}

func TestLimitResumeRetryRecoversHeldBookingBeforeTick(t *testing.T) {
	for _, tc := range []struct {
		name    string
		drift   time.Duration
		kind    string
		edit    bool
		created bool
	}{
		{name: "same slot", kind: store.ScheduleKindLegacy},
		{name: "drifted slot", kind: store.ScheduleKindLegacy, drift: time.Minute},
		{name: "generic twin", created: true},
		{name: "edited legacy", kind: store.ScheduleKindLegacy, edit: true, created: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, ctx, mv := newSchedAPITest(t)
			at := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
			held := legacyHeld(mv, "late-held", at, func(s *store.Schedule) {
				s.ReuseTarget, s.SpecLabel = "s1", schedlimit.Label("ja", "s1")
				s.ManagedKind = tc.kind
			})
			if err := api.store.CreateSchedule(ctx, held); err != nil {
				t.Fatal(err)
			}
			if tc.edit {
				if err := api.store.UpdateSchedule(ctx, held, held.Arm()); err != nil {
					t.Fatal(err)
				}
			}
			next := at.Add(tc.drift)
			resp := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(next), "")
			if tc.created {
				if resp.Code != http.StatusCreated {
					t.Fatalf("expected a separate booking: %d %s", resp.Code, resp.Body.String())
				}
				if row, ok, err := api.store.GetSchedule(ctx, held.ID); err != nil || !ok || !row.ApprovalPending {
					t.Fatalf("original lost its hold: %+v, %v", row, err)
				}
				return
			}
			if resp.Code != http.StatusOK {
				t.Fatalf("retry did not recover the held booking: %d %s", resp.Code, resp.Body.String())
			}
			booking := decode[scheduleDTO](t, resp)
			if booking.ID != held.ID || booking.ApprovalPending || booking.NextRun != next.Format(time.RFC3339) {
				t.Fatalf("response did not return the released booking: %+v", booking)
			}
			rows, err := api.store.ListSchedules(ctx, mv.MembershipID)
			if err != nil || len(rows) != 1 || rows[0].ManagedKind != store.ScheduleKindLimitResume {
				t.Fatalf("want one managed booking, got %+v err %v", rows, err)
			}
		})
	}
}

func TestLimitResumeMemberApprovalKeepsLegacyBooking(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	at := time.Now().UTC().Add(time.Hour)
	row := legacyHeld(mv, "old-held", at, func(s *store.Schedule) {
		s.ReuseTarget, s.SpecLabel = "s1", schedlimit.Label("ja", "s1")
	})
	if err := api.store.CreateSchedule(ctx, row); err != nil {
		t.Fatal(err)
	}
	if r := doJSON(api.approve, mv, "POST", `{"generation":0}`, row.ID); r.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", r.Code, r.Body.String())
	}
	got, ok, err := api.store.GetSchedule(ctx, row.ID)
	if err != nil || !ok || got.ManagedKind != store.ScheduleKindLegacy || got.ApprovalPending {
		t.Fatalf("approved legacy booking: found=%v row=%+v err=%v", ok, got, err)
	}
	if r := doTokenJSON(api.runNow, mv, "POST", "", row.ID); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "limit_resume_fixed") {
		t.Fatalf("token run-now: %d %s", r.Code, r.Body.String())
	}
	r := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at.Add(time.Minute)), "")
	if r.Code != http.StatusOK || decode[scheduleDTO](t, r).ID != row.ID {
		t.Fatalf("retry did not recover the approved booking: %d %s", r.Code, r.Body.String())
	}
}

func TestLimitResumeHandlesBookingChangedByOlderControlPlane(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	at := time.Now().UTC().Add(time.Hour)
	r := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at), "")
	if r.Code != http.StatusCreated {
		t.Fatalf("book: %d %s", r.Code, r.Body.String())
	}
	d := decode[scheduleDTO](t, r)
	row, ok, err := api.store.GetSchedule(ctx, d.ID)
	if err != nil || !ok {
		t.Fatalf("read booking: found=%v err=%v", ok, err)
	}
	// A generic edit by an older CP leaves the new kind column intact.
	row.Prompt = "a member's own prompt"
	if err := api.store.UpdateSchedule(ctx, row, row.Arm()); err != nil {
		t.Fatal(err)
	}
	if r = doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at.Add(time.Minute)), ""); r.Code != http.StatusCreated {
		t.Fatalf("retry reused the changed booking: %d %s", r.Code, r.Body.String())
	}
	if r = doTokenJSON(api.resume, mv, "POST", "", d.ID); r.Code != http.StatusOK {
		t.Errorf("token resume on the changed booking: %d %s", r.Code, r.Body.String())
	}
	if r = doTokenJSON(api.runNow, mv, "POST", "", d.ID); r.Code != http.StatusOK {
		t.Errorf("token run-now on the changed booking: %d %s", r.Code, r.Body.String())
	}
}

// A row that went through the release pass is as fixed on the token face as a new booking.
func TestReleasedRowIsFixedOnTheTokenFace(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	if err := api.store.CreateSchedule(ctx, legacyHeld(mv, "old", time.Now().Add(time.Hour), nil)); err != nil {
		t.Fatal(err)
	}
	if rel, _, err := schedlimit.ReleaseHeld(ctx, api.store, time.Now(), scheduleRetryWindow, nil); err != nil || rel != 1 {
		t.Fatalf("release %d %v", rel, err)
	}
	if r := doTokenJSON(api.runNow, mv, "POST", "", "old"); r.Code != http.StatusConflict {
		t.Errorf("run-now on a released row: %d", r.Code)
	}
}

// A resend whose time drifted by seconds (the Agent's "now + 2 minutes") still finds the live row;
// a booking for the same session hours later is a different one.
func TestLimitResumeResendWithDriftedTimeReturnsTheLiveRow(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	at := time.Now().Add(2 * time.Minute)
	var a, b, c scheduleDTO
	_ = json.Unmarshal(doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at), "").Body.Bytes(), &a)
	_ = json.Unmarshal(doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at.Add(40*time.Second)), "").Body.Bytes(), &b)
	_ = json.Unmarshal(doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at.Add(3*time.Hour)), "").Body.Bytes(), &c)
	if a.ID == "" || b.ID != a.ID || c.ID == a.ID || c.ID == "" {
		t.Fatalf("ids %q %q %q", a.ID, b.ID, c.ID)
	}
	// The row now carries the time the resend asked for, so the Agent's record and the CP agree.
	if got, _, _ := api.store.GetSchedule(ctx, a.ID); got.Spec != at.Add(40*time.Second).UTC().Format(time.RFC3339) || got.NextRun != got.Spec {
		t.Fatalf("row time %s next %s, want the resend's %s", got.Spec, got.NextRun, at.Add(40*time.Second).UTC().Format(time.RFC3339))
	}
	// An earlier time within the window (a move by a few minutes) is the same booking moved in place.
	var m scheduleDTO
	_ = json.Unmarshal(doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at.Add(-2*time.Minute)), "").Body.Bytes(), &m)
	wantEarly := at.Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	if got, _, _ := api.store.GetSchedule(ctx, a.ID); m.ID != a.ID || m.Spec != wantEarly || got.Spec != wantEarly || got.NextRun != wantEarly {
		t.Fatalf("a move of two minutes: id %q spec %q, row spec %q next %q, want %q on one row", m.ID, m.Spec, got.Spec, got.NextRun, wantEarly)
	}
	if rows, _ := api.store.ListSchedules(ctx, mv.MembershipID); len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
}

func TestLimitResumeMoveOfDueBookingIsRefused(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	due := legacyHeld(mv, "due", time.Now().Add(-time.Minute), func(s *store.Schedule) {
		s.ApprovalPending, s.ReuseTarget, s.SpecLabel = false, "t", schedlimit.Label("ja", "t")
		s.CreatedAt = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	})
	if err := api.store.CreateSchedule(ctx, due); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"session": "t", "resume_at": time.Now().Add(90 * time.Second).UTC().Format(time.RFC3339), "locale": "ja"})
	if r := doTokenJSON(api.createLimitResume, mv, "POST", string(b), ""); r.Code != http.StatusConflict {
		t.Fatalf("move of a due booking: %d %s", r.Code, r.Body.String())
	}
	if rows, err := api.store.ListSchedules(ctx, mv.MembershipID); err != nil || len(rows) != 1 || rows[0].NextRun != due.NextRun {
		t.Fatalf("due booking changed: rows=%+v err=%v", rows, err)
	}
}
