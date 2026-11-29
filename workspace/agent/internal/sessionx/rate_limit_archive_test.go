package sessionx

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// archiveRLEnv is a stopped claude session holding a usage-limit booking (and the booking an
// early move replaced and has still to cancel).
func archiveRLEnv(t *testing.T, name string) (*rateLimitFixture, session.Meta, time.Time) {
	t.Helper()
	f := newRateLimitFixture(t)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), ".claude"))
	setRateLimitPref(t, true)
	now := time.Now()
	m := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude}
	session.WriteMeta(m)
	if err := RateLimitStates.Write(name, rateLimitState{At: now.Format(time.RFC3339),
		ResumeAt: now.Add(time.Hour).Format(time.RFC3339), ScheduleID: "sch_live", MovedFrom: "sch_old"}); err != nil {
		t.Fatal(err)
	}
	return f, m, now
}

func assertDeleted(t *testing.T, f *rateLimitFixture, want ...string) {
	t.Helper()
	got := slices.Clone(f.deleted)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("deletes = %v, want %v", f.deleted, want)
	}
}

// Archiving cancels the booking and closes the episode; restoring books nothing back, and a fire
// of the cancelled booking that was already in flight is refused.
func TestArchiveCancelsTheUsageLimitBooking(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc1")
	if w := callHandler(HandleArchiveSession, http.MethodPost, m.Name, ""); w.Code != http.StatusOK {
		t.Fatalf("archive = %d %s", w.Code, w.Body)
	}
	assertDeleted(t, f, "sch_live", "sch_old")
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the archived session still has a usage-limit episode")
	}
	if p := pendingRateLimitCleanups(); len(p) != 0 {
		t.Errorf("cancellations pending: %v", p)
	}

	if w := callHandler(HandleRestoreSession, http.MethodPost, m.Name, ""); w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body)
	}
	rateLimitTickSession(m, now.Add(time.Minute))
	if f.scheduled != 0 {
		t.Errorf("booked %d resume(s) for a restored session", f.scheduled)
	}
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("restoring brought an episode back")
	}
	if !refuseCancelledResume(m.Name, TurnSourceSchedule, rateLimitResumePrompt(), "sch_live") {
		t.Error("a fire of the cancelled booking would be delivered to the restored session")
	}
}

// A cancel the Control Plane does not confirm is kept on disk and finished by the sweep once the
// Control Plane answers, without booking anything for the archived session meanwhile.
func TestArchiveKeepsAFailedCancelForTheSweep(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc2")
	f.dropErr = errors.New("dial tcp: connection refused")
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	if p := pendingRateLimitCleanups(); len(p) != 2 || p["sch_live"].Session != m.Name {
		t.Fatalf("pending cancellations = %v, want sch_live and sch_old kept", p)
	}
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the episode stayed open on an archived session")
	}

	rateLimitTick(now.Add(time.Minute))
	if p := pendingRateLimitCleanups(); p["sch_live"].Tries != 2 {
		t.Fatalf("after a failed retry: %v", p)
	}
	f.dropErr = nil
	rateLimitTick(now.Add(2 * time.Minute))
	if p := pendingRateLimitCleanups(); len(p) != 0 {
		t.Fatalf("pending cancellations after the Control Plane came back = %v", p)
	}
	if f.scheduled != 0 {
		t.Errorf("booked %d resume(s) for an archived session", f.scheduled)
	}
}

// A session that is archived while its episode still holds a booking (the stopped-TTL sweep, an
// archive from before archiving cancelled, an Agent that stopped mid-archive) books nothing, and
// has the booking cancelled by the sweep once the grace has passed.
func TestSweepCancelsTheBookingOfAnArchivedSession(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc3")
	m.Archived, m.ArchivedAt = true, now.UTC().Format(time.RFC3339)
	session.WriteMeta(m)
	rateLimitTick(now.Add(time.Minute))
	if len(f.deleted) != 0 || f.scheduled != 0 {
		t.Fatalf("inside the grace: deleted %v, booked %d; want neither", f.deleted, f.scheduled)
	}
	if _, has := RateLimitStates.Read(m.Name); !has {
		t.Fatal("the episode went inside the grace")
	}
	rateLimitTick(now.Add(archivedResumeGrace + time.Minute))
	assertDeleted(t, f, "sch_live", "sch_old")
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the sweep left the archived session's episode")
	}
	rateLimitTick(now.Add(archivedResumeGrace + 2*time.Minute))
	if f.scheduled != 0 || len(f.deleted) != 2 {
		t.Errorf("a later sweep booked %d / deleted %v", f.scheduled, f.deleted)
	}
}

// A row archived before ArchivedAt existed has no date: the sweep cancels at once.
func TestSweepCancelsTheBookingOfAnUndatedArchivedSession(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc7")
	m.Archived = true
	session.WriteMeta(m)
	rateLimitTick(now.Add(time.Minute))
	assertDeleted(t, f, "sch_live", "sch_old")
}

// A cancellation that cannot be recorded keeps the episode of the archived session, so the sweep
// tries again rather than forgetting a live booking.
func TestArchivedEpisodeStaysWhenTheCancelCannotBeRecorded(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc4")
	path := rateLimitCleanups.Path(rateLimitCleanupKey)
	if err := os.MkdirAll(path, 0o700); err != nil { // a directory where the file goes: the write fails
		t.Fatal(err)
	}
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	if st, has := RateLimitStates.Read(m.Name); !has || st.ScheduleID != "sch_live" {
		t.Fatalf("episode = %+v (%v), want it kept for the sweep", st, has)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	rateLimitTick(now.Add(archivedResumeGrace + time.Minute))
	assertDeleted(t, f, "sch_live", "sch_old")
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the episode survived the sweep")
	}
}

// A shelf write that fails leaves the session active, and its booking with it.
func TestFailedShelfWriteKeepsTheBooking(t *testing.T) {
	f, m, _ := archiveRLEnv(t, "rlarc5")
	if err := os.WriteFile(session.MetaPath(m.Name), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ArchiveSession(m); err == nil {
		t.Fatal("archive of an unreadable meta succeeded")
	}
	if st, has := RateLimitStates.Read(m.Name); !has || st.ScheduleID != "sch_live" {
		t.Fatalf("episode = %+v (%v), want the booking kept", st, has)
	}
	if len(f.deleted) != 0 || rateLimitCancelRecorded("sch_live") {
		t.Errorf("deletes = %v, recorded = %v; want the booking untouched", f.deleted, rateLimitCancelRecorded("sch_live"))
	}
}

func stubRecreateLaunch(t *testing.T, err error) {
	t.Helper()
	orig := launchTmuxFn
	launchTmuxFn = func(session.Meta, bool) error { return err }
	t.Cleanup(func() { launchTmuxFn = orig })
	t.Cleanup(WaitListBackground)
}

// A recreate that launches its successor cancels the old slot's booking.
func TestRecreateCancelsTheOldSlotsBooking(t *testing.T) {
	f, m, _ := archiveRLEnv(t, "rlarc6")
	stubRecreateLaunch(t, nil)
	if w := callHandler(HandleRecreateSession, http.MethodPost, m.Name, ""); w.Code != http.StatusOK {
		t.Fatalf("recreate = %d %s", w.Code, w.Body)
	}
	assertDeleted(t, f, "sch_live", "sch_old")
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the old slot still has a usage-limit episode")
	}
}

// A recreate whose successor fails to launch puts the old slot back with its booking.
func TestFailedRecreateKeepsTheOldSlotsBooking(t *testing.T) {
	f, m, _ := archiveRLEnv(t, "rlarc8")
	stubRecreateLaunch(t, http.ErrAbortHandler)
	if w := callHandler(HandleRecreateSession, http.MethodPost, m.Name, ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("recreate = %d %s, want the launch failure (500)", w.Code, w.Body)
	}
	if cur, _ := session.ReadMeta(m.Name); cur.Archived {
		t.Fatal("the old slot stayed on the shelf")
	}
	if st, has := RateLimitStates.Read(m.Name); !has || st.ScheduleID != "sch_live" || len(f.deleted) != 0 {
		t.Fatalf("episode = %+v (%v), deletes = %v; want the booking kept", st, has, f.deleted)
	}
}
