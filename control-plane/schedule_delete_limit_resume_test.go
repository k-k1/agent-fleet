package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/schedlimit"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// limitResumeRow is a booking of session as the CP builds it.
func limitResumeRow(mv store.MembershipView, id, session string) store.Schedule {
	return store.Schedule{ID: id, MembershipID: mv.MembershipID, TenantID: mv.TenantID, SpecKind: "once",
		Spec: "2026-12-30T09:00:00Z", SpecLabel: schedlimit.Label("ja", session), TZ: "UTC", WakePolicy: "wake",
		SessionMode: "reuse", ReuseTarget: session, AgentKind: "claude", Prompt: schedlimit.PromptFor("ja"),
		OverlapPolicy: "skip", MissingTargetPolicy: "fail", Enabled: true, NextRun: "2026-12-30T09:00:00Z",
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(), ManagedKind: store.ScheduleKindLimitResume}
}

func deleteLimitResumeRow(api scheduleAPI, mv store.MembershipView, id, session string) (int, string) {
	return deleteRowOfSession(api.deleteLimitResume, "limit-resume", mv, id, session)
}

func deleteUnpausedResumeRow(api scheduleAPI, mv store.MembershipView, id, session string) (int, string) {
	return deleteRowOfSession(api.deleteUnlessPaused, "unless-paused", mv, id, session)
}

func deleteRowOfSession(del func(http.ResponseWriter, *http.Request, store.MembershipView), route string, mv store.MembershipView, id, session string) (int, string) {
	r := httptest.NewRequest("DELETE", "/internal/schedules/"+id+"/"+route+"?session="+url.QueryEscape(session), nil)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	del(w, r, mv)
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body.Error.Code
}

// DELETE …/limit-resume takes exactly the rows schedlimit.IsBooking calls a booking (#6993), and
// DELETE …/unless-paused?session=… those of them that the outcome read does not call paused (#7030). The
// condition is SQL, so every field of a schedule is changed in turn and the two are compared as the
// row reads back: a field IsBooking starts to look at, or a new one, cannot be left out of the SQL.
func TestScheduleDeleteLimitResumeAgreesWithIsBooking(t *testing.T) {
	eachDialect(t, func(t *testing.T, e *inboxEnv) {
		ctx := context.Background()
		mv := store.MembershipView{MembershipID: e.members["a"], TenantID: e.t1.ID}
		api := newScheduleAPI(&manager{store: e.st})
		type variant struct {
			name string
			mut  func(*store.Schedule)
		}
		variants := []variant{
			{"as booked", func(*store.Schedule) {}},
			{"paused", func(s *store.Schedule) { s.Enabled, s.NextRun = false, "" }},
			{"legacy kind", func(s *store.Schedule) { s.ManagedKind = store.ScheduleKindLegacy }},
			{"held kind", func(s *store.Schedule) { s.ManagedKind = store.ScheduleKindLimitResumeHeld }},
			{"no kind", func(s *store.Schedule) { s.ManagedKind = "" }},
			{"operator delivery", func(s *store.Schedule) { s.DeliverTo = "operator" }},
			{"english label", func(s *store.Schedule) { s.SpecLabel = schedlimit.Label("en", s.ReuseTarget) }},
			{"another session's label", func(s *store.Schedule) { s.SpecLabel = schedlimit.Label("en", "s2") }},
			{"space around the prompt", func(s *store.Schedule) { s.Prompt = "\u3000\u00a0\n\t " + s.Prompt + " \r\n\u2028" }},
			{"a longer prompt", func(s *store.Schedule) { s.Prompt += " x" }},
			{"a longer prompt, paused", func(s *store.Schedule) { s.Prompt, s.Enabled, s.NextRun = s.Prompt+" x", false, "" }},
			{"another mode", func(s *store.Schedule) { s.SessionMode, s.ReuseTarget = "new", "" }},
		}
		for i, p := range schedlimit.Prompts {
			variants = append(variants, variant{fmt.Sprintf("prompt %d", i), func(s *store.Schedule) { s.Prompt = p }})
		}
		typ := reflect.TypeOf(store.Schedule{})
		for i := range typ.NumField() {
			f := typ.Field(i)
			switch f.Name {
			case "ID", "MembershipID", "TenantID": // whose row it is, not what it is
				continue
			}
			variants = append(variants, variant{"field " + f.Name, func(s *store.Schedule) {
				switch v := reflect.ValueOf(s).Elem().Field(i); v.Kind() {
				case reflect.String:
					v.SetString("other")
				case reflect.Bool:
					v.SetBool(!v.Bool())
				case reflect.Int:
					v.SetInt(v.Int() + 1)
				}
			}})
		}
		taken, kept, paused, editedPaused := 0, 0, 0, 0
		for i, v := range variants {
			id := fmt.Sprintf("sch_%d", i)
			row := limitResumeRow(mv, id, "s1")
			v.mut(&row)
			if err := e.st.CreateSchedule(ctx, row); err != nil {
				t.Fatalf("%s: %v", v.name, err)
			}
			stored, _, err := e.st.GetSchedule(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			want := schedlimit.IsBooking(stored) && stored.ReuseTarget == "s1"

			// The sweep's delete first: a row it keeps is there for the other one.
			wantCode, wantErr := http.StatusOK, ""
			switch {
			case !want: // whether it is paused or not
				if scheduleOutcomeOf(stored).Outcome == scheduleOutcomePaused {
					editedPaused++
				}
				wantCode, wantErr = http.StatusConflict, "not_limit_resume"
			case scheduleOutcomeOf(stored).Outcome == scheduleOutcomePaused:
				paused++
				wantCode, wantErr = http.StatusConflict, "schedule_paused"
			}
			sweepCode, sweepErr := deleteUnpausedResumeRow(api, mv, id, "s1")
			_, left, err := e.st.GetSchedule(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if sweepCode != wantCode || sweepErr != wantErr || left != (wantErr != "") {
				t.Errorf("%s: unless paused: %d %s, still there %v; want %d %s", v.name, sweepCode, sweepErr, left, wantCode, wantErr)
			}
			if !left {
				if err := e.st.CreateSchedule(ctx, row); err != nil {
					t.Fatal(err)
				}
			}

			code, errCode := deleteLimitResumeRow(api, mv, id, "s1")
			_, there, err := e.st.GetSchedule(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if want {
				taken++
				if code != http.StatusOK || there {
					t.Errorf("%s: %d %s, still there %v; want it deleted", v.name, code, errCode, there)
				}
				continue
			}
			kept++
			if code != http.StatusConflict || errCode != "not_limit_resume" || !there {
				t.Errorf("%s: %d %s, still there %v; want 409 not_limit_resume and the row kept", v.name, code, errCode, there)
			}
		}
		if taken < 12 || kept < 20 || paused == 0 || paused == taken || editedPaused == 0 {
			t.Fatalf("control: %d rows were bookings (%d paused) and %d were not (%d paused)", taken, paused, kept, editedPaused)
		}

		if err := e.st.CreateSchedule(ctx, limitResumeRow(mv, "sch_other", "s2")); err != nil {
			t.Fatal(err)
		}
		if code, errCode := deleteLimitResumeRow(api, mv, "sch_other", "s1"); code != http.StatusConflict || errCode != "not_limit_resume" {
			t.Errorf("another session's booking = %d %s, want 409 not_limit_resume", code, errCode)
		}
		if code, errCode := deleteUnpausedResumeRow(api, mv, "sch_other", "s1"); code != http.StatusConflict || errCode != "not_limit_resume" {
			t.Errorf("unless paused: another session's booking = %d %s, want 409 not_limit_resume", code, errCode)
		}
		if code, errCode := deleteLimitResumeRow(api, mv, "sch_other", ""); code != http.StatusBadRequest || errCode != "bad_session" {
			t.Errorf("no session = %d %s, want 400 bad_session", code, errCode)
		}
		if code, errCode := deleteLimitResumeRow(api, mv, "sch_missing", "s1"); code != http.StatusNotFound || errCode != "not_found" {
			t.Errorf("a missing row = %d %s, want 404 not_found", code, errCode)
		}
		// Another member's booking is a missing one, and stays.
		b := store.MembershipView{MembershipID: e.members["b"], TenantID: e.t1.ID}
		if err := e.st.CreateSchedule(ctx, limitResumeRow(b, "sch_b", "s1")); err != nil {
			t.Fatal(err)
		}
		if code, _ := deleteLimitResumeRow(api, mv, "sch_b", "s1"); code != http.StatusNotFound {
			t.Errorf("another member's row = %d, want 404", code)
		}
		if code, _ := deleteUnpausedResumeRow(api, mv, "sch_b", "s1"); code != http.StatusNotFound {
			t.Errorf("unless paused: another member's row = %d, want 404", code)
		}
		if ok, err := e.st.DeleteLimitResume(ctx, "sch_b", mv.MembershipID, schedlimit.BookingOf("s1")); ok || err != nil {
			t.Errorf("the store deleted another member's row: %v %v", ok, err)
		}
		if ok, err := e.st.DeleteLimitResumeUnlessPaused(ctx, "sch_b", mv.MembershipID, schedlimit.BookingOf("s1")); ok || err != nil {
			t.Errorf("unless paused: the store deleted another member's row: %v %v", ok, err)
		}
	})
}

// The edit as a person makes it in the Console: a booking whose time alone moved is still the session's,
// one given another prompt is theirs.
func TestScheduleDeleteLimitResumeAfterAConsoleEdit(t *testing.T) {
	eachDialect(t, func(t *testing.T, e *inboxEnv) {
		ctx := context.Background()
		mv := store.MembershipView{MembershipID: e.members["a"], TenantID: e.t1.ID}
		api := newScheduleAPI(&manager{store: e.st})
		for i, tc := range []struct {
			name, patch string
			code        int
		}{
			{"moved to another time", fmt.Sprintf(`"spec":%q`, time.Now().UTC().Add(3*time.Hour).Format(time.RFC3339)), http.StatusOK},
			{"another prompt", `"prompt":"write the weekly report"`, http.StatusConflict},
			{"made to repeat", `"spec_kind":"cron","spec":"0 9 * * 1"`, http.StatusConflict},
		} {
			for route, del := range map[string]func(scheduleAPI, store.MembershipView, string, string) (int, string){
				"limit-resume": deleteLimitResumeRow, "unless-paused": deleteUnpausedResumeRow,
			} {
				id := fmt.Sprintf("sch_%s_%d", route, i)
				if err := e.st.CreateSchedule(ctx, limitResumeRow(mv, id, "s1")); err != nil {
					t.Fatal(err)
				}
				w := e.do("a", "PATCH", "/api/schedules/"+id, json.RawMessage(`{"generation":0,`+tc.patch+`}`))
				if w.Code != http.StatusOK {
					t.Fatalf("%s: the edit answered %d %s", tc.name, w.Code, w.Body)
				}
				if code, errCode := del(api, mv, id, "s1"); code != tc.code || (code == http.StatusConflict && errCode != "not_limit_resume") {
					t.Errorf("%s, %s: %d %s, want %d", tc.name, route, code, errCode, tc.code)
				}
			}
		}
	})
}
