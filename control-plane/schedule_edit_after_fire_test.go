package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// writeAfterStore runs before once, just before the first UpdateSchedule: the PATCH handler has read
// the row by then, so whatever before does lands between the edit's read and its write.
type writeAfterStore struct {
	store.ScheduleStore
	before func()
}

func (s *writeAfterStore) UpdateSchedule(ctx context.Context, sc store.Schedule, from store.ScheduleArm) error {
	if b := s.before; b != nil {
		s.before = nil
		b()
	}
	return s.ScheduleStore.UpdateSchedule(ctx, sc, from)
}

// An edit that read a due row before the scheduler fired and recorded it is refused rather than
// written: its write would put back the booking the fire spent, and the next tick would fire the
// same slot a second time (#5998). Read again, the same edit goes through and leaves the slot
// spent. On both dialects.
func TestScheduleEditReadBeforeAFireKeepsTheSlotSpent(t *testing.T) {
	archiveDialects(t, testScheduleEditReadBeforeAFireKeepsTheSlotSpent)
}

func testScheduleEditReadBeforeAFireKeepsTheSlotSpent(t *testing.T, st *store.SQL) {
	ctx := context.Background()
	mid := realMembership(t, st, ctx)
	mv := store.MembershipView{MembershipID: mid, TenantID: "default"}
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	n := 0
	create := func(t *testing.T, kind, spec string) store.Schedule {
		t.Helper()
		n++
		sc := store.Schedule{ID: fmt.Sprintf("sch_e%d", n), MembershipID: mid, TenantID: "default", SpecKind: kind, Spec: spec,
			TZ: "UTC", SessionMode: "new", Prompt: "p", Enabled: true, NextRun: past, CreatedAt: past, UpdatedAt: past}
		if err := st.CreateSchedule(ctx, sc); err != nil {
			t.Fatal(err)
		}
		// A row a failed case leaves due must not fire in the next case's tick.
		t.Cleanup(func() { _ = st.SetScheduleEnabled(ctx, sc.ID, mid, false, "", store.NowTS()) })
		return sc
	}
	get := func(t *testing.T, id string) store.Schedule {
		t.Helper()
		got, ok, err := st.GetSchedule(ctx, id)
		if err != nil || !ok {
			t.Fatalf("get %s: %v %v", id, ok, err)
		}
		return got
	}
	fires := func(id string) int {
		f := &duringFirer{id: id}
		newScheduler(st, f, time.Minute).tickAt(ctx, time.Now().UTC())
		return f.count(id)
	}

	for _, c := range []struct {
		name, kind, spec, patch string
		spent                   func(store.Schedule) bool
	}{
		{"a once, renamed", "once", past, `{"spec_label":"renamed"}`,
			func(s store.Schedule) bool { return !s.Enabled && s.NextRun == "" }},
		{"an interval, its prompt edited", "interval", "3600", `{"prompt":"edited"}`,
			func(s store.Schedule) bool { return s.Enabled && s.NextRun > past }},
		{"an interval, the same spec sent again", "interval", "3600", `{"spec_kind":"interval","spec":"3600"}`,
			func(s store.Schedule) bool { return s.Enabled && s.NextRun > past }},
	} {
		t.Run(c.name, func(t *testing.T) {
			sc := create(t, c.kind, c.spec)
			api := newScheduleAPI(&manager{store: st})
			fired := 0
			api.store = &writeAfterStore{ScheduleStore: st, before: func() { fired = fires(sc.ID) }}
			rr := doJSON(api.update, mv, "PATCH", c.patch, sc.ID)
			if fired != 1 {
				t.Fatalf("the fire between the read and the write fired %d times, want 1", fired)
			}
			if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "schedule_changed") {
				t.Fatalf("an edit read before the fire: %d %s, want 409 schedule_changed", rr.Code, rr.Body.String())
			}
			if got := get(t, sc.ID); !c.spent(got) {
				t.Fatalf("the spent slot was re-armed: enabled=%v next_run=%q", got.Enabled, got.NextRun)
			}
			if n := fires(sc.ID); n != 0 {
				t.Fatalf("the spent slot fired again: %d", n)
			}

			// Read again, the edit lands and still leaves the slot spent.
			api.store = st
			if rr := doJSON(api.update, mv, "PATCH", c.patch, sc.ID); rr.Code != http.StatusOK {
				t.Fatalf("the edit read after the fire: %d %s", rr.Code, rr.Body.String())
			}
			if got := get(t, sc.ID); !c.spent(got) {
				t.Fatalf("the edit read after the fire re-armed the slot: enabled=%v next_run=%q", got.Enabled, got.NextRun)
			}
			if n := fires(sc.ID); n != 0 {
				t.Fatalf("the spent slot fired again after the edit: %d", n)
			}
		})
	}
}
