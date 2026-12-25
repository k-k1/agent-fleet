package sessionx

// A schedule keeps its id when a person edits it, so a booking the Agent still names can be a
// schedule of another use by the time the session ends (#6993) or the sweep gives the booking up
// (#7030). Either deletes a row only while the Control Plane says that it is still that session's
// usage-limit resume.

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// editedRows makes the CP hold ids as schedules a person has made of the bookings. asked collects
// "session id" for every delete the end of a session sent.
func editedRows(t *testing.T, ids ...string) (asked *[]string) {
	t.Helper()
	asked = &[]string{}
	prev := dropSessionResume
	t.Cleanup(func() { dropSessionResume = prev })
	dropSessionResume = func(name, id string) (bool, error) {
		*asked = append(*asked, name+" "+id)
		if slices.Contains(ids, id) {
			return true, nil
		}
		return false, dropRateLimitSchedule(id)
	}
	return asked
}

// sessionEnds are the ways a session's bookings end with it.
var sessionEnds = map[string]func(t *testing.T, m session.Meta){
	"archived": func(t *testing.T, m session.Meta) {
		if err := ArchiveSession(m); err != nil {
			t.Fatal(err)
		}
	},
	"archived, and only the sweep finds it": func(t *testing.T, m session.Meta) {
		if _, ok := UpdateSessionMeta(m.Name, func(cur *session.Meta) bool { cur.Archived = true; return true }); !ok {
			t.Fatal("the meta was not written")
		}
		rateLimitTick(time.Now())
	},
	"bulk archived": func(t *testing.T, m session.Meta) {
		prev := inBackground
		t.Cleanup(func() { inBackground = prev })
		inBackground = func(f func()) { f() }
		cancelShelvedBookings(t.Context(), m.Name)
	},
	"retired": func(_ *testing.T, m session.Meta) { cancelBookedResume(m.Name) },
	"moved away": func(t *testing.T, m session.Meta) {
		t.Cleanup(func() { lifegate.Reopen(m.Name) }) // the gate is process memory, and the next test uses the name
		if _, ok := UpdateSessionMeta(m.Name, func(cur *session.Meta) bool { cur.Moving = "other"; return true }); !ok {
			t.Fatal("the meta was not written")
		}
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

// firedBooking and firedEdit are what the CP says of a delivery: the row was the session's resume when
// it was taken up to fire, or a schedule a person had made of it. Both carry the same id, and here the
// same text.
var firedBooking, firedEdit = true, false

func delivered(name, id string, booking *bool) bool {
	return !refuseScheduledResume(name, TurnSourceSchedule, rateLimitResumePromptFor("en"), id, booking)
}

// The sweep gave the booking up, the Control Plane did not answer, and a person edited the row before
// the session ended. Unedited, the row goes with the session as before.
func TestSessionEndLeavesAGivenUpBookingEditedSince(t *testing.T) {
	for name, end := range sessionEnds {
		for _, edited := range []bool{true, false} {
			t.Run(name+map[bool]string{true: ", edited", false: ", unedited"}[edited], func(t *testing.T) {
				f := newEarlyFixture(t)
				f.ran, f.dropErr = true, errors.New("unreachable")
				rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
				if c, ok := pendingRateLimitCleanups()["sch_old"]; !ok || !c.KeepPaused {
					t.Fatalf("control: pending %v %+v", ok, c)
				}
				f.dropErr, f.deleted = nil, nil
				var rows, want []string
				if edited {
					rows = []string{"sch_old"}
				} else {
					want = []string{"sch_old"}
				}
				asked := editedRows(t, rows...)
				end(t, f.m)
				for range 2 {
					retryRateLimitScheduleCleanups()
				}
				if left := pendingRateLimitCleanups(); len(left) != 0 || !slices.Equal(f.deleted, want) {
					t.Errorf("deleted %v, still pending %v; want deleted %v", f.deleted, left, want)
				}
				if !slices.Equal(*asked, []string{f.m.Name + " sch_old"}) {
					t.Errorf("the CP was asked for %v, want the one row of this session once", *asked)
				}
			})
		}
	}
}

// After an early lift the CP kept the paused old row, and only the write that takes it off the episode
// failed. The person makes another schedule of it, and the archive finds its id in the episode.
func TestArchiveLeavesARowOfAStaleEpisodeEditedSince(t *testing.T) {
	for _, tc := range []struct {
		name          string
		edited        bool
		ledgerFails   bool
		archiveDelete []string
	}{
		{"edited", true, false, []string{"sch_new9"}},
		{"edited, and the ledger cannot be written", true, true, []string{"sch_new9"}},
		{"still the paused resume", false, false, []string{"sch_new9", "sch_old"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEarlyFixture(t)
			st := stateOf(t, f.m.Name)
			st.MovedFrom, st.ScheduleID, st.Source = "sch_old", "sch_new9", rateLimitSourceResetEarly
			if err := RateLimitStates.Write(f.m.Name, st); err != nil {
				t.Fatal(err)
			}
			f.pausedAtDelete = true
			rateLimitTickSession(f.m, f.now)
			if got := stateOf(t, f.m.Name); got.MovedFrom != "" || !isLeftPaused("sch_old") || len(f.deleted) != 0 {
				t.Fatalf("control: episode %+v, deleted %v; want the row left to the person", got, f.deleted)
			}
			if err := RateLimitStates.Write(f.m.Name, st); err != nil { // as if that write had failed
				t.Fatal(err)
			}
			var rows []string
			if tc.edited {
				rows = []string{"sch_old"}
			}
			editedRows(t, rows...)
			if tc.ledgerFails {
				brokenLedger(t)
			}
			if err := ArchiveSession(f.m); err != nil {
				t.Fatal(err)
			}
			slices.Sort(f.deleted)
			if !slices.Equal(f.deleted, tc.archiveDelete) {
				t.Errorf("deleted %v, want %v", f.deleted, tc.archiveDelete)
			}
			if _, has := RateLimitStates.Read(f.m.Name); has {
				t.Error("the episode is still there")
			}
			if !delivered(f.m.Name, "sch_old", &firedEdit) {
				t.Error("the person's schedule is refused")
			}
			for _, id := range []string{"sch_old", "sch_new9"} {
				if delivered(f.m.Name, id, &firedBooking) || delivered(f.m.Name, id, nil) {
					t.Errorf("a fire of the cancelled booking %s is let through", id)
				}
			}
		})
	}
}

// Retire does not report an edited row as a resume it cancelled, nor as one it could not end: whether
// or not the Agent knew the booking's id, and also when one write of the ledger fails.
func TestRetireReportsAnEditedRowAsNeither(t *testing.T) {
	for _, op := range []bool{false, true} { // only the op is known: the edit lands between the lookup and the delete
		for _, fault := range []string{"", "the record", "the save after the answer"} {
			for _, edited := range []bool{true, false} {
				t.Run(fmt.Sprintf("op=%v, fails=%q, edited=%v", op, fault, edited), func(t *testing.T) {
					f := newEarlyFixture(t)
					if op {
						st := stateOf(t, f.m.Name)
						st.ScheduleID, st.BookingOp = "", newBookingOp()
						if err := RateLimitStates.Write(f.m.Name, st); err != nil {
							t.Fatal(err)
						}
						lookUpLimitBooking = func(string, time.Duration) (string, error) { return "sch_old", nil }
					}
					var rows, deleted []string
					if edited {
						rows = []string{"sch_old"}
					} else {
						deleted = []string{"sch_old"}
					}
					editedRows(t, rows...)
					switch fault {
					case "the record":
						brokenLedger(t)
					case "the save after the answer":
						answer := dropSessionResume
						dropSessionResume = func(name, id string) (bool, error) {
							readOnlyLedger(t)
							return answer(name, id)
						}
					}
					cancelled, left := cancelBookedResume(f.m.Name)
					_, has := RateLimitStates.Read(f.m.Name)
					// Unedited, a failed write is reported as an end that is not certain, as before.
					wantCancelled, wantLeft := !edited && fault == "", !edited && fault != ""
					if cancelled != wantCancelled || (len(left) != 0) != wantLeft || has != wantLeft || !slices.Equal(f.deleted, deleted) {
						t.Errorf("cancelled %v, left %v, episode kept %v, deleted %v; want cancelled %v, left %v",
							cancelled, left, has, f.deleted, wantCancelled, wantLeft)
					}
				})
			}
		}
	}
}

// readOnlyLedger makes every write of the cancellation ledger fail until the test ends, while what is
// on it can still be read.
func readOnlyLedger(t *testing.T) {
	t.Helper()
	dir := filepath.Dir(rateLimitCleanups.Path(rateLimitCleanupKey))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := rateLimitCleanups.Write("probe", nil); err == nil {
		t.Skip("the directory's mode does not stop this user from writing")
	}
}

// A whole route switch, or one that is rolled back, whose cancellation met a row edited meanwhile. The
// person's schedule names the session and still says the resume text: it is delivered. A fire of the
// booking from before the edit, which was waiting on the gate, is not.
func TestRouteSwitchTellsAnEditedScheduleFromTheBookingItWas(t *testing.T) {
	for _, tc := range []struct {
		name    string
		launch  []error
		episode string
	}{
		{"switched", nil, ""},
		{"rolled back", []error{errors.New("tmux: no server")}, "sch_new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSwitchEnv(t, subscriptionRoute)
			e.launchErr = tc.launch
			editedRows(t, "sch_old")
			if _, err := e.run(); (err != nil) != (tc.launch != nil) {
				t.Fatal(err)
			}
			retryRateLimitScheduleCleanups()
			if st, _ := RateLimitStates.Read(e.name); st.ScheduleID != tc.episode || slices.Contains(e.events, "drop:sch_old") {
				t.Fatalf("control: episode %+v, events %v", st, e.events)
			}
			if !delivered(e.name, "sch_old", &firedEdit) {
				t.Error("the person's schedule is refused")
			}
			if delivered(e.name, "sch_old", &firedBooking) {
				t.Error("the fire of the cancelled booking is let through")
			}
		})
	}
}

// The person pointed the schedule at a session that runs on. The CP's answer that the row is not the
// retired session's resume is lost by the ledger, so the cancellation is still on it as pending.
func TestEditedScheduleIsDeliveredWhileItsOldCancellationIsPending(t *testing.T) {
	h, other := useOriginFake(t, "edited_dst")
	if err := recordRateLimitCancel("retired", "sch_old"); err != nil {
		t.Fatal(err)
	}
	send := func(booking string) int {
		t.Helper()
		return postInput(t, other.Name, `{"prompt":`+strconv.Quote(rateLimitResumeBodyFor("en"))+
			`,"source":"schedule","schedule_id":"sch_old"`+booking+`}`).Code
	}
	for name, booking := range map[string]string{"a booking": `,"limit_resume":true`, "a CP that does not say": ""} {
		if code := send(booking); code != http.StatusConflict {
			t.Errorf("%s: %d, want 409", name, code)
		}
	}
	if code := send(`,"limit_resume":false`); code != http.StatusOK {
		t.Fatalf("the person's schedule: %d, want 200", code)
	}
	if got := h.next(t).Prompt; got != rateLimitResumeBodyFor("en") {
		t.Errorf("injected %q", got)
	}
}

// A move or a route switch that fails after its cancellation met an edited row books the resume again:
// the id the episode names is no resume any more.
func TestRollbackRebooksWhenTheBookingWasEditedAway(t *testing.T) {
	f := newEarlyFixture(t)
	editedRows(t, "sch_old")
	if err := (&routeSwitchRun{name: f.m.Name}).cancelBooking(); err != nil {
		t.Fatal(err)
	}
	mu := rateLimitEpisodeLock(f.m.Name)
	mu.Lock()
	repairRateLimitBookingAfterMove(f.m.Name, f.now)
	mu.Unlock()
	if st := stateOf(t, f.m.Name); st.ScheduleID != "sch_new1" || f.scheduled != 1 || len(f.deleted) != 0 {
		t.Errorf("episode %+v, booked %d, deleted %v; want a new booking beside the person's row", st, f.scheduled, f.deleted)
	}
}

// A CP from before the route cannot say what the row has become, and the row goes as it always did.
func TestSessionEndAgainstAnOlderCP(t *testing.T) {
	f := newEarlyFixture(t)
	prev := dropSessionResume
	t.Cleanup(func() { dropSessionResume = prev })
	dropSessionResume = func(string, string) (bool, error) { return false, errNoConditionalDelete }
	if err := ArchiveSession(f.m); err != nil {
		t.Fatal(err)
	}
	if left := pendingRateLimitCleanups(); len(left) != 0 || !slices.Equal(f.deleted, []string{"sch_old"}) {
		t.Errorf("deleted %v, still pending %v", f.deleted, left)
	}
}

// Every way the sweep gives a booking up while the session goes on. The row a person made into another
// schedule stays and is delivered, and the cancellation is settled; unedited, it goes as before.
func TestSweepLeavesABookingEditedIntoAnotherSchedule(t *testing.T) {
	replaced := func(source string) func(t *testing.T, f *earlyFixture) {
		return func(t *testing.T, f *earlyFixture) {
			st := stateOf(t, f.m.Name)
			st.MovedFrom, st.ScheduleID, st.Source = "sch_old", "sch_new9", source
			if err := RateLimitStates.Write(f.m.Name, st); err != nil {
				t.Fatal(err)
			}
			rateLimitTickSession(f.m, f.now)
		}
	}
	for _, tc := range []struct {
		name    string
		giveUp  func(t *testing.T, f *earlyFixture)
		episode string // the booking the episode names afterwards, "" when it is over
		// keptUnrecorded: while the ledger cannot take the cancellation, the episode keeps the old id.
		keptUnrecorded bool
	}{
		{"the session moved on", func(t *testing.T, f *earlyFixture) {
			f.ran = true
			rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, true)
		}, "", true},
		{"the limit lifted early", func(t *testing.T, f *earlyFixture) {
			f.lifted = true
			rateLimitFollowUp(f.m, stateOf(t, f.m.Name), f.now, false)
		}, "sch_new1", true},
		{"an early lift left the old row", replaced(rateLimitSourceResetEarly), "sch_new9", true},
		{"a newer refusal left the old row", replaced("banner"), "sch_new9", false},
	} {
		for _, fault := range []string{"", "the CP is unreachable at first", "the record", "the save after the answer"} {
			for _, edited := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, fails=%q, edited=%v", tc.name, fault, edited), func(t *testing.T) {
					f := newEarlyFixture(t)
					f.editedAtDelete = edited
					ask := dropUnpausedRateLimitSchedule
					var asked []string
					dropUnpausedRateLimitSchedule = func(name, id string) (cancelEnd, error) {
						asked = append(asked, name+" "+id)
						switch {
						case fault == "the CP is unreachable at first" && len(asked) == 1:
							return cancelTried, errors.New("unreachable")
						case fault == "the save after the answer":
							readOnlyLedger(t)
						}
						return ask(name, id)
					}
					repair := func() {}
					if fault == "the record" {
						repair = brokenLedger(t)
					}
					tc.giveUp(t, f)
					retryRateLimitScheduleCleanups()
					if st := stateOf(t, f.m.Name); fault == "the record" && tc.keptUnrecorded {
						// The episode keeps the id until the ledger can take it, and a booking on its way that
						// was replaced is refused by that, also by an Agent that has restarted since.
						unrecordedCancels.Clear()
						if st.ScheduleID != "sch_old" && (st.MovedFrom != "sch_old" || delivered(f.m.Name, "sch_old", &firedBooking)) {
							t.Errorf("episode %+v, want it to keep sch_old and a fire of that booking refused", st)
						}
						if !delivered(f.m.Name, "sch_old", &firedEdit) {
							t.Error("the person's schedule is refused meanwhile")
						}
						repair()
						f.lifted = false
						rateLimitTickSession(f.m, f.now.Add(time.Minute))
						retryRateLimitScheduleCleanups()
					}

					var want []string
					if !edited {
						want = []string{"sch_old"}
					}
					if f.deleted = slices.Compact(f.deleted); !slices.Equal(f.deleted, want) { // a failed save asks again
						t.Errorf("deleted %v, want %v", f.deleted, want)
					}
					if asked = slices.Compact(asked); !slices.Equal(asked, []string{f.m.Name + " sch_old"}) {
						t.Errorf("the CP was asked for %v, want the old row as this session's", asked)
					}
					if left := pendingRateLimitCleanups(); fault != "the save after the answer" && len(left) != 0 {
						t.Errorf("still pending: %v", left)
					}
					if st, has := RateLimitStates.Read(f.m.Name); st.ScheduleID != tc.episode || has != (tc.episode != "") || st.MovedFrom != "" {
						t.Errorf("episode %+v (%v), want it to name %q", st, has, tc.episode)
					}
					if edited && !delivered(f.m.Name, "sch_old", &firedEdit) {
						t.Error("the person's schedule is refused")
					}
				})
			}
		}
	}
}

// A booking that a newer refusal replaced can be on its way when the person edits its row: that fire is
// refused although the row stays, also when the ledger cannot be written.
func TestReplacedBookingFiredBeforeItsEditIsRefused(t *testing.T) {
	for _, ledgerFails := range []bool{false, true} {
		f := newEarlyFixture(t)
		f.editedAtDelete = true
		if ledgerFails {
			brokenLedger(t)
		}
		if err := cancelReplacedRateLimitSchedule(f.m.Name, "sch_old"); err != nil {
			t.Fatal(err)
		}
		if delivered(f.m.Name, "sch_old", &firedBooking) || !delivered(f.m.Name, "sch_old", &firedEdit) || len(f.deleted) != 0 {
			t.Errorf("ledger fails %v: fire of the booking let through %v, of the edit %v, deleted %v", ledgerFails,
				delivered(f.m.Name, "sch_old", &firedBooking), delivered(f.m.Name, "sch_old", &firedEdit), f.deleted)
		}
	}
}
