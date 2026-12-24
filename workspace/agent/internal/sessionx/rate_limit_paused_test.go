package sessionx

// A resume a person paused is theirs (#6936): the sweep neither deletes it nor books beside it when
// the session moves on or the limit lifts early, also when the pause lands between the read of the
// row's state and its delete.

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
)

func TestRateLimitEarlyLiftLeavesAPausedBooking(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome bookingOutcome
	}{
		{"paused by a person", outcomePaused},
		{"the CP cannot be read", outcomeUnread},
		{"an older CP cannot say", outcomeUnknown},
	} {
		for _, atLimit := range []bool{false, true} {
			f := newEarlyFixture(t)
			f.lifted, f.codexLimited, f.outcome = true, atLimit, tc.outcome
			sweep := func(now time.Time) {
				t.Helper()
				if atLimit {
					rateLimitRecover(f.m, stateOf(t, f.m.Name), now, false, agents.LimitWindow)
				} else {
					rateLimitFollowUp(f.m, stateOf(t, f.m.Name), now, false)
				}
			}
			before := stateOf(t, f.m.Name)
			sweep(f.now)
			if f.liftN == 0 || f.outcomeCalls == 0 {
				t.Fatalf("%s (at limit %v): control: evidence asked %d times, the CP %d times", tc.name, atLimit, f.liftN, f.outcomeCalls)
			}
			if st := stateOf(t, f.m.Name); st != before || f.scheduled != 0 || len(f.deleted) != 0 {
				t.Errorf("%s (at limit %v): episode %+v booked=%d deleted=%v, want the booking untouched", tc.name, atLimit, st, f.scheduled, f.deleted)
			}
			// Resumed by the person, or the CP back: the next sweep moves it.
			f.outcome = outcomePending
			sweep(f.now.Add(time.Minute))
			if st := stateOf(t, f.m.Name); st.Source != rateLimitSourceResetEarly || f.scheduled != 1 || !slices.Equal(f.deleted, []string{"sch_old"}) {
				t.Errorf("%s (at limit %v): once pending: episode %+v booked=%d deleted=%v, want it moved", tc.name, atLimit, st, f.scheduled, f.deleted)
			}
		}
	}
}

func TestRateLimitMovedOnAsksBeforeItDeletes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome bookingOutcome
		deleted []string
		kept    bool
	}{
		{"pending", outcomePending, []string{"sch_old"}, false},
		{"paused by a person", outcomePaused, nil, false},
		{"gone", outcomeGone, []string{"sch_old"}, false},
		{"fired by hand", outcomeFired, []string{"sch_old"}, false},
		{"an older CP", outcomeUnknown, []string{"sch_old"}, false},
		{"the CP cannot be read", outcomeUnread, nil, true},
	} {
		for _, alive := range []bool{true, false} {
			f := newEarlyFixture(t)
			f.ran, f.outcome = true, tc.outcome
			rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, alive)
			if _, has := RateLimitStates.Read(f.m.Name); has != tc.kept || !slices.Equal(f.deleted, tc.deleted) || f.scheduled != 0 {
				t.Errorf("%s (alive %v): episode kept %v, deleted %v, booked %d; want kept %v, deleted %v",
					tc.name, alive, has, f.deleted, f.scheduled, tc.kept, tc.deleted)
			}
		}
	}
}

// The CP answered pending, and refuses the delete because the row was paused since.
func TestRateLimitPausedBetweenTheReadAndTheDeleteStays(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome bookingOutcome
		run     func(t *testing.T, f *earlyFixture)
		booked  int
	}{
		{"moved on by hand", outcomePending, func(t *testing.T, f *earlyFixture) {
			f.ran = true
			rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
		}, 0},
		{"the limit lifted early", outcomePending, func(t *testing.T, f *earlyFixture) {
			f.lifted = true
			rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, false)
		}, 1},
		{"the clock says it is over", outcomeUnknown, func(t *testing.T, f *earlyFixture) {
			rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now.Add(49*time.Hour), true)
		}, 0},
		{"at the limit again after its time", outcomeUnknown, func(t *testing.T, f *earlyFixture) {
			f.codexLimited, f.codexReset, f.codexResetOK = true, f.now.Add(60*time.Hour), true
			rateLimitRecover(f.m, stateOf(t, f.m.Name), f.now.Add(49*time.Hour), false, agents.LimitWindow)
		}, 1},
		{"the resume did not land", outcomeFired, func(t *testing.T, f *earlyFixture) {
			f.codexLimited = true
			rateLimitRecover(f.m, stateOf(t, f.m.Name), f.now.Add(49*time.Hour), false, agents.LimitWindow)
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, paused := range []bool{false, true} {
				f := newEarlyFixture(t)
				f.outcome, f.pausedAtDelete = tc.outcome, paused
				tc.run(t, f)
				want := []string{"sch_old"}
				if paused {
					want = nil
				}
				if !slices.Equal(f.deleted, want) || f.scheduled != tc.booked {
					t.Errorf("paused %v: deleted %v, booked %d; want %v, %d", paused, f.deleted, f.scheduled, want, tc.booked)
				}
				if st, _ := RateLimitStates.Read(f.m.Name); st.ScheduleID == "sch_old" || st.MovedFrom != "" {
					t.Errorf("paused %v: episode %+v still holds the old booking", paused, st)
				}
				if left := pendingRateLimitCleanups(); len(left) != 0 {
					t.Errorf("paused %v: cancellations still to retry: %v", paused, left)
				}
			}
		})
	}
}

// A delete the CP did not confirm is retried, and the row may be paused by then. A session that is
// archived meanwhile takes the row with it, paused or not.
func TestRateLimitCancelRetryKeepsARowPausedSince(t *testing.T) {
	for _, archived := range []bool{false, true} {
		f := newEarlyFixture(t)
		f.dropErr = errors.New("unreachable")
		if err := cancelUnlessPaused(f.m.Name, "sch_x"); err != nil {
			t.Fatal(err)
		}
		if _, ok := pendingRateLimitCleanups()["sch_x"]; !ok {
			t.Fatal("control: the failed cancellation is not kept for a retry")
		}
		f.dropErr, f.deleted, f.pausedAtDelete = nil, nil, true
		if archived {
			if err := recordRateLimitCancelKeep(f.m.Name, "sch_x", archiveCancelKeep); err != nil {
				t.Fatal(err)
			}
		}
		retryRateLimitScheduleCleanups()
		var want []string
		if archived {
			want = []string{"sch_x"}
		}
		if _, ok := pendingRateLimitCleanups()["sch_x"]; ok || !slices.Equal(f.deleted, want) {
			t.Errorf("archived %v: deleted %v (want %v), still pending %v", archived, f.deleted, want, ok)
		}
	}
}

func TestDeleteRateLimitScheduleUnlessPaused(t *testing.T) {
	cpErr := func(status int, body string) error { return &mcpx.CPScheduleError{Status: status, Body: body} }
	for _, tc := range []struct {
		name   string
		err    error
		paused bool
		failed bool
	}{
		{"deleted", nil, false, false},
		{"paused", cpErr(409, `{"error":{"code":"schedule_paused","message":"x"}}`), true, false},
		{"already gone", cpErr(404, `{"error":{"code":"not_found"}}`), false, false},
		{"another conflict", cpErr(409, `{"error":{"code":"schedule_changed"}}`), false, true},
		{"a conflict that is not JSON", cpErr(409, "conflict"), false, true},
		{"server error", cpErr(500, `{"error":{"code":"schedule_paused"}}`), false, true},
		{"no answer", errors.New("connection refused"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := scheduleDo
			t.Cleanup(func() { scheduleDo = prev })
			var call string
			scheduleDo = func(method, path string, body []byte) (string, error) {
				call = method + " " + path
				return "", tc.err
			}
			paused, err := deleteRateLimitScheduleUnlessPaused("sch_1")
			if paused != tc.paused || (err != nil) != tc.failed {
				t.Errorf("paused=%v err=%v, want paused=%v failed=%v", paused, err, tc.paused, tc.failed)
			}
			if want := http.MethodDelete + " /internal/schedules/sch_1?unless_paused=1"; call != want {
				t.Errorf("called %q, want %q", call, want)
			}
		})
	}
}
