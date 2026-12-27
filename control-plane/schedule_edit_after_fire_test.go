package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
// same slot a second time (#5998). The same holds for a run-now booked between the read and the
// write. Read again, the same edit goes through and leaves the booking as the other write left it.
// Neither race moves the generation, so the Console rows' precondition (generation 0) still holds,
// what refuses them is the booking, and the answer (schedule_run_raced) lets the same form retry.
// On both dialects.
func TestScheduleEditReadBeforeAFireKeepsTheSlotSpent(t *testing.T) {
	eachStoreDialect(t, testScheduleEditReadBeforeAFireKeepsTheSlotSpent)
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
		// As create stores it, so a token-face edit that changes nothing of the run shape is not held.
		applyScheduleDefaults(&sc)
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

	type check func(t *testing.T, s store.Schedule)
	spentOnce := func(t *testing.T, s store.Schedule) {
		t.Helper()
		if s.Enabled || s.NextRun != "" {
			t.Fatalf("the spent once was re-armed: enabled=%v next_run=%q", s.Enabled, s.NextRun)
		}
	}
	advanced := func(t *testing.T, s store.Schedule) {
		t.Helper()
		if !s.Enabled || s.NextRun <= past {
			t.Fatalf("the spent slot was re-armed: enabled=%v next_run=%q", s.Enabled, s.NextRun)
		}
	}
	runNowKept := func(t *testing.T, s store.Schedule) {
		t.Helper()
		if !s.Enabled || s.NextRun != past || !s.ManualFirePending {
			t.Fatalf("the run-now was cleared: enabled=%v next_run=%q manual=%v", s.Enabled, s.NextRun, s.ManualFirePending)
		}
	}
	type do func(h func(http.ResponseWriter, *http.Request, store.MembershipView), mv store.MembershipView, method, body, id string) *httptest.ResponseRecorder

	for _, c := range []struct {
		name, kind, spec, patch string
		via                     do
		// race is the write that lands between the edit's read and its write; nil is a scheduler tick.
		race func(t *testing.T, id string)
		// kept checks the booking after the refused edit and after the re-read one.
		kept check
		// edited reports whether the patch's own change is on the row.
		edited func(store.Schedule) bool
	}{
		{name: "a once, renamed", kind: "once", spec: past, patch: `{"generation":0,"spec_label":"renamed"}`, via: doJSON,
			kept: spentOnce, edited: func(s store.Schedule) bool { return s.SpecLabel == "renamed" }},
		{name: "an interval, its prompt edited", kind: "interval", spec: "3600", patch: `{"generation":0,"prompt":"edited"}`, via: doJSON,
			kept: advanced, edited: func(s store.Schedule) bool { return s.Prompt == "edited" }},
		// The token face keeps an identical timing's next run, so without the guard this one writes
		// the fired slot back as it is.
		{name: "an interval, the same spec re-sent on the token face", kind: "interval", spec: "3600",
			patch: `{"spec_kind":"interval","spec":"3600","show_in_sessions":true}`, via: doTokenJSON,
			kept: advanced, edited: func(s store.Schedule) bool { return s.ShowInSessions && !s.ApprovalPending }},
		// A run-now booked at the very slot the edit read moves only manual_fire_pending.
		{name: "a run-now at the same instant", kind: "interval", spec: "3600", patch: `{"generation":0,"spec_label":"renamed"}`, via: doJSON,
			race: func(t *testing.T, id string) {
				if err := st.MarkManualFirePending(ctx, id, mid, store.ScheduleOriginConsole, past, store.NowTS()); err != nil {
					t.Error(err)
				}
			},
			kept: runNowKept, edited: func(s store.Schedule) bool { return s.SpecLabel == "renamed" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			sc := create(t, c.kind, c.spec)
			api := newScheduleAPI(&manager{store: st})
			raced := false
			api.store = &writeAfterStore{ScheduleStore: st, before: func() {
				raced = true
				if c.race != nil {
					c.race(t, sc.ID)
				} else if n := fires(sc.ID); n != 1 {
					t.Errorf("the fire between the read and the write fired %d times, want 1", n)
				}
			}}
			rr := c.via(api.update, mv, "PATCH", c.patch, sc.ID)
			if !raced {
				t.Fatalf("the edit never reached its write: %d %s", rr.Code, rr.Body.String())
			}
			if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "schedule_run_raced") {
				t.Fatalf("an edit read before the race: %d %s, want 409 schedule_run_raced", rr.Code, rr.Body.String())
			}
			got := get(t, sc.ID)
			c.kept(t, got)
			if c.edited(got) {
				t.Fatal("the refused edit was written")
			}
			if c.race == nil {
				if n := fires(sc.ID); n != 0 {
					t.Fatalf("the spent slot fired again: %d", n)
				}
			}

			// Read again, the edit lands and leaves the booking as the race left it.
			api.store = st
			if rr := c.via(api.update, mv, "PATCH", c.patch, sc.ID); rr.Code != http.StatusOK {
				t.Fatalf("the edit read after the race: %d %s", rr.Code, rr.Body.String())
			}
			got = get(t, sc.ID)
			c.kept(t, got)
			if !c.edited(got) {
				t.Fatalf("the edit read after the race was not written: %+v", got)
			}
			if c.race == nil {
				if n := fires(sc.ID); n != 0 {
					t.Fatalf("the spent slot fired again after the edit: %d", n)
				}
			}
		})
	}
}
