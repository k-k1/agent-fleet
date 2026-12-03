package mcpreg

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

// syncedNames records the files meterFileSync is asked to sync, and lets fail refuse some.
func syncedNames(t *testing.T, fail func(name string) bool) func() []string {
	t.Helper()
	old := meterFileSync
	t.Cleanup(func() { meterFileSync = old })
	var mu sync.Mutex
	var names []string
	meterFileSync = func(f *os.File) error {
		mu.Lock()
		names = append(names, f.Name())
		mu.Unlock()
		if fail != nil && fail(f.Name()) {
			return errors.New("I/O error")
		}
		return old(f)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), names...)
	}
}

func anySuffix(names []string, suffix string) bool {
	for _, n := range names {
		if strings.HasSuffix(n, suffix) {
			return true
		}
	}
	return false
}

// A run entry a host reset could take back does not let calls through: what they forwarded would
// sit behind a record that reads as never metered by this run.
func TestMeterRunEntryWaitsForTheSync(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	meterDirSync = func(string) error { return errors.New("I/O error") }
	m := startMeter()
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterNoEntry {
		t.Fatalf("an entry renamed into place but not synced let a call through: %v", a.verdict)
	}
	meterDirSync = old
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterAdmitted {
		t.Fatalf("synced: %v", a.verdict)
	}
}

// The open date and the list of metered dates are synced: an open date taken back could reopen a
// closed date.
func TestMeterStateIsSynced(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	names := syncedNames(t, nil)
	startMeter().stop()
	got := names()
	if !anySuffix(got, "state.json.af-tmp") || !anySuffix(got, "2027-01-10.json.af-tmp") {
		t.Fatalf("synced %v", got)
	}
}

// A run end claims the detail log whole only once the log is synced: the record and the log are
// separate files, and a host reset may keep the claim without the rows.
func TestMeterStopClaimsTheLogOnlyOnceSynced(t *testing.T) {
	date := completeDate(t)
	real := meterFileSync
	names := syncedNames(t, func(name string) bool { return strings.HasSuffix(name, ".jsonl") })
	m := startMeter()
	countWithRow(t, m, date)
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("a log that could not be synced was claimed whole: %+v", r)
	}
	if !anySuffix(names(), date+".jsonl") {
		t.Fatalf("the log was not synced: %v", names())
	}

	meterFileSync = real
	m2 := startMeter()
	countWithRow(t, m2, date)
	m2.close()
	if r := ownRun(t, date, m2.run); !r.Ended || !r.Logged {
		t.Fatalf("a synced log is claimed whole: %+v", r)
	}
}

func TestRelayDropsExpect(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), map[string]string{"Expect": "100-continue"})
	readAll(t, resp)
	if up.count() != 1 {
		t.Fatalf("forwarded %d", up.count())
	}
	if v := up.at(0).Header.Values("Expect"); len(v) != 0 {
		t.Fatalf("Expect reached the server: %q", v)
	}
}

// failDirSyncOnce makes meterDirSync fail its next call only, and reports whether it has.
func failDirSyncOnce(t *testing.T) *atomic.Bool {
	t.Helper()
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	failed := &atomic.Bool{}
	meterDirSync = func(dir string) error {
		if failed.CompareAndSwap(false, true) {
			return errors.New("I/O error")
		}
		return old(dir)
	}
	return failed
}

// One failed sync of the run entry at the start marks nothing: no call went through, and the
// limited definition is admitted once the entry is written.
func TestMeterEntrySyncFailureAtStartMarksNothing(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	clock.set(at("2027-01-09", "08:00"))
	startMeter().stop()
	clock.set(at("2027-01-10", "08:00"))
	failed := failDirSyncOnce(t)
	m := startMeter()
	if !failed.Load() || m.entered["2027-01-10"] {
		t.Fatal("precondition: the entry's sync at the start failed")
	}
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("a failed entry sync at the start left the day refusing: %v", a.verdict)
	}
	if d := diskDay(t, "2027-01-10"); d.PartialAll || d.Defs["g"].Partial {
		t.Fatalf("marked partial: %+v", d)
	}
}

// The same at the date's advance.
func TestMeterEntrySyncFailureAtAdvanceMarksNothing(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("precondition: %v", a.verdict)
	}
	clock.set(at("2027-01-11", "08:00"))
	failed := failDirSyncOnce(t)
	// The advance's entry write fails; the admission writes it again before it decides.
	if a := admit(m, "g"); a.verdict != meterAdmitted || !failed.Load() {
		t.Fatalf("the entry written again admits: %v (sync failed: %v)", a.verdict, failed.Load())
	}
	if d := diskDay(t, "2027-01-11"); d.PartialAll || d.Defs["g"].Partial {
		t.Fatalf("marked partial: %+v", d)
	}
}

// A file system that cannot sync a directory: the run entry is taken as written, as the rename
// was all main did, but a limited definition's reservation is refused, as before.
func TestMeterDirectorySyncUnsupported(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	meterDirSync = func(string) error { return &os.PathError{Op: "sync", Path: "/x", Err: syscall.EINVAL} }
	m := cleanStart(t, clock)
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterAdmitted {
		t.Fatalf("an unlimited call: %v", a.verdict)
	}
	if a := admit(m, "g"); a.verdict == meterAdmitted {
		t.Fatal("a limited reservation without a synced directory was admitted")
	}
}

func TestDirSyncUnsupported(t *testing.T) {
	dir := t.TempDir()
	old, oldFile := meterDirSync, meterFileSync
	t.Cleanup(func() { meterDirSync, meterFileSync = old, oldFile })
	for _, e := range []error{syscall.EINVAL, syscall.ENOTSUP} {
		meterDirSync = func(string) error { return &os.PathError{Op: "sync", Path: dir, Err: e} }
		err := writeFileDurable(dir+"/f", []byte("x"), 0o600)
		if err == nil || !dirSyncUnsupported(err) {
			t.Errorf("%v: %v", e, err)
		}
	}
	meterDirSync = func(string) error { return syscall.EIO }
	if err := writeFileDurable(dir+"/f", []byte("x"), 0o600); err == nil || dirSyncUnsupported(err) {
		t.Errorf("an I/O error: %v", err)
	}
	meterDirSync = old
	meterFileSync = func(*os.File) error { return syscall.EINVAL }
	if err := writeFileDurable(dir+"/g", []byte("x"), 0o600); err == nil || dirSyncUnsupported(err) {
		t.Errorf("a file that could not be synced is not written: %v", err)
	}
}

// A log whose sync failed at the first stop is not claimed whole by a second stop of the same run
// whose sync succeeds: the kernel reports a lost write-back once.
func TestMeterLogSyncFailureStaysForTheRun(t *testing.T) {
	date := completeDate(t)
	real := meterFileSync
	syncedNames(t, func(name string) bool { return strings.HasSuffix(name, ".jsonl") })
	m := startMeter()
	countWithRow(t, m, date)
	m.stop()
	meterFileSync = real
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("claimed whole after a failed sync: %+v", r)
	}
}

// A log this run wrote rows to and that is gone is not claimed whole; a date without rows is.
func TestMeterLogMissingFileIsNotClaimed(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	countWithRow(t, m, date)
	if err := os.Remove(filepath.Join(meterLogDir(), date+".jsonl")); err != nil {
		t.Fatal(err)
	}
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("a log gone since its rows were written was claimed whole: %+v", r)
	}

	date = completeDate(t)
	m = startMeter()
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || !r.Logged {
		t.Fatalf("a date without rows: %+v", r)
	}
}

// A log replaced or cut since this run wrote its rows is not claimed whole.
func TestMeterLogReplacedOrCutIsNotClaimed(t *testing.T) {
	for name, spoil := range map[string]func(path string) error{
		// Another file of the same length: only its identity tells it apart.
		"replaced": func(path string) error {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(path+".new", b, 0o600); err != nil {
				return err
			}
			return os.Rename(path+".new", path)
		},
		"cut": func(path string) error { return os.Truncate(path, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			date := completeDate(t)
			m := startMeter()
			countWithRow(t, m, date)
			if err := spoil(filepath.Join(meterLogDir(), date+".jsonl")); err != nil {
				t.Fatal(err)
			}
			m.close()
			if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
				t.Fatalf("claimed whole: %+v", r)
			}
		})
	}
}
