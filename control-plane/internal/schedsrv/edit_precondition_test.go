package schedsrv

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func scheduleChangedAnswer(rr *httptest.ResponseRecorder) bool {
	return rr.Code == http.StatusConflict && strings.Contains(rr.Body.String(), "schedule_changed")
}

// The Console face must say which version it edits; the token face may leave it out, and is held to
// it when it does say (#5492).
func TestScheduleEditPreconditionPerFace(t *testing.T) {
	api, ctx, mv := newSchedAPITest(t)
	api.holdTokenWrites = false
	var d DTO
	_ = json.Unmarshal(doJSON(api.Create, mv, "POST", approvalBody, "").Body.Bytes(), &d)
	prompt := func() string {
		t.Helper()
		sch, _, err := api.store.GetSchedule(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		return sch.Prompt
	}

	if rr := doJSON(api.Update, mv, "PATCH", `{"prompt":"no version"}`, d.ID); rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "schedule_generation_required") || prompt() != "p" {
		t.Fatalf("Console edit without a generation: %d %s, prompt %q", rr.Code, rr.Body.String(), prompt())
	}
	if rr := doTokenJSON(api.Update, mv, "PATCH", `{"prompt":"token"}`, d.ID); rr.Code != http.StatusOK || prompt() != "token" {
		t.Fatalf("token edit without a generation: %d %s, prompt %q", rr.Code, rr.Body.String(), prompt())
	}
	if rr := doTokenJSON(api.Update, mv, "PATCH", `{"generation":0,"prompt":"stale token"}`, d.ID); !scheduleChangedAnswer(rr) || prompt() != "token" {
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
	var d DTO
	_ = json.Unmarshal(doJSON(api.Create, mv, "POST", approvalBody, "").Body.Bytes(), &d)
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
