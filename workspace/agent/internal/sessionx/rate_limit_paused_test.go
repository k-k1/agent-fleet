package sessionx

// A resume a person paused is theirs (#6936): the sweep neither deletes it nor books beside it when
// the session moves on or the limit lifts early, also when the pause lands between the read of the
// row's state and its delete.

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestRateLimitEarlyLiftLeavesAPausedBooking(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome bookingOutcome
	}{
		{"paused by a person", outcomePaused},
		{"the CP cannot be read", outcomeUnread},
		{"the CP answers with an error page", outcomeUnknown},
		{"an older CP cannot say", outcomeUnsupported},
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
	}{
		{"pending", outcomePending, []string{"sch_old"}},
		{"paused by a person", outcomePaused, nil},
		{"gone", outcomeGone, []string{"sch_old"}},
		{"fired by hand", outcomeFired, []string{"sch_old"}},
		{"an older CP", outcomeUnsupported, []string{"sch_old"}},
		{"the CP cannot be read", outcomeUnread, nil},
		{"the CP answers with an error page", outcomeUnknown, nil},
	} {
		for _, alive := range []bool{true, false} {
			f := newEarlyFixture(t)
			f.ran, f.outcome = true, tc.outcome
			rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, alive)
			if _, has := RateLimitStates.Read(f.m.Name); has || !slices.Equal(f.deleted, tc.deleted) || f.scheduled != 0 {
				t.Errorf("%s (alive %v): episode kept %v, deleted %v, booked %d; want it dropped, deleted %v",
					tc.name, alive, has, f.deleted, f.scheduled, tc.deleted)
			}
		}
	}
}

// The work is finished, and the CP does not say what state the row is in, or the sweep's reads are
// used up: the row may come due before the next sweep, so its resume is refused at once and the
// question is asked again. An early lift seen in the same sweep must not book anything.
func TestRateLimitMovedOnWithAnUnreadableRow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		first   bookingOutcome
		budget  time.Duration
		then    bookingOutcome
		deleted []string
	}{
		{"unread, then pending", outcomeUnread, rateLimitOutcomeBudget, outcomePending, []string{"sch_old"}},
		{"unread, then paused", outcomeUnread, rateLimitOutcomeBudget, outcomePaused, nil},
		{"an error page, then pending", outcomeUnknown, rateLimitOutcomeBudget, outcomePending, []string{"sch_old"}},
		{"the budget is used up", outcomeUnread, 0, outcomePending, []string{"sch_old"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEarlyFixture(t)
			f.ran, f.lifted = true, true
			reads := 0
			readRateLimitOutcome = func(string, time.Duration) bookingOutcome {
				reads++
				if tc.budget > 0 && reads <= 2 {
					return tc.first
				}
				return tc.then
			}
			(&rateLimitSweep{outcomeTimeLeft: tc.budget}).rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
			if f.scheduled != 0 {
				t.Errorf("a resume was booked for finished work")
			}
			if tc.budget > 0 {
				if len(f.deleted) != 0 {
					t.Errorf("deleted %v on no answer", f.deleted)
				}
				if !refuseCancelledResume(f.m.Name, TurnSourceSchedule, rateLimitResumePromptFor("en"), "sch_old") {
					t.Error("the resume is let through while the cancellation is pending")
				}
			}
			retryRateLimitScheduleCleanups()
			if left := pendingRateLimitCleanups(); len(left) != 0 || !slices.Equal(f.deleted, tc.deleted) {
				t.Errorf("deleted %v (want %v), still pending %v", f.deleted, tc.deleted, left)
			}
		})
	}
}

// When the decision can be neither recorded nor sent, the episode stays for the next sweep, and an
// early lift still books nothing.
func TestRateLimitMovedOnThatCannotBeSettledBooksNothing(t *testing.T) {
	f := newEarlyFixture(t)
	f.ran, f.lifted = true, true
	reads := 0
	readRateLimitOutcome = func(string, time.Duration) bookingOutcome {
		if reads++; reads <= 2 {
			return outcomeUnread
		}
		return outcomePending
	}
	brokenLedger(t)
	rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
	if st := stateOf(t, f.m.Name); st.ScheduleID != "sch_old" || f.scheduled != 0 || len(f.deleted) != 0 {
		t.Errorf("episode %+v booked=%d deleted=%v, want it untouched", st, f.scheduled, f.deleted)
	}
}

// brokenLedger makes every read and write of the cancellation ledger fail, until the returned
// function takes the obstacle away.
func brokenLedger(t *testing.T) (repair func()) {
	t.Helper()
	path := rateLimitCleanups.Path(rateLimitCleanupKey)
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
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

// A delete the CP did not confirm is retried, and the row may be paused by then: it stays, unless
// its session is gone by then. The episode was dropped with the cancellation, so nothing but the
// ledger names the row when the session goes.
func TestRateLimitCancelRetryKeepsARowPausedSince(t *testing.T) {
	const kept, gone = false, true
	edit := func(change func(*session.Meta)) func(t *testing.T, m session.Meta) {
		return func(t *testing.T, m session.Meta) {
			if _, ok := UpdateSessionMeta(m.Name, func(cur *session.Meta) bool { change(cur); return true }); !ok {
				t.Fatal("the meta was not written")
			}
		}
	}
	for _, tc := range []struct {
		name string
		then func(t *testing.T, m session.Meta)
		row  bool
	}{
		{"nothing else happened", func(*testing.T, session.Meta) {}, kept},
		{"archived", func(t *testing.T, m session.Meta) {
			if err := ArchiveSession(m); err != nil {
				t.Fatal(err)
			}
		}, gone},
		{"retired", edit(func(m *session.Meta) { m.RetiredAt = time.Now().Format(time.RFC3339) }), gone},
		{"moved away", edit(func(m *session.Meta) { m.MovedTo = "other" }), gone},
		{"deleted", func(_ *testing.T, m session.Meta) { session.RemoveMeta(m.Name) }, gone},
		{"the meta cannot be read", func(t *testing.T, m session.Meta) {
			if err := os.WriteFile(session.MetaPath(m.Name), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, kept},
		{"shelved by a recreate that may still fail", func(t *testing.T, m session.Meta) {
			_, tok, wrote, err := shelveProvisionally(m.Name, func(cur *session.Meta) bool { cur.Archived = true; return true })
			if err != nil || !wrote {
				t.Fatalf("shelve: %v %v", wrote, err)
			}
			t.Cleanup(func() { unmarkShelvedProvisionally(m.Name, tok) })
		}, kept},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEarlyFixture(t)
			f.ran, f.dropErr = true, errors.New("unreachable")
			rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
			_, pending := pendingRateLimitCleanups()["sch_old"]
			if _, has := RateLimitStates.Read(f.m.Name); has || !pending {
				t.Fatalf("control: episode kept %v, cancellation pending %v", has, pending)
			}
			f.dropErr, f.deleted, f.pausedAtDelete = nil, nil, true
			tc.then(t, f.m)
			retryRateLimitScheduleCleanups()
			var want []string
			if tc.row == gone {
				want = []string{"sch_old"}
			}
			if left := pendingRateLimitCleanups(); len(left) != 0 || !slices.Equal(f.deleted, want) {
				t.Errorf("deleted %v (want %v), still pending %v", f.deleted, want, left)
			}
		})
	}
}

// The CP kept the paused row, but the episode could not be removed: an archive that follows finds the
// id there and deletes the row, although its cancellation reads as done.
func TestRateLimitArchiveDeletesARowLeftPaused(t *testing.T) {
	f := newEarlyFixture(t)
	f.pausedAtDelete = true
	if err := cancelUnlessPaused(f.m.Name, "sch_old"); err != nil || len(f.deleted) != 0 {
		t.Fatalf("control: err %v, deleted %v", err, f.deleted)
	}
	if err := ArchiveSession(f.m); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.deleted, []string{"sch_old"}) {
		t.Errorf("deleted %v, want the row of the archived session gone", f.deleted)
	}
}

// The same, with the session still there: the person resumes the row, and the sweep's next decision
// about it is a new cancellation.
func TestRateLimitRowLeftPausedCanBeCancelledLater(t *testing.T) {
	f := newEarlyFixture(t)
	f.pausedAtDelete = true
	if err := cancelUnlessPaused(f.m.Name, "sch_old"); err != nil || len(f.deleted) != 0 {
		t.Fatalf("control: err %v, deleted %v", err, f.deleted)
	}
	f.pausedAtDelete, f.ran = false, true
	rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
	if !slices.Equal(f.deleted, []string{"sch_old"}) {
		t.Errorf("deleted %v, want the resumed row of the finished work cancelled", f.deleted)
	}
}

// The ledger could not be written after the CP kept the row, and the person resumed it before the
// next sweep: the cancellation still on disk must not delete it. A new decision about it may.
func TestRateLimitRowLeftPausedStaysWhenTheLedgerWriteFails(t *testing.T) {
	f := newEarlyFixture(t)
	if err := recordCancelUnlessPaused(f.m.Name, "sch_x"); err != nil {
		t.Fatal(err)
	}
	onDisk, _ := rateLimitCleanups.Read(rateLimitCleanupKey)
	f.pausedAtDelete = true
	finishRateLimitCancel("sch_x")
	// What a failed write leaves: the cancellation as it was before the CP answered.
	if err := rateLimitCleanups.Write(rateLimitCleanupKey, onDisk); err != nil {
		t.Fatal(err)
	}
	f.pausedAtDelete = false // resumed
	retryRateLimitScheduleCleanups()
	if left := pendingRateLimitCleanups(); len(f.deleted) != 0 || len(left) != 0 {
		t.Fatalf("deleted %v, still pending %v; want the resumed row left alone", f.deleted, left)
	}
	if err := cancelUnlessPaused(f.m.Name, "sch_x"); err != nil || !slices.Equal(f.deleted, []string{"sch_x"}) {
		t.Errorf("a later cancellation: err %v, deleted %v", err, f.deleted)
	}
}

// The new booking of an early lift is dropped when the episode cannot be written, unless a person
// has paused it by then.
func TestRateLimitMoveRollbackKeepsANewRowPausedSince(t *testing.T) {
	for _, paused := range []bool{false, true} {
		f := newEarlyFixture(t)
		f.lifted, f.pausedAtDelete = true, paused
		st := stateOf(t, f.m.Name)
		put := putRateLimitSchedule
		path := RateLimitStates.Path(f.m.Name)
		putRateLimitSchedule = func(m session.Meta, at time.Time) (string, error) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(path, "x"), 0o755); err != nil {
				t.Fatal(err)
			}
			return put(m, at)
		}
		rateLimitFollowUp(f.m, st, f.now, false)
		want := []string{"sch_new1"}
		if paused {
			want = nil
		}
		if f.scheduled != 1 || !slices.Equal(f.deleted, want) {
			t.Errorf("paused %v: booked %d, deleted %v; want 1, %v", paused, f.scheduled, f.deleted, want)
		}
	}
}

// An early lift an older Agent recorded and did not finish, against a CP with no outcome route: it
// can never say whether the row is paused, and the row must not stay to wake the session.
func TestRateLimitInterruptedMoveAgainstACPWithoutTheOutcomeRoute(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    int
		deleted []string
	}{
		{"no route", 404, []string{"sch_old"}},
		{"an error page", 502, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEarlyFixture(t)
			prev := outcomeGet
			t.Cleanup(func() { outcomeGet = prev })
			readRateLimitOutcome = fetchRateLimitOutcome
			outcomeGet = func(string, time.Duration) (int, string, error) { return tc.code, "page", nil }
			st := stateOf(t, f.m.Name)
			st.MovedFrom, st.ScheduleID, st.Source = "sch_old", "sch_new9", rateLimitSourceResetEarly
			if err := RateLimitStates.Write(f.m.Name, st); err != nil {
				t.Fatal(err)
			}
			rateLimitTickSession(f.m, f.now)
			if got := stateOf(t, f.m.Name); got.MovedFrom != "" || got.ScheduleID != "sch_new9" || !slices.Equal(f.deleted, tc.deleted) {
				t.Errorf("episode %+v deleted %v, want deleted %v", got, f.deleted, tc.deleted)
			}
		})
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
