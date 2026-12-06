package store

import (
	"context"
	"errors"
	"testing"
)

// UpdateSchedule refuses a write when any one column of the booking it read has moved while the
// generation has not, which is what a fire's record, a gate evaluation, a hold for removal and
// run-now do (#5998). Each column is moved alone, so each is pinned on its own. On both dialects.
func TestUpdateScheduleRefusesAMovedBooking(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := context.Background()
		const slot = "2026-10-03T09:00:00Z"
		for i, c := range []struct {
			name, set string
			v         any
		}{
			{"nothing moved", "", nil},
			{"next_run", "next_run", "2026-10-03T10:00:00Z"},
			{"enabled", "enabled", 0},
			{"manual_fire_pending", "manual_fire_pending", 1},
		} {
			t.Run(c.name, func(t *testing.T) {
				id := "s" + string(rune('a'+i))
				if err := st.CreateSchedule(ctx, Schedule{ID: id, MembershipID: "m1", TenantID: "default", SpecKind: "interval",
					Spec: "3600", Prompt: "p", Enabled: true, NextRun: slot}); err != nil {
					t.Fatal(err)
				}
				read, _, err := st.GetSchedule(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if c.set != "" {
					if _, err := st.db.ExecContext(ctx, `UPDATE schedule SET `+c.set+`=? WHERE id=?`, c.v, id); err != nil {
						t.Fatal(err)
					}
				}
				edit := read
				edit.Prompt = "edited"
				err = st.UpdateSchedule(ctx, edit, read.Arm())
				got, _, gerr := st.GetSchedule(ctx, id)
				if gerr != nil {
					t.Fatal(gerr)
				}
				if c.set == "" {
					if err != nil || got.Prompt != "edited" || got.Generation != read.Generation+1 {
						t.Fatalf("an edit of an unmoved row: err=%v prompt=%q generation %d -> %d", err, got.Prompt, read.Generation, got.Generation)
					}
					return
				}
				if !errors.Is(err, ErrScheduleChanged) {
					t.Fatalf("an edit read before %s moved: %v, want ErrScheduleChanged", c.set, err)
				}
				if got.Prompt != "p" || got.Generation != read.Generation {
					t.Fatalf("the refused edit was written: prompt=%q generation %d -> %d", got.Prompt, read.Generation, got.Generation)
				}
				if got.Arm() == read.Arm() {
					t.Fatalf("the moved %s was written back: %+v", c.set, got.Arm())
				}
			})
		}
	})
}
