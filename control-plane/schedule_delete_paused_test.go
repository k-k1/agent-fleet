package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// DELETE …/unless-paused refuses exactly the rows the outcome read calls paused, whatever put them
// there, and a plain DELETE still removes them (#6936). On both dialects, since the refusal is SQL.
func TestScheduleDeleteUnlessPausedAgreesWithTheOutcome(t *testing.T) {
	eachDialect(t, func(t *testing.T, e *inboxEnv) {
		ctx := context.Background()
		mv := store.MembershipView{MembershipID: e.members["a"], TenantID: e.t1.ID}
		api := newScheduleAPI(&manager{store: e.st})
		del := func(id, suffix string, mv store.MembershipView) (int, string) {
			r := httptest.NewRequest("DELETE", "/internal/schedules/"+id+suffix, nil)
			r.SetPathValue("id", id)
			w := httptest.NewRecorder()
			if suffix == "" {
				api.delete(w, r, mv)
			} else {
				api.deleteUnlessPaused(w, r, mv)
			}
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			return w.Code, body.Error.Code
		}
		exists := func(id string) bool {
			_, ok, err := e.st.GetSchedule(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			return ok
		}

		seen := map[string]int{}
		for bits := range 32 {
			enabled, armed, held, ran, rearmed := bits&1 != 0, bits&2 != 0, bits&4 != 0, bits&8 != 0, bits&16 != 0
			id := fmt.Sprintf("sch_%d", bits)
			row := store.Schedule{ID: id, MembershipID: mv.MembershipID, TenantID: mv.TenantID, SpecKind: "once",
				Spec: "2026-12-30T09:00:00Z", SessionMode: "reuse", ReuseTarget: "s1", Prompt: "p", Enabled: enabled,
				ApprovalPending: held, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}
			if armed {
				row.NextRun = "2026-12-30T09:00:00Z"
			}
			if ran {
				row.LastRun, row.LastStatus = "2026-12-24T09:00:00Z", "fired"
			}
			if err := e.st.CreateSchedule(ctx, row); err != nil {
				t.Fatal(err)
			}
			if rearmed {
				if _, err := e.st.DB().ExecContext(ctx, `UPDATE schedule SET rearmed_after_run=1 WHERE id=?`, id); err != nil {
					t.Fatal(err)
				}
			}
			outcome := readOutcome(t, api, mv, id).Outcome
			seen[outcome]++
			code, errCode := del(id, "/unless-paused", mv)
			name := fmt.Sprintf("enabled=%v armed=%v held=%v ran=%v rearmed=%v (%s)", enabled, armed, held, ran, rearmed, outcome)
			if outcome != scheduleOutcomePaused {
				if code != http.StatusOK || exists(id) {
					t.Errorf("%s: %d %s, still there %v; want it deleted", name, code, errCode, exists(id))
				}
				continue
			}
			if code != http.StatusConflict || errCode != "schedule_paused" || !exists(id) {
				t.Errorf("%s: %d %s, still there %v; want 409 schedule_paused and the row kept", name, code, errCode, exists(id))
			}
			if code, _ := del(id, "", mv); code != http.StatusOK || exists(id) {
				t.Errorf("%s: a plain delete answered %d, still there %v", name, code, exists(id))
			}
		}
		if seen[scheduleOutcomePaused] == 0 || seen[scheduleOutcomePending] == 0 || seen[scheduleOutcomeFired] == 0 {
			t.Fatalf("control: outcomes covered = %v", seen)
		}

		if code, errCode := del("sch_missing", "/unless-paused", mv); code != http.StatusNotFound || errCode != "not_found" {
			t.Errorf("a missing row = %d %s, want 404 not_found", code, errCode)
		}
		// Another member's live row is a missing one, and stays.
		if err := e.st.CreateSchedule(ctx, store.Schedule{ID: "sch_b", MembershipID: e.members["b"], TenantID: mv.TenantID, SpecKind: "once",
			Spec: "2026-12-30T09:00:00Z", NextRun: "2026-12-30T09:00:00Z", Enabled: true, Prompt: "p"}); err != nil {
			t.Fatal(err)
		}
		if code, _ := del("sch_b", "/unless-paused", mv); code != http.StatusNotFound || !exists("sch_b") {
			t.Errorf("another member's row = %d, still there %v", code, exists("sch_b"))
		}
		if ok, err := e.st.DeleteScheduleUnlessPaused(ctx, "sch_b", mv.MembershipID); ok || err != nil || !exists("sch_b") {
			t.Errorf("the store deleted another member's row: %v %v", ok, err)
		}
	})
}
