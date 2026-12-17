package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func scheduleChangedAnswer(rr *httptest.ResponseRecorder) bool {
	return rr.Code == http.StatusConflict && strings.Contains(rr.Body.String(), "schedule_changed")
}

// A retarget confirmation left open in one tab cannot overwrite what a second tab did meanwhile
// (#5492). Driven through the member route, so what the Console sends and reads back is what is
// judged: both tabs start from the same list.
func TestScheduleStaleRetargetCannotOverwriteASecondTab(t *testing.T) {
	for _, c := range []struct {
		name   string
		second func(e *inboxEnv, id string, gen int) *httptest.ResponseRecorder
		want   func(s store.Schedule) bool
	}{
		{"another target", func(e *inboxEnv, id string, gen int) *httptest.ResponseRecorder {
			return e.do("a", "PATCH", "/api/schedules/"+id, map[string]any{"generation": gen, "reuse_target": "second-tab"})
		}, func(s store.Schedule) bool { return s.SessionMode == "reuse" && s.ReuseTarget == "second-tab" }},
		{"assistant mode", func(e *inboxEnv, id string, gen int) *httptest.ResponseRecorder {
			return e.do("a", "PATCH", "/api/schedules/"+id, map[string]any{"generation": gen, "session_mode": "assistant", "reuse_target": "conv-1"})
		}, func(s store.Schedule) bool { return s.SessionMode == "assistant" && s.ReuseTarget == "conv-1" }},
		{"pause", func(e *inboxEnv, id string, _ int) *httptest.ResponseRecorder {
			return e.do("a", "POST", "/api/schedules/"+id+"/pause", nil)
		}, func(s store.Schedule) bool { return !s.Enabled && s.ReuseTarget == "old-sess" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newInboxEnv(t)
			ctx := context.Background()
			now := store.NowTS()
			sc := store.Schedule{ID: "sch_tabs", MembershipID: e.members["a"], TenantID: "default", SpecKind: "interval", Spec: "3600",
				SessionMode: "reuse", ReuseTarget: "old-sess", MissingTargetPolicy: "fail", Prompt: "p", Enabled: true,
				NextRun: "2099-01-01T00:00:00Z", CreatedAt: now, UpdatedAt: now}
			applyScheduleDefaults(&sc)
			if err := e.st.CreateSchedule(ctx, sc); err != nil {
				t.Fatal(err)
			}
			list := decode[[]scheduleDTO](t, e.do("a", "GET", "/api/schedules", nil))
			if len(list) != 1 {
				t.Fatalf("list: %+v", list)
			}
			seen := list[0].Generation

			if rr := c.second(e, sc.ID, seen); rr.Code != http.StatusOK {
				t.Fatalf("second tab: %d %s", rr.Code, rr.Body.String())
			}
			rr := e.do("a", "PATCH", "/api/schedules/"+sc.ID, map[string]any{"generation": seen, "reuse_target": "first-tab"})
			if !scheduleChangedAnswer(rr) {
				t.Fatalf("stale retarget: %d %s, want 409 schedule_changed", rr.Code, rr.Body.String())
			}
			got, _, _ := e.st.GetSchedule(ctx, sc.ID)
			if !c.want(got) {
				t.Fatalf("the stale retarget changed the row: %+v", got)
			}

			// After a refresh the same member edit goes through.
			list = decode[[]scheduleDTO](t, e.do("a", "GET", "/api/schedules", nil))
			rr = e.do("a", "PATCH", "/api/schedules/"+sc.ID, map[string]any{"generation": list[0].Generation, "reuse_target": "first-tab"})
			if rr.Code != http.StatusOK {
				t.Fatalf("retarget after a refresh: %d %s", rr.Code, rr.Body.String())
			}
			// The answer carries the new version, so the next edit from it needs no list read.
			next := decode[scheduleDTO](t, rr)
			if rr := e.do("a", "PATCH", "/api/schedules/"+sc.ID, map[string]any{"generation": next.Generation, "spec_label": "x"}); rr.Code != http.StatusOK {
				t.Fatalf("edit from the returned version: %d %s", rr.Code, rr.Body.String())
			}
		})
	}
}

// The Console face must say which version it edits; the token face may leave it out, and is held to
// it when it does say (#5492).
func TestScheduleEditPreconditionPerFace(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	api.holdTokenWrites = false
	var d scheduleDTO
	_ = json.Unmarshal(doJSON(api.create, mv, "POST", approvalBody, "").Body.Bytes(), &d)
	prompt := func() string {
		t.Helper()
		sch, _, err := api.store.GetSchedule(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		return sch.Prompt
	}

	if rr := doJSON(api.update, mv, "PATCH", `{"prompt":"no version"}`, d.ID); rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "schedule_generation_required") || prompt() != "p" {
		t.Fatalf("Console edit without a generation: %d %s, prompt %q", rr.Code, rr.Body.String(), prompt())
	}
	if rr := doTokenJSON(api.update, mv, "PATCH", `{"prompt":"token"}`, d.ID); rr.Code != http.StatusOK || prompt() != "token" {
		t.Fatalf("token edit without a generation: %d %s, prompt %q", rr.Code, rr.Body.String(), prompt())
	}
	if rr := doTokenJSON(api.update, mv, "PATCH", `{"generation":0,"prompt":"stale token"}`, d.ID); !scheduleChangedAnswer(rr) || prompt() != "token" {
		t.Fatalf("token edit from a stale generation: %d %s, prompt %q", rr.Code, rr.Body.String(), prompt())
	}
	// Stale wins over a field the new version would refuse: the member has to look at it first.
	if rr := consolePatchAt(api, mv, `{"spec":"not a spec"}`, d.ID, 0); !scheduleChangedAnswer(rr) {
		t.Fatalf("stale and invalid: %d %s", rr.Code, rr.Body.String())
	}
	if rr := consolePatch(api, mv, `{"prompt":"current"}`, d.ID); rr.Code != http.StatusOK || prompt() != "current" {
		t.Fatalf("Console edit of the current version: %d %s, prompt %q", rr.Code, rr.Body.String(), prompt())
	}
}

// Another edit landing between the handler's read and its write is a changed schedule, not a raced
// run: the form it came from must not be sent again (#5492).
func TestScheduleEditRacingAnotherEditIsChanged(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	var d scheduleDTO
	_ = json.Unmarshal(doJSON(api.create, mv, "POST", approvalBody, "").Body.Bytes(), &d)
	st := api.store
	api.store = &writeAfterStore{ScheduleStore: st, before: func() {
		cur, _, _ := st.GetSchedule(ctx, d.ID)
		cur.SpecLabel = "second tab"
		if err := st.UpdateSchedule(ctx, cur, cur.Arm()); err != nil {
			t.Error(err)
		}
	}}
	if rr := consolePatchAt(api, mv, `{"prompt":"first tab"}`, d.ID, d.Generation); !scheduleChangedAnswer(rr) {
		t.Fatalf("edit racing an edit: %d %s, want 409 schedule_changed", rr.Code, rr.Body.String())
	}
	if got, _, _ := st.GetSchedule(ctx, d.ID); got.SpecLabel != "second tab" || got.Prompt != "p" {
		t.Fatalf("the refused edit changed the row: %+v", got)
	}
}
