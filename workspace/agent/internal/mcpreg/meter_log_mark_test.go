package mcpreg

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// viewOf is date as the member's overview shows it.
func viewOf(t *testing.T, m *meterStore, date string) MeterViewDay {
	t.Helper()
	v, err := m.view(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range v.Days {
		if d.Date == date {
			return d
		}
	}
	t.Fatalf("%s is not in the view: %+v", date, v)
	return MeterViewDay{}
}

// ownRun is run's entry in date's record on disk.
func ownRun(t *testing.T, date, run string) meterRun {
	t.Helper()
	for _, r := range diskDay(t, date).Runs {
		if r.ID == run {
			return r
		}
	}
	t.Fatalf("no entry of %s on %s", run, date)
	return meterRun{}
}

// completeDate starts the test on a date whose record holds nothing partial: metering began the
// day before.
func completeDate(t *testing.T) (date string) {
	t.Helper()
	clock := withMeterHome(t, at("2026-12-01", "10:00"))
	startMeter().stop()
	clock.set(at("2026-12-02", "10:00"))
	return "2026-12-02"
}

// countWithRow counts one call on m and lets the worker write its row.
func countWithRow(t *testing.T, m *meterStore, date string) {
	t.Helper()
	n := len(readLogRows(t, date))
	if !m.settle(reserve(t, m, "d1", OriginUser), true, false) {
		t.Fatal("the count was not written")
	}
	m.finishRowForTest(meterLogRow{Date: date, Def: "d1", Origin: OriginUser, Outcome: outcomeOK})
	waitLogRows(t, date, n+1)
	deadline := time.Now().Add(5 * time.Second)
	for m.rowsOwed(date) {
		if time.Now().After(deadline) {
			t.Fatal("the written row is still owed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A run that stops with every row made says so, and its date reads as exact; while it runs, its
// own entry does not make the date inexact.
func TestMeterLogExactAfterACleanStop(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	countWithRow(t, m, date)
	if v := viewOf(t, m, date); v.LogInexact {
		t.Fatalf("the running Agent's own rows made the date inexact: %+v", v)
	}
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || !r.Logged {
		t.Fatalf("a clean stop with every row made: %+v", r)
	}
	m2 := startMeter()
	defer m2.close()
	if v := viewOf(t, m2, date); v.LogInexact || v.Defs[0].Sent != 1 {
		t.Fatalf("%+v", v)
	}
	if rows := readLogRows(t, date); len(rows) != 1 {
		t.Fatalf("%d rows", len(rows))
	}
}

// A run that dies between a count and its row (issue #5733, first case) leaves the date inexact:
// the row is lost and nothing counted it as left out.
func TestMeterLogInexactAfterACrashBetweenCountAndRow(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	countWithRow(t, m, date)
	if !m.settle(reserve(t, m, "d1", OriginUser), true, false) {
		t.Fatal("the count was not written")
	}
	m.seal() // the Agent dies: the second row never comes
	m2 := startMeter()
	defer m2.close()
	dd := diskDef(t, date, "d1")
	if rows := int64(len(readLogRows(t, date))); dd.Sent != 2 || rows+dd.LogOmitted != 1 {
		t.Fatalf("the case under test: sent %d, rows %d, left out %d", dd.Sent, rows, dd.LogOmitted)
	}
	if v := viewOf(t, m2, date); !v.LogInexact {
		t.Fatalf("a date that falls short reads as exact: %+v", v)
	}
}

// A graceful stop that finds a row still queued cannot vouch for it: the process may exit first.
// Calls left out by a full queue are counted before the end mark, and a call metered after the
// stop takes the mark back.
func TestMeterLogStopMarksOnlyWhatItCanVouchFor(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	defer m.close()
	row := meterLogRow{Date: date, Def: "d1", Origin: OriginUser, Outcome: outcomeOK}

	m.pendMu.Lock()
	m.leftOut[pendingKey{date, "d1"}] = &pendingRows{origin: OriginUser, n: 2}
	m.pendMu.Unlock()
	m.stop()
	if r := ownRun(t, date, m.run); !r.Ended || !r.Logged {
		t.Fatalf("rows a full queue left out are counted at the stop: %+v", r)
	}
	if dd := diskDef(t, date, "d1"); dd.LogOmitted != 2 {
		t.Fatalf("%+v", dd)
	}

	countWithRow(t, m, date)
	if r := ownRun(t, date, m.run); r.Ended || r.Logged {
		t.Fatalf("a call after the stop leaves the end mark standing: %+v", r)
	}

	pendingRow(m, row)
	m.stop()
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("a stop with a row still queued vouched for it: %+v", r)
	}
	if v := viewOf(t, m, date); !v.LogInexact {
		t.Fatalf("an ended run's own mark is taken at its word: %+v", v)
	}
}

// A date an older version counted on (issue #5733, second case) reads as inexact: its entry has no
// mark, and one that rewrote the record dropped the marks of the others.
func TestMeterLogInexactForADateAnOlderVersionCounted(t *testing.T) {
	date := completeDate(t)
	write := func(d meterDay) {
		b, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(meterDir(), d.Date+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	defs := map[string]*meterDef{"d1": {Origin: OriginUser, Sent: 3}}
	m := startMeter()
	defer m.close()
	for _, c := range []struct {
		name    string
		day     meterDay
		inexact bool
	}{
		{"every run vouched", meterDay{Defs: defs, Runs: []meterRun{{ID: "a", Ended: true, Logged: true}, {ID: "b", Ended: true, Logged: true}}}, false},
		{"an older run", meterDay{Defs: defs, Runs: []meterRun{{ID: "a", Ended: true, Logged: true}, {ID: "old", Ended: true}}}, true},
		{"no run entry", meterDay{Defs: defs}, true},
		{"no run entry, nothing counted", meterDay{Defs: map[string]*meterDef{"d1": {Origin: OriginUser}}}, false},
		{"a lost record", meterDay{Defs: defs, PartialAll: true, Runs: []meterRun{{ID: "a", Ended: true, Logged: true}}}, true},
		{"an unclean run", meterDay{Defs: defs, PartialAll: true, Exact: []string{"d1"}, Runs: []meterRun{{ID: "a", Unclean: true}}}, true},
	} {
		c.day.Date = "2026-11-20"
		write(c.day)
		if v := viewOf(t, m, c.day.Date); v.LogInexact != c.inexact {
			t.Errorf("%s: inexact %v, want %v", c.name, v.LogInexact, c.inexact)
		}
	}
	if v := viewOf(t, m, date); v.LogInexact {
		t.Fatalf("the open date of a running Agent: %+v", v)
	}
}

// A date past the retention window that a reservation still keeps in memory has had its log
// deleted: it reads as inexact, and a stop does not vouch for it.
func TestMeterLogInexactPastTheRetentionWindow(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	defer m.close()
	countWithRow(t, m, date)
	reserve(t, m, "d1", OriginUser) // still open: the record stays
	meterNow = func() time.Time { return at(dateAdd(date, meterRetention+1), "10:00") }
	m.adoptNow()
	m.pruneLog()
	if rows := readLogRows(t, date); len(rows) != 0 {
		t.Fatalf("the case under test: the log past the window is deleted, %d rows", len(rows))
	}
	if v := viewOf(t, m, date); !v.LogInexact || v.Defs[0].Sent != 1 {
		t.Fatalf("a date whose log was deleted reads as exact: %+v", v)
	}
	m.stop()
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("a stop vouched for a deleted log: %+v", r)
	}
}

// Counts a record held before any run entry stay unvouched once this run adds its own entry, and
// after it stops cleanly.
func TestMeterLogInexactForCountsWithoutARunEntry(t *testing.T) {
	date := completeDate(t)
	b, err := json.Marshal(meterDay{Date: date, Defs: map[string]*meterDef{"d1": {Origin: OriginUser, Sent: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(meterDir(), date+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	m := startMeter()
	if v := viewOf(t, m, date); !v.LogInexact {
		t.Fatalf("this run's entry hid the counts no run stands for: %+v", v)
	}
	m.close()
	if d := diskDay(t, date); !d.Unlogged || len(d.Runs) != 1 || !d.Runs[0].Logged {
		t.Fatalf("%+v", d)
	}
	m2 := startMeter()
	defer m2.close()
	if v := viewOf(t, m2, date); !v.LogInexact {
		t.Fatalf("after a clean stop: %+v", v)
	}
}

// inexactOnDate is whether the date view flags date, reading one row a page.
func inexactOnDate(t *testing.T, m *meterStore, date string) bool {
	t.Helper()
	v, err := m.viewDate(context.Background(), date, 1, -1)
	if err != nil || v.Day == nil {
		t.Fatalf("%v %+v", err, v)
	}
	return v.Day.LogInexact
}

// A log deleted, restored to an older copy or grown after the clean stop that vouched for it
// (issue #5759) is found when the date is read.
func TestMeterViewDateFlagsALogChangedAfterTheStop(t *testing.T) {
	clock := withMeterHome(t, at("2026-12-01", "10:00"))
	startMeter().stop()
	clock.set(at("2026-12-02", "10:00"))
	date := "2026-12-02"
	m := startMeter()
	countWithRow(t, m, date)
	path := filepath.Join(meterLogDir(), date+".jsonl")
	older, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	countWithRow(t, m, date)
	m.close()
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	clock.set(at("2026-12-03", "10:00"))
	m2 := startMeter()
	defer m2.close()
	if inexactOnDate(t, m2, date) {
		t.Fatal("an untouched log, read a page at a time, reads as inexact")
	}
	for _, c := range []struct {
		name string
		log  []byte
	}{
		{"an older copy", older},
		{"a row too many", append(append([]byte{}, whole...), older...)},
		{"deleted", nil},
	} {
		if c.log == nil {
			err = os.Remove(path)
		} else {
			err = os.WriteFile(path, c.log, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if !inexactOnDate(t, m2, date) {
			t.Errorf("%s: reads as exact", c.name)
		}
	}
}

// Calls still owed their row, and calls counted as left out, do not make the date view flag a date;
// a row gone from the open date does, while one more than counted there may be an append under way.
func TestMeterViewDateAllowsRowsStillOwed(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	defer m.close()
	countWithRow(t, m, date)
	if !m.settle(reserve(t, m, "d1", OriginUser), true, false) {
		t.Fatal("the count was not written")
	}
	if inexactOnDate(t, m, date) {
		t.Fatal("a row not made yet reads as lost")
	}
	m.pendMu.Lock()
	k := pendingKey{date, "d1"}
	m.leftOut[k], m.pending[k] = m.pending[k], nil
	delete(m.pending, k)
	m.pendMu.Unlock()
	if inexactOnDate(t, m, date) {
		t.Fatal("a row a full queue left out reads as lost")
	}
	m.mu.Lock()
	m.writeLeftOutLocked()
	m.mu.Unlock()
	if inexactOnDate(t, m, date) {
		t.Fatal("a row counted as left out reads as lost")
	}
	path := filepath.Join(meterLogDir(), date+".jsonl")
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(append([]byte{}, whole...), whole...), 0o600); err != nil {
		t.Fatal(err)
	}
	if inexactOnDate(t, m, date) {
		t.Fatal("a row past the snapshot of the open date reads as inexact")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !inexactOnDate(t, m, date) {
		t.Fatal("the open date's deleted log reads as exact")
	}
}

// The log bounds a definition's name; the counts are compared under the same bound.
func TestMeterRowsDifferBoundsDefinitionNames(t *testing.T) {
	long := strings.Repeat("d", meterLogToolMax+1)
	day := &MeterViewDay{Closed: true, Defs: []MeterViewDef{{ID: long, Sent: 3, LogOmitted: 1}}}
	if rowsDiffer(day, map[string]int64{boundToolName(long): 2}, map[string]int64{}) {
		t.Fatal("a long definition's rows read as differing")
	}
}

// The comparison is per definition: a row of one definition standing in for another's keeps the
// total and still flags the date.
func TestMeterViewDateComparesRowsPerDefinition(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	countWithRow(t, m, date)
	if !m.settle(reserve(t, m, "d2", OriginUser), true, false) {
		t.Fatal("the count was not written")
	}
	m.finishRowForTest(meterLogRow{Date: date, Def: "d2", Origin: OriginUser, Outcome: outcomeOK})
	waitLogRows(t, date, 2)
	m.close()
	m2 := startMeter()
	defer m2.close()
	if inexactOnDate(t, m2, date) {
		t.Fatal("an untouched log of two definitions reads as inexact")
	}
	path := filepath.Join(meterLogDir(), date+".jsonl")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	swapped := strings.Replace(string(b), `"def":"d1"`, `"def":"d2"`, 1)
	if swapped == string(b) {
		t.Fatalf("no row of d1 in %q", b)
	}
	if err := os.WriteFile(path, []byte(swapped), 0o600); err != nil {
		t.Fatal(err)
	}
	if !inexactOnDate(t, m2, date) {
		t.Fatal("a row moved from one definition to another reads as exact")
	}
}

// Rows written and the date closed between the view's snapshot and its read of the log leave more
// rows than the snapshot counted; that is not a changed log.
func TestMeterViewDateAllowsRowsWrittenDuringTheRead(t *testing.T) {
	clock := withMeterHome(t, at("2026-12-01", "10:00"))
	startMeter().stop()
	clock.set(at("2026-12-02", "10:00"))
	date := "2026-12-02"
	m := startMeter()
	defer m.close()
	if !m.settle(reserve(t, m, "d1", OriginUser), true, false) {
		t.Fatal("the count was not written")
	}
	read := viewReadLog
	t.Cleanup(func() { viewReadLog = read })
	raced := false
	viewReadLog = func(dir, name string, max int64) ([]byte, unix.Stat_t, error) {
		if !raced {
			// The run's first append, so the view reads again and sees every row.
			raced = true
			m.finishRowForTest(meterLogRow{Date: date, Def: "d1", Origin: OriginUser, Outcome: outcomeOK})
			waitLogRows(t, date, 1)
			countWithRow(t, m, date)
			clock.set(at("2026-12-03", "10:00"))
			m.mu.Lock()
			m.advanceLocked()
			m.mu.Unlock()
		}
		return read(dir, name, max)
	}
	v, err := m.viewDate(context.Background(), date, 10, -1)
	if err != nil {
		t.Fatal(err)
	}
	if !raced || v.LogRows != 2 || v.Day == nil || v.Day.Defs[0].Sent != 1 {
		t.Fatalf("the case under test: raced %v, %d rows, %+v", raced, v.LogRows, v.Day)
	}
	if v.Day.LogInexact {
		t.Fatal("rows appended during the read make the date inexact")
	}
}

// A date that opens after the view's snapshot has no owed rows in it, so its counts are not
// compared: a call on it may be waiting for its row.
func TestMeterViewDateSkipsADateOpenedAfterTheSnapshot(t *testing.T) {
	clock := withMeterHome(t, at("2026-12-01", "10:00"))
	startMeter().stop()
	clock.set(at("2026-12-02", "10:00"))
	m := startMeter()
	defer m.close()
	date := "2026-12-03"
	read := meterViewRead
	t.Cleanup(func() { meterViewRead = read })
	meterViewRead = func(s *meterStore, d string) (*meterDay, error) {
		clock.set(at(date, "10:00"))
		if !s.settle(reserve(t, s, "d1", OriginUser), true, false) {
			t.Fatal("the count was not written")
		}
		return read(s, d)
	}
	v, err := m.viewDate(context.Background(), date, 10, -1)
	if err != nil {
		t.Fatal(err)
	}
	if v.Day == nil || len(v.Day.Defs) != 1 || v.Day.Defs[0].Sent != 1 || v.LogRows != 0 {
		t.Fatalf("the case under test: %+v, %d rows", v.Day, v.LogRows)
	}
	if v.Day.LogInexact {
		t.Fatal("a call still waiting for its row makes the date inexact")
	}
}
