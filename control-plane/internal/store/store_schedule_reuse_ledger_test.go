package store

import (
	"context"
	"fmt"
	"testing"
)

// The reuse ledger follows the pin and the mode (#5492): the write that changes either empties it, any
// other edit leaves it, and a fire's save lands only while the row is still the one that fire read.
// On both dialects.
func TestScheduleReuseLedgerFollowsThePin(t *testing.T) {
	dialects(t, func(t *testing.T, st *SQL, _ bool) {
		ctx := context.Background()
		const started, later = "2026-10-01T09:00:00Z", "2026-10-02T09:00:00Z"
		n := 0
		get := func(t *testing.T, id string) Schedule {
			t.Helper()
			got, ok, err := st.GetSchedule(ctx, id)
			if err != nil || !ok {
				t.Fatalf("get %s: %v %v", id, ok, err)
			}
			return got
		}
		// seed is a schedule pinned to "a" whose fires have adopted session.
		seed := func(t *testing.T, session string, runs int) Schedule {
			t.Helper()
			n++
			sc := Schedule{ID: fmt.Sprintf("s%d", n), MembershipID: "m1", TenantID: "default", SpecKind: "interval", Spec: "3600",
				Prompt: "p", Enabled: true, NextRun: "2026-10-03T09:00:00Z", SessionMode: "reuse", ReuseTarget: "a",
				ReuseSession: session, ReuseRunCount: runs}
			if session != "" {
				sc.ReuseStartedAt = started
			}
			if err := st.CreateSchedule(ctx, sc); err != nil {
				t.Fatal(err)
			}
			return get(t, sc.ID)
		}
		edit := func(t *testing.T, id string, change func(*Schedule)) {
			t.Helper()
			cur := get(t, id)
			next := cur
			change(&next)
			if err := st.UpdateSchedule(ctx, next, cur.Arm()); err != nil {
				t.Fatal(err)
			}
		}
		wantLedger := func(t *testing.T, id, session, startedAt string, runs int) {
			t.Helper()
			if got := get(t, id); got.ReuseSession != session || got.ReuseStartedAt != startedAt || got.ReuseRunCount != runs {
				t.Fatalf("ledger = %q/%q/%d, want %q/%q/%d", got.ReuseSession, got.ReuseStartedAt, got.ReuseRunCount, session, startedAt, runs)
			}
		}
		toB := func(s *Schedule) { s.ReuseTarget = "b" }
		toA := func(s *Schedule) { s.ReuseTarget = "a" }
		toNew := func(s *Schedule) { s.SessionMode = "new" }
		toReuse := func(s *Schedule) { s.SessionMode = "reuse" }
		prompt := func(s *Schedule) { s.Prompt = "edited" }

		for _, c := range []struct {
			name   string
			change func(*Schedule)
			reset  bool
		}{
			{"the target", toB, true},
			{"the mode", toNew, true},
			{"the prompt", prompt, false},
		} {
			t.Run("an edit of "+c.name, func(t *testing.T) {
				sc := seed(t, "s", 7)
				edit(t, sc.ID, c.change)
				if c.reset {
					wantLedger(t, sc.ID, "", "", 0)
				} else {
					wantLedger(t, sc.ID, "s", started, 7)
				}
			})
		}

		for _, c := range []struct {
			name    string
			session string
			edits   []func(*Schedule)
			saved   bool
		}{
			{"nothing changed", "s", nil, true},
			{"nothing changed, first fire", "", nil, true},
			{"the prompt changed", "s", []func(*Schedule){prompt}, true},
			{"the target changed", "s", []func(*Schedule){toB}, false},
			{"the target changed, first fire", "", []func(*Schedule){toB}, false},
			{"the mode changed, first fire", "", []func(*Schedule){toNew}, false},
			{"the target changed and came back", "s", []func(*Schedule){toB, toA}, false},
			{"the mode changed and came back", "s", []func(*Schedule){toNew, toReuse}, false},
		} {
			t.Run("a fire saves after "+c.name, func(t *testing.T) {
				read := seed(t, c.session, 3)
				for _, e := range c.edits {
					edit(t, read.ID, e)
				}
				before := get(t, read.ID)
				saved, err := st.SetScheduleReuse(ctx, read, "s2", later, 4, later)
				if err != nil || saved != c.saved {
					t.Fatalf("saved=%v err=%v, want %v", saved, err, c.saved)
				}
				if c.saved {
					wantLedger(t, read.ID, "s2", later, 4)
				} else {
					wantLedger(t, read.ID, "", "", 0)
					if got := get(t, read.ID); got.UpdatedAt != before.UpdatedAt {
						t.Fatalf("a refused save moved updated_at: %q -> %q", before.UpdatedAt, got.UpdatedAt)
					}
				}
			})
		}
	})
}
