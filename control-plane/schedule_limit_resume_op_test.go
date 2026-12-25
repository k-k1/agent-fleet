package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func limitResumeOpBody(at time.Time, op string) string {
	b, _ := json.Marshal(map[string]any{
		"session": "s1", "resume_at": at.UTC().Format(time.RFC3339), "agent_kind": "claude", "locale": "en", "op": op,
	})
	return string(b)
}

// An Agent that lost the answer to its booking finds the row by the op it sent, whatever became of the
// row since, and finds nothing once the row is gone or a person made another schedule of it (#6941).
func TestLimitResumeIsFoundByItsOp(t *testing.T) {
	eachDialect(t, func(t *testing.T, e *inboxEnv) {
		ctx := context.Background()
		mv := store.MembershipView{MembershipID: e.members["a"], TenantID: e.t1.ID}
		api := newScheduleAPI(&manager{store: e.st})
		find := func(mv store.MembershipView, op string) (int, scheduleOutcomeDTO, string) {
			t.Helper()
			w := httptest.NewRecorder()
			api.limitResumeByOp(w, httptest.NewRequest("GET", "/internal/schedules/limit-resume?op="+op, nil), mv)
			var out scheduleOutcomeDTO
			var bad struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			_ = json.Unmarshal(w.Body.Bytes(), &bad)
			return w.Code, out, bad.Error.Code
		}
		book := func(at time.Time, op string, want int) string {
			t.Helper()
			w := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeOpBody(at, op), "")
			if w.Code != want {
				t.Fatalf("book: %d %s, want %d", w.Code, w.Body.String(), want)
			}
			return decode[scheduleDTO](t, w).ID
		}
		wantNone := func(name string, mv store.MembershipView, op string) {
			t.Helper()
			if code, out, errCode := find(mv, op); code != http.StatusNotFound || errCode != "not_found" {
				t.Errorf("%s: %d %s %+v, want 404 not_found", name, code, errCode, out)
			}
		}
		wantRow := func(name, op, id, outcome string) {
			t.Helper()
			if code, out, _ := find(mv, op); code != http.StatusOK || out.ScheduleID != id || out.Outcome != outcome {
				t.Errorf("%s: %d %+v, want %s %s", name, code, out, id, outcome)
			}
		}
		const op1, op2, op3 = "op_1aaaaaaaaaaaaaaa", "op_2aaaaaaaaaaaaaaa", "op_3aaaaaaaaaaaaaaa"
		at := time.Now().Add(time.Hour)

		wantNone("before the booking", mv, op1)
		id := book(at, op1, http.StatusCreated)
		wantRow("booked", op1, id, scheduleOutcomePending)
		wantNone("another member", store.MembershipView{MembershipID: e.members["b"], TenantID: e.t1.ID}, op1)

		// A resend with an op of its own takes the row over, moved or not; one without leaves the op.
		row, _, err := e.st.GetSchedule(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got := book(at, op2, http.StatusOK); got != id {
			t.Fatalf("exact resend booked %s", got)
		}
		wantRow("exact resend", op2, id, scheduleOutcomePending)
		wantNone("the op the resend replaced", mv, op1)
		if after, _, _ := e.st.GetSchedule(ctx, id); after.Generation != row.Generation {
			t.Errorf("generation %d -> %d: the op is not an edit", row.Generation, after.Generation)
		}
		if got := book(at.Add(time.Minute), op3, http.StatusOK); got != id {
			t.Fatalf("moved resend booked %s", got)
		}
		wantRow("moved resend", op3, id, scheduleOutcomePending)
		book(at.Add(time.Minute), "", http.StatusOK)
		wantRow("a resend from an older Agent", op3, id, scheduleOutcomePending)

		if err := e.st.SetScheduleEnabled(ctx, id, mv.MembershipID, false, "", store.NowTS()); err != nil {
			t.Fatal(err)
		}
		wantRow("paused by a person", op3, id, scheduleOutcomePaused)
		if _, err := e.st.DB().ExecContext(ctx, `UPDATE schedule SET last_run=?, last_status='fired', rearmed_after_run=0 WHERE id='`+id+`'`, store.NowTS()); err != nil {
			t.Fatal(err)
		}
		wantRow("fired", op3, id, scheduleOutcomeFired)
		if _, err := e.st.DB().ExecContext(ctx, `UPDATE schedule SET prompt='water the plants' WHERE id='`+id+`'`); err != nil {
			t.Fatal(err)
		}
		wantNone("made into another schedule", mv, op3)

		id = book(at, op1, http.StatusCreated)
		if err := e.st.DeleteSchedule(ctx, id, mv.MembershipID); err != nil {
			t.Fatal(err)
		}
		wantNone("deleted", mv, op1)
	})
}

// A row without an op must never be found, and an op is bounded before it reaches the store.
func TestLimitResumeOpIsChecked(t *testing.T) {
	api, _, mv := newSchedAPITest(t)
	at := time.Now().Add(time.Hour)
	if w := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeBody(at), ""); w.Code != http.StatusCreated {
		t.Fatalf("control: %d %s", w.Code, w.Body.String())
	}
	for _, op := range []string{"", "short", "op_0123456789%20abcdef", strings.Repeat("a", 65)} {
		w := httptest.NewRecorder()
		api.limitResumeByOp(w, httptest.NewRequest("GET", "/internal/schedules/limit-resume?op="+op, nil), mv)
		if w.Code != http.StatusBadRequest {
			t.Errorf("lookup of %q: %d %s, want 400", op, w.Code, w.Body.String())
		}
		if op == "" {
			continue // a booking without an op is an older Agent's
		}
		if w := doTokenJSON(api.createLimitResume, mv, "POST", limitResumeOpBody(at, op), ""); w.Code != http.StatusBadRequest {
			t.Errorf("booking with %q: %d %s, want 400", op, w.Code, w.Body.String())
		}
	}
}
