package sessionx

// A schedule keeps its id when a person edits it, so a booking the Agent still names can be a
// schedule of another use by the time the session ends (#6993). The end of the session deletes a row
// only while the Control Plane says that it is still that session's usage-limit resume.

import (
	"errors"
	"slices"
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

func delivered(name, id string) bool {
	return !refuseCancelledResume(name, TurnSourceSchedule, rateLimitResumePromptFor("en"), id)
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
				// The person's schedule may still say the resume text, and may name this session.
				if edited && rateLimitDeliveryRefused("sch_old") {
					t.Error("the edited schedule's delivery is refused")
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
			if got := delivered(f.m.Name, "sch_old"); got != tc.edited {
				t.Errorf("a delivery of sch_old is let through: %v, want %v", got, tc.edited)
			}
			if delivered(f.m.Name, "sch_new9") {
				t.Error("control: the deleted booking's delivery is let through")
			}
		})
	}
}

// Retire does not report an edited row as a resume it cancelled, nor as one it could not end.
func TestRetireReportsAnEditedRowAsNeither(t *testing.T) {
	f := newEarlyFixture(t)
	editedRows(t, "sch_old")
	cancelled, left := cancelBookedResume(f.m.Name)
	if _, has := RateLimitStates.Read(f.m.Name); cancelled || len(left) != 0 || has || len(f.deleted) != 0 {
		t.Errorf("cancelled %v, left %v, episode kept %v, deleted %v", cancelled, left, has, f.deleted)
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
