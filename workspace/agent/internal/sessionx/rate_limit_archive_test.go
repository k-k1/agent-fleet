package sessionx

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// archiveRLEnv is a stopped claude session holding a usage-limit booking (and the booking an
// early move replaced and has still to cancel).
func archiveRLEnv(t *testing.T, name string) (*rateLimitFixture, session.Meta, time.Time) {
	t.Helper()
	return archiveRLEnvOf(t, session.Meta{Name: name, Kind: session.KindClaude})
}

// archiveRLEnvOf is archiveRLEnv for a session of another kind or driver.
func archiveRLEnvOf(t *testing.T, m session.Meta) (*rateLimitFixture, session.Meta, time.Time) {
	t.Helper()
	f := newRateLimitFixture(t)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), ".claude"))
	setRateLimitPref(t, true)
	unrecordedCancels.Clear()
	t.Cleanup(unrecordedCancels.Clear)
	now := time.Now()
	name := m.Name
	m.Dir = t.TempDir()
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

// A session that is archived while its episode still holds a booking (an archive from before
// archiving cancelled, an Agent that stopped mid-archive) has it cancelled by the next sweep.
func TestSweepCancelsTheBookingOfAnArchivedSession(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc3")
	m.Archived, m.ArchivedAt = true, now.UTC().Format(time.RFC3339)
	session.WriteMeta(m)
	rateLimitTick(now.Add(time.Minute))
	assertDeleted(t, f, "sch_live", "sch_old")
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the sweep left the archived session's episode")
	}
	rateLimitTick(now.Add(2 * time.Minute))
	if f.scheduled != 0 || len(f.deleted) != 2 {
		t.Errorf("a later sweep booked %d / deleted %v", f.scheduled, f.deleted)
	}
}

// The sweep books nothing for an archived session whose episode has no booking yet, though the
// same episode on an active session is booked.
func TestSweepBooksNothingForAnArchivedSession(t *testing.T) {
	f := newRateLimitFixture(t)
	setRateLimitPref(t, true)
	now := time.Now()
	f.codexResetOK, f.codexReset = true, now.Add(time.Hour)
	unbooked := rateLimitState{At: now.Format(time.RFC3339)}
	active := session.Meta{Name: "rlarc9a", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged}
	shelved := session.Meta{Name: "rlarc9b", Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged,
		Archived: true, ArchivedAt: now.UTC().Format(time.RFC3339)}
	for _, m := range []session.Meta{active, shelved} {
		session.WriteMeta(m)
		if err := RateLimitStates.Write(m.Name, unbooked); err != nil {
			t.Fatal(err)
		}
	}
	rateLimitTickSession(active, now)
	if f.scheduled != 1 {
		t.Fatalf("the active session was booked %d time(s), want 1: the fixture does not book", f.scheduled)
	}
	// A recreate's provisional shelf: the episode is kept, and still nothing is booked.
	tok := markShelvedProvisionally(shelved.Name)
	rateLimitTickSession(shelved, now)
	unmarkShelvedProvisionally(shelved.Name, tok)
	if f.scheduled != 1 {
		t.Errorf("booked %d resume(s), want none for the provisional shelf", f.scheduled-1)
	}
	if _, has := RateLimitStates.Read(shelved.Name); !has {
		t.Error("the sweep dropped the episode of a provisional shelf")
	}
	rateLimitTickSession(shelved, now)
	if f.scheduled != 1 {
		t.Errorf("booked %d resume(s), want none for the archived session", f.scheduled-1)
	}
	if _, has := RateLimitStates.Read(shelved.Name); has {
		t.Error("the archived session's window episode survived the sweep")
	}
}

// A recreate's provisional shelf is left alone by the sweep until the recreate is done with it.
func TestSweepLeavesAProvisionalShelfAlone(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc10")
	m.Archived, m.ArchivedAt = true, now.UTC().Format(time.RFC3339)
	session.WriteMeta(m)
	tok := markShelvedProvisionally(m.Name)
	t.Cleanup(func() { unmarkShelvedProvisionally(m.Name, tok) })
	rateLimitTick(now.Add(time.Hour))
	if len(f.deleted) != 0 || f.scheduled != 0 {
		t.Fatalf("on a provisional shelf: deleted %v, booked %d; want neither", f.deleted, f.scheduled)
	}
	if st, has := RateLimitStates.Read(m.Name); !has || st.ScheduleID != "sch_live" {
		t.Fatalf("episode = %+v (%v), want the booking kept", st, has)
	}
	unmarkShelvedProvisionally(m.Name, tok)
	rateLimitTick(now.Add(time.Hour + time.Minute))
	assertDeleted(t, f, "sch_live", "sch_old")
}

// failCleanupWrites makes the cleanup record unwritable (a directory where its file goes) until
// the returned func is called.
func failCleanupWrites(t *testing.T) func() {
	t.Helper()
	path := rateLimitCleanups.Path(rateLimitCleanupKey)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

func markShelvedProvisionally(name string) shelfToken {
	tok := shelfToken(shelfTokens.Add(1))
	provisionalShelf.Store(name, tok)
	return tok
}

// A cancellation that cannot be recorded is sent at once instead, and refused in memory: a restore
// after it finds no booking, and a fire the Control Plane had already taken up is not delivered.
func TestArchiveDeletesDirectlyWhenTheCancelCannotBeRecorded(t *testing.T) {
	f, m, now := archiveRLEnvOf(t, session.Meta{Name: "rlarc4", Kind: session.KindCodex, Driver: session.DriverManaged})
	restore := failCleanupWrites(t)
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	restore()
	assertDeleted(t, f, "sch_live", "sch_old")
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the episode survived a direct cancel")
	}
	if w := callHandler(HandleRestoreSession, http.MethodPost, m.Name, ""); w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body)
	}
	rateLimitTick(now.Add(time.Minute))
	if f.scheduled != 0 {
		t.Errorf("booked %d resume(s) for the restored session", f.scheduled)
	}
	for id, want := range map[string]bool{"sch_live": true, "sch_old": true, "sch_other": false} {
		if got := refuseCancelledResume(m.Name, TurnSourceSchedule, rateLimitResumePrompt(), id); got != want {
			t.Errorf("a fire of %s refused = %v, want %v", id, got, want)
		}
	}
}

// When the cancellation can be neither recorded nor sent, the archived session keeps its episode
// and the sweep tries again.
func TestArchivedEpisodeStaysWhenTheCancelCanBeNeitherRecordedNorSent(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc11")
	restore := failCleanupWrites(t)
	f.dropErr = errors.New("dial tcp: connection refused")
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	if st, has := RateLimitStates.Read(m.Name); !has || st.ScheduleID != "sch_live" {
		t.Fatalf("episode = %+v (%v), want it kept for the sweep", st, has)
	}
	restore()
	f.dropErr = nil
	f.deleted = nil
	rateLimitTick(now.Add(time.Minute))
	assertDeleted(t, f, "sch_live", "sch_old")
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the episode survived the sweep")
	}
}

// A spend episode books nothing and is what shows a stopped row at its spend limit: archiving
// keeps it, taking off any booking it holds.
func TestArchiveKeepsTheSpendEpisode(t *testing.T) {
	f, m, _ := archiveRLEnv(t, "rlarc12")
	if err := RateLimitStates.Write(m.Name, rateLimitState{At: time.Now().Format(time.RFC3339), Spend: true,
		ScheduleID: "sch_spend"}); err != nil {
		t.Fatal(err)
	}
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	assertDeleted(t, f, "sch_spend")
	st, has := RateLimitStates.Read(m.Name)
	if !has || !st.Spend || st.ScheduleID != "" {
		t.Fatalf("episode = %+v (%v), want the spend episode kept without its booking", st, has)
	}
}

// The Control Plane answers a booking request with a live booking of the same session near the
// instant asked for. A delete still pending comes back that way after a restore: it is not taken
// as the new booking, and the resume is booked under a new id once the delete has gone through.
func TestBookingRefusesAnIDBeingCancelled(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc13")
	f.dropErr = errors.New("dial tcp: connection refused")
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	if w := callHandler(HandleRestoreSession, http.MethodPost, m.Name, ""); w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body)
	}
	answer := "sch_live"
	putRateLimitSchedule = func(session.Meta, time.Time, string) (string, error) { f.scheduled++; return answer, nil }
	if err := RateLimitStates.Write(m.Name, rateLimitState{At: now.Format(time.RFC3339)}); err != nil { // the next limit
		t.Fatal(err)
	}
	f.resetAt, f.resetOK = now.Add(time.Hour), true
	cur, _ := session.ReadMeta(m.Name)
	st := scheduleRateLimitResume(cur, stateOf(t, m.Name), now)
	if st.ScheduleID != "" || st.ScheduleTries != 0 || f.scheduled != 1 {
		t.Fatalf("after the CP answered with the id being cancelled: %+v (asked %d); want no id and no try spent", st, f.scheduled)
	}
	f.dropErr, answer = nil, "sch_new"
	retryRateLimitScheduleCleanups()
	st = scheduleRateLimitResume(cur, st, now)
	if st.ScheduleID != "sch_new" {
		t.Fatalf("after the delete went through: %+v, want the new booking", st)
	}
	if refuseCancelledResume(m.Name, TurnSourceSchedule, rateLimitResumePrompt(), "sch_new") {
		t.Error("the new booking would be refused")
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

// The Control Plane's delete is the archive's last step: a restore that lands while it waits must
// find the archive's own bookkeeping already written, not have it written over its own.
func TestArchiveCancelsAfterItsBookkeeping(t *testing.T) {
	f, m, _ := archiveRLEnv(t, "rlarc14")
	var archivedBefore []int
	dropRateLimitSchedule = func(id string) error {
		f.deleted = append(f.deleted, id)
		archivedBefore = lineageEventIndices(t, "archived", m.Name)
		return nil
	}
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	assertDeleted(t, f, "sch_live", "sch_old")
	if len(archivedBefore) != 1 {
		t.Fatalf("archived events written before the delete = %v, want the archive's one", archivedBefore)
	}
}

// A recreate whose launch fails puts the old slot back with its booking, though the sweep ran
// while the launch was under way.
func TestFailedRecreateKeepsTheBookingAcrossASweep(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc15")
	orig := launchTmuxFn
	launchTmuxFn = func(session.Meta, bool) error {
		if !shelvedProvisionally(m.Name) {
			t.Error("the old slot is not on a provisional shelf during the launch")
		}
		rateLimitTick(now.Add(time.Minute))
		return http.ErrAbortHandler
	}
	t.Cleanup(func() { launchTmuxFn = orig })
	t.Cleanup(WaitListBackground)
	if w := callHandler(HandleRecreateSession, http.MethodPost, m.Name, ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("recreate = %d %s, want the launch failure (500)", w.Code, w.Body)
	}
	rateLimitTick(now.Add(2 * time.Minute))
	if cur, _ := session.ReadMeta(m.Name); cur.Archived || shelvedProvisionally(m.Name) {
		t.Fatalf("archived = %v, provisional = %v; want the old slot active", cur.Archived, shelvedProvisionally(m.Name))
	}
	// sch_old is the booking an early move replaced: the active slot's sweep cancels it as usual.
	if st, has := RateLimitStates.Read(m.Name); !has || st.ScheduleID != "sch_live" || slices.Contains(f.deleted, "sch_live") {
		t.Fatalf("episode = %+v (%v), deletes = %v; want the booking kept", st, has, f.deleted)
	}
}

// The rollback of a provisional shelf is one step under the episode lock: a sweep holding the lock
// sees the slot either still provisional or active, never archived without the mark.
func TestProvisionalShelfRollbackIsOneStepForTheSweep(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlarc16")
	_, tok, wrote, err := shelveProvisionally(m.Name, shelveForTest)
	if !wrote || err != nil {
		t.Fatalf("shelve = %v %v", wrote, err)
	}
	t.Cleanup(func() { unmarkShelvedProvisionally(m.Name, tok) })
	mu := rateLimitEpisodeLock(m.Name)
	mu.Lock()
	done := make(chan error, 1)
	go func() { done <- unshelveProvisionally(m.Name, tok) }()
	time.Sleep(50 * time.Millisecond)
	cur, _ := session.ReadMeta(m.Name)
	if !cur.Archived || !shelvedProvisionally(m.Name) {
		mu.Unlock()
		t.Fatalf("the rollback went ahead under the sweep's lock: archived = %v, provisional = %v", cur.Archived, shelvedProvisionally(m.Name))
	}
	mu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if cur, _ := session.ReadMeta(m.Name); cur.Archived || shelvedProvisionally(m.Name) {
		t.Fatalf("after the rollback: archived = %v, provisional = %v", cur.Archived, shelvedProvisionally(m.Name))
	}
}

// An archive that lands while a recreate launches leaves the booking to the recreate: a failed
// launch puts the slot back with its booking, a successful one cancels it.
func TestArchiveDuringARecreateLeavesTheBookingToIt(t *testing.T) {
	for _, tc := range []struct {
		name      string
		launchErr error
		active    bool
	}{{"failed launch", http.ErrAbortHandler, true}, {"launched", nil, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f, m, _ := archiveRLEnv(t, "rlarc17")
			orig := launchTmuxFn
			launchTmuxFn = func(session.Meta, bool) error {
				cur, _ := session.ReadMeta(m.Name)
				if err := ArchiveSession(cur); err != nil {
					t.Errorf("archive during the launch: %v", err)
				}
				if len(f.deleted) != 0 {
					t.Errorf("the archive cancelled %v during the recreate", f.deleted)
				}
				return tc.launchErr
			}
			t.Cleanup(func() { launchTmuxFn = orig })
			t.Cleanup(WaitListBackground)
			callHandler(HandleRecreateSession, http.MethodPost, m.Name, "")
			cur, _ := session.ReadMeta(m.Name)
			st, has := RateLimitStates.Read(m.Name)
			if tc.active {
				if cur.Archived || !has || st.ScheduleID != "sch_live" || len(f.deleted) != 0 {
					t.Fatalf("archived = %v, episode = %+v (%v), deletes = %v; want an active slot with its booking", cur.Archived, st, has, f.deleted)
				}
				return
			}
			if !cur.Archived || has {
				t.Fatalf("archived = %v, episode = %+v (%v); want the shelved slot without an episode", cur.Archived, st, has)
			}
			assertDeleted(t, f, "sch_live", "sch_old")
		})
	}
}

func shelveForTest(cur *session.Meta) bool { markArchived(cur); return true }

// Two recreates of one slot can overlap: the first one's slot is restored while it launches, and a
// second recreate shelves it again. Whatever the first one does afterwards (confirm, exit) leaves
// the second one's mark and the booking alone, so a failed second launch puts the slot back with
// its booking.
func TestOverlappingRecreatesKeepEachOthersMark(t *testing.T) {
	for _, confirmFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "first confirms before the second shelves", false: "first confirms after"}[confirmFirst], func(t *testing.T) {
			f, m, now := archiveRLEnv(t, "rlarc18")
			_, tokA, wrote, err := shelveProvisionally(m.Name, shelveForTest)
			if !wrote || err != nil {
				t.Fatalf("shelve A = %v %v", wrote, err)
			}
			if _, ok := RestoreSession(m.Name); !ok { // restored while A launches
				t.Fatal("restore failed")
			}
			if confirmFirst {
				confirmProvisionalShelf(m.Name, tokA) // the slot is active: nothing to cancel
			}
			_, tokB, wrote, err := shelveProvisionally(m.Name, shelveForTest)
			if !wrote || err != nil {
				t.Fatalf("shelve B = %v %v", wrote, err)
			}
			if !confirmFirst {
				confirmProvisionalShelf(m.Name, tokA) // B's shelf is not A's to confirm
			}
			unmarkShelvedProvisionally(m.Name, tokA) // A's deferred exit
			if !shelvedProvisionally(m.Name) {
				t.Fatal("A's exit cleared B's mark")
			}
			rateLimitTick(now.Add(time.Minute))
			if len(f.deleted) != 0 {
				t.Fatalf("deletes = %v while B launches", f.deleted)
			}
			if err := unshelveProvisionally(m.Name, tokB); err != nil { // B's launch fails
				t.Fatal(err)
			}
			if cur, _ := session.ReadMeta(m.Name); cur.Archived || shelvedProvisionally(m.Name) {
				t.Fatalf("archived = %v, provisional = %v; want the slot active", cur.Archived, shelvedProvisionally(m.Name))
			}
			if st, has := RateLimitStates.Read(m.Name); !has || st.ScheduleID != "sch_live" || slices.Contains(f.deleted, "sch_live") {
				t.Fatalf("episode = %+v (%v), deletes = %v; want the booking kept", st, has, f.deleted)
			}
		})
	}
}

// An expired in-memory refusal is pruned by the sweep rather than kept until a lookup that never
// comes; a live one stays.
func TestSweepPrunesExpiredInMemoryRefusals(t *testing.T) {
	archiveRLEnv(t, "rlarc19")
	unrecordedCancels.Store("sch_expired", time.Now().Add(-time.Second))
	refuseInMemory("sch_live", time.Hour)
	rateLimitTick(time.Now())
	if _, ok := unrecordedCancels.Load("sch_expired"); ok {
		t.Error("the expired refusal was kept")
	}
	if !refusedInMemory("sch_live") {
		t.Error("the live refusal was pruned")
	}
}

// A recreate whose shelf another one has taken over leaves it alone when its own launch fails: the
// slot stays on the newer recreate's shelf, confirmed or still provisional.
func TestStaleRecreateFailureLeavesTheNewerShelf(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		t.Run(map[bool]string{true: "newer confirmed", false: "newer still launching"}[confirmed], func(t *testing.T) {
			f, m, now := archiveRLEnv(t, "rlarc20")
			_, tokA, _, _ := shelveProvisionally(m.Name, shelveForTest)
			if _, ok := RestoreSession(m.Name); !ok {
				t.Fatal("restore failed")
			}
			_, tokB, wrote, err := shelveProvisionally(m.Name, shelveForTest)
			if !wrote || err != nil {
				t.Fatalf("shelve B = %v %v", wrote, err)
			}
			if confirmed {
				confirmProvisionalShelf(m.Name, tokB)
			}
			if err := unshelveProvisionally(m.Name, tokA); err != nil { // A's launch fails
				t.Fatal(err)
			}
			if cur, _ := session.ReadMeta(m.Name); !cur.Archived {
				t.Fatal("A's failure took the newer recreate's shelf down")
			}
			if confirmed {
				assertDeleted(t, f, "sch_live", "sch_old")
				return
			}
			if !shelvedProvisionally(m.Name) {
				t.Fatal("A's failure cleared B's mark")
			}
			rateLimitTick(now.Add(time.Minute))
			if len(f.deleted) != 0 {
				t.Fatalf("deletes = %v while B launches", f.deleted)
			}
			if err := unshelveProvisionally(m.Name, tokB); err != nil {
				t.Fatal(err)
			}
			if st, has := RateLimitStates.Read(m.Name); !has || st.ScheduleID != "sch_live" {
				t.Fatalf("episode = %+v (%v), want the booking kept after B's failure", st, has)
			}
		})
	}
}

// A second recreate whose shelf write fails leaves the first one's mark in place.
func TestFailedShelfWriteKeepsTheHoldersMark(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc21")
	_, tokA, wrote, err := shelveProvisionally(m.Name, shelveForTest)
	if !wrote || err != nil {
		t.Fatalf("shelve A = %v %v", wrote, err)
	}
	t.Cleanup(func() { unmarkShelvedProvisionally(m.Name, tokA) })
	shelved, _ := session.ReadMeta(m.Name)
	if err := os.WriteFile(session.MetaPath(m.Name), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, wrote, _ := shelveProvisionally(m.Name, shelveForTest); wrote {
		t.Fatal("the shelf write of an unreadable meta succeeded")
	}
	session.WriteMeta(shelved)
	if !shelvedProvisionally(m.Name) {
		t.Fatal("B's failed write cleared A's mark")
	}
	rateLimitTick(now.Add(time.Minute))
	if len(f.deleted) != 0 {
		t.Fatalf("deletes = %v while A launches", f.deleted)
	}
}

// expireStopped puts m past a one-hour stopped TTL without anything having listed it since.
func expireStopped(t *testing.T, m session.Meta) session.Meta {
	t.Helper()
	t.Setenv("AF_SESSION_STOPPED_TTL", "1h")
	prev := deps.FinalizeSessionUsage
	deps.FinalizeSessionUsage = func(session.Meta) {} // the usage ledger is not under test
	t.Cleanup(func() { deps.FinalizeSessionUsage = prev })
	m.StoppedAt = time.Now().Add(-48 * time.Hour).Format(time.RFC3339)
	session.WriteMeta(m)
	return m
}

// listed makes the request the Control Plane's scheduler makes before it delivers a resume, and
// reports whether the answer has the session.
func listed(t *testing.T, name string) bool {
	t.Helper()
	rec := httptest.NewRecorder()
	HandleListSessions(rec, httptest.NewRequest(http.MethodGet, "/sessions", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Sessions []session.Session `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(list.Sessions, func(s session.Session) bool { return s.Name == name })
}

// The list that finds the stopped TTL up can be the one the scheduler makes to deliver the resume.
// A session whose booking may still fire is in that answer and stays off the shelf; any other is
// archived by it.
func TestStoppedTTLArchiveWaitsForTheBookedResume(t *testing.T) {
	at := func(d time.Duration) string { return time.Now().Add(d).Format(time.RFC3339) }
	for _, tc := range []struct {
		name string
		st   *rateLimitState // nil = no episode
		edit func(*session.Meta)
		keep bool
	}{
		{name: "no episode"},
		{name: "episode without a booking", st: &rateLimitState{At: at(-time.Hour), ResumeAt: at(time.Hour)}},
		{name: "unlanded resume", st: &rateLimitState{At: at(-9 * time.Hour), ResumeAt: at(-time.Hour), Unlanded: at(-time.Hour)}},
		{name: "booking ahead", st: &rateLimitState{At: at(-time.Hour), ResumeAt: at(time.Hour), ScheduleID: "sch_live"}, keep: true},
		{name: "booking firing now", st: &rateLimitState{At: at(-time.Hour), ResumeAt: at(-time.Minute), ScheduleID: "sch_live"}, keep: true},
		{name: "booking fired late", st: &rateLimitState{At: at(-9 * time.Hour), ResumeAt: at(-5 * time.Hour), ScheduleID: "sch_live"}, keep: true},
		{name: "booking no sweep settled for a day", st: &rateLimitState{At: at(-30 * time.Hour), ResumeAt: at(-25 * time.Hour), ScheduleID: "sch_live"}},
		{name: "spend limit, its window booking fired late", st: &rateLimitState{At: at(-9 * time.Hour), ResumeAt: at(-5 * time.Hour), ScheduleID: "sch_live", Spend: true}, keep: true},
		{name: "kind no longer watched, booking fired late", st: &rateLimitState{At: at(-9 * time.Hour), ResumeAt: at(-5 * time.Hour), ScheduleID: "sch_live"},
			edit: func(m *session.Meta) { m.Kind = session.KindCodex }, keep: true},
		{name: "unfinished move, booking ahead", st: &rateLimitState{At: at(-time.Hour), ResumeAt: at(time.Hour), ScheduleID: "sch_live"},
			edit: func(m *session.Meta) { m.Moving = "elsewhere" }, keep: true},
		{name: "unfinished move, booking past the bound", st: &rateLimitState{At: at(-30 * time.Hour), ResumeAt: at(-25 * time.Hour), ScheduleID: "sch_live"},
			edit: func(m *session.Meta) { m.Moving = "elsewhere" }},
		{name: "retired", st: &rateLimitState{At: at(-time.Hour), ResumeAt: at(time.Hour), ScheduleID: "sch_live"},
			edit: func(m *session.Meta) { m.RetiredAt = at(-time.Hour) }},
		{name: "moved away", st: &rateLimitState{At: at(-time.Hour), ResumeAt: at(time.Hour), ScheduleID: "sch_live"},
			edit: func(m *session.Meta) { m.MovedTo = "elsewhere" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, m, _ := archiveRLEnv(t, "rlttl1")
			if tc.edit != nil {
				tc.edit(&m)
			}
			m = expireStopped(t, m)
			RateLimitStates.Remove(m.Name)
			if tc.st != nil {
				if err := RateLimitStates.Write(m.Name, *tc.st); err != nil {
					t.Fatal(err)
				}
			}
			if got := listed(t, m.Name); got != tc.keep {
				t.Errorf("in the list that crossed the TTL = %v, want %v", got, tc.keep)
			}
			cur, _ := session.ReadMeta(m.Name)
			if cur.Archived == tc.keep {
				t.Errorf("archived = %v, want %v", cur.Archived, !tc.keep)
			}
			if tc.keep && cur.StoppedAt != m.StoppedAt {
				t.Errorf("the stop time moved from %s to %s: the TTL would start over", m.StoppedAt, cur.StoppedAt)
			}
			if len(f.deleted) != 0 {
				t.Errorf("the list deleted %v", f.deleted)
			}
		})
	}
}

// Once the sweep has taken the spent booking off the episode, the next list archives the session
// on the TTL that has been up all along.
func TestStoppedTTLArchivesOnceTheBookingIsGone(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlttl2")
	expireStopped(t, m)
	if !listed(t, m.Name) {
		t.Fatal("archived while its resume was booked")
	}
	f.outcome = outcomeSkipped
	rateLimitTick(now.Add(time.Hour + rateLimitCleanupGrace + time.Minute))
	assertDeleted(t, f, "sch_live", "sch_old")
	if listed(t, m.Name) {
		t.Error("still listed after the booking was gone")
	}
	if cur, _ := session.ReadMeta(m.Name); !cur.Archived {
		t.Error("not archived after the booking was gone")
	}
}

// While a sweep step holds the episode (it may be booking right now, waiting on the Control
// Plane), the list neither waits for it nor archives the session.
func TestStoppedTTLArchiveYieldsToASweepStep(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlttl3")
	m = expireStopped(t, m)
	RateLimitStates.Remove(m.Name)
	mu := rateLimitEpisodeLock(m.Name)
	mu.Lock()
	release := sync.OnceFunc(mu.Unlock)
	got := make(chan bool, 1)
	done := make(chan struct{})
	// The episode locks are global, and listed can fail the test while this one is held.
	t.Cleanup(func() { release(); <-done })
	go func() {
		defer close(done)
		_, wrote := archiveExpiredStopped(m.Name, m.StoppedAt, time.Now())
		got <- wrote
	}()
	select {
	case wrote := <-got:
		if wrote {
			t.Error("archived during a sweep step")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the archive waited for the sweep step")
	}
	inList := listed(t, m.Name)
	release()
	if !inList {
		t.Error("left out of the list during a sweep step")
	}
	if listed(t, m.Name) {
		t.Error("still listed after the sweep step ended")
	}
}

// A Control Plane that never says how the booking ended does not keep the session listed for good.
func TestStoppedTTLArchivesWhenTheOutcomeCannotBeRead(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlttl4")
	expireStopped(t, m)
	f.outcome = outcomeUnread
	rateLimitTick(now.Add(5 * time.Hour))
	st, has := RateLimitStates.Read(m.Name)
	if !has || st.ScheduleID != "sch_live" {
		t.Fatalf("episode = %+v (%v), want the booking kept while its outcome is unread", st, has)
	}
	cur, _ := session.ReadMeta(m.Name)
	// archiveRLEnv's ResumeAt plus the 24 hours the guide promises, written out on purpose.
	bound := now.Add(time.Hour + 24*time.Hour)
	if !awaitsBookedResume(cur, bound.Add(-time.Minute)) {
		t.Error("the wait ended before its bound")
	}
	if _, wrote := archiveExpiredStopped(m.Name, cur.StoppedAt, bound.Add(time.Minute)); !wrote {
		t.Error("still held back past the bound")
	}
}

// An episode file that cannot be read right now may name a booking, so this list leaves the
// session alone; a damaged one names none.
func TestStoppedTTLArchiveWaitsForAReadableEpisode(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlttl5")
	expireStopped(t, m)
	path := RateLimitStates.Path(m.Name)
	RateLimitStates.Remove(m.Name)
	if err := os.Mkdir(path, 0o700); err != nil { // reading a directory fails for any uid
		t.Fatal(err)
	}
	if !listed(t, m.Name) {
		t.Error("archived while its episode could not be read")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if listed(t, m.Name) {
		t.Error("a damaged episode kept the session listed")
	}
}

// A session started after the list read its stop time is not archived on that old stop.
func TestStoppedTTLArchiveSparesASessionStartedMeanwhile(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlttl6")
	m = expireStopped(t, m)
	RateLimitStates.Remove(m.Name)
	UpdateSessionMeta(m.Name, func(cur *session.Meta) bool { cur.StoppedAt = ""; return true })
	if cur, wrote := archiveExpiredStopped(m.Name, m.StoppedAt, time.Now()); wrote || cur.Archived {
		t.Error("archived a session that was started meanwhile")
	}
}

// failEpisodeRemoval makes every unlink of an episode file fail until the returned func is called.
func failEpisodeRemoval(t *testing.T) (heal func()) {
	t.Helper()
	orig := removeEpisode
	removeEpisode = func(string) error { return errors.New("unlink: input/output error") }
	t.Cleanup(func() { removeEpisode = orig })
	return func() { removeEpisode = orig }
}

// An archive whose episode file cannot be unlinked closes the episode in place: a restore before
// the sweep's retry succeeds must show no resume time, and the restored session must book nothing.
func TestArchiveClosesAnEpisodeThatCannotBeRemoved(t *testing.T) {
	f, m, now := archiveRLEnv(t, "rlarc20")
	heal := failEpisodeRemoval(t)
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	assertDeleted(t, f, "sch_live", "sch_old")
	st, has := RateLimitStates.Read(m.Name)
	if !has || st.ScheduleID != "" || st.MovedFrom != "" || st.ResumeAt != "" {
		t.Fatalf("episode = %+v (%v), want one closed in place", st, has)
	}
	if !episodeStale(st, now) {
		t.Error("the closed episode is not stale")
	}

	// A sweep that still cannot unlink keeps it closed.
	rateLimitTick(now.Add(time.Minute))
	if st, _ := RateLimitStates.Read(m.Name); st != closedEpisode {
		t.Fatalf("episode after a failed retry = %+v", st)
	}

	// Restored before the unlink works again.
	if w := callHandler(HandleRestoreSession, http.MethodPost, m.Name, ""); w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body)
	}
	cur, _ := session.ReadMeta(m.Name)
	if _, state := currentRateLimitEpisode(cur, now.Add(2*time.Minute), true); state != "" {
		t.Errorf("the restored session's row shows state %q from the closed episode", state)
	}
	if fleetLimitEpisode(m.Name, now.Add(2*time.Minute)) != "" {
		t.Error("the restored session still has a limit episode in the fleet view")
	}
	rateLimitTick(now.Add(2 * time.Minute))
	if f.scheduled != 0 {
		t.Errorf("booked %d resume(s) for the restored session", f.scheduled)
	}
	assertDeleted(t, f, "sch_live", "sch_old")

	// Once the unlink works, the sweep removes it.
	heal()
	rateLimitTick(now.Add(3 * time.Minute))
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the closed episode survived a sweep that could remove it")
	}
}

// The sweep removes a closed episode of a session still on the shelf once the unlink works.
func TestSweepRemovesAClosedEpisodeOfAnArchivedSession(t *testing.T) {
	_, m, now := archiveRLEnv(t, "rlarc21")
	heal := failEpisodeRemoval(t)
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	if st, has := RateLimitStates.Read(m.Name); !has || st != closedEpisode {
		t.Fatalf("episode = %+v (%v), want it closed in place before the unlink heals", st, has)
	}
	heal()
	rateLimitTick(now.Add(time.Minute))
	if _, has := RateLimitStates.Read(m.Name); has {
		t.Error("the closed episode of an archived session was not removed")
	}
}

// A closed episode left on a restored session does not stand in the way of a real new limit: it
// is stale, so the next limit opens an episode of its own and books its own resume.
func TestClosedEpisodeDoesNotBlockANewLimit(t *testing.T) {
	f, m, now := archiveRLEnvOf(t, session.Meta{Name: "rlarc22", Kind: session.KindCodex, Driver: session.DriverManaged})
	failEpisodeRemoval(t)
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	if w := callHandler(HandleRestoreSession, http.MethodPost, m.Name, ""); w.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", w.Code, w.Body)
	}
	if st, has := RateLimitStates.Read(m.Name); !has || st != closedEpisode {
		t.Fatalf("episode = %+v (%v), want the closed one", st, has)
	}
	f.deleted = nil
	f.codexLimited, f.codexResetOK, f.codexReset = true, true, now.Add(3*time.Hour)
	cur, _ := session.ReadMeta(m.Name)
	rateLimitRecover(cur, stateOf(t, m.Name), now.Add(time.Minute), false, agents.LimitWindow)
	st := stateOf(t, m.Name)
	if f.scheduled != 1 || st.ScheduleID != "sch_test" || st.At == "" {
		t.Fatalf("scheduled=%d episode=%+v, want a new episode with its own booking", f.scheduled, st)
	}
}

// A closed episode is not evidence that the session was cut off by a limit: a move's snapshot of
// a stopped session that has one does not say so to its successor.
func TestMoveSnapshotIgnoresAClosedEpisode(t *testing.T) {
	_, m, _ := archiveRLEnv(t, "rlarc23")
	if in := readMoveSource(m); !in.CutOffByLimit {
		t.Fatal("an open episode no longer marks the move source as cut off by the limit")
	}
	if err := RateLimitStates.Write(m.Name, closedEpisode); err != nil {
		t.Fatal(err)
	}
	if in := readMoveSource(m); in.CutOffByLimit {
		t.Error("a closed episode marks the move source as cut off by the limit")
	}
}
