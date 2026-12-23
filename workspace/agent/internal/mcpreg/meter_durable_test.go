package mcpreg

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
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

// A log replaced or cut since this run wrote its rows is not claimed whole, also when a later row
// was appended to what was left: that append moves the committed state past the loss.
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
		"cut":     func(path string) error { return os.Truncate(path, 0) },
		"removed": os.Remove,
		// The same file, the same length or longer: only its content tells.
		"rewritten": func(path string) error { return rewriteLog(path, "") },
		"rewritten longer": func(path string) error {
			return rewriteLog(path, `{"def":"d1"}`+"\n")
		},
	} {
		for _, appended := range []bool{false, true} {
			sub := name
			if appended {
				sub += ", then appended"
			}
			t.Run(sub, func(t *testing.T) {
				date := completeDate(t)
				m := startMeter()
				countWithRow(t, m, date)
				if err := spoil(filepath.Join(meterLogDir(), date+".jsonl")); err != nil {
					t.Fatal(err)
				}
				if appended {
					countWithRow(t, m, date)
				}
				m.close()
				if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
					t.Fatalf("claimed whole: %+v", r)
				}
			})
		}
	}
}

// syncedDirs records the directories meterDirSync is asked to sync since the last take, and lets
// fail refuse some.
func syncedDirs(t *testing.T, fail func(dir string) bool) (take func() map[string]bool) {
	t.Helper()
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	var mu sync.Mutex
	dirs := map[string]bool{}
	meterDirSync = func(dir string) error {
		mu.Lock()
		dirs[dir] = true
		mu.Unlock()
		if fail != nil && fail(dir) {
			return errors.New("I/O error")
		}
		return old(dir)
	}
	return func() map[string]bool {
		mu.Lock()
		defer mu.Unlock()
		got := dirs
		dirs = map[string]bool{}
		return got
	}
}

// The first creation syncs every directory up to the one that already existed, so a host reset
// cannot drop the new ones; a later run syncs up to the data directory.
func TestMeterFirstCreationSyncsTheParents(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	home := paths.HomeDir()
	take := syncedDirs(t, nil)
	startMeter().close()
	got := take()
	for p := meterDir(); ; p = filepath.Dir(p) {
		if !got[p] {
			t.Errorf("%s was not synced: %v", p, got)
		}
		if p == home {
			break
		}
	}
	if got[filepath.Dir(home)] {
		t.Errorf("synced past the directory that existed: %v", got)
	}

	startMeter().close()
	got = take()
	data := paths.AgentDataDir()
	if !got[filepath.Dir(meterDir())] || !got[data] || got[filepath.Dir(data)] {
		t.Errorf("a later run: %v", got)
	}
}

// Until the parents are synced no call goes through, for an unlimited definition either: the run
// entry it waits for could be lost with its directory.
func TestMeterCallsWaitForTheParentSync(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	var broken atomic.Bool
	broken.Store(true)
	syncedDirs(t, func(dir string) bool { return broken.Load() && dir == filepath.Dir(meterDir()) })
	m := startMeter()
	defer m.close()
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterNoEntry {
		t.Fatalf("an entry in a directory that could be lost let a call through: %v", a.verdict)
	}
	broken.Store(false)
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterAdmitted {
		t.Fatalf("synced: %v", a.verdict)
	}
}

// A directory made again mid-run is linked again before a limited reservation counts as written;
// once linked it is not synced again.
func TestMeterDirectoryMadeAgainSyncsItsParents(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	var broken atomic.Bool
	take := syncedDirs(t, func(dir string) bool { return broken.Load() && dir == filepath.Dir(meterDir()) })
	m := cleanStart(t, clock)
	defer m.close()
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("precondition: %v", a.verdict)
	}
	take()
	if a := admit(m, "g"); a.verdict != meterAdmitted || take()[filepath.Dir(meterDir())] {
		t.Fatalf("a linked directory's parent was synced again (%v)", a.verdict)
	}
	if err := os.RemoveAll(meterDir()); err != nil {
		t.Fatal(err)
	}
	take()
	broken.Store(true)
	if a := admit(m, "g"); a.verdict == meterAdmitted {
		t.Fatal("a limited reservation in a directory not linked again was admitted")
	}
	if !take()[filepath.Dir(meterDir())] {
		t.Fatal("the parent of the directory made again was not synced")
	}
	broken.Store(false)
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("synced: %v", a.verdict)
	}
}

// failParent makes meterDirSync fail on dir with errno while the returned switch is on.
func failParent(t *testing.T, dir func() string, errno syscall.Errno) *atomic.Bool {
	t.Helper()
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	on := &atomic.Bool{}
	meterDirSync = func(p string) error {
		if on.Load() && p == dir() {
			return &os.PathError{Op: "sync", Path: p, Err: errno}
		}
		return old(p)
	}
	return on
}

var cannotSync = []syscall.Errno{syscall.EINVAL, syscall.ENOTSUP, syscall.EACCES}

// A parent of a directory just made that cannot be synced or opened counts as a directory that
// cannot be synced: the run entry and state.json are taken as written, a limited reservation is
// refused.
func TestMeterNewEntryParentCannotSync(t *testing.T) {
	for _, errno := range cannotSync {
		t.Run(errno.Error(), func(t *testing.T) {
			clock := withMeterHome(t, at("2027-01-10", "08:00"))
			setLimits(t, limitDef("g", 5))
			on := failParent(t, func() string { return filepath.Dir(meterDir()) }, errno)
			m := cleanStart(t, clock)
			defer m.close()
			if err := os.RemoveAll(meterDir()); err != nil {
				t.Fatal(err)
			}
			on.Store(true)
			if a := admit(m, "g"); a.verdict == meterAdmitted {
				t.Fatal("a limited reservation under an unsynced parent was admitted")
			}
			if a := m.reserveWriting("d1", OriginUser); a.verdict != meterAdmitted {
				t.Fatalf("an unlimited call: %v", a.verdict)
			}
			if m.stateDirty {
				t.Fatal("state.json was not taken as written")
			}
		})
	}
}

// A directory above that was there before refuses nothing however its sync fails: neither the parent
// of an existing meter directory nor one above a directory just made.
func TestMeterExistingParentSyncFailureRefusesNothing(t *testing.T) {
	for _, errno := range append([]syscall.Errno{syscall.EIO}, cannotSync...) {
		for name, dir := range map[string]func() string{
			"parent":            func() string { return filepath.Dir(meterDir()) },
			"above the new one": paths.AgentDataDir,
		} {
			t.Run(name+" "+errno.Error(), func(t *testing.T) {
				clock := withMeterHome(t, at("2027-01-10", "08:00"))
				setLimits(t, limitDef("g", 5))
				on := failParent(t, dir, errno)
				cleanStart(t, clock).close()
				on.Store(true)
				m := startMeter()
				defer m.close()
				if a := admit(m, "g"); a.verdict != meterAdmitted {
					t.Fatalf("an existing directory: %v", a.verdict)
				}
				if name == "parent" {
					return
				}
				if err := os.RemoveAll(meterDir()); err != nil {
					t.Fatal(err)
				}
				if a := admit(m, "g"); a.verdict != meterAdmitted {
					t.Fatalf("above a directory made again: %v", a.verdict)
				}
			})
		}
	}
}

// Once a stop has linked the log directory its parent is not new any more: a later failure to open
// it does not take the claim back.
func TestMeterLinkedLogDirectoryStaysClaimed(t *testing.T) {
	date := completeDate(t)
	on := failParent(t, func() string { return filepath.Dir(meterLogDir()) }, syscall.EACCES)
	m := startMeter()
	countWithRow(t, m, date) // makes the log directory
	m.stop()
	if r := ownRun(t, date, m.run); !r.Logged {
		t.Fatalf("precondition: %+v", r)
	}
	on.Store(true)
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || !r.Logged {
		t.Fatalf("the claim was taken back: %+v", r)
	}
}

// A log directory made again while the parents of the one before are being synced stays new: the
// sync under way may not cover its entry.
func TestMeterLogDirectoryMadeAgainDuringTheSyncStaysNew(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	countWithRow(t, m, date) // makes the log directory
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	remade := false
	meterDirSync = func(dir string) error {
		err := old(dir)
		if dir == filepath.Dir(meterLogDir()) && !remade {
			remade = true
			if err := os.RemoveAll(meterLogDir()); err != nil {
				t.Error(err)
			}
			fd, err := m.openLogDir() // as an append of another date would
			if err != nil {
				t.Error(err)
			} else {
				unix.Close(fd)
			}
		}
		return err
	}
	m.stop()
	meterDirSync = old
	if top, _ := m.logMade(); !remade || top == "" {
		t.Fatalf("the directory made again reads as linked (made again: %v)", remade)
	}
	m.close()
}

// A log directory just made whose parent cannot be opened is not claimed whole, though the meter's
// own directory is linked already.
func TestMeterNewLogDirectoryParentUnreadableIsNotClaimed(t *testing.T) {
	date := completeDate(t)
	on := failParent(t, func() string { return filepath.Dir(meterLogDir()) }, syscall.EACCES)
	m := startMeter()
	on.Store(true)
	countWithRow(t, m, date) // makes the log directory
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("claimed whole: %+v", r)
	}

	// The next run made nothing: the same parent is passed over.
	m2 := startMeter()
	countWithRow(t, m2, date)
	m2.close()
	if r := ownRun(t, date, m2.run); !r.Ended || !r.Logged {
		t.Fatalf("an existing log directory: %+v", r)
	}
}

// state.json links its directory by itself: a run entry that could not be written does not leave
// the open date in a directory a host reset can drop.
func TestMeterStateAloneSyncsTheParents(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	syncedNames(t, func(name string) bool { return strings.HasSuffix(name, "2027-01-10.json.af-tmp") })
	take := syncedDirs(t, nil)
	m := startMeter()
	defer m.close()
	if got := take(); !got[filepath.Dir(meterDir())] {
		t.Fatalf("state.json was written without its directory's parent: %v", got)
	}
}

// With nothing above a relative home, "." is the first directory that existed.
func TestMeterFirstCreationUnderARelativeHome(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	t.Chdir(t.TempDir())
	t.Setenv("HOME", "new-home")
	take := syncedDirs(t, nil)
	startMeter().close()
	if got := take(); !got["new-home"] || !got["."] {
		t.Fatalf("synced %v", got)
	}
}

// A run end claims the detail log whole only once the entries leading to its directory are synced.
func TestMeterStopClaimsTheLogOnlyOnceItsDirectoryIsLinked(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	countWithRow(t, m, date)
	take := syncedDirs(t, func(dir string) bool { return dir == filepath.Dir(meterLogDir()) })
	m.close()
	if got := take(); !got[filepath.Dir(meterLogDir())] {
		t.Fatalf("the log directory's parent was not synced: %v", got)
	}
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("a log whose directory could be lost was claimed whole: %+v", r)
	}
}

// rewriteLog changes a byte of the file in place, keeping its inode, and appends tail.
func rewriteLog(path, tail string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	i := bytes.Index(b, []byte(`"d1"`))
	if i < 0 {
		return errors.New("no row to rewrite")
	}
	b[i+2] = '9'
	return os.WriteFile(path, append(b, tail...), 0o600)
}

// A log another writer only added to still holds what this run wrote, and is claimed whole.
func TestMeterLogGrownByAnotherWriterStaysClaimed(t *testing.T) {
	for _, appended := range []bool{false, true} {
		date := completeDate(t)
		m := startMeter()
		countWithRow(t, m, date)
		f, err := os.OpenFile(filepath.Join(meterLogDir(), date+".jsonl"), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(`{"def":"d1"}` + "\n"); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if appended {
			// countWithRow waits for one row more than it finds.
			countWithRow(t, m, date)
		}
		m.close()
		if r := ownRun(t, date, m.run); !r.Ended || !r.Logged {
			t.Fatalf("appended %v: %+v", appended, r)
		}
	}
}

// Another directory put at the meter's path mid-run (a restore) has entries nobody synced: no
// limited reservation counts as written before its parents are synced again, up to the data
// directory, and state.json is written into it.
func TestMeterDirectorySwappedSyncsItsParentsAgain(t *testing.T) {
	aside := func(dir string) error { return os.Rename(dir, dir+".old") }
	for name, c := range map[string]struct {
		swap func() error
		// parent is the directory whose sync is broken: it holds an entry the swap made.
		parent func() string
	}{
		"renamed aside": {
			func() error {
				if err := aside(meterDir()); err != nil {
					return err
				}
				return os.Mkdir(meterDir(), 0o700)
			},
			func() string { return filepath.Dir(meterDir()) },
		},
		// The new directory may get the removed one's inode, unless that one is held open.
		"removed and made again": {
			func() error {
				if err := os.RemoveAll(meterDir()); err != nil {
					return err
				}
				return os.Mkdir(meterDir(), 0o700)
			},
			func() string { return filepath.Dir(meterDir()) },
		},
		"the directory above swapped": {
			func() error {
				if err := aside(filepath.Dir(meterDir())); err != nil {
					return err
				}
				return os.MkdirAll(meterDir(), 0o700)
			},
			paths.AgentDataDir,
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := withMeterHome(t, at("2027-01-10", "08:00"))
			setLimits(t, limitDef("g", 5))
			on := failParent(t, c.parent, syscall.EIO)
			m := cleanStart(t, clock)
			defer m.close()
			if a := admit(m, "g"); a.verdict != meterAdmitted {
				t.Fatalf("precondition: %v", a.verdict)
			}
			if err := c.swap(); err != nil {
				t.Fatal(err)
			}
			on.Store(true)
			if a := admit(m, "g"); a.verdict == meterAdmitted {
				t.Fatal("a limited reservation in a directory not linked again was admitted")
			}
			on.Store(false)
			if a := admit(m, "g"); a.verdict != meterAdmitted {
				t.Fatalf("synced: %v", a.verdict)
			}
			if _, err := os.Stat(m.statePath()); err != nil {
				t.Fatalf("state.json was not written into the new directory: %v", err)
			}
		})
	}
}

// A directory swapped in while the parents are synced is not the one remembered: the sync may
// not cover its entry.
func TestMeterDirectorySwappedDuringTheSyncIsSyncedAgain(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	defer m.close()
	if err := os.RemoveAll(meterDir()); err != nil {
		t.Fatal(err)
	}
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	swaps, syncs := 0, 0
	meterDirSync = func(dir string) error {
		err := old(dir)
		if dir == filepath.Dir(meterDir()) {
			syncs++
			if swaps == 0 {
				swaps++
				if err := os.Rename(meterDir(), meterDir()+".old"); err != nil {
					t.Error(err)
				}
				if err := os.Mkdir(meterDir(), 0o700); err != nil {
					t.Error(err)
				}
			}
		}
		return err
	}
	admit(m, "g")
	admit(m, "g")
	if swaps != 1 || syncs < 2 {
		t.Fatalf("swapped %d times, parent synced %d times", swaps, syncs)
	}
}

// The mark of a log directory just made is merged under the lock: one a stop dropped during the
// walk does not come back, and one still unsynced is kept.
func TestMeterLogDirectoryMarkIsMergedAfterTheWalk(t *testing.T) {
	for _, linked := range []bool{false, true} {
		withMeterHome(t, at("2027-01-10", "08:00"))
		m := startMeter()
		found := madeFrom(m.logDir, "")
		higher := filepath.Dir(found)
		m.logMadeTop = higher
		old := logDirMadeFrom
		t.Cleanup(func() { logDirMadeFrom = old })
		logDirMadeFrom = func(dir, before string) string {
			top := old(dir, before)
			if linked {
				_, gen := m.logMade()
				m.logLinked(gen)
			}
			return top
		}
		m.noteLogDir()
		logDirMadeFrom = old
		want := higher
		if linked {
			want = found
		}
		if top, _ := m.logMade(); found == "" || top != want {
			t.Errorf("linked %v: %q, want %q", linked, top, want)
		}
		m.close()
	}
}
