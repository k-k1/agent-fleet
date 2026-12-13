package sessionx

// The CP's record of a booked resume decides what the sweep does once the clock says the booking
// should be over (#5693, docs/log/47 §4-16): a pending row is held, a paused one is a person's, a
// terminal one with no turn started since retires the stop for good, and an older CP keeps the
// clock-based behaviour (covered by the §4-13 tests, which run with the fixture's unknown answer).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

func TestFetchRateLimitOutcomeMapsTheAnswers(t *testing.T) {
	orig := outcomeGet
	t.Cleanup(func() { outcomeGet = orig })
	for _, tc := range []struct {
		name string
		code int
		body string
		err  error
		want bookingOutcome
	}{
		{"pending", 200, `{"schedule_id":"sch_1","outcome":"pending"}`, nil, outcomePending},
		{"pending, scheduler off", 200, `{"schedule_id":"sch_1","outcome":"pending","scheduler_off":true}`, nil, outcomePending},
		{"paused", 200, `{"schedule_id":"sch_1","outcome":"paused"}`, nil, outcomePaused},
		{"fired", 200, `{"schedule_id":"sch_1","outcome":"fired","status":"fired","fired_at":"2026-12-04T10:00:00Z"}`, nil, outcomeFired},
		{"skipped", 200, `{"schedule_id":"sch_1","outcome":"skipped","status":"skipped_overlap"}`, nil, outcomeSkipped},
		{"failed", 200, `{"schedule_id":"sch_1","outcome":"failed","status":"error:delivery"}`, nil, outcomeFailed},
		{"an outcome this build does not know", 200, `{"schedule_id":"sch_1","outcome":"later"}`, nil, outcomeUnknown},
		{"another row's answer", 200, `{"schedule_id":"sch_2","outcome":"fired"}`, nil, outcomeUnknown},
		{"the Console page of a CP without the route", 200, `<!DOCTYPE html><html></html>`, nil, outcomeUnknown},
		{"a 2xx that is not 200", 202, `{"schedule_id":"sch_1","outcome":"fired"}`, nil, outcomeUnknown},
		{"JSON 404 not_found", 404, `{"error":{"code":"not_found","message":"no such schedule"}}`, nil, outcomeGone},
		{"bare 404 of a CP without the route", 404, "404 page not found\n", nil, outcomeUnknown},
		{"JSON 404 with another code", 404, `{"error":{"code":"route_missing"}}`, nil, outcomeUnknown},
		{"405", 405, "", nil, outcomeUnknown},
		{"500 with a not_found body", 500, `{"error":{"code":"not_found"}}`, nil, outcomeUnknown},
		{"500 with a fired body", 500, `{"schedule_id":"sch_1","outcome":"fired"}`, nil, outcomeUnknown},
		{"no answer", 0, "", errors.New("connection refused"), outcomeUnread},
		{"body timed out", 200, `{"schedule_id":"sch_1","outcome":"fired"}`, context.DeadlineExceeded, outcomeUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var path string
			var timeout time.Duration
			outcomeGet = func(p string, to time.Duration) (int, string, error) {
				path, timeout = p, to
				return tc.code, tc.body, tc.err
			}
			const budget = 2 * time.Second
			if got := fetchRateLimitOutcome("sch_1", budget); got != tc.want {
				t.Errorf("outcome = %q, want %q", got, tc.want)
			}
			if path != "/internal/schedules/sch_1/outcome" || timeout != budget {
				t.Errorf("asked %s within %s", path, timeout)
			}
		})
	}
}

func TestRateLimitSweepSharesOutcomeReadBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRateLimitFixture(t)
		setRateLimitPref(t, false)
		now := time.Now()
		due := now.Add(-rateLimitCleanupGrace - time.Minute)
		episodes := make(map[string]rateLimitState)
		for _, name := range []string{"a", "b", "c", "d", "e"} {
			m := rlCodexMeta()
			m.Name = name
			id := "sch_" + name
			if name == "e" {
				id = ""
			}
			outcomeEpisode(t, m, due.Add(-time.Hour), due, id)
			episodes[name] = stateOf(t, name)
		}
		var requested []string
		var timeouts []time.Duration
		original := outcomeGet
		t.Cleanup(func() { outcomeGet = original })
		readRateLimitOutcome = fetchRateLimitOutcome
		outcomeGet = func(path string, timeout time.Duration) (int, string, error) {
			requested = append(requested, path)
			timeouts = append(timeouts, timeout)
			switch path {
			case "/internal/schedules/sch_a/outcome":
				time.Sleep(2 * time.Second)
				return 200, `{"schedule_id":"sch_a","outcome":"pending"}`, nil
			case "/internal/schedules/sch_b/outcome":
				time.Sleep(timeout)
				return 0, "", context.DeadlineExceeded
			case "/internal/schedules/sch_c/outcome":
				return 200, `{"schedule_id":"sch_c","outcome":"paused"}`, nil
			case "/internal/schedules/sch_d/outcome":
				return 404, "404 page not found\n", nil
			default:
				t.Fatalf("unexpected outcome request %s", path)
				return 0, "", nil
			}
		}
		var sweep rateLimitSweep
		sweep.rateLimitTick(now)
		if want := []time.Duration{rateLimitOutcomeBudget, rateLimitOutcomeBudget - 2*time.Second}; !slices.Equal(timeouts, want) {
			t.Fatalf("first sweep read timeouts = %v, want %v", timeouts, want)
		}
		if got := time.Since(now); got != rateLimitOutcomeBudget {
			t.Errorf("first sweep took %s, want %s", got, rateLimitOutcomeBudget)
		}
		for _, name := range []string{"b", "c", "d"} {
			if got := stateOf(t, name); got != episodes[name] {
				t.Errorf("unread %s changed from %+v to %+v", name, episodes[name], got)
			}
		}
		if _, ok := RateLimitStates.Read("e"); ok || len(f.deleted) != 0 || f.scheduled != 0 {
			t.Errorf("unbooked episode kept=%v, cancelled=%v, booked=%d", ok, f.deleted, f.scheduled)
		}

		requested = nil
		sweep.rateLimitTick(time.Now())
		wantOrder := []string{"/internal/schedules/sch_c/outcome", "/internal/schedules/sch_d/outcome", "/internal/schedules/sch_a/outcome", "/internal/schedules/sch_b/outcome"}
		if !slices.Equal(requested, wantOrder) {
			t.Errorf("second sweep requested %v, want %v", requested, wantOrder)
		}
		if got := stateOf(t, "c"); got.Held != "sch_c" {
			t.Errorf("paused booking was not held after reading it: %+v", got)
		}
		if _, ok := RateLimitStates.Read("d"); ok || !slices.Equal(f.deleted, []string{"sch_d"}) {
			t.Errorf("legacy CP fallback kept episode=%v, cancelled=%v", ok, f.deleted)
		}
	})
}

func TestRateLimitRecoverPreservesUnreadBooking(t *testing.T) {
	f := newRateLimitFixture(t)
	setRateLimitPref(t, true)
	now := time.Now()
	f.codexResetOK, f.codexReset = true, now.Add(time.Hour)
	m := rlCodexMeta()
	due := now.Add(-rateLimitRebookSettle - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_spent")
	st := stateOf(t, m.Name)

	var sweep rateLimitSweep // the earlier reads consumed the budget
	sweep.rateLimitRecover(m, st, now, false, agents.LimitWindow)
	if got := stateOf(t, m.Name); got != st || len(f.deleted) != 0 || f.scheduled != 0 || f.outcomeCalls != 0 {
		t.Errorf("state=%+v, cancelled=%v, booked=%d, reads=%d", got, f.deleted, f.scheduled, f.outcomeCalls)
	}
}

// outcomeEpisode writes a codex managed episode whose booking was due at resumeAt, opened an hour
// before it.
func outcomeEpisode(t *testing.T, m session.Meta, at, resumeAt time.Time, id string) {
	t.Helper()
	session.WriteMeta(m)
	if err := RateLimitStates.Write(m.Name, rateLimitState{
		At: at.Format(time.RFC3339), ResumeAt: resumeAt.Format(time.RFC3339),
		ScheduleID: id, ScheduleTries: 1,
	}); err != nil {
		t.Fatal(err)
	}
}

// recordTurnStart records a turn start for the session now, as a driver's working write does.
func recordTurnStart(m session.Meta) {
	sid := session.UUID(m.Dir, m.Name)
	status.Persist(sid, "idle")
	status.Persist(sid, "working")
}

// A row the CP still calls pending past its instant (a CP that was down or starting) keeps the
// episode and the row: deleting it would drop a resume that is still going to fire. Past the hold
// the clock decides again, so a CP that never ticks does not swallow every later limit.
func TestRateLimitPendingBookingIsHeldPastItsInstant(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexLimited, f.codexResetOK, f.codexReset = true, true, now.Add(4*time.Hour)
	f.outcome = outcomePending
	m := rlCodexMeta()
	due := now.Add(-rateLimitCleanupGrace - time.Minute) // spent and stale by the clock
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_pending")

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	if f.outcomeCalls != 1 || f.scheduled != 0 || len(f.deleted) != 0 {
		t.Fatalf("asked=%d bookings=%d deleted=%v, want 1/0/none while the row is pending",
			f.outcomeCalls, f.scheduled, f.deleted)
	}
	if st := stateOf(t, m.Name); st.ScheduleID != "sch_pending" || st.Unlanded != "" {
		t.Fatalf("state = %+v, want the pending booking kept", st)
	}
	// The chip still says the session waits on its limit (the clock alone would have dropped it).
	if state, _, ok := rateLimitWaiting(m, now); !ok || state != agents.StateLimited {
		t.Errorf("rateLimitWaiting = %q/%v while the resume is held", state, ok)
	}
	// A stopped session's follow-up keeps it too.
	rateLimitFollowUp(m, stateOf(t, m.Name), now, false)
	if len(f.deleted) != 0 || stateOf(t, m.Name).ScheduleID != "sch_pending" {
		t.Fatalf("follow-up deleted %v / state %+v, want the pending row kept", f.deleted, stateOf(t, m.Name))
	}

	later := due.Add(rateLimitOutcomeHold + time.Minute)
	rateLimitRecover(m, stateOf(t, m.Name), later, false, agents.LimitWindow)
	if len(f.deleted) != 1 || f.deleted[0] != "sch_pending" || f.scheduled != 1 {
		t.Errorf("past the hold: deleted=%v bookings=%d, want [sch_pending]/1", f.deleted, f.scheduled)
	}
}

// The resume fired (or was skipped, or failed) and no turn started since the episode opened: the
// session is at the same stop, so the spent row is deleted and that stop is not booked again,
// however many sweeps follow. A turn that starts later is a new stop and books again.
func TestRateLimitResumeThatDidNotLandIsNotRebooked(t *testing.T) {
	for _, o := range []bookingOutcome{outcomeFired, outcomeSkipped, outcomeFailed, outcomeGone} {
		t.Run(string(o), func(t *testing.T) {
			f := newRateLimitFixture(t)
			now := time.Now()
			f.codexLimited, f.codexResetOK, f.codexReset = true, true, now.Add(4*time.Hour)
			f.outcome = o
			m := rlCodexMeta()
			due := now.Add(-rateLimitRebookSettle - time.Minute)
			outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_spent")

			rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
			st := stateOf(t, m.Name)
			if f.scheduled != 0 || st.Unlanded == "" || st.ScheduleID != "" {
				t.Fatalf("bookings=%d state=%+v, want none and an unlanded episode", f.scheduled, st)
			}
			if len(f.deleted) != 1 || f.deleted[0] != "sch_spent" {
				t.Errorf("deleted = %v, want the spent row", f.deleted)
			}
			for i := 1; i <= 3; i++ {
				rateLimitRecover(m, stateOf(t, m.Name), now.Add(time.Duration(i)*10*time.Minute), false, agents.LimitWindow)
			}
			if f.scheduled != 0 || f.outcomeCalls != 1 {
				t.Errorf("later sweeps: bookings=%d asked=%d, want 0/1 for the same stop", f.scheduled, f.outcomeCalls)
			}
			if state, at, ok := rateLimitWaiting(m, now); !ok || state != agents.StateLimited || at != "" {
				t.Errorf("rateLimitWaiting = %q/%q/%v, want limited with no time", state, at, ok)
			}

			recordTurnStart(m) // a person typed, and the limit refused it again: a new stop
			later := now.Add(time.Hour)
			rateLimitRecover(m, stateOf(t, m.Name), later, false, agents.LimitWindow)
			if st := stateOf(t, m.Name); f.scheduled != 1 || st.Unlanded != "" || st.ScheduleID != "sch_test" {
				t.Errorf("new stop: bookings=%d state=%+v, want a fresh booking", f.scheduled, st)
			}
		})
	}
}

// The resume started a turn (the Agent's own record, not the CP's fired) and the limit refused
// it again: that is a new stop, booked as before (docs/log/47 §4-13).
func TestRateLimitResumeThatLandedIsRebooked(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	next := now.Add(4 * time.Hour)
	f.codexLimited, f.codexResetOK, f.codexReset = true, true, next
	f.outcome = outcomeFired
	m := rlCodexMeta()
	due := now.Add(-rateLimitRebookSettle - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_spent")
	recordTurnStart(m)

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	st := stateOf(t, m.Name)
	if f.scheduled != 1 || st.ScheduleID != "sch_test" || st.Unlanded != "" || !f.scheduleAt.Equal(next) {
		t.Fatalf("bookings=%d state=%+v at=%v, want a new booking at %v", f.scheduled, st, f.scheduleAt, next)
	}
	if len(f.deleted) != 1 || f.deleted[0] != "sch_spent" {
		t.Errorf("deleted = %v, want the spent row", f.deleted)
	}
}

// A paused row is a person's: neither deleted nor booked over while held. Past the hold the
// episode lets go of it without deleting it, and the stop books again.
func TestRateLimitPausedBookingIsLeftToThePerson(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexLimited, f.codexResetOK, f.codexReset = true, true, now.Add(4*time.Hour)
	f.outcome = outcomePaused
	m := rlCodexMeta()
	due := now.Add(-rateLimitRebookSettle - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_paused")

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	if f.scheduled != 0 || len(f.deleted) != 0 || stateOf(t, m.Name).ScheduleID != "sch_paused" {
		t.Fatalf("bookings=%d deleted=%v state=%+v, want the paused row held", f.scheduled, f.deleted, stateOf(t, m.Name))
	}
	later := due.Add(rateLimitOutcomeHold + time.Minute)
	rateLimitRecover(m, stateOf(t, m.Name), later, false, agents.LimitWindow)
	if len(f.deleted) != 0 || f.scheduled != 1 || stateOf(t, m.Name).ScheduleID != "sch_test" {
		t.Errorf("past the hold: deleted=%v bookings=%d, want none deleted and one new booking", f.deleted, f.scheduled)
	}

	// The follow-up path: a stopped session's paused row past the hold is forgotten, not deleted.
	f2 := newRateLimitFixture(t)
	f2.outcome = outcomePaused
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_paused")
	rateLimitFollowUp(m, stateOf(t, m.Name), later, false)
	if _, ok := RateLimitStates.Read(m.Name); ok || len(f2.deleted) != 0 {
		t.Errorf("follow-up past the hold: episode kept=%v deleted=%v, want forgotten, none deleted", ok, f2.deleted)
	}
}

// A session that was stopped when its resume fired: the follow-up keeps the episode as unlanded,
// so the session coming back at the same stop books nothing, and one that comes back off its
// limit drops it.
func TestRateLimitStoppedSessionKeepsTheUnlandedStop(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexResetOK, f.codexReset = true, now.Add(4*time.Hour)
	f.outcome = outcomeSkipped
	m := rlCodexMeta()
	due := now.Add(-rateLimitCleanupGrace - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_spent")

	rateLimitFollowUp(m, stateOf(t, m.Name), now, false)
	if st := stateOf(t, m.Name); st.Unlanded == "" || st.ScheduleID != "" || len(f.deleted) != 1 {
		t.Fatalf("state=%+v deleted=%v, want an unlanded episode and the row deleted", st, f.deleted)
	}
	rateLimitFollowUp(m, stateOf(t, m.Name), now.Add(time.Hour), false)
	if _, ok := RateLimitStates.Read(m.Name); !ok || f.scheduled != 0 {
		t.Fatal("a stopped session's unlanded episode was dropped or booked")
	}

	f.codexLimited = true // back, at the same stop
	rateLimitRecover(m, stateOf(t, m.Name), now.Add(2*time.Hour), false, agents.LimitWindow)
	if f.scheduled != 0 {
		t.Fatalf("bookings = %d, want none for the same stop after a restart", f.scheduled)
	}
	// Long past its instant, the chip still says the session waits on its limit, with no time.
	if state, at, ok := rateLimitWaiting(m, now.Add(2*time.Hour)); !ok || state != agents.StateLimited || at != "" {
		t.Errorf("rateLimitWaiting = %q/%q/%v, want limited with no time", state, at, ok)
	}
	rateLimitFollowUp(m, stateOf(t, m.Name), now.Add(3*time.Hour), true) // live and off its limit
	if _, ok := RateLimitStates.Read(m.Name); ok {
		t.Error("the unlanded episode outlived the limit on a live session")
	}
}

// A live session that is no longer at its limit when its booking turns out not to have landed has
// nothing left to dedupe: the row and the episode are cleaned up as before.
func TestRateLimitFollowUpCleansAnUnlandedBookingOnALiveSession(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.outcome = outcomeFailed
	m := rlCodexMeta()
	due := now.Add(-rateLimitCleanupGrace - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_spent")

	rateLimitFollowUp(m, stateOf(t, m.Name), now, true)
	if _, ok := RateLimitStates.Read(m.Name); ok || len(f.deleted) != 1 {
		t.Errorf("episode kept=%v deleted=%v, want it removed with its row", ok, f.deleted)
	}
}

// The CP is asked only once the clock says the booking should be over: a booking still ahead, or
// one that fired seconds ago, costs no call.
func TestRateLimitOutcomeIsAskedOnlyPastTheClock(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexLimited = true
	f.outcome = outcomeFired
	m := rlCodexMeta()
	outcomeEpisode(t, m, now.Add(-time.Hour), now.Add(-30*time.Second), "sch_inflight")
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	rateLimitFollowUp(m, stateOf(t, m.Name), now, false)
	if f.outcomeCalls != 0 || stateOf(t, m.Name).ScheduleID != "sch_inflight" {
		t.Errorf("asked=%d state=%+v, want no call and the booking kept", f.outcomeCalls, stateOf(t, m.Name))
	}
}

// A pending row past its instant on a live session that is no longer at its limit: the session has
// moved on, and the scheduler reaching the row later would type "the limit has reset, continue" into
// unrelated work, so it is cancelled as main's clock did, whatever the kind can say about completed
// turns (muse has no RanTurnSince). A paused row is released, not deleted.
func TestRateLimitLiveSessionOffItsLimitDoesNotHoldARow(t *testing.T) {
	metas := []session.Meta{rlCodexMeta(), {Name: "rlmuse2", Dir: "/tmp/rlmuse2", Kind: session.KindMuse, Driver: session.DriverManaged}}
	for _, m := range metas {
		for _, tc := range []struct {
			outcome bookingOutcome
			deleted int
		}{{outcomePending, 1}, {outcomePaused, 0}} {
			t.Run(m.Kind+"/"+string(tc.outcome), func(t *testing.T) {
				f := newRateLimitFixture(t)
				now := time.Now()
				f.outcome = tc.outcome
				due := now.Add(-rateLimitCleanupGrace - time.Minute)
				outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_row")

				rateLimitFollowUp(m, stateOf(t, m.Name), now, true)
				if _, ok := RateLimitStates.Read(m.Name); ok || len(f.deleted) != tc.deleted {
					t.Errorf("episode kept=%v deleted=%v, want it gone and %d deleted", ok, f.deleted, tc.deleted)
				}
			})
		}
	}
}

// The session moves from a window limit to a spend limit while its window booking is held: the
// spend episode books nothing and carries no booking, so the held row is let go as main's clock did
// (deleted), except a person's paused row, which stays theirs.
func TestRateLimitSpendLimitDoesNotKeepAHeldWindowBooking(t *testing.T) {
	for _, tc := range []struct {
		outcome bookingOutcome
		deleted int
	}{{outcomePending, 1}, {outcomePaused, 0}} {
		t.Run(string(tc.outcome), func(t *testing.T) {
			f := newRateLimitFixture(t)
			now := time.Now()
			f.outcome = tc.outcome
			m := rlCodexMeta()
			due := now.Add(-rateLimitRebookSettle - time.Minute)
			outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_window")

			rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitSpend)
			st := stateOf(t, m.Name)
			if !st.Spend || st.ScheduleID != "" || len(f.deleted) != tc.deleted {
				t.Errorf("state=%+v deleted=%v, want a spend episode without the booking and %d deleted",
					st, f.deleted, tc.deleted)
			}
		})
	}
}

// A paused row stays the person's even when the claude side would cancel an Agent booking (the
// member chose claude's own wait).
func TestRateLimitPausedRowSurvivesTheNativeWait(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.outcome = outcomePaused
	b, _ := json.Marshal(map[string]any{"claudeLimitResumeMode": "native"})
	if err := os.MkdirAll(filepath.Dir(uiprefs.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(uiprefs.Path(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	m := rlMeta()
	due := now.Add(-rateLimitRebookSettle - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_paused")

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	if len(f.deleted) != 0 || stateOf(t, m.Name).ScheduleID != "sch_paused" {
		t.Errorf("deleted=%v state=%+v, want the paused row kept", f.deleted, stateOf(t, m.Name))
	}
	// Premise: the same sweep does cancel a pending (Agent-owned) row.
	f.outcome = outcomePending
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	if len(f.deleted) != 1 {
		t.Errorf("premise: a pending row under the native wait was not cancelled (deleted=%v)", f.deleted)
	}
}

// An input the Agent delivered after the episode opened makes the limit now a new stop even when no
// turn start was recorded (a driver that reported the turn's end without its start).
func TestRateLimitDeliveredInputIsANewStop(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexLimited, f.codexResetOK, f.codexReset = true, true, now.Add(4*time.Hour)
	f.outcome = outcomeFired
	m := rlCodexMeta()
	due := now.Add(-rateLimitRebookSettle - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_spent")
	noteDeliveredInput(m.Name, due.Add(-time.Hour/2)) // well after the episode opened

	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	if st := stateOf(t, m.Name); f.scheduled != 1 || st.Unlanded != "" {
		t.Errorf("bookings=%d state=%+v, want a new stop booked", f.scheduled, st)
	}
}

// The comparison point is the instant the episode opened, to the nanosecond: an input in the same
// second, after it, counts. An episode written before OpenedAt existed falls back to At plus a
// second, so a start in the stop's own second is not taken for a new one.
func TestRateLimitMovedOffStopComparesWithTheOpeningInstant(t *testing.T) {
	newRateLimitFixture(t)
	m := rlCodexMeta()
	opened := time.Date(2026, 12, 4, 12, 0, 0, 200_000_000, time.UTC)
	st := rateLimitState{At: opened.Format(time.RFC3339), OpenedAt: opened.Format(time.RFC3339Nano)}
	if err := RateLimitStates.Write(m.Name, st); err != nil { // inputs are recorded only with an episode
		t.Fatal(err)
	}
	noteDeliveredInput(m.Name, opened.Add(450*time.Millisecond))
	if !movedOffStop(m, st) {
		t.Error("an input 450 ms after the episode opened, in the same second, was not counted")
	}
	noteDeliveredInput(m.Name, opened.Add(-time.Millisecond))
	if movedOffStop(m, st) {
		t.Error("an input before the episode opened was counted")
	}
	legacy := rateLimitState{At: opened.Format(time.RFC3339)}
	noteDeliveredInput(m.Name, opened.Add(450*time.Millisecond))
	if movedOffStop(m, legacy) {
		t.Error("an episode without OpenedAt counted an input in its own second")
	}
	noteDeliveredInput(m.Name, opened.Add(time.Second))
	if !movedOffStop(m, legacy) {
		t.Error("an episode without OpenedAt missed an input a second later")
	}
	// A new episode records the instant it opened.
	f := newRateLimitFixture(t)
	f.codexResetOK, f.codexReset = true, time.Now().Add(time.Hour)
	session.WriteMeta(m)
	sweep := time.Now().Add(-5 * time.Second) // the sweep started before it reached this session
	before := time.Now()
	rateLimitRecover(m, rateLimitState{}, sweep, false, agents.LimitWindow)
	after := time.Now()
	got, err := time.Parse(time.RFC3339Nano, stateOf(t, m.Name).OpenedAt)
	if err != nil || got.Before(before) || got.After(after) {
		t.Errorf("OpenedAt = %v (%v), want this session's own instant in [%v, %v], not the sweep's",
			got, err, before, after)
	}
}

// An unlanded stop is not held for ever: past rateLimitUnlandedTTL it books once more, the
// backstop for a move off the stop that neither record saw.
func TestRateLimitUnlandedStopExpires(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexLimited, f.codexResetOK, f.codexReset = true, true, now.Add(time.Hour)
	f.outcome = outcomeFailed
	m := rlCodexMeta()
	due := now.Add(-rateLimitRebookSettle - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_spent")
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	if stateOf(t, m.Name).Unlanded == "" {
		t.Fatal("premise: the episode was not retired as unlanded")
	}
	rateLimitRecover(m, stateOf(t, m.Name), now.Add(rateLimitUnlandedTTL-time.Minute), false, agents.LimitWindow)
	if f.scheduled != 0 {
		t.Fatalf("bookings = %d inside the TTL", f.scheduled)
	}
	later := now.Add(rateLimitUnlandedTTL + time.Minute)
	f.codexReset = later.Add(time.Hour)
	rateLimitRecover(m, stateOf(t, m.Name), later, false, agents.LimitWindow)
	if f.scheduled != 1 {
		t.Errorf("bookings = %d past the TTL, want 1", f.scheduled)
	}
}

// Only the CP's own "still held" lets the chip outlive the clock: against a CP that cannot answer,
// a booking past its cleanup grace drops the chip exactly as main did.
func TestRateLimitChipOutlivesTheClockOnlyForAHeldBooking(t *testing.T) {
	newRateLimitFixture(t)
	now := time.Now()
	m := rlCodexMeta()
	due := now.Add(-rateLimitCleanupGrace - time.Minute)
	for _, tc := range []struct {
		held string
		want bool
	}{{"", false}, {"sch_other", false}, {"sch_x", true}} {
		f := newRateLimitFixture(t)
		f.codexLimited = true
		session.WriteMeta(m)
		if err := RateLimitStates.Write(m.Name, rateLimitState{
			At: due.Add(-time.Hour).Format(time.RFC3339), ResumeAt: due.Format(time.RFC3339),
			ScheduleID: "sch_x", Held: tc.held,
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := rateLimitWaiting(m, now); ok != tc.want {
			t.Errorf("held=%q: chip shown=%v, want %v", tc.held, ok, tc.want)
		}
	}
}

// A prompt typed straight into a claude pane, whose turn start no hook recorded, still shows in
// claude's transcript (RecordedSince): the limit after it is a new stop.
func TestRateLimitKindRecordIsANewStop(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.codexLimited, f.codexResetOK, f.codexReset = true, true, now.Add(4*time.Hour)
	f.outcome = outcomeSkipped
	var recorded time.Time
	editUsageLimitTraits(t, session.KindCodex, func(tr *agents.UsageLimitTraits) {
		tr.RecordedSince = func(_ session.Meta, at time.Time) bool { return recorded.After(at) }
	})
	m := rlCodexMeta()
	due := now.Add(-rateLimitRebookSettle - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_spent")
	rateLimitRecover(m, stateOf(t, m.Name), now, false, agents.LimitWindow)
	if stateOf(t, m.Name).Unlanded == "" || f.scheduled != 0 {
		t.Fatal("premise: the stop was not retired as unlanded")
	}
	recorded = now.Add(time.Minute)
	rateLimitRecover(m, stateOf(t, m.Name), now.Add(2*time.Minute), false, agents.LimitWindow)
	if f.scheduled != 1 {
		t.Errorf("bookings = %d, want the new stop booked", f.scheduled)
	}
}

func TestRateLimitClaudeCountsOnlyMainTranscriptRecords(t *testing.T) {
	f := newRateLimitFixture(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	f.outcome = outcomeSkipped
	m := rlMeta()
	now := time.Now()
	due := now.Add(-rateLimitRebookSettle - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_skipped")
	st := stateOf(t, m.Name)
	path := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "proj", session.UUID(m.Dir, m.Name)+".jsonl")
	record := func(typ string, at time.Time, sidechain bool) string {
		return fmt.Sprintf("{\"type\":%q,\"timestamp\":%q,\"isSidechain\":%t}\n", typ, at.Format(time.RFC3339Nano), sidechain)
	}
	oldMain := record("assistant", due.Add(-2*time.Hour), false)
	sidechain := record("assistant", now, true)
	writeFile(t, path, oldMain+sidechain)
	if got, _ := rateLimitBookingVerdict(m, st, now, true); got != bookingNotLanded {
		t.Errorf("an inline subagent record changed the verdict to %v, want unlanded", got)
	}
	newMain := record("user", due.Add(time.Minute), false)
	writeFile(t, path, oldMain+newMain+sidechain)
	if got, _ := rateLimitBookingVerdict(m, st, now, true); got != bookingOver {
		t.Errorf("a new main turn behind a sidechain record gave verdict %v, want over", got)
	}
}

func TestRateLimitAgyCountsOnlyNewUserSteps(t *testing.T) {
	f := newRateLimitFixture(t)
	m, _, add := agyIdentityFixture(t, "agy_limit_outcome")
	f.outcome = outcomeSkipped
	now := time.Now()
	due := now.Add(-rateLimitCleanupGrace - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_skipped")
	add([][2]int{{0, 14}, {1, 15}}, 1)
	st := stateOf(t, m.Name)
	mark, ok := liveStateTraits(m.Kind).TurnMark(m)
	if !ok {
		t.Fatal("could not read the baseline step")
	}
	st.OpenedMark = mark

	add([][2]int{{2, 15}}, 2) // The previous run's late model step and executor row.
	if got, _ := rateLimitBookingVerdict(m, st, now, true); got != bookingNotLanded {
		t.Errorf("a DB write without a new user step changed the verdict to %v, want unlanded", got)
	}

	add([][2]int{{3, 14}}, -1) // A prompt typed into the pane with no start hook or executor end.
	if got, _ := rateLimitBookingVerdict(m, st, now, true); got != bookingOver {
		t.Errorf("a new user step gave verdict %v, want over", got)
	}
	f.outcome = outcomePending
	rateLimitFollowUp(m, st, now, false)
	if len(f.deleted) != 0 || stateOf(t, m.Name).Held != st.ScheduleID {
		t.Fatalf("an unfinished user step released the pending booking: deleted=%v", f.deleted)
	}

	f.outcome = outcomeSkipped
	st.OpenedMark = "" // A legacy episode or one opened before the DB could be read.
	if got, _ := rateLimitBookingVerdict(m, st, now, true); got != bookingNotLanded {
		t.Errorf("a DB write with no baseline changed the verdict to %v, want unlanded", got)
	}
}

// An input is recorded only for a session with an open episode, and records past
// deliveredInputsMaxAge are pruned.
func TestDeliveredInputsAreBounded(t *testing.T) {
	newRateLimitFixture(t)
	now := time.Now()
	noteDeliveredInput("rl_noepisode", now)
	if _, ok := deliveredInputs.Load("rl_noepisode"); ok {
		t.Error("an input to a session with no episode was recorded")
	}
	m := rlCodexMeta()
	outcomeEpisode(t, m, now.Add(-time.Hour), now, "sch_x")
	noteDeliveredInput(m.Name, now.Add(-deliveredInputsMaxAge-time.Minute))
	pruneDeliveredInputs(now)
	if _, ok := deliveredInputs.Load(m.Name); ok {
		t.Error("a record past the max age survived the prune")
	}
	noteDeliveredInput(m.Name, now)
	pruneDeliveredInputs(now)
	if _, ok := deliveredInputs.Load(m.Name); !ok {
		t.Error("a fresh record was pruned")
	}
}

// queuedFakeHandle is a Managed handle whose SendQueued answers queued as told.
type queuedFakeHandle struct {
	agents.ThreadHandle
	queued bool
}

func (h *queuedFakeHandle) Send(agents.TurnInput) error { return nil }
func (h *queuedFakeHandle) SendQueued(agents.TurnInput) (bool, error) {
	return h.queued, nil
}

// An input the managed driver only queued behind a running turn may be dropped before it starts, so
// it does not count as moving the session off its stop; one it started does.
func TestManagedInputCountsOnlyWhenItStarted(t *testing.T) {
	for _, queued := range []bool{true, false} {
		t.Run(map[bool]string{true: "queued", false: "started"}[queued], func(t *testing.T) {
			_, m := useOriginFake(t, "rl_queued")
			newRateLimitFixture(t)
			session.WriteMeta(m)
			prev := managedDrivers[session.KindCodex]
			managedDrivers[session.KindCodex] = queuedFakeDriver{h: &queuedFakeHandle{queued: queued}}
			t.Cleanup(func() { managedDrivers[session.KindCodex] = prev })
			outcomeEpisode(t, m, time.Now().Add(-time.Hour), time.Now(), "sch_x")
			rec := postInput(t, m.Name, `{"prompt":"go on"}`)
			if rec.Code != 200 {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if _, ok := deliveredInputs.Load(m.Name); ok == queued {
				t.Errorf("recorded=%v for queued=%v", ok, queued)
			}
		})
	}
}

type queuedFakeDriver struct {
	agents.Driver
	h *queuedFakeHandle
}

func (d queuedFakeDriver) Resume(session.Meta) (agents.ThreadHandle, error) { return d.h, nil }

// A stopped session that was worked after its stop (and then stopped) no longer waits on its
// resume: the pending row is deleted at the clock's time as on main, not held to wake it for done
// work. One with nothing since the stop keeps it (TestRateLimitPendingBookingIsHeldPastItsInstant).
func TestRateLimitStoppedSessionMovedOnDoesNotHoldARow(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.outcome = outcomePending
	m := rlCodexMeta()
	due := now.Add(-rateLimitCleanupGrace - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_pending")
	noteDeliveredInput(m.Name, due.Add(-time.Hour/2)) // worked by hand after the stop

	rateLimitFollowUp(m, stateOf(t, m.Name), now, false)
	if _, ok := RateLimitStates.Read(m.Name); ok || len(f.deleted) != 1 || f.deleted[0] != "sch_pending" {
		t.Errorf("episode kept=%v deleted=%v, want the pending row cancelled", ok, f.deleted)
	}
}

// A stopped session whose kind record moved (agy's DB checkpoint) without a turn or input the Agent
// saw still waits on its resume: the pending row is held, not deleted.
func TestRateLimitStoppedSessionKeepsItsRowOnAKindRecordAlone(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.outcome = outcomePending
	editUsageLimitTraits(t, session.KindCodex, func(tr *agents.UsageLimitTraits) {
		tr.RecordedSince = func(session.Meta, time.Time) bool { return true }
	})
	m := rlCodexMeta()
	due := now.Add(-rateLimitCleanupGrace - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_pending")

	rateLimitFollowUp(m, stateOf(t, m.Name), now, false)
	if _, ok := RateLimitStates.Read(m.Name); !ok || len(f.deleted) != 0 {
		t.Errorf("episode kept=%v deleted=%v, want the pending row held", ok, f.deleted)
	}
}

// A polled kind's turn that ended after the stop, with no start hook recorded, releases a stopped
// session's pending row; one that failed, or a mark with no new input, does not. The episode records
// the kind's mark when it opens.
func TestRateLimitStoppedSessionReleasesOnAHooklessPolledTurn(t *testing.T) {
	for _, tc := range []struct {
		name         string
		ended, known bool
		failure      string
		wantReleased bool
	}{
		{"completed", true, true, "", true},
		{"failed", true, true, "quota", false},
		{"no new input", false, true, "", false},
		{"unknown", true, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRateLimitFixture(t)
			now := time.Now()
			f.outcome = outcomePending
			var asked string
			editLiveStateTraits(t, session.KindCodex, func(tr *agents.LiveStateTraits) {
				tr.TurnMark = func(session.Meta) (string, bool) { return "7", true }
				tr.EndedAfter = func(_ session.Meta, mark string) (bool, bool) { asked = mark; return tc.ended, tc.known }
				tr.TurnFailure = func(session.Meta, string) string { return tc.failure }
			})
			m := rlCodexMeta()
			f.codexLimited, f.codexResetOK, f.codexReset = true, true, now.Add(time.Hour)
			rateLimitRecover(m, rateLimitState{}, now, false, agents.LimitWindow)
			st := stateOf(t, m.Name)
			if st.OpenedMark != "7" || st.ScheduleID == "" {
				t.Fatalf("premise: episode %+v, want the mark recorded and a booking", st)
			}
			due := now.Add(-rateLimitCleanupGrace - time.Minute)
			st.ResumeAt = due.Format(time.RFC3339)
			if err := RateLimitStates.Write(m.Name, st); err != nil {
				t.Fatal(err)
			}

			rateLimitFollowUp(m, stateOf(t, m.Name), now, false)
			if released := len(f.deleted) == 1; released != tc.wantReleased || asked != "7" {
				t.Errorf("deleted=%v asked=%q, want released=%v against mark 7", f.deleted, asked, tc.wantReleased)
			}
		})
	}
}

// An episode opened before the mark was recorded (or by a kind whose mark could not be read) has
// nothing to compare a polled turn with: the stopped session keeps its row.
func TestRateLimitStoppedSessionWithoutAMarkKeepsItsRow(t *testing.T) {
	f := newRateLimitFixture(t)
	now := time.Now()
	f.outcome = outcomePending
	editLiveStateTraits(t, session.KindCodex, func(tr *agents.LiveStateTraits) {
		tr.EndedAfter = func(session.Meta, string) (bool, bool) { return true, true }
		tr.TurnFailure = func(session.Meta, string) string { return "" }
	})
	m := rlCodexMeta()
	due := now.Add(-rateLimitCleanupGrace - time.Minute)
	outcomeEpisode(t, m, due.Add(-time.Hour), due, "sch_pending")

	rateLimitFollowUp(m, stateOf(t, m.Name), now, false)
	if _, ok := RateLimitStates.Read(m.Name); !ok || len(f.deleted) != 0 {
		t.Errorf("episode kept=%v deleted=%v, want the pending row held", ok, f.deleted)
	}
}
