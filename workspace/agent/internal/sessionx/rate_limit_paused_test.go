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
	"strconv"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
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
		{"an older CP, or an error page", outcomeUnknown},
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

// The session finished other work. The delete itself says whether a person holds the row, so an outcome
// read that fails, or that the sweep has no time left for, does not keep a row that is about to fire.
func TestRateLimitMovedOnLeavesOnlyAPausedRow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		oldCP   bool
		outcome bookingOutcome
		deleted []string
	}{
		{"pending", false, outcomePending, []string{"sch_old"}},
		{"paused by a person", false, outcomePaused, nil},
		{"the outcome cannot be read", false, outcomeUnread, []string{"sch_old"}},
		{"the outcome answers with an error page", false, outcomeUnknown, []string{"sch_old"}},
		{"older CP: pending", true, outcomePending, []string{"sch_old"}},
		{"older CP: paused by a person", true, outcomePaused, nil},
		{"older CP: no outcome route", true, outcomeUnknown, []string{"sch_old"}},
		{"older CP: the outcome cannot be read", true, outcomeUnread, []string{"sch_old"}},
	} {
		for _, alive := range []bool{true, false} {
			f := newEarlyFixture(t)
			f.ran, f.lifted, f.oldCP, f.outcome = true, true, tc.oldCP, tc.outcome
			(&rateLimitSweep{}).rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, alive)
			if _, has := RateLimitStates.Read(f.m.Name); has || !slices.Equal(f.deleted, tc.deleted) || f.scheduled != 0 {
				t.Errorf("%s (alive %v): episode kept %v, deleted %v, booked %d; want it dropped, deleted %v",
					tc.name, alive, has, f.deleted, f.scheduled, tc.deleted)
			}
		}
	}
}

// A stopped session judged by its own record of a completed turn asks for the state first. An answer of
// paused settles it: no delete is sent, which would take the row if the person resumed it meanwhile.
func TestRateLimitStoppedAfterFinishingSendsNoDeleteForAPausedRow(t *testing.T) {
	for _, tc := range []struct {
		outcome bookingOutcome
		deleted []string
		kept    bool
	}{
		{outcomePaused, nil, false},
		{outcomePending, []string{"sch_old"}, false},
		{outcomeGone, []string{"sch_old"}, false},
		{outcomeUnread, nil, true},
		{outcomeUnknown, nil, true},
	} {
		f := newEarlyFixture(t)
		editUsageLimitTraits(t, session.KindCodex, func(tr *agents.UsageLimitTraits) {
			tr.CompletedAfterMark = func(session.Meta, string) bool { return true }
		})
		f.m.Driver = "" // only a Terminal session is judged by its mark
		st := stateOf(t, f.m.Name)
		st.OpenedMark = "mark"
		if err := RateLimitStates.Write(f.m.Name, st); err != nil {
			t.Fatal(err)
		}
		readRateLimitOutcome = func(string, time.Duration) bookingOutcome {
			f.outcome = outcomePending // resumed right after the answer
			return tc.outcome
		}
		rateLimitFollowUp(f.m, st, f.now, false)
		if _, has := RateLimitStates.Read(f.m.Name); has != tc.kept || !slices.Equal(f.deleted, tc.deleted) {
			t.Errorf("%q: episode kept %v, deleted %v; want %v, %v", tc.outcome, has, f.deleted, tc.kept, tc.deleted)
		}
	}
}

// When the decision can be neither recorded nor sent, the episode stays for the next sweep, and an
// early lift seen in the same sweep books nothing for the finished work.
func TestRateLimitMovedOnThatCannotBeSettledBooksNothing(t *testing.T) {
	f := newEarlyFixture(t)
	f.ran, f.lifted, f.dropErr = true, true, errors.New("unreachable")
	brokenLedger(t)
	rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
	if st := stateOf(t, f.m.Name); st.ScheduleID != "sch_old" || f.scheduled != 0 {
		t.Errorf("episode %+v booked=%d, want it untouched", st, f.scheduled)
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

// The CP kept the paused row, and one write around that failed. The person resumes the row before the
// next sweep: it is delivered, and the sweep does not delete it.
func TestRateLimitRowLeftPausedIsThePersonsAfterOneFailedWrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		// giveUp runs the sweep that meets the paused row, with one write failing.
		giveUp func(t *testing.T, f *earlyFixture)
		kept   bool // the episode is still there after that sweep
	}{
		{"every write succeeds", func(t *testing.T, f *earlyFixture) {
			rateLimitTickSession(f.m, f.now)
		}, false},
		{"the first ledger write", func(t *testing.T, f *earlyFixture) {
			repair := brokenLedger(t)
			rateLimitTickSession(f.m, f.now)
			repair()
		}, false},
		{"the ledger write after the answer", func(t *testing.T, f *earlyFixture) {
			refuse := dropUnpausedRateLimitSchedule
			var recorded map[string]rateLimitScheduleCleanup
			dropUnpausedRateLimitSchedule = func(name, id string) (cancelEnd, error) {
				recorded, _ = rateLimitCleanups.Read(rateLimitCleanupKey)
				return refuse(name, id)
			}
			rateLimitTickSession(f.m, f.now)
			dropUnpausedRateLimitSchedule = refuse
			if _, ok := recorded["sch_old"]; !ok {
				t.Fatal("control: the cancellation was not on record when the CP was asked")
			}
			if err := rateLimitCleanups.Write(rateLimitCleanupKey, recorded); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"every ledger write and the removal of the episode", func(t *testing.T, f *earlyFixture) {
			st := stateOf(t, f.m.Name)
			brokenLedger(t) // for the later sweeps too
			rateLimitTickSession(f.m, f.now)
			if err := RateLimitStates.Write(f.m.Name, st); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"the removal of the episode", func(t *testing.T, f *earlyFixture) {
			st := stateOf(t, f.m.Name)
			rateLimitTickSession(f.m, f.now)
			if err := RateLimitStates.Write(f.m.Name, st); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEarlyFixture(t)
			f.ran, f.pausedAtDelete = true, true
			tc.giveUp(t, f)
			if _, has := RateLimitStates.Read(f.m.Name); has != tc.kept {
				t.Errorf("episode kept %v after the refusal, want %v", has, tc.kept)
			}
			f.pausedAtDelete = false // resumed
			if refuseCancelledResume(f.m.Name, TurnSourceSchedule, rateLimitResumePromptFor("en"), "sch_old") {
				t.Error("the resumed row's delivery is refused")
			}
			for range 2 {
				retryRateLimitScheduleCleanups()
				rateLimitTickSession(f.m, f.now.Add(time.Minute))
			}
			_, has := RateLimitStates.Read(f.m.Name)
			if left := pendingRateLimitCleanups(); has || len(f.deleted) != 0 || len(left) != 0 {
				t.Errorf("episode kept %v, deleted %v, still pending %v; want the row left alone", has, f.deleted, left)
			}
		})
	}
}

// The same after an early lift, when the write that takes the old row off the episode fails: resumed,
// the row is delivered. Archiving the session still ends it.
func TestRateLimitReplacedRowLeftPausedIsDelivered(t *testing.T) {
	f := newEarlyFixture(t)
	f.lifted, f.pausedAtDelete = true, true
	refuse := dropUnpausedRateLimitSchedule
	var replaced rateLimitState
	dropUnpausedRateLimitSchedule = func(name, id string) (cancelEnd, error) {
		replaced = stateOf(t, f.m.Name)
		return refuse(name, id)
	}
	rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, false)
	if replaced.MovedFrom != "sch_old" {
		t.Fatalf("control: episode at the delete %+v", replaced)
	}
	if err := RateLimitStates.Write(f.m.Name, replaced); err != nil {
		t.Fatal(err)
	}
	refused := func() bool {
		return refuseCancelledResume(f.m.Name, TurnSourceSchedule, rateLimitResumePromptFor("en"), "sch_old")
	}
	if refused() {
		t.Error("the resumed row's delivery is refused")
	}
	if err := ArchiveSession(f.m); err != nil {
		t.Fatal(err)
	}
	if !refused() || !slices.Contains(f.deleted, "sch_old") {
		t.Errorf("archived: refused %v, deleted %v", refused(), f.deleted)
	}
}

// A settled cancellation that a failed write left on the ledger does not cancel the row once an episode
// holds it again.
func TestRateLimitStaleCancelDoesNotReachANewBooking(t *testing.T) {
	f := newEarlyFixture(t)
	if err := recordCancelUnlessPaused(f.m.Name, "sch_x"); err != nil {
		t.Fatal(err)
	}
	stale, _ := rateLimitCleanups.Read(rateLimitCleanupKey)
	f.pausedAtDelete = true
	finishRateLimitCancel("sch_x")
	if err := rateLimitCleanups.Write(rateLimitCleanupKey, stale); err != nil {
		t.Fatal(err)
	}
	f.pausedAtDelete = false
	putRateLimitSchedule = func(session.Meta, time.Time, string) (string, error) { return "sch_x", nil }
	id, err := bookRateLimitSchedule(f.m, f.now, "")
	if id != "sch_x" || err != nil {
		t.Fatalf("booked %q, %v", id, err)
	}
	st := stateOf(t, f.m.Name)
	st.ScheduleID = id
	if err := RateLimitStates.Write(f.m.Name, st); err != nil {
		t.Fatal(err)
	}
	if refuseCancelledResume(f.m.Name, TurnSourceSchedule, rateLimitResumePromptFor("en"), id) {
		t.Error("the new booking's delivery is refused")
	}
	retryRateLimitScheduleCleanups()
	if len(f.deleted) != 0 {
		t.Errorf("deleted %v, want the new booking kept", f.deleted)
	}
}

// While the ledger cannot be read or written, such a row is not taken up: its old cancellation could
// come back and cancel it, or the mark that holds that off would swallow the next real one. Once the
// ledger works again it is taken up, kept, and can be cancelled.
func TestRateLimitRowLeftPausedIsNotTakenUpDuringALedgerFault(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode // of the ledger's directory
	}{{"unreadable", 0o000}, {"read-only", 0o500}} {
		t.Run(tc.name, func(t *testing.T) {
			if os.Getuid() == 0 {
				t.Skip("root ignores the mode")
			}
			f := newEarlyFixture(t)
			if err := recordCancelUnlessPaused(f.m.Name, "sch_x"); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(rateLimitCleanups.Path(rateLimitCleanupKey))
			refuse := dropUnpausedRateLimitSchedule
			dropUnpausedRateLimitSchedule = func(name, id string) (cancelEnd, error) {
				if err := os.Chmod(dir, tc.mode); err != nil { // the fault begins during the call
					t.Fatal(err)
				}
				return refuse(name, id)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			f.pausedAtDelete = true
			finishRateLimitCancel("sch_x")
			dropUnpausedRateLimitSchedule = refuse
			f.pausedAtDelete = false // resumed
			putRateLimitSchedule = func(session.Meta, time.Time, string) (string, error) { return "sch_x", nil }
			if id, err := bookRateLimitSchedule(f.m, f.now, ""); !errors.Is(err, errBookingBeingCancelled) {
				t.Fatalf("booked %q, %v during the fault; want it put off", id, err)
			}
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, ok := pendingRateLimitCleanups()["sch_x"]; !ok {
				t.Fatal("control: the fault left no stale cancellation")
			}
			if id, err := bookRateLimitSchedule(f.m, f.now, ""); id != "sch_x" || err != nil {
				t.Fatalf("booked %q, %v after the fault", id, err)
			}
			retryRateLimitScheduleCleanups()
			if len(f.deleted) != 0 {
				t.Fatalf("deleted %v, want the new booking kept", f.deleted)
			}
			if err := cancelUnlessPaused(f.m.Name, "sch_x"); err != nil || !slices.Equal(f.deleted, []string{"sch_x"}) {
				t.Errorf("err %v, deleted %v; want the new booking cancelled", err, f.deleted)
			}
		})
	}
}

// An episode that takes such a row up again (the CP answers a new booking with it) can cancel it.
func TestRateLimitRowLeftPausedCanBeBookedAgain(t *testing.T) {
	f := newEarlyFixture(t)
	f.pausedAtDelete = true
	if err := cancelUnlessPaused(f.m.Name, "sch_x"); err != nil || len(f.deleted) != 0 {
		t.Fatalf("control: err %v, deleted %v", err, f.deleted)
	}
	f.pausedAtDelete = false
	putRateLimitSchedule = func(session.Meta, time.Time, string) (string, error) { return "sch_x", nil }
	if id, err := bookRateLimitSchedule(f.m, f.now, ""); id != "sch_x" || err != nil {
		t.Fatalf("booked %q, %v", id, err)
	}
	if err := cancelUnlessPaused(f.m.Name, "sch_x"); err != nil || !slices.Equal(f.deleted, []string{"sch_x"}) {
		t.Errorf("err %v, deleted %v; want it cancelled", err, f.deleted)
	}
}

// Ending a session's bookings covers a cancellation that only the ledger still names, also when the
// session is back before the next sweep: the decision was made when it was archived, moved or switched.
// A row the sweep has left to a person is not one of them, whether or not the ledger could be written
// then: the person may have made another schedule of it, which keeps the id.
func TestRateLimitPendingCancelLosesItsConditionWhenTheSessionGoes(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, m session.Meta)
	}{
		{"archived and restored", func(t *testing.T, m session.Meta) {
			if err := ArchiveSession(m); err != nil {
				t.Fatal(err)
			}
			if cur, ok := RestoreSession(m.Name); !ok || cur.Archived {
				t.Fatal("control: not restored")
			}
		}},
		{"archived for good", func(t *testing.T, m session.Meta) {
			if err := ArchiveSession(m); err != nil {
				t.Fatal(err)
			}
		}},
		{"bulk archive", func(t *testing.T, m session.Meta) { cancelShelvedBookings(t.Context(), m.Name) }},
		{"moved away and reopened", func(t *testing.T, m session.Meta) {
			if _, ok := UpdateSessionMeta(m.Name, func(cur *session.Meta) bool { cur.Moving = "other"; return true }); !ok {
				t.Fatal("the meta was not written")
			}
			if err := (&sourceMove{source: m.Name, target: "other"}).commit(); err != nil {
				t.Fatal(err)
			}
			if err := reopenMovedSession(m.Name); err != nil {
				t.Fatal(err)
			}
		}},
		{"bulk archive while the sweep holds the ledger", func(t *testing.T, m session.Meta) {
			prev := inBackground
			t.Cleanup(func() { inBackground = prev })
			var later []func()
			inBackground = func(f func()) { later = append(later, f) }
			rateLimitCleanupMu.Lock()
			cancelShelvedBookings(t.Context(), m.Name)
			rateLimitCleanupMu.Unlock()
			for _, f := range later {
				f()
			}
		}},
		{"retired", func(t *testing.T, m session.Meta) {
			pending := len(cancelsLeavingPaused(m.Name))
			if cancelled, left := cancelBookedResume(m.Name); cancelled || len(left) != pending {
				t.Errorf("reported cancelled %v, left %v; want the unconfirmed cancel named", cancelled, left)
			}
		}},
		{"route switch", func(t *testing.T, m session.Meta) {
			if err := (&routeSwitchRun{name: m.Name}).cancelBooking(); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		for _, state := range []string{"pending", "left to a person", "left to a person, still on the ledger"} {
			settled := state != "pending"
			t.Run(tc.name+", "+state, func(t *testing.T) {
				f := newEarlyFixture(t)
				prev := inBackground
				t.Cleanup(func() { inBackground = prev })
				inBackground = func(f func()) { f() }
				f.ran, f.dropErr = true, errors.New("unreachable")
				rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
				if c, ok := pendingRateLimitCleanups()["sch_old"]; !ok || !c.leavesPaused() {
					t.Fatalf("control: pending %v %+v", ok, c)
				}
				want := []string{"sch_old"}
				if settled {
					want = nil
					onDisk, _ := rateLimitCleanups.Read(rateLimitCleanupKey)
					f.dropErr, f.pausedAtDelete = nil, true
					retryRateLimitScheduleCleanups()
					if left := pendingRateLimitCleanups(); len(left) != 0 || !isLeftPaused("sch_old") {
						t.Fatalf("control: still pending %v", left)
					}
					if state != "left to a person" {
						if err := rateLimitCleanups.Write(rateLimitCleanupKey, onDisk); err != nil {
							t.Fatal(err)
						}
					}
				}
				f.deleted = nil
				tc.end(t, f.m)
				if !settled {
					f.dropErr, f.deleted, f.pausedAtDelete = nil, nil, true
				}
				retryRateLimitScheduleCleanups()
				if left := pendingRateLimitCleanups(); len(left) != 0 || !slices.Equal(f.deleted, want) {
					t.Errorf("deleted %v, still pending %v; want deleted %v", f.deleted, left, want)
				}
			})
		}
	}
}

// A row the sweep gave up goes with its session, without asking whether a person holds it. A row that a
// newer booking replaced never does: it is asked about until the CP says, and stays while it is paused.
func TestRateLimitOnlyAGivenUpRowGoesWithTheSession(t *testing.T) {
	ends := map[string]func(t *testing.T, m session.Meta){
		"live": func(*testing.T, session.Meta) {},
		"archived": func(t *testing.T, m session.Meta) {
			if err := ArchiveSession(m); err != nil {
				t.Fatal(err)
			}
		},
		"gone, and its end could record nothing": func(t *testing.T, m session.Meta) {
			if _, ok := UpdateSessionMeta(m.Name, func(cur *session.Meta) bool { cur.Archived = true; return true }); !ok {
				t.Fatal("the meta was not written")
			}
		},
		"bulk archived": func(t *testing.T, m session.Meta) { cancelShelvedBookings(t.Context(), m.Name) },
		"retired":       func(_ *testing.T, m session.Meta) { cancelBookedResume(m.Name) },
		"moved away": func(t *testing.T, m session.Meta) {
			t.Cleanup(func() { lifegate.Reopen(m.Name) }) // the gate is process memory, and the next test uses the name
			if err := (&sourceMove{source: m.Name, target: "other"}).commit(); err != nil {
				t.Fatal(err)
			}
		},
		"route switch": func(t *testing.T, m session.Meta) {
			if err := (&routeSwitchRun{name: m.Name}).cancelBooking(); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, end := range ends {
		for _, tc := range []struct {
			cp      string
			oldCP   bool
			outcome bookingOutcome
			settled bool // the CP said that the replaced row is paused
		}{{"current CP, paused", false, outcomePaused, true}, {"older CP, paused", true, outcomePaused, true}, {"older CP, no answer", true, outcomeUnread, false}} {
			for _, replaced := range []bool{false, true} {
				t.Run(name+", "+tc.cp+", replaced="+strconv.FormatBool(replaced), func(t *testing.T) {
					f := newEarlyFixture(t)
					prev := inBackground
					t.Cleanup(func() { inBackground = prev })
					inBackground = func(f func()) { f() }
					RateLimitStates.Remove(f.m.Name)
					if name == "moved away" {
						if _, ok := UpdateSessionMeta(f.m.Name, func(cur *session.Meta) bool { cur.Moving = "other"; return true }); !ok {
							t.Fatal("the meta was not written")
						}
					}
					f.oldCP, f.outcome, f.pausedAtDelete = tc.oldCP, tc.outcome, !tc.oldCP
					record := recordCancelUnlessPaused
					if replaced {
						record = recordReplacedCancel
					}
					if err := record(f.m.Name, "sch_old"); err != nil {
						t.Fatal(err)
					}
					asked := 0
					ask := dropUnpausedRateLimitSchedule
					dropUnpausedRateLimitSchedule = func(name, id string) (cancelEnd, error) { asked++; return ask(name, id) }
					end(t, f.m)
					retryRateLimitScheduleCleanups()
					gone := !replaced && (name != "live" || !tc.settled) // an older CP that cannot say: deleted as given up
					_, pending := pendingRateLimitCleanups()["sch_old"]
					if deleted := len(f.deleted) != 0; deleted != gone || pending != (replaced && !tc.settled) {
						t.Errorf("deleted %v, still pending %v; want deleted %v", f.deleted, pending, gone)
					}
					if wantAsk := replaced || name == "live"; (asked != 0) != wantAsk {
						t.Errorf("the CP was asked %d times whether the row is paused, want asked=%v", asked, wantAsk)
					}
				})
			}
		}
	}
}

// The session goes away while the CP answers that the row is paused: whoever ends the session finds the
// cancellation settled already, so the sweep that settled it deletes the row. A row that a newer
// booking replaced stays the person's.
func TestRateLimitSessionGoneDuringARefusalTakesTheRow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*session.Meta)
		deleted []string
	}{
		{"moved away", func(m *session.Meta) { m.MovedTo = "other" }, []string{"sch_old"}},
		{"archived", func(m *session.Meta) { m.Archived = true }, []string{"sch_old"}},
		{"retired", func(m *session.Meta) { m.RetiredAt = time.Now().Format(time.RFC3339) }, []string{"sch_old"}},
		{"renamed", func(m *session.Meta) { m.Title = "x" }, nil},
	} {
		for _, how := range []string{"first try", "retry", "retry, replaced by a newer booking"} {
			t.Run(tc.name+", "+how, func(t *testing.T) {
				f := newEarlyFixture(t)
				f.pausedAtDelete = true
				record, want := recordCancelUnlessPaused, tc.deleted
				if how == "retry, replaced by a newer booking" {
					record, want = recordReplacedCancel, nil
				}
				if err := record(f.m.Name, "sch_old"); err != nil {
					t.Fatal(err)
				}
				refuse := dropUnpausedRateLimitSchedule
				dropUnpausedRateLimitSchedule = func(name, id string) (cancelEnd, error) {
					if _, ok := UpdateSessionMeta(f.m.Name, func(cur *session.Meta) bool { tc.change(cur); return true }); !ok {
						t.Fatal("the meta was not written")
					}
					return refuse(name, id)
				}
				if how == "first try" {
					finishRateLimitCancel("sch_old")
				} else {
					retryRateLimitScheduleCleanups()
				}
				if left := pendingRateLimitCleanups(); len(left) != 0 || !slices.Equal(f.deleted, want) {
					t.Errorf("deleted %v, still pending %v; want deleted %v", f.deleted, left, want)
				}
			})
		}
	}
}

// A bulk archive whose record had to wait still ends the bookings it found, although the session was
// restored and a sweep left the paused row alone before its turn came. So it does when the episode
// still holds a newer booking.
func TestRateLimitBulkArchiveOutlivesARestoreAndASweep(t *testing.T) {
	for _, newer := range []bool{false, true} {
		t.Run("newer booking="+strconv.FormatBool(newer), func(t *testing.T) { bulkArchiveAfterASweep(t, newer) })
	}
}

func bulkArchiveAfterASweep(t *testing.T, newer bool) {
	f := newEarlyFixture(t)
	prev := inBackground
	t.Cleanup(func() { inBackground = prev })
	var later []func()
	inBackground = func(f func()) { later = append(later, f) }
	f.ran, f.lifted, f.dropErr = !newer, newer, errors.New("unreachable")
	want := []string{"sch_old"}
	if newer {
		want = []string{"sch_new1", "sch_old"}
	}
	rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
	if st, _ := RateLimitStates.Read(f.m.Name); (st.ScheduleID == "sch_new1") != newer {
		t.Fatalf("control: episode %+v", st)
	}
	rateLimitCleanupMu.Lock()
	cancelShelvedBookings(t.Context(), f.m.Name)
	rateLimitCleanupMu.Unlock()
	f.dropErr, f.deleted, f.pausedAtDelete = nil, nil, true
	retryRateLimitScheduleCleanups() // the session is off the shelf here
	if left := pendingRateLimitCleanups(); len(left) != 0 || len(f.deleted) != 0 || len(later) != 1 {
		t.Fatalf("control: pending %v, deleted %v, in the background %d", left, f.deleted, len(later))
	}
	later[0]()
	slices.Sort(f.deleted)
	if !slices.Equal(f.deleted, want) {
		t.Errorf("deleted %v, want the shelved bookings %v gone", f.deleted, want)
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
		putRateLimitSchedule = func(m session.Meta, at time.Time, op string) (string, error) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(path, "x"), 0o755); err != nil {
				t.Fatal(err)
			}
			return put(m, at, op)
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

// A replacement that did not finish cancelling the old row, against a CP from before the conditional
// delete that cannot say whether the row is paused. After an early lift the row goes, as it would wake
// the session a second time. After a newer refusal it is kept and asked about again.
func TestRateLimitInterruptedMoveAgainstAnOlderCP(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		code         int
		body         string
		deleted      []string
		pending      bool
	}{
		{"early lift, no outcome route", rateLimitSourceResetEarly, 404, "404 page not found\n", []string{"sch_old"}, false},
		{"early lift, an error page", rateLimitSourceResetEarly, 502, "page", []string{"sch_old"}, false},
		{"early lift, paused", rateLimitSourceResetEarly, 200, `{"schedule_id":"sch_old","outcome":"paused"}`, nil, false},
		{"newer refusal, no outcome route", "banner", 404, "404 page not found\n", nil, true},
		{"newer refusal, an error page", "banner", 502, "page", nil, true},
		{"newer refusal, pending", "banner", 200, `{"schedule_id":"sch_old","outcome":"pending"}`, []string{"sch_old"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEarlyFixture(t)
			prev := outcomeGet
			t.Cleanup(func() { outcomeGet = prev })
			readRateLimitOutcome = fetchRateLimitOutcome
			outcomeGet = func(string, time.Duration) (int, string, error) { return tc.code, tc.body, nil }
			f.oldCP = true
			st := stateOf(t, f.m.Name)
			st.MovedFrom, st.ScheduleID, st.Source = "sch_old", "sch_new9", tc.source
			if err := RateLimitStates.Write(f.m.Name, st); err != nil {
				t.Fatal(err)
			}
			rateLimitTickSession(f.m, f.now)
			retryRateLimitScheduleCleanups()
			_, pending := pendingRateLimitCleanups()["sch_old"]
			if got := stateOf(t, f.m.Name); got.MovedFrom != "" || got.ScheduleID != "sch_new9" || !slices.Equal(f.deleted, tc.deleted) || pending != tc.pending {
				t.Errorf("episode %+v deleted %v pending %v, want deleted %v pending %v", got, f.deleted, pending, tc.deleted, tc.pending)
			}
		})
	}
}

// Both conditional deletes read the CP's answer the same way; each knows only the refusals of its route.
func TestConditionalDeletes(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		refusals   map[string]cancelEnd
		del        func() (cancelEnd, error)
	}{
		{"unless paused", "/internal/schedules/sch_1/unless-paused?session=a+b%26c",
			map[string]cancelEnd{"schedule_paused": cancelPaused, "not_limit_resume": cancelEdited},
			func() (cancelEnd, error) { return deleteRateLimitScheduleUnlessPaused("a b&c", "sch_1") }},
		{"of a session's resume", "/internal/schedules/sch_1/limit-resume?session=a+b%26c",
			map[string]cancelEnd{"not_limit_resume": cancelEdited},
			func() (cancelEnd, error) {
				edited, err := deleteSessionResume("a b&c", "sch_1")
				if edited {
					return cancelEdited, err
				}
				return cancelTried, err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) { conditionalDeleteAnswers(t, tc.path, tc.refusals, tc.del) })
	}
}

func conditionalDeleteAnswers(t *testing.T, path string, refusals map[string]cancelEnd, del func() (cancelEnd, error)) {
	cpErr := func(status int, body string) error { return &mcpx.CPScheduleError{Status: status, Body: body} }
	type answer struct {
		name   string
		body   string
		err    error
		end    cancelEnd
		failed bool
		noDel  bool
	}
	answers := []answer{
		{"deleted", `{"deleted":true,"id":"sch_1"}`, nil, cancelTried, false, false},
		{"the Console page of an older CP", "<!DOCTYPE html>", nil, cancelTried, true, true},
		{"another JSON answer", `{}`, nil, cancelTried, true, false},
		{"no route", "", cpErr(404, "404 page not found\n"), cancelTried, true, true},
		{"no method", "", cpErr(405, "Method Not Allowed\n"), cancelTried, true, true},
		{"already gone", "", cpErr(404, `{"error":{"code":"not_found"}}`), cancelTried, false, false},
		{"another conflict", "", cpErr(409, `{"error":{"code":"schedule_changed"}}`), cancelTried, true, false},
		{"a conflict that is not JSON", "", cpErr(409, "conflict"), cancelTried, true, false},
		{"server error", "", cpErr(500, `{"error":{"code":"not_limit_resume"}}`), cancelTried, true, false},
		{"no answer", "", errors.New("connection refused"), cancelTried, true, false},
	}
	for _, code := range []string{"schedule_paused", "not_limit_resume"} {
		end, known := refusals[code]
		answers = append(answers, answer{"refused with " + code, "", cpErr(409, `{"error":{"code":"`+code+`","message":"x"}}`), end, !known, false})
	}
	for _, tc := range answers {
		t.Run(tc.name, func(t *testing.T) {
			prev := scheduleDo
			t.Cleanup(func() { scheduleDo = prev })
			var call string
			scheduleDo = func(method, path string, body []byte) (string, error) {
				call = method + " " + path
				return tc.body, tc.err
			}
			end, err := del()
			if end != tc.end || (err != nil) != tc.failed || errors.Is(err, errNoConditionalDelete) != tc.noDel {
				t.Errorf("end=%v err=%v, want end=%v failed=%v no route=%v", end, err, tc.end, tc.failed, tc.noDel)
			}
			if want := http.MethodDelete + " " + path; call != want {
				t.Errorf("called %q, want %q", call, want)
			}
		})
	}
}
