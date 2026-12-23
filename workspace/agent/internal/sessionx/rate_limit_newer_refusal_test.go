package sessionx

// A session refused again, by another quota, while the resume of its first refusal is booked. The
// kind is agy, the one that can tell two refusals apart (UsageLimitTraits.RefusalID), read through
// its own conversation DB and pane.

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func agyRefusalFrame(countdown string) string {
	if countdown != "" {
		countdown = " Resets in " + countdown + "."
	}
	return strings.Replace(agyQuotaFrame, " Resets in 1h39m46s.", countdown, 1)
}

type newerRefusalFixture struct {
	*rateLimitFixture
	m     session.Meta
	first rateLimitState
	add   func(steps [][2]int, endIdx int)
}

// newNewerRefusalFixture is a session whose first refusal (user step 0, error step 1, reset in
// 1h39m46s) is booked as sch_1.
func newNewerRefusalFixture(t *testing.T) *newerRefusalFixture {
	t.Helper()
	f := &newerRefusalFixture{rateLimitFixture: newRateLimitFixture(t)}
	f.outcome = outcomePending
	f.m, _, f.add = agyIdentityFixture(t, "agy_newer_"+strconv.FormatInt(time.Now().UnixNano(), 36))
	setRateLimitPref(t, true)
	putRateLimitSchedule = func(_ session.Meta, at time.Time) (string, error) {
		if f.scheduleErr != nil {
			return "", f.scheduleErr
		}
		f.scheduled++
		f.scheduleAt = at
		return "sch_" + strconv.Itoa(f.scheduled), nil
	}
	f.add([][2]int{{0, 14}, {1, 17}}, 1)
	agyFakePane(t, agyRefusalFrame("1h39m46s"))
	f.sweep(t, time.Now())
	f.first = stateOf(t, f.m.Name)
	if f.scheduled != 1 || f.first.ScheduleID != "sch_1" || f.first.Refusal == "" {
		t.Fatalf("control: the first refusal gave %d bookings, episode %+v", f.scheduled, f.first)
	}
	return f
}

// sweep is the recover step the sweep takes for a live session at its limit.
func (f *newerRefusalFixture) sweep(t *testing.T, now time.Time) {
	t.Helper()
	kind, at := atUsageLimit(f.m)
	if !at || kind != agents.LimitWindow {
		t.Fatalf("control: the session does not read as at its limit (%q %v)", kind, at)
	}
	st, _ := RateLimitStates.Read(f.m.Name)
	rateLimitRecover(f.m, st, now, false, kind)
}

func (f *newerRefusalFixture) refuseAgain(t *testing.T, countdown string) {
	t.Helper()
	f.add([][2]int{{2, 14}, {3, 17}}, 3)
	agyFakePane(t, agyRefusalFrame(countdown))
}

func wantResetIn(t *testing.T, st rateLimitState, d time.Duration) {
	t.Helper()
	at, err := time.Parse(time.RFC3339, st.ResumeAt)
	if err != nil || time.Until(at.Add(-d)).Abs() > time.Minute {
		t.Errorf("ResumeAt = %s, want about %s from now", st.ResumeAt, d)
	}
}

func TestRateLimitNewerRefusalMovesTheBooking(t *testing.T) {
	for _, tc := range []struct {
		name, countdown string
		reset           time.Duration
		outcome         bookingOutcome
		deleted         []string
	}{
		{"later reset", "90h39m41s", 90*time.Hour + 39*time.Minute, outcomePending, []string{"sch_1"}},
		{"earlier reset", "25m", 25 * time.Minute, outcomePending, []string{"sch_1"}},
		{"the old row was fired by hand", "90h39m41s", 90*time.Hour + 39*time.Minute, outcomeFired, []string{"sch_1"}},
		{"the old row is paused by a person", "90h39m41s", 90*time.Hour + 39*time.Minute, outcomePaused, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNewerRefusalFixture(t)
			f.outcome = tc.outcome
			f.refuseAgain(t, tc.countdown)
			now := time.Now().Add(time.Minute)
			f.sweep(t, now)
			st := stateOf(t, f.m.Name)
			if f.scheduled != 2 || st.ScheduleID != "sch_2" || !slices.Equal(f.deleted, tc.deleted) {
				t.Fatalf("bookings=%d deleted=%v episode %+v, want sch_2 booked and %v deleted", f.scheduled, f.deleted, st, tc.deleted)
			}
			wantResetIn(t, st, tc.reset)
			// It is an episode of its own: what moved the session before it is no longer "since".
			if st.At == f.first.At || st.OpenedMark != "3" || st.Refusal == f.first.Refusal || st.MovedFrom != "" {
				t.Errorf("episode %+v, want one opened at the newer refusal", st)
			}
			reached := 0
			for _, ev := range notice.List() {
				if ev.Kind == rateLimitNoticeReached {
					reached++
				}
			}
			if reached != 2 {
				t.Errorf("reached notices = %d, want one per refusal", reached)
			}
			f.sweep(t, now.Add(time.Minute))
			if f.scheduled != 2 || !slices.Equal(f.deleted, tc.deleted) {
				t.Errorf("the next sweep booked again: bookings=%d deleted=%v", f.scheduled, f.deleted)
			}
		})
	}
}

// What must leave the booking alone, and whether the newer refusal is settled by it (no later sweep
// weighs it again) or still open.
func TestRateLimitNewerRefusalKeepsTheBooking(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, f *newerRefusalFixture)
		settled bool
	}{
		{"the same reset", func(t *testing.T, f *newerRefusalFixture) { f.refuseAgain(t, "1h38m12s") }, true},
		{"the same refusal read with a later base", func(t *testing.T, f *newerRefusalFixture) {
			// What an Agent restart does to the countdown: no new input, another instant.
			agyFakePane(t, agyRefusalFrame("9h"))
		}, true},
		{"no countdown", func(t *testing.T, f *newerRefusalFixture) { f.refuseAgain(t, "") }, false},
		{"the CP cannot be read", func(t *testing.T, f *newerRefusalFixture) {
			f.outcome = outcomeUnread
			f.refuseAgain(t, "90h")
		}, false},
		{"an older CP cannot say whether the row is paused", func(t *testing.T, f *newerRefusalFixture) {
			f.outcome = outcomeUnknown
			f.refuseAgain(t, "90h")
		}, false},
		{"the new booking is refused", func(t *testing.T, f *newerRefusalFixture) {
			f.scheduleErr = errors.New("unreachable")
			f.refuseAgain(t, "90h")
		}, false},
		{"auto-resume is off", func(t *testing.T, f *newerRefusalFixture) {
			setRateLimitPref(t, false)
			f.refuseAgain(t, "90h")
		}, false},
		{"an episode from before the refusal was recorded", func(t *testing.T, f *newerRefusalFixture) {
			st := f.first
			st.Refusal = ""
			if err := RateLimitStates.Write(f.m.Name, st); err != nil {
				t.Fatal(err)
			}
			f.refuseAgain(t, "90h")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNewerRefusalFixture(t)
			tc.arrange(t, f)
			f.sweep(t, time.Now())
			st := stateOf(t, f.m.Name)
			if st.ScheduleID != "sch_1" || st.ResumeAt != f.first.ResumeAt || st.At != f.first.At || f.scheduled != 1 || len(f.deleted) != 0 {
				t.Fatalf("bookings=%d deleted=%v episode %+v, want the first booking untouched", f.scheduled, f.deleted, st)
			}
			// Settled is what the next sweep shows once nothing else is in the way.
			f.outcome, f.scheduleErr = outcomePending, nil
			setRateLimitPref(t, true)
			agyFakePane(t, agyRefusalFrame("50h"))
			f.sweep(t, time.Now())
			if moved := f.scheduled == 2 && slices.Equal(f.deleted, []string{"sch_1"}); moved == tc.settled {
				t.Errorf("a later sweep: moved=%v (bookings=%d deleted=%v), want settled=%v", moved, f.scheduled, f.deleted, tc.settled)
			}
		})
	}
}

// A cancellation that could not be recorded is settled before the booking moves again: replacing it
// first would forget the row it names.
func TestRateLimitNewerRefusalWaitsForAnUnsettledReplacement(t *testing.T) {
	f := newNewerRefusalFixture(t)
	st := f.first
	st.MovedFrom = "sch_0"
	if err := RateLimitStates.Write(f.m.Name, st); err != nil {
		t.Fatal(err)
	}
	f.refuseAgain(t, "90h")
	f.sweep(t, time.Now())
	if st := stateOf(t, f.m.Name); st.MovedFrom != "sch_0" || f.scheduled != 1 {
		t.Fatalf("bookings=%d episode %+v, want MovedFrom kept and nothing booked", f.scheduled, st)
	}
}

// limitCP stands in for the Control Plane's rows: a request within five minutes of a live row is a
// resend and gets that row, as POST /internal/schedules/limit-resume answers.
type limitCP struct {
	rows   map[string]time.Time
	paused map[string]bool
	n      int
	// after runs once a request has been accepted, before its answer is given.
	after func() error
	// onOutcome runs on every state read, before it is answered.
	onOutcome func(id string)
	dropErr   error
}

func useLimitCP(t *testing.T, f *newerRefusalFixture) *limitCP {
	t.Helper()
	cp := &limitCP{rows: map[string]time.Time{}, paused: map[string]bool{}, n: 1}
	cp.rows["sch_1"], _ = time.Parse(time.RFC3339, f.first.ResumeAt)
	putRateLimitSchedule = func(_ session.Meta, at time.Time) (string, error) {
		id := ""
		for k, v := range cp.rows {
			if !cp.paused[k] && v.Sub(at).Abs() < 5*time.Minute {
				id = k
			}
		}
		if id == "" {
			cp.n++
			id = "sch_" + strconv.Itoa(cp.n)
		}
		cp.rows[id] = at
		if cp.after != nil {
			if err := cp.after(); err != nil {
				return "", err
			}
		}
		return id, nil
	}
	dropRateLimitSchedule = func(id string) error {
		if cp.dropErr != nil {
			return cp.dropErr
		}
		delete(cp.rows, id)
		return nil
	}
	readRateLimitOutcome = func(id string, _ time.Duration) bookingOutcome {
		if cp.onOutcome != nil {
			cp.onOutcome(id)
		}
		switch _, ok := cp.rows[id]; {
		case !ok:
			return outcomeGone
		case cp.paused[id]:
			return outcomePaused
		}
		return outcomePending
	}
	return cp
}

func (cp *limitCP) ids() []string {
	out := []string{}
	for id := range cp.rows {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// The pane can lag the conversation: a newer refusal is not settled by the older one's countdown.
func TestRateLimitNewerRefusalWaitsForThePane(t *testing.T) {
	f := newNewerRefusalFixture(t)
	f.add([][2]int{{2, 14}, {3, 17}}, 3)
	setAgyQuotaErrorPayloadReset(t, f.m, 3, "90h39m41s")
	f.sweep(t, time.Now()) // the pane still shows 1h39m46s
	if st := stateOf(t, f.m.Name); st.Refusal != f.first.Refusal || f.scheduled != 1 {
		t.Fatalf("bookings=%d episode %+v, want the newer refusal still open", f.scheduled, st)
	}
	agyFakePane(t, agyRefusalFrame("90h39m41s"))
	f.sweep(t, time.Now())
	if st := stateOf(t, f.m.Name); f.scheduled != 2 || st.ScheduleID != "sch_2" {
		t.Fatalf("bookings=%d episode %+v, want it moved once the pane caught up", f.scheduled, st)
	}
}

// A turn that completes while the CP is being asked is after the new episode: a stop right behind it
// must still give up the booking.
func TestRateLimitTurnCompletedDuringTheMoveCountsAsLater(t *testing.T) {
	f := newNewerRefusalFixture(t)
	cp := useLimitCP(t, f)
	done := false
	cp.onOutcome = func(string) {
		if !done {
			done = true
			f.add([][2]int{{4, 14}, {5, 15}}, 5)
		}
	}
	f.refuseAgain(t, "90h")
	f.sweep(t, time.Now())
	st := stateOf(t, f.m.Name)
	if !done || st.ScheduleID != "sch_2" || st.OpenedMark != "3" {
		t.Fatalf("episode %+v, want the mark from before the turn", st)
	}
	agyFakePane(t, "")
	rateLimitFollowUp(f.m, st, time.Now(), false)
	if len(cp.rows) != 0 {
		t.Errorf("rows = %v, want the booking of the finished work gone", cp.ids())
	}
}

// The CP accepted the new booking and the Agent never learned its id: it stopped right there, or the
// answer was lost. The row is found again even though the countdown now counts from a later base, or
// yet another refusal came first.
func TestRateLimitNewerRefusalFindsItsUnrecordedBooking(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop bool
		then func(t *testing.T, f *newerRefusalFixture)
		// want is the reset the one remaining row ends at.
		want time.Duration
	}{
		{"the Agent stopped", true, func(t *testing.T, f *newerRefusalFixture) { agyFakePane(t, agyRefusalFrame("90h10m")) }, 90 * time.Hour},
		{"the answer was lost", false, func(t *testing.T, f *newerRefusalFixture) { agyFakePane(t, agyRefusalFrame("90h10m")) }, 90 * time.Hour},
		{"another refusal came first", false, func(t *testing.T, f *newerRefusalFixture) {
			f.add([][2]int{{4, 14}, {5, 17}}, 5)
			agyFakePane(t, agyRefusalFrame("30h"))
		}, 30 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNewerRefusalFixture(t)
			cp := useLimitCP(t, f)
			cp.after = func() error {
				if tc.stop {
					panic("the Agent stopped")
				}
				return errors.New("no answer")
			}
			f.refuseAgain(t, "90h")
			func() {
				defer func() {
					if r := recover(); (r != nil) != tc.stop {
						t.Fatalf("control: recovered %v", r)
					}
				}()
				f.sweep(t, time.Now())
			}()
			if st := stateOf(t, f.m.Name); st.ScheduleID != "sch_1" || !slices.Equal(cp.ids(), []string{"sch_1", "sch_2"}) {
				t.Fatalf("control: rows %v episode %+v", cp.ids(), st)
			}
			cp.after = nil
			tc.then(t, f)
			f.sweep(t, time.Now())
			f.sweep(t, time.Now())
			st := stateOf(t, f.m.Name)
			if len(cp.rows) != 1 || !slices.Equal(cp.ids(), []string{st.ScheduleID}) || st.Rebook != nil {
				t.Errorf("rows %v episode %+v, want one row, the episode's", cp.ids(), st)
			}
			wantResetIn(t, st, tc.want)
		})
	}
}

// A person pauses the older row after the move was decided, or while its cancellation is being
// retried: it stays.
func TestRateLimitReplacedRowPausedMeanwhileIsKept(t *testing.T) {
	f := newNewerRefusalFixture(t)
	cp := useLimitCP(t, f)
	cp.after = func() error { cp.paused["sch_1"] = true; return nil }
	f.refuseAgain(t, "90h")
	f.sweep(t, time.Now())
	if st := stateOf(t, f.m.Name); !slices.Equal(cp.ids(), []string{"sch_1", "sch_2"}) || st.ScheduleID != "sch_2" || st.MovedFrom != "" {
		t.Errorf("paused during the booking: rows %v episode %+v", cp.ids(), st)
	}

	f = newNewerRefusalFixture(t)
	cp = useLimitCP(t, f)
	cp.dropErr = errors.New("unreachable")
	f.refuseAgain(t, "90h")
	f.sweep(t, time.Now())
	if _, ok := pendingRateLimitCleanups()["sch_1"]; !ok {
		t.Fatal("control: the failed cancellation is not kept for a retry")
	}
	cp.dropErr, cp.paused["sch_1"] = nil, true
	retryRateLimitScheduleCleanups()
	if _, ok := pendingRateLimitCleanups()["sch_1"]; ok || !slices.Equal(cp.ids(), []string{"sch_1", "sch_2"}) {
		t.Errorf("paused before the retry: rows %v, still pending %v", cp.ids(), ok)
	}
}

// The CP may have taken the older row for delivery before it was replaced: its prompt is refused
// although the delete was confirmed, and before the cancellation was recorded. The new one is not.
func TestRateLimitReplacedBookingInFlightIsRefused(t *testing.T) {
	f := newNewerRefusalFixture(t)
	cp := useLimitCP(t, f)
	refused := func(id string) bool {
		return refuseCancelledResume(f.m.Name, TurnSourceSchedule, rateLimitResumePromptFor("en"), id)
	}
	if refused("sch_1") {
		t.Fatal("control: the current booking is refused")
	}
	f.refuseAgain(t, "90h")
	f.sweep(t, time.Now())
	retryRateLimitScheduleCleanups() // the next sweep must not forget it
	if !slices.Equal(cp.ids(), []string{"sch_2"}) || !refused("sch_1") || refused("sch_2") {
		t.Errorf("rows %v, refused old=%v new=%v", cp.ids(), refused("sch_1"), refused("sch_2"))
	}
	st := stateOf(t, f.m.Name)
	st.MovedFrom = "sch_9"
	if err := RateLimitStates.Write(f.m.Name, st); err != nil {
		t.Fatal(err)
	}
	if !refused("sch_9") {
		t.Error("a replaced booking whose cancellation is not recorded yet was let through")
	}
}
