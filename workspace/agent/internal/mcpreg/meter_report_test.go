package mcpreg

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// tickTo moves the clock and advances the open date, as the meter's ticker does.
func tickTo(m *meterStore, clock *meterClock, ts time.Time) {
	clock.set(ts)
	m.mu.Lock()
	m.advanceLocked()
	m.mu.Unlock()
}

func reportDates(rep MeterReport) []string {
	out := []string{}
	for _, d := range rep.Days {
		out = append(out, d.Date)
	}
	return out
}

func reportDay(t *testing.T, rep MeterReport, date string) MeterReportDay {
	t.Helper()
	for _, d := range rep.Days {
		if d.Date == date {
			return d
		}
	}
	t.Fatalf("no %s in the report: %v", date, reportDates(rep))
	return MeterReportDay{}
}

func TestMeterReportTenantTotalsAndClosure(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	r := reserve(t, m, "t1", OriginTenant)
	m.settle(r, true, false)
	r = reserve(t, m, "t1", OriginTenant)
	m.settle(r, false, true)
	r = reserve(t, m, "u1", OriginUser)
	m.settle(r, true, false)
	m.mu.Lock()
	m.days["2027-01-10"].def("t1", "").Limited = 3
	m.writeLocked(m.days["2027-01-10"], "")
	m.mu.Unlock()

	clock.set(at("2027-01-11", "23:59"))
	late := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-12", "00:05"))

	rep, err := m.report(context.Background(), m.run, "")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Open != "2027-01-12" || rep.Run != m.run {
		t.Fatalf("open %s run %s", rep.Open, rep.Run)
	}
	d10 := reportDay(t, rep, "2027-01-10")
	if !d10.Closed || !d10.Partial {
		t.Fatalf("the first date is closed, and partial because metering began after it opened: %+v", d10)
	}
	if len(d10.Defs) != 1 || d10.Defs[0] != (MeterReportDef{ID: "t1", Sent: 2, Assumed: 1, Limited: 3}) {
		t.Fatalf("only the tenant definition, with its totals: %+v", d10.Defs)
	}
	if d11 := reportDay(t, rep, "2027-01-11"); d11.Closed || len(d11.Defs) != 1 || d11.Defs[0].Sent != 0 {
		t.Fatalf("a date with an open reservation is open, and the reservation is not reported: %+v", d11)
	}
	if d12 := reportDay(t, rep, "2027-01-12"); d12.Closed {
		t.Fatalf("the open date is open: %+v", d12)
	}
	if rep.Cursor != "2027-01-11" {
		t.Fatalf("the cursor waits at the earliest date that may still change: %s", rep.Cursor)
	}

	m.settle(late, true, false)
	rep, _ = m.report(context.Background(), m.run, rep.Cursor)
	if got := reportDates(rep); len(got) != 2 || got[0] != "2027-01-11" {
		t.Fatalf("the cursor bounds the report: %v", got)
	}
	if d11 := reportDay(t, rep, "2027-01-11"); !d11.Closed || d11.Defs[0].Sent != 1 {
		t.Fatalf("settled, the date closes: %+v", d11)
	}
	if rep.Cursor != "2027-01-12" {
		t.Fatalf("cursor %s", rep.Cursor)
	}
}

func TestMeterReportCursorBelongsToItsRun(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	clock.set(at("2027-01-12", "12:00"))
	m.stop()
	m.seal()

	// A start after a run that did not end cleanly may mark older dates partial: a cursor from
	// the last run must not hide them.
	m2 := startMeter()
	if rep, _ := m2.report(context.Background(), m2.run, "2027-01-12"); len(rep.Days) != 1 {
		t.Fatalf("this run's cursor bounds the report: %v", reportDates(rep))
	}
	rep, _ := m2.report(context.Background(), m.run, "2027-01-12")
	// 2027-01-11 has no record: nothing was metered under it, so it is left out, never zero.
	if got := reportDates(rep); len(got) != 2 || got[0] != "2027-01-10" {
		t.Fatalf("another run's cursor gets the whole window: %v", got)
	}
}

func TestMeterReportHoldsTheCursorAtAnUnreadableRecord(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	clock.set(at("2027-01-11", "12:00"))
	r := reserve(t, m, "t1", OriginTenant)
	m.settle(r, true, false)
	if err := os.WriteFile(filepath.Join(meterDir(), "2027-01-10.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := m.report(context.Background(), m.run, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := reportDates(rep); len(got) != 1 || got[0] != "2027-01-11" {
		t.Fatalf("an unreadable record is not reported: %v", got)
	}
	if rep.Cursor != "2027-01-10" {
		t.Fatalf("an unreadable record holds the cursor until it is dealt with: %s", rep.Cursor)
	}
}

func TestHandleMeterReport(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	call := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		HandleMeterReport(w, httptest.NewRequest(http.MethodGet, "/workspace/mcp-calls"+query, nil))
		return w
	}
	if w := call(""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no relay, no counter: %d %s", w.Code, w.Body)
	}
	m := openMeter()
	t.Cleanup(func() { closeMeter(m) })
	if w := call("?since=2027-1-1"); w.Code != http.StatusBadRequest {
		t.Fatalf("a malformed since: %d", w.Code)
	}
	w := call("?since=2027-01-10&run=x")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var rep MeterReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Run != m.run || rep.Open != "2027-01-10" || rep.Cursor != "2027-01-10" || len(rep.Days) != 1 {
		t.Fatalf("%+v", rep)
	}
	closeMeter(m)
	if w := call(""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a closed counter: %d", w.Code)
	}
}

// A user-registered definition's reservation across midnight changes nothing in the report: the
// date closes and the cursor moves as if it were not there.
func TestMeterReportIgnoresUserReservations(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "23:59"))
	m := startMeter()
	r := reserve(t, m, "t1", OriginTenant)
	m.settle(r, true, false)
	late := reserve(t, m, "u1", OriginUser)
	tickTo(m, clock, at("2027-01-11", "00:05"))
	before, _ := m.report(context.Background(), m.run, "")
	m.settle(late, true, false)
	after, _ := m.report(context.Background(), m.run, "")
	if d := reportDay(t, before, "2027-01-10"); !d.Closed || len(d.Defs) != 1 {
		t.Fatalf("a user definition's open call kept the date open: %+v", d)
	}
	if before.Cursor != "2027-01-11" || after.Cursor != before.Cursor {
		t.Fatalf("the cursor moved with a user definition's call: %s then %s", before.Cursor, after.Cursor)
	}
	b, _ := json.Marshal(before.Days)
	a, _ := json.Marshal(after.Days)
	if string(a) != string(b) {
		t.Fatalf("settling a user definition's call changed the report:\n%s\n%s", b, a)
	}
}

// A run that ended without its end mark leaves its dates partial at the next start; a cursor
// from that run does not hide an older date the CP had already seen closed and complete.
func TestMeterReportAfterAnUncleanRunMarksPastDatesPartial(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	clock.set(at("2027-01-11", "12:00"))
	r := reserve(t, m, "t1", OriginTenant)
	m.settle(r, true, false)
	tickTo(m, clock, at("2027-01-12", "12:00"))
	rep, _ := m.report(context.Background(), m.run, "")
	if d := reportDay(t, rep, "2027-01-11"); !d.Closed || d.Partial || rep.Cursor != "2027-01-12" {
		t.Fatalf("before the crash: %+v cursor %s", d, rep.Cursor)
	}
	m.seal() // a crash: no end mark is written

	m2 := startMeter()
	rep, _ = m2.report(context.Background(), m.run, rep.Cursor)
	if d := reportDay(t, rep, "2027-01-11"); !d.Closed || !d.Partial || len(d.Defs) != 1 || d.Defs[0].Sent != 1 {
		t.Fatalf("the recovered date is reported again, now partial: %+v", d)
	}
}

// Reading closed dates from disk never holds the meter's lock: a slow home volume does not stop
// the relay from taking and settling reservations.
func TestMeterReportReadsClosedDatesOutsideTheLock(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	r := reserve(t, m, "t1", OriginTenant)
	m.settle(r, true, false)
	clock.set(at("2027-01-11", "12:00"))
	m.mu.Lock()
	m.advanceLocked()
	m.mu.Unlock()

	entered, release := make(chan struct{}), make(chan struct{})
	old := meterReportRead
	meterReportRead = func(m *meterStore, date string) (*meterDay, error) {
		if date == "2027-01-10" {
			close(entered)
			<-release
		}
		return old(m, date)
	}
	t.Cleanup(func() { meterReportRead = old })
	done := make(chan MeterReport)
	go func() {
		rep, _ := m.report(context.Background(), m.run, "")
		done <- rep
	}()
	<-entered
	reserved := make(chan struct{})
	go func() {
		r := reserve(t, m, "t1", OriginTenant)
		m.settle(r, true, false)
		close(reserved)
	}()
	select {
	case <-reserved:
	case <-time.After(5 * time.Second):
		t.Fatal("a reservation waited on the report's disk read")
	}
	close(release)
	rep := <-done
	if d := reportDay(t, rep, "2027-01-10"); !d.Closed || d.Defs[0].Sent != 1 {
		t.Fatalf("%+v", d)
	}
}

func TestMeterReportStopsWhenTheCallerGoesAway(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	clock.set(at("2027-01-11", "12:00"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.report(ctx, m.run, ""); err == nil {
		t.Fatal("a cancelled report answered")
	}
}

// A date whose tenant reservation stays open past the retention window is reported on its own:
// the window's dates keep being collected meanwhile, and once it closes its final state is
// reported on every pull for meterOwedDays, so an answer the CP lost is sent again.
func TestMeterReportOwesADateOlderThanTheWindow(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	hung := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-14", "12:00"))
	r := reserve(t, m, "t1", OriginTenant)
	m.settle(r, true, false)
	rep, _ := m.report(context.Background(), m.run, "")
	if d := reportDay(t, rep, "2027-01-10"); d.Closed {
		t.Fatalf("the old date is still open: %+v", d)
	}
	if d := reportDay(t, rep, "2027-01-14"); d.Defs[0].Sent != 1 || rep.Cursor != "2027-01-14" {
		t.Fatalf("the old open date must not hold today's collection: %+v cursor %s", d, rep.Cursor)
	}
	m.settle(hung, true, false)
	tickTo(m, clock, at("2027-01-15", "12:00")) // prunes what is past the window
	for i := 0; i < 2; i++ {                    // the first answer is lost; the same pull again gets the same state
		rep, _ = m.report(context.Background(), m.run, "2027-01-14")
		if d := reportDay(t, rep, "2027-01-10"); !d.Closed || len(d.Defs) != 1 || d.Defs[0].Sent != 1 {
			t.Fatalf("pull %d, the final state of the old date: %+v", i, d)
		}
	}
	tickTo(m, clock, at("2027-01-23", "12:00"))
	rep, _ = m.report(context.Background(), m.run, rep.Cursor)
	if got := reportDates(rep); len(got) == 0 || got[0] == "2027-01-10" {
		t.Fatalf("still reported after meterOwedDays: %v", got)
	}
	tickTo(m, clock, at("2027-01-24", "12:00"))
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-10.json")); !os.IsNotExist(err) {
		t.Fatalf("the old record was kept after it stopped being owed: %v", err)
	}
}

// One report at a time: a read stuck on disk does not have later pulls pile up behind it, and a
// caller that goes away during the read gets no answer built from half of it.
func TestMeterReportOneAtATimeAndCancelled(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	tickTo(m, clock, at("2027-01-11", "12:00"))
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	old := meterReportRead
	meterReportRead = func(m *meterStore, date string) (*meterDay, error) {
		if date == "2027-01-10" {
			close(entered)
			<-release
			cancel()
		}
		return old(m, date)
	}
	t.Cleanup(func() { meterReportRead = old })
	done := make(chan error)
	go func() {
		_, err := m.report(ctx, m.run, "")
		done <- err
	}()
	<-entered
	if _, err := m.report(context.Background(), m.run, ""); err != errMeterBusy {
		t.Fatalf("a second report while one reads: %v", err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("a report whose caller went away answered")
	}
	meterReportRead = old
	if _, err := m.report(context.Background(), m.run, ""); err != nil {
		t.Fatalf("the slot was not given back: %v", err)
	}
}

// While the last run's records wait for their recovery the cursor stays at the window's start, and
// the report leaves the recovery (file I/O under the meter's lock) to the relay and the ticker.
func TestMeterReportHoldsTheCursorWhileRecoveryWaits(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	tickTo(m, clock, at("2027-01-11", "12:00"))
	m.mu.Lock()
	m.needRecover = true
	m.mu.Unlock()
	rep, _ := m.report(context.Background(), m.run, "")
	if rep.Cursor != dateAdd("2027-01-11", -meterRetention) {
		t.Fatalf("cursor %s", rep.Cursor)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.needRecover {
		t.Fatal("the report ran the recovery itself")
	}
}

// A date that leaves the window with a tenant reservation open is owed whether or not a report saw
// it so: settled before any pull, its final state is still reported; and with no pull after that,
// it is dropped, record included, meterOwedDays after it closed.
func TestMeterReportOwesADateSettledBeforeAnyPull(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	hung := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-14", "12:00"))
	m.settle(hung, true, false)
	tickTo(m, clock, at("2027-01-15", "12:00"))
	rep, _ := m.report(context.Background(), m.run, "2027-01-15")
	if d := reportDay(t, rep, "2027-01-10"); !d.Closed || len(d.Defs) != 1 || d.Defs[0].Sent != 1 {
		t.Fatalf("the final state of a date settled before any pull: %+v", d)
	}
	tickTo(m, clock, at("2027-01-22", "12:00"))
	m.mu.Lock()
	owed, kept := len(m.owed), m.days["2027-01-10"] != nil
	m.mu.Unlock()
	if owed != 0 || kept {
		t.Fatalf("still owed %d, in memory %v, past meterOwedDays with no pull", owed, kept)
	}
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-10.json")); !os.IsNotExist(err) {
		t.Fatalf("the record of a date no longer owed was kept: %v", err)
	}
}

// However many dates are owed, a report carries at most meterOwedMax of them, so the window's
// dates are still collected, and every owed date's final state goes out in turn.
func TestMeterReportBoundsTheOwedDates(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	start := at("2027-01-01", "12:00")
	clock := withMeterHome(t, start)
	m := startMeter()
	n := meterOwedMax + 10
	var hung []meterResv
	for i := 0; i < n; i++ {
		tickTo(m, clock, start.AddDate(0, 0, i))
		hung = append(hung, reserve(t, m, "t1", OriginTenant))
	}
	tickTo(m, clock, start.AddDate(0, 0, n+3))
	today := m.open
	m.settle(reserve(t, m, "t1", OriginTenant), true, false)
	rep, _ := m.report(context.Background(), m.run, "")
	if len(rep.Days) > meterOwedMax+meterRetention+1 {
		t.Fatalf("a report of %d dates", len(rep.Days))
	}
	if d := reportDay(t, rep, today); d.Defs[0].Sent != 1 || rep.Cursor != today {
		t.Fatalf("today under %d owed dates: %+v cursor %s", n, d, rep.Cursor)
	}
	for _, r := range hung {
		m.settle(r, true, false)
	}
	final := map[string]bool{}
	for pull := 0; pull < 2; pull++ {
		rep, _ = m.report(context.Background(), m.run, today)
		if len(rep.Days) > meterOwedMax+meterRetention+1 {
			t.Fatalf("pull %d, a report of %d dates", pull, len(rep.Days))
		}
		for _, d := range rep.Days {
			if d.Date < today && d.Closed && len(d.Defs) == 1 && d.Defs[0].Sent == 1 {
				final[d.Date] = true
			}
		}
	}
	if len(final) < n {
		t.Fatalf("final states reported in two pulls: %d of %d", len(final), n)
	}
}

// The last tenant reservation of the window's oldest date settling between the last pull and the
// tick that moves the date out: its final state is still reported after the tick, and the date
// is reported once, not twice, while it is in the window.
func TestMeterReportOwesTheOldestDateSettledBeforeItLeaves(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	hung := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-12", "23:55"))
	rep, _ := m.report(context.Background(), m.run, "")
	if d := reportDay(t, rep, "2027-01-10"); d.Closed || rep.Cursor != "2027-01-10" {
		t.Fatalf("the oldest date while open: %+v cursor %s", d, rep.Cursor)
	}
	m.settle(hung, true, false)
	rep, _ = m.report(context.Background(), m.run, rep.Cursor)
	if n := len(reportDates(rep)); n != len(uniq(reportDates(rep))) {
		t.Fatalf("a date reported twice: %v", reportDates(rep))
	}
	since := "2027-01-10" // the CP lost that answer: its cursor stays here
	tickTo(m, clock, at("2027-01-13", "00:01"))
	rep, _ = m.report(context.Background(), m.run, since)
	if d := reportDay(t, rep, "2027-01-10"); !d.Closed || len(d.Defs) != 1 || d.Defs[0].Sent != 1 {
		t.Fatalf("the final state of the date that left the window: %+v", d)
	}
}

func uniq(xs []string) map[string]bool {
	out := map[string]bool{}
	for _, x := range xs {
		out[x] = true
	}
	return out
}
