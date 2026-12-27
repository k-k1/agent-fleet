package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// duringFirer runs during while the fire of schedule id is being delivered, which is where a
// person's write lands when it races the scheduler.
type duringFirer struct {
	fakeFirer
	id     string
	during func()
}

func (f *duringFirer) fire(ctx context.Context, sch store.Schedule, slot time.Time) (string, string, error) {
	if sch.ID == f.id && f.during != nil {
		f.during()
	}
	return f.fakeFirer.fire(ctx, sch, slot)
}

// count is how many times schedule id fired.
func (f *duringFirer) count(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, got := range f.fired {
		if got == id {
			n++
		}
	}
	return n
}

// A fire's record advances the ledger only while the row still holds the booking the fire was
// taken from (#5777): a re-arm, a pause or a run-now made during the delivery stands, the run is
// still stamped and appended to the history. An edit that leaves the time alone does not count
// as a new booking, so the slot is spent and does not fire twice. On both dialects.
func TestSchedulerFireKeepsABookingMadeDuringDelivery(t *testing.T) {
	eachStoreDialect(t, testSchedulerFireKeepsABookingMadeDuringDelivery)
}

func testSchedulerFireKeepsABookingMadeDuringDelivery(t *testing.T, st *store.SQL) {
	ctx := context.Background()
	mid := realMembership(t, st, ctx)
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	n := 0
	create := func(t *testing.T, kind, spec string) store.Schedule {
		t.Helper()
		n++
		sc := store.Schedule{ID: fmt.Sprintf("sch_r%d", n), MembershipID: mid, TenantID: "default", SpecKind: kind, Spec: spec,
			TZ: "UTC", SessionMode: "new", Prompt: "p", Enabled: true, NextRun: past, CreatedAt: past, UpdatedAt: past}
		if err := st.CreateSchedule(ctx, sc); err != nil {
			t.Fatal(err)
		}
		// A row a failed step leaves due must not fire in the next step's tick.
		t.Cleanup(func() { _ = st.SetScheduleEnabled(ctx, sc.ID, mid, false, "", store.NowTS()) })
		got, _, _ := st.GetSchedule(ctx, sc.ID)
		return got
	}
	tickAt := func(now time.Time, id string, during func()) *duringFirer {
		f := &duringFirer{id: id, during: during}
		newScheduler(st, f, time.Minute).tickAt(ctx, now)
		return f
	}
	tick := func(id string, during func()) *duringFirer { return tickAt(time.Now().UTC(), id, during) }
	get := func(t *testing.T, id string) store.Schedule {
		t.Helper()
		got, ok, err := st.GetSchedule(ctx, id)
		if err != nil || !ok {
			t.Fatalf("get %s: %v %v", id, ok, err)
		}
		return got
	}
	// triggers lists the run history's triggers sorted: two fires can share a fired_at second, so
	// the history's order between them is not defined.
	triggers := func(t *testing.T, id string) string {
		t.Helper()
		r, err := st.ListScheduleRuns(ctx, id, mid, 50)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, run := range r {
			out = append(out, run.Trigger)
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	stamped := func(t *testing.T, got store.Schedule) {
		t.Helper()
		if got.LastRun == "" || got.LastStatus != "fired" {
			t.Errorf("the run is not stamped: last_run=%q last_status=%q", got.LastRun, got.LastStatus)
		}
	}
	// runNow arms a run-now on a fresh row; the fire of it is what the steps below race.
	runNow := func(t *testing.T, kind, spec string) store.Schedule {
		t.Helper()
		sc := create(t, kind, spec)
		if err := st.MarkManualFirePending(ctx, sc.ID, mid, store.ScheduleOriginConsole, past, past); err != nil {
			t.Fatal(err)
		}
		return sc
	}
	// The writes a person makes during a delivery run on the fire's goroutine: they report, never stop.
	must := func(t *testing.T, err error) {
		if err != nil {
			t.Error(err)
		}
	}

	t.Run("run-now, then a resume to a later time", func(t *testing.T) {
		// The issue's case: a once run early, paused and resumed to its own time while it fires.
		sc := runNow(t, "once", future)
		f := tick(sc.ID, func() {
			must(t, st.SetScheduleEnabled(ctx, sc.ID, mid, false, "", store.NowTS()))
			must(t, st.SetScheduleEnabled(ctx, sc.ID, mid, true, future, store.NowTS()))
		})
		if f.count(sc.ID) != 1 {
			t.Fatalf("fired %d times, want 1", f.count(sc.ID))
		}
		got := get(t, sc.ID)
		if !got.Enabled || got.NextRun != future || !got.RearmedAfterRun {
			t.Fatalf("the resume was lost: enabled=%v next_run=%q rearmed=%v", got.Enabled, got.NextRun, got.RearmedAfterRun)
		}
		if got.ManualFirePending {
			t.Error("the run-now flag is still set: the resumed fire would run as manual")
		}
		stamped(t, got)
		if tr := triggers(t, sc.ID); tr != "manual" {
			t.Fatalf("run history: %s", tr)
		}
		if o := scheduleOutcomeOf(got); o.Outcome != scheduleOutcomePending {
			t.Errorf("outcome = %q, want pending", o.Outcome)
		}
		// Paused after that, it reads as paused, not as the earlier run's result.
		must(t, st.SetScheduleEnabled(ctx, sc.ID, mid, false, "", store.NowTS()))
		if o := scheduleOutcomeOf(get(t, sc.ID)); o.Outcome != scheduleOutcomePaused {
			t.Errorf("outcome after a pause = %q, want paused", o.Outcome)
		}
	})

	t.Run("run-now, then a resume to a time that is due when the fire is recorded", func(t *testing.T) {
		// A slow delivery outlasts the resumed time: that slot is still the regular one.
		sc := runNow(t, "interval", "3600")
		var at string
		tick(sc.ID, func() {
			at = store.NowTS()
			must(t, st.SetScheduleEnabled(ctx, sc.ID, mid, false, "", at))
			must(t, st.SetScheduleEnabled(ctx, sc.ID, mid, true, at, at))
		})
		got := get(t, sc.ID)
		if got.NextRun != at || got.ManualFirePending {
			t.Fatalf("after the fire: next_run=%q (want %q) manual=%v", got.NextRun, at, got.ManualFirePending)
		}
		if f := tickAt(time.Now().Add(time.Second).UTC(), sc.ID, nil); f.count(sc.ID) != 1 {
			t.Fatalf("the resumed slot did not fire: %d", f.count(sc.ID))
		}
		if tr := triggers(t, sc.ID); tr != "manual,scheduled" {
			t.Fatalf("run history: %s, want the resumed slot as scheduled", tr)
		}
	})

	t.Run("run-now, then an edit that moves the time", func(t *testing.T) {
		sc := runNow(t, "interval", "3600")
		var at string
		tick(sc.ID, func() {
			cur, _, err := st.GetSchedule(ctx, sc.ID)
			must(t, err)
			at = store.NowTS()
			if at == cur.NextRun {
				at = time.Now().Add(time.Second).UTC().Format(time.RFC3339)
			}
			from := cur.Arm()
			cur.NextRun, cur.UpdatedAt = at, at
			must(t, st.UpdateSchedule(ctx, cur, from))
		})
		got := get(t, sc.ID)
		if got.NextRun != at || got.ManualFirePending {
			t.Fatalf("after the fire: next_run=%q (want %q) manual=%v", got.NextRun, at, got.ManualFirePending)
		}
		stamped(t, got)
	})

	t.Run("run-now, then a pause", func(t *testing.T) {
		sc := runNow(t, "interval", "3600")
		tick(sc.ID, func() { must(t, st.SetScheduleEnabled(ctx, sc.ID, mid, false, "", store.NowTS())) })
		got := get(t, sc.ID)
		if got.Enabled || got.NextRun != "" || got.ManualFirePending {
			t.Fatalf("after the fire: enabled=%v next_run=%q manual=%v", got.Enabled, got.NextRun, got.ManualFirePending)
		}
		stamped(t, got)
	})

	t.Run("run-now, then an edit that disables it", func(t *testing.T) {
		sc := runNow(t, "interval", "3600")
		tick(sc.ID, func() {
			cur, _, err := st.GetSchedule(ctx, sc.ID)
			must(t, err)
			from := cur.Arm()
			cur.Enabled, cur.UpdatedAt = false, store.NowTS()
			must(t, st.UpdateSchedule(ctx, cur, from))
		})
		got := get(t, sc.ID)
		if got.Enabled || got.ManualFirePending {
			t.Fatalf("after the fire: enabled=%v manual=%v", got.Enabled, got.ManualFirePending)
		}
		stamped(t, got)
	})

	t.Run("a pause of a cron", func(t *testing.T) {
		sc := create(t, "cron", "0 9 * * *")
		tick(sc.ID, func() { must(t, st.SetScheduleEnabled(ctx, sc.ID, mid, false, "", store.NowTS())) })
		got := get(t, sc.ID)
		if got.Enabled || got.NextRun != "" {
			t.Fatalf("the pause was undone: enabled=%v next_run=%q", got.Enabled, got.NextRun)
		}
		stamped(t, got)
	})

	t.Run("a run-now during a scheduled fire", func(t *testing.T) {
		sc := create(t, "interval", "3600")
		var at string
		tick(sc.ID, func() {
			at = store.NowTS()
			must(t, st.MarkManualFirePending(ctx, sc.ID, mid, store.ScheduleOriginConsole, at, at))
		})
		got := get(t, sc.ID)
		if !got.Enabled || got.NextRun != at || !got.ManualFirePending {
			t.Fatalf("the run-now was lost: enabled=%v next_run=%q manual=%v", got.Enabled, got.NextRun, got.ManualFirePending)
		}
		stamped(t, got)
		// The next tick delivers it, as a manual run.
		if f := tickAt(time.Now().Add(time.Second).UTC(), sc.ID, nil); f.count(sc.ID) != 1 {
			t.Fatalf("the run-now did not fire: %d", f.count(sc.ID))
		}
		if tr := triggers(t, sc.ID); tr != "manual,scheduled" {
			t.Fatalf("run history: %s", tr)
		}
		if got := get(t, sc.ID); got.ManualFirePending || got.NextRun <= at {
			t.Fatalf("after the run-now's fire: manual=%v next_run=%q", got.ManualFirePending, got.NextRun)
		}
	})

	t.Run("a second run-now during a manual fire", func(t *testing.T) {
		sc := runNow(t, "interval", "3600")
		var at string
		// The fire's own clock is a minute behind the press, as it is after a slow delivery.
		tickAt(time.Now().Add(-time.Minute).UTC(), sc.ID, func() {
			at = store.NowTS()
			must(t, st.MarkManualFirePending(ctx, sc.ID, mid, store.ScheduleOriginConsole, at, at))
		})
		got := get(t, sc.ID)
		if got.NextRun != at || !got.ManualFirePending {
			t.Fatalf("the second run-now was lost: next_run=%q manual=%v", got.NextRun, got.ManualFirePending)
		}
		if f := tick(sc.ID, nil); f.count(sc.ID) != 1 {
			t.Fatalf("the second run-now did not fire: %d", f.count(sc.ID))
		}
		if tr := triggers(t, sc.ID); tr != "manual,manual" {
			t.Fatalf("run history: %s", tr)
		}
	})

	t.Run("an edit that keeps the time spends the slot", func(t *testing.T) {
		sc := create(t, "once", past)
		tick(sc.ID, func() {
			cur, _, err := st.GetSchedule(ctx, sc.ID)
			must(t, err)
			cur.SpecLabel, cur.UpdatedAt = "renamed", store.NowTS()
			must(t, st.UpdateSchedule(ctx, cur, cur.Arm()))
		})
		got := get(t, sc.ID)
		if got.Enabled || got.NextRun != "" || got.SpecLabel != "renamed" {
			t.Fatalf("the spent once is still armed: enabled=%v next_run=%q label=%q", got.Enabled, got.NextRun, got.SpecLabel)
		}
		if f := tick(sc.ID, nil); f.count(sc.ID) != 0 {
			t.Fatalf("the slot fired again: %d", f.count(sc.ID))
		}
	})

	t.Run("an edit that keeps the time keeps a pending run-now", func(t *testing.T) {
		sc := runNow(t, "interval", "3600")
		cur := get(t, sc.ID)
		cur.SpecLabel, cur.UpdatedAt = "renamed", store.NowTS()
		if err := st.UpdateSchedule(ctx, cur, cur.Arm()); err != nil {
			t.Fatal(err)
		}
		if got := get(t, sc.ID); !got.ManualFirePending || got.NextRun != past {
			t.Fatalf("a label edit dropped the run-now: manual=%v next_run=%q", got.ManualFirePending, got.NextRun)
		}
	})

	t.Run("no write in between advances the ledger", func(t *testing.T) {
		sc := create(t, "interval", "3600")
		tick(sc.ID, nil)
		got := get(t, sc.ID)
		if !got.Enabled || got.NextRun <= store.NowTS() || got.RearmedAfterRun {
			t.Fatalf("not advanced: enabled=%v next_run=%q rearmed=%v", got.Enabled, got.NextRun, got.RearmedAfterRun)
		}
	})
}

// A gated fire's record advances from the next_run its claim wrote, not from the slot it listed:
// otherwise every gated fire would read as superseded and keep a stale rearmed_after_run.
func TestGateFireRecordAdvancesFromTheClaim(t *testing.T) {
	e := newGateEnv(t, shortGap)
	// Paused and resumed to the slot, so the row carries rearmed_after_run into the fire.
	if err := e.st.SetScheduleEnabled(e.ctx, "sch_g", e.mid, false, "", store.NowTS()); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetScheduleEnabled(e.ctx, "sch_g", e.mid, true, gateSlot, store.NowTS()); err != nil {
		t.Fatal(err)
	}
	if !e.row(t).RearmedAfterRun {
		t.Fatal("setup: the resume did not set rearmed_after_run")
	}
	e.gate.set(redItems, nil)
	e.sc.tickAt(e.ctx, gateNow)
	if e.fired() != 1 {
		t.Fatalf("fired %d, want 1", e.fired())
	}
	row := e.row(t)
	if row.RearmedAfterRun || row.LastStatus != "fired" || row.GateLastVerdict != gateVerdictFire {
		t.Fatalf("the fire was not recorded as the row's run: rearmed=%v last_status=%q verdict=%q",
			row.RearmedAfterRun, row.LastStatus, row.GateLastVerdict)
	}
}
