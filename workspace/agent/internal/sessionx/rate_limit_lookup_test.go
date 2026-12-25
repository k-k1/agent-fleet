package sessionx

// Bookings whose id the Agent never learned (rate_limit_lookup.go, #6941): the request went out, and
// the answer was lost or the Agent stopped before it wrote the id.

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var errNoAnswer = errors.New("no answer")

// newLostBooking is a session at its limit (user step 0, error step 1) whose first booking the CP made
// as sch_2 and whose answer the Agent did not get.
func newLostBooking(t *testing.T) (*newerRefusalFixture, *limitCP) {
	t.Helper()
	f := newNewerRefusalFixture(t)
	cp := useLimitCP(t, f)
	delete(cp.rows, "sch_1")
	RateLimitStates.Remove(f.m.Name)
	cp.after = func() error { return errNoAnswer }
	f.sweep(t, time.Now())
	cp.after = nil
	if st := stateOf(t, f.m.Name); st.ScheduleID != "" || st.BookingOp == "" || !slices.Equal(cp.ids(), []string{"sch_2"}) {
		t.Fatalf("control: rows %v episode %+v", cp.ids(), st)
	}
	return f, cp
}

func wantOnlyRow(t *testing.T, f *newerRefusalFixture, cp *limitCP, id string) {
	t.Helper()
	st := stateOf(t, f.m.Name)
	if st.ScheduleID != id || st.BookingOp != "" || st.Rebook != nil || !slices.Equal(cp.ids(), []string{id}) {
		t.Errorf("rows %v episode %+v, want %s and nothing else", cp.ids(), st, id)
	}
}

// The next sweep finds the row, however far the reset read then lies from the one it was made for. The
// op was on file before the request, so an Agent that stopped in it finds the row too.
func TestRateLimitFirstBookingIsFound(t *testing.T) {
	for _, stop := range []bool{false, true} {
		f, cp := newLostBooking(t)
		if stop {
			cp.rows = map[string]time.Time{}
			RateLimitStates.Remove(f.m.Name)
			cp.after = func() error { panic("the Agent stopped") }
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("control: the request did not go out")
					}
				}()
				f.sweep(t, time.Now())
			}()
			cp.after = nil
		}
		row := cp.ids()
		agyFakePane(t, agyRefusalFrame("9h")) // the countdown counts from a later base
		f.sweep(t, time.Now())
		if len(row) != 1 {
			t.Fatalf("control: rows %v", row)
		}
		wantOnlyRow(t, f, cp, row[0])
		f.sweep(t, time.Now())
		wantOnlyRow(t, f, cp, row[0])
	}
}

// A request that made no row is found to have made none, and the resume is booked again. A CP without
// the lookup says the same, and hands its row back for the resend.
func TestRateLimitFirstBookingThatWasNotMadeIsBookedAgain(t *testing.T) {
	f, cp := newLostBooking(t)
	delete(cp.rows, "sch_2")
	f.sweep(t, time.Now())
	wantOnlyRow(t, f, cp, "sch_3")

	f, cp = newLostBooking(t)
	cp.old = true
	f.sweep(t, time.Now())
	wantOnlyRow(t, f, cp, "sch_2")
}

// While the CP does not answer the lookup, nothing is booked and the episode is not let go, whatever
// the session does; once it answers, the row is there to be cancelled, moved or kept.
func TestRateLimitUnknownBookingIsHeldUntilTheCPAnswers(t *testing.T) {
	t.Run("still at the limit", func(t *testing.T) {
		f, cp := newLostBooking(t)
		cp.findErr = errNoAnswer
		for range maxRateLimitScheduleTries + 1 {
			f.sweep(t, time.Now())
		}
		// Past the instant the clock would call the booking spent.
		f.sweep(t, time.Now().Add(2*time.Hour))
		if st := stateOf(t, f.m.Name); st.BookingOp == "" || !slices.Equal(cp.ids(), []string{"sch_2"}) {
			t.Fatalf("rows %v episode %+v, want the request still open", cp.ids(), st)
		}
		cp.findErr = nil
		f.sweep(t, time.Now())
		wantOnlyRow(t, f, cp, "sch_2")
	})
	t.Run("the work was finished", func(t *testing.T) {
		f, cp := newLostBooking(t)
		cp.findErr = errNoAnswer
		f.add([][2]int{{2, 14}, {3, 15}}, 3)
		agyFakePane(t, agyIdleFrame)
		rateLimitTickSession(f.m, time.Now().Add(time.Minute))
		rateLimitTickSession(f.m, time.Now().Add(2*time.Hour+rateLimitCleanupGrace)) // where the clock drops an episode
		if st := stateOf(t, f.m.Name); st.BookingOp == "" {
			t.Fatal("the episode was let go with a row it cannot name")
		}
		cp.findErr = nil
		rateLimitTickSession(f.m, time.Now().Add(time.Minute))
		if _, has := RateLimitStates.Read(f.m.Name); has || len(cp.rows) != 0 {
			t.Errorf("rows %v, episode kept %v; want neither", cp.ids(), has)
		}
	})
	t.Run("refused again by another quota", func(t *testing.T) {
		f, cp := newLostBooking(t)
		cp.findErr = errNoAnswer
		f.refuseAgain(t, "90h")
		f.sweep(t, time.Now())
		cp.findErr = nil
		f.sweep(t, time.Now())
		wantOnlyRow(t, f, cp, "sch_3")
		wantResetIn(t, stateOf(t, f.m.Name), 90*time.Hour)
	})
	t.Run("for too long", func(t *testing.T) {
		f, cp := newLostBooking(t)
		cp.findErr = errNoAnswer
		late := time.Now().Add(2*time.Hour + rateLimitOutcomeHold)
		agyFakePane(t, agyIdleFrame)
		rateLimitTickSession(f.m, late)
		if _, has := RateLimitStates.Read(f.m.Name); has {
			t.Fatal("the episode outlived rateLimitOutcomeHold")
		}
		cp.findErr = nil
		retryRateLimitScheduleCleanups()
		if len(cp.rows) != 0 {
			t.Errorf("rows %v, want the row cancelled once the CP answered", cp.ids())
		}
	})
}

// The menu is dismissed although the CP does not answer: while it is up the session takes no input.
func TestRateLimitUnknownBookingDoesNotHoldTheMenu(t *testing.T) {
	f := newRateLimitFixture(t)
	setRateLimitPref(t, true)
	now := time.Now()
	m := rlMeta()
	st := rateLimitState{At: now.Format(time.RFC3339), ResumeAt: now.Add(time.Hour).Format(time.RFC3339), BookingOp: "lr_1", ScheduleTries: 1}
	rateLimitRecover(m, st, now, true, agents.LimitWindow)
	if got := stateOf(t, m.Name); f.dismissed != 1 || f.scheduled != 0 || got.BookingOp != "lr_1" {
		t.Errorf("dismissed=%d bookings=%d episode %+v, want the menu gone and the request still open", f.dismissed, f.scheduled, got)
	}
}

// The session goes away before the next sweep: the row goes with it, at once or as soon as the CP
// answers, and a delivery of it that was already under way is refused.
func TestUnknownBookingGoesWithItsSession(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, m session.Meta){
		"archive": func(t *testing.T, m session.Meta) {
			if err := ArchiveSession(m); err != nil {
				t.Fatal(err)
			}
			cancelArchivedResume(m.Name)
		},
		"archived before the Agent stopped": func(t *testing.T, m session.Meta) {
			if err := ArchiveSession(m); err != nil {
				t.Fatal(err)
			}
			rateLimitTickSession(m, time.Now())
		},
		"bulk archive": func(t *testing.T, m session.Meta) {
			prev := inBackground
			t.Cleanup(func() { inBackground = prev })
			inBackground = func(f func()) { f() }
			cancelShelvedBookings(t.Context(), m.Name)
		},
		"retire": func(t *testing.T, m session.Meta) { cancelBookedResume(m.Name) },
		"move": func(t *testing.T, m session.Meta) {
			t.Cleanup(func() { lifegate.Reopen(m.Name) })
			m.Moving = m.Name + "-target"
			session.WriteMeta(m)
			if err := (&sourceMove{source: m.Name, target: m.Moving}).commit(); err != nil {
				t.Fatal(err)
			}
		},
		"route switch": func(t *testing.T, m session.Meta) {
			if err := (&routeSwitchRun{name: m.Name}).cancelBooking(); err != nil {
				t.Fatal(err)
			}
		},
	} {
		for _, lost := range []string{"first booking", "newer refusal"} {
			for _, reach := range []string{"the CP answers", "no lookup", "no delete"} {
				t.Run(name+"/"+lost+"/"+reach, func(t *testing.T) {
					var f *newerRefusalFixture
					var cp *limitCP
					if lost == "first booking" {
						f, cp = newLostBooking(t)
					} else {
						f = newNewerRefusalFixture(t)
						cp = useLimitCP(t, f)
						cp.after = func() error { return errNoAnswer }
						f.refuseAgain(t, "90h")
						f.sweep(t, time.Now())
						cp.after = nil
						if st := stateOf(t, f.m.Name); st.Rebook == nil || !slices.Equal(cp.ids(), []string{"sch_1", "sch_2"}) {
							t.Fatalf("control: rows %v episode %+v", cp.ids(), st)
						}
					}
					switch reach {
					case "no lookup":
						cp.findErr = errNoAnswer
					case "no delete":
						cp.dropErr = errNoAnswer
					}
					end(t, f.m)
					if reach != "the CP answers" {
						if _, still := cp.rows["sch_2"]; !still {
							t.Fatalf("control: rows %v", cp.ids())
						}
						cp.findErr, cp.dropErr = nil, nil
						retryRateLimitScheduleCleanups()
					}
					if len(cp.rows) != 0 {
						t.Errorf("rows %v, want none left to wake the session", cp.ids())
					}
					if name != "move" && !rateLimitCancelRecorded("sch_2") {
						t.Error("a delivery that was under way would be let through")
					}
					retryRateLimitScheduleCleanups()
					if left := pendingRateLimitCleanups(); len(left) != 0 {
						t.Errorf("still pending: %+v", left)
					}
				})
			}
		}
	}
}

// With the ledger unreadable the row is deleted at once, and the episode kept when that fails.
func TestUnknownBookingOfAnArchivedSessionWithoutALedger(t *testing.T) {
	f, cp := newLostBooking(t)
	if err := rateLimitCleanups.Write(rateLimitCleanupKey, map[string]rateLimitScheduleCleanup{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rateLimitCleanups.Path(rateLimitCleanupKey), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	cp.findErr = errNoAnswer
	if err := ArchiveSession(f.m); err != nil {
		t.Fatal(err)
	}
	cancelArchivedResume(f.m.Name)
	if st := stateOf(t, f.m.Name); st.BookingOp == "" {
		t.Fatal("the request was forgotten with its row still there")
	}
	cp.findErr = nil
	rateLimitTickSession(f.m, time.Now())
	if _, has := RateLimitStates.Read(f.m.Name); has || len(cp.rows) != 0 || !rateLimitCancelRecorded("sch_2") {
		t.Errorf("rows %v, episode kept %v, refused %v; want it cancelled", cp.ids(), has, rateLimitCancelRecorded("sch_2"))
	}
}

// A retire tells the user which cancellations did not go through, a row found by its request included.
func TestUnknownBookingWhoseDeleteFailedIsReported(t *testing.T) {
	f, cp := newLostBooking(t)
	cp.dropErr = errNoAnswer
	if cancelled, left := cancelBookedResume(f.m.Name); cancelled || len(left) != 1 {
		t.Errorf("cancelled=%v left=%v, want the unconfirmed cancel named", cancelled, left)
	}
}

// A request the Agent gave up on can commit after the first lookup: the cancellation asks once more
// before it is forgotten.
func TestUnknownBookingThatCommitsLateIsCancelled(t *testing.T) {
	f, cp := newLostBooking(t)
	at := cp.rows["sch_2"]
	delete(cp.rows, "sch_2")
	if cancelled, left := cancelBookedResume(f.m.Name); !cancelled || len(left) != 0 {
		t.Errorf("cancelled=%v left=%v, want no trouble reported for a row that is not there", cancelled, left)
	}
	cp.rows["sch_2"] = at
	retryRateLimitScheduleCleanups()
	if len(cp.rows) != 0 {
		t.Errorf("rows %v, want the late row cancelled", cp.ids())
	}

	// One that never commits is asked for only until bookingOpSettle has passed.
	key := bookingOpKey("lr_never")
	if err := rateLimitCleanups.Write(rateLimitCleanupKey, map[string]rateLimitScheduleCleanup{
		key: {Session: f.m.Name, Since: time.Now().Add(-bookingOpSettle).Format(time.RFC3339)}}); err != nil {
		t.Fatal(err)
	}
	retryRateLimitScheduleCleanups()
	if rateLimitCancelRecorded(key) {
		t.Error("a request the CP never got is asked for for ever")
	}
}

// The reset of the newer refusal has passed, and its row is still pending on a CP that was down. The
// CP refuses to move a due row, so asking again would leave it to fire beside the older booking.
func TestRateLimitDueRebookRowIsFound(t *testing.T) {
	f := newNewerRefusalFixture(t)
	cp := useLimitCP(t, f)
	cp.after = func() error { return errNoAnswer }
	f.refuseAgain(t, "30s")
	f.sweep(t, time.Now())
	cp.after = func() error { t.Error("the CP was asked to book"); return errNoAnswer }
	if st := stateOf(t, f.m.Name); st.Rebook == nil || !slices.Equal(cp.ids(), []string{"sch_1", "sch_2"}) {
		t.Fatalf("control: rows %v episode %+v", cp.ids(), st)
	}
	f.sweep(t, time.Now().Add(rateLimitResumeLead+30*time.Second))
	wantOnlyRow(t, f, cp, "sch_2")
}

// The answer to the booking of an early lift is lost: the row is found by the next sweep even though
// the instant it would ask for by then is another one.
func TestRateLimitEarlyLiftFindsItsBooking(t *testing.T) {
	f := newEarlyFixture(t)
	f.lifted = true
	ops := map[string]string{}
	put := putRateLimitSchedule
	putRateLimitSchedule = func(m session.Meta, at time.Time, op string) (string, error) {
		id, _ := put(m, at, op)
		if ops[op] = id; f.scheduled == 1 {
			return "", errNoAnswer
		}
		return id, nil
	}
	lookUpLimitBooking = func(op string, _ time.Duration) (string, error) { return ops[op], nil }
	rateLimitTickSession(f.m, f.now)
	if st := stateOf(t, f.m.Name); st.ScheduleID != "sch_old" || st.Rebook == nil || len(f.deleted) != 0 {
		t.Fatalf("control: deleted=%v episode %+v", f.deleted, st)
	}
	rateLimitTickSession(f.m, f.now.Add(time.Minute))
	st := stateOf(t, f.m.Name)
	if f.scheduled != 1 || st.ScheduleID != "sch_new1" || st.Source != rateLimitSourceResetEarly || st.Rebook != nil || !slices.Equal(f.deleted, []string{"sch_old"}) {
		t.Errorf("bookings=%d deleted=%v episode %+v, want sch_new1 in place of sch_old", f.scheduled, f.deleted, st)
	}
}

// The stopped-TTL archive waits for a booking whose id is not known as for any other.
func TestUnknownBookingHoldsTheExpiryArchive(t *testing.T) {
	f, _ := newLostBooking(t)
	if !awaitsBookedResume(f.m, time.Now()) {
		t.Error("the session would be archived with a resume on its way")
	}
}

// Only the CP's own answers settle a lookup: an error page taken for "none" would forget a live row.
func TestFetchLimitBooking(t *testing.T) {
	prev := outcomeGet
	t.Cleanup(func() { outcomeGet = prev })
	for _, tc := range []struct {
		name, body string
		code       int
		err        error
		id         string
		failed     bool
	}{
		{"found", `{"schedule_id":"sch_1","outcome":"pending"}`, 200, nil, "sch_1", false},
		{"none", `{"error":{"code":"not_found"}}`, 404, nil, "", false},
		{"an older CP", "404 page not found", 404, nil, "", false},
		{"an older CP's Console page", "<!doctype html>", 200, nil, "", false},
		{"an older CP with only the POST", "Method Not Allowed", 405, nil, "", false},
		{"another JSON answer", `{}`, 200, nil, "", true},
		{"a gateway's page", "<html>bad gateway</html>", 502, nil, "", true},
		{"a refused token", `{"error":{"code":"unauthorized"}}`, 401, nil, "", true},
		{"no answer", "", 0, errNoAnswer, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := ""
			outcomeGet = func(path string, _ time.Duration) (int, string, error) { asked = path; return tc.code, tc.body, tc.err }
			id, err := fetchLimitBooking("lr_1", time.Second)
			if id != tc.id || (err != nil) != tc.failed {
				t.Errorf("id=%q err=%v, want %q failed=%v", id, err, tc.id, tc.failed)
			}
			if asked != "/internal/schedules/limit-resume?op=lr_1" {
				t.Errorf("asked %s", asked)
			}
		})
	}
	if op := newBookingOp(); len(op) < 16 || len(op) > 64 || strings.Trim(op, "lr_0123456789abcdef") != "" || op == newBookingOp() {
		t.Errorf("op %q, want one the CP accepts and no other request has", op)
	}
}
