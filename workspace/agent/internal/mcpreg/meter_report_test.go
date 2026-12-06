package mcpreg

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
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
// reported on every pull until the CP confirms it stored it, and for meterOwedDays after it closed,
// so an answer the CP lost is sent again.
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
	// Past meterOwedDays with no confirmation (every pull's fold failed): still reported.
	tickTo(m, clock, at("2027-01-23", "12:00"))
	rep, _ = m.report(context.Background(), m.run, rep.Cursor)
	reportDay(t, rep, "2027-01-10")
	if _, err := m.applyCollected(MeterCollected{Run: m.run, Days: []MeterCollectedDay{}, Owed: []string{"2027-01-10"}}); err != nil {
		t.Fatal(err)
	}
	tickTo(m, clock, at("2027-01-24", "12:00"))
	rep, _ = m.report(context.Background(), m.run, rep.Cursor)
	if got := reportDates(rep); len(got) == 0 || got[0] == "2027-01-10" {
		t.Fatalf("still reported after meterOwedDays and the CP's confirmation: %v", got)
	}
	tickTo(m, clock, at("2027-01-25", "12:00"))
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
// it so: settled before any pull, its final state is still reported; and with no confirmation from
// the CP (a CP that predates it), it is dropped, record included, meterOwedUnconfirmedDays after
// it closed.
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
	owed := len(m.owed)
	m.mu.Unlock()
	if owed != 1 {
		t.Fatalf("an unconfirmed date was dropped after meterOwedDays: owed %d", owed)
	}
	tickTo(m, clock, at("2027-04-15", "12:00")) // closed 2027-01-14, + meterOwedUnconfirmedDays + 1
	m.mu.Lock()
	owed, kept := len(m.owed), m.days["2027-01-10"] != nil
	m.mu.Unlock()
	if owed != 0 || kept {
		t.Fatalf("still owed %d, in memory %v, past meterOwedUnconfirmedDays", owed, kept)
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

// An owed date the CP has not confirmed survives a restart, state.json lost included: its record
// carries the mark, is neither pruned nor forgotten, and the next run keeps reporting its final
// state. A confirmation survives a restart too, and a restart past the expiry drops the date.
func TestMeterOwedDateSurvivesARestart(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	hung := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-14", "12:00"))
	m.settle(hung, true, false)
	tickTo(m, clock, at("2027-01-15", "12:00"))
	m.stop()
	m.seal()

	clock.set(at("2027-01-16", "12:00"))
	if err := os.Remove(filepath.Join(meterDir(), "state.json")); err != nil {
		t.Fatal(err)
	}
	m2 := startMeter()
	rep, _ := m2.report(context.Background(), m2.run, "")
	if d := reportDay(t, rep, "2027-01-10"); !d.Closed || len(d.Defs) != 1 || d.Defs[0].Sent != 1 {
		t.Fatalf("the owed date after a restart: %+v", d)
	}
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-10.json")); err != nil {
		t.Fatalf("the owed date's record was pruned at the start: %v", err)
	}
	// Confirmed, it expires meterOwedDays after it closed (2027-01-14), and the confirmation
	// survives a restart too.
	if _, err := m2.applyCollected(MeterCollected{Run: m2.run, Days: []MeterCollectedDay{}, Owed: []string{"2027-01-10"}}); err != nil {
		t.Fatal(err)
	}
	m2.stop()
	m2.seal()
	clock.set(at("2027-01-21", "12:00"))
	m3 := startMeter()
	m3.mu.Lock()
	o := m3.owed["2027-01-10"]
	m3.mu.Unlock()
	if o == nil || !o.confirmed || o.closed != "2027-01-14" {
		t.Fatalf("the owed date after a second restart: %+v", o)
	}
	m3.stop()
	m3.seal()
	// Stopped across its expiry (closed 2027-01-14 + meterOwedDays): the start drops it, record
	// included, before any report.
	clock.set(at("2027-01-25", "12:00"))
	m4 := startMeter()
	m4.mu.Lock()
	n := len(m4.owed)
	m4.mu.Unlock()
	if n != 0 {
		t.Fatalf("a confirmed date was kept past meterOwedDays by a start: %d owed", n)
	}
	rep, _ = m4.report(context.Background(), m4.run, "")
	if got := uniq(reportDates(rep)); got["2027-01-10"] {
		t.Fatalf("an expired date reported: %v", reportDates(rep))
	}
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-10.json")); !os.IsNotExist(err) {
		t.Fatalf("an expired date's record was kept: %v", err)
	}
}

// An unconfirmed owed date is dropped by a start past meterOwedUnconfirmedDays too.
func TestMeterStartDropsAnUnconfirmedDatePastItsBound(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	hung := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-14", "12:00"))
	m.settle(hung, true, false)
	m.stop()
	m.seal()
	clock.set(at("2027-04-15", "12:00"))
	m2 := startMeter()
	m2.mu.Lock()
	n := len(m2.owed)
	m2.mu.Unlock()
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-10.json")); n != 0 || !os.IsNotExist(err) {
		t.Fatalf("owed %d, record %v, past meterOwedUnconfirmedDays", n, err)
	}
}

// The window's oldest date, whose last tenant reservation settles there, is owed across a restart
// on the same day: the start keeps it although the window still holds it, and once the tick moves
// it out its final state is still reported.
func TestMeterOwedOnTheWindowsFirstDateSurvivesARestart(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	settled := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-12", "12:00"))
	m.settle(settled, true, false) // 2027-01-10 is the window's first date
	m.stop()
	m.seal()

	m2 := startMeter() // same day
	m2.stop()
	m2.seal()
	clock.set(at("2027-01-13", "12:00"))
	m3 := startMeter()
	rep, _ := m3.report(context.Background(), m3.run, "2027-01-13")
	if d := reportDay(t, rep, "2027-01-10"); !d.Closed || len(d.Defs) != 1 || d.Defs[0].Sent != 1 {
		t.Fatalf("the boundary date settled before the restart: %+v", d)
	}
}

// A start whose recovery closes a hung call on the window's first date owes that date: the next
// day's start, with no pull between, still reports its final state.
func TestMeterRecoveryOnTheWindowsFirstDateOwesIt(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	reserve(t, m, "t1", OriginTenant) // left open: the recovery closes it
	tickTo(m, clock, at("2027-01-11", "12:00"))
	m.stop()
	m.seal()

	clock.set(at("2027-01-12", "12:00")) // 2027-01-10 is the window's first date
	m2 := startMeter()
	if mk := diskDay(t, "2027-01-10").Owed; mk == nil || mk.Closed != "2027-01-12" {
		t.Fatalf("the recovered record's owed mark: %+v", mk)
	}
	m2.stop()
	m2.seal()
	clock.set(at("2027-01-13", "12:00"))
	m3 := startMeter()
	rep, _ := m3.report(context.Background(), m3.run, "2027-01-13")
	if d := reportDay(t, rep, "2027-01-10"); !d.Closed || len(d.Defs) != 1 || d.Defs[0].Assumed != 1 {
		t.Fatalf("the boundary date the recovery closed: %+v", d)
	}
}

// A start whose directory cannot be listed recovers only the dates state.json knows. Until the
// listing works, nothing is pruned: a record past the window it has not read yet may be owed.
func TestMeterPruneWaitsForTheRecovery(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	reserve(t, m, "t1", OriginTenant) // in the window when the process dies
	m.seal()

	clock.set(at("2027-01-20", "12:00"))
	m2 := startMeter()
	m2.mu.Lock()
	defer m2.mu.Unlock()
	// As if the start's listing had failed and the old date were not in state.json.
	m2.needRecover = true
	delete(m2.owed, "2027-01-10")
	delete(m2.days, "2027-01-10")
	m2.pruneLocked()
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-10.json")); err != nil {
		t.Fatalf("pruned before the recovery: %v", err)
	}
	m2.flushDirtyLocked()
	if o := m2.owed["2027-01-10"]; o == nil || o.closed == "" {
		t.Fatalf("the late recovery did not owe the date: %+v", o)
	}
}

// An owed record that cannot be read at the start, nor moved aside, is neither reported nor
// confirmed from what this run holds alone; once it can be read, its own counts are reported and
// a confirmation is taken.
func TestMeterOwedDateWaitsForItsUnreadRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	hung := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-14", "12:00"))
	m.settle(hung, true, false)
	m.stop()
	m.seal()

	rec := filepath.Join(meterDir(), "2027-01-10.json")
	if err := os.Chmod(rec, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(meterDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(meterDir(), 0o700); _ = os.Chmod(rec, 0o600) })
	clock.set(at("2027-01-15", "12:00"))
	m2 := startMeter()
	m2.mu.Lock()
	unread := m2.unread["2027-01-10"]
	m2.mu.Unlock()
	if !unread {
		t.Fatal("the record was read or moved aside: the test does not reach the unread case")
	}
	rep, _ := m2.report(context.Background(), m2.run, "")
	if got := uniq(reportDates(rep)); got["2027-01-10"] {
		t.Fatalf("an unread owed date reported: %+v", reportDay(t, rep, "2027-01-10"))
	}
	if _, err := m2.applyCollected(MeterCollected{Run: m2.run, Days: []MeterCollectedDay{}, Owed: []string{"2027-01-10"}}); err == nil {
		t.Log("written") // the dirty record cannot be written yet either way
	}
	m2.mu.Lock()
	o := m2.owed["2027-01-10"]
	m2.mu.Unlock()
	if o == nil || o.confirmed || o.closed != "" {
		t.Fatalf("an unread owed date (not closed: its expiry waits for the record): %+v", o)
	}

	_ = os.Chmod(meterDir(), 0o700)
	_ = os.Chmod(rec, 0o600)
	if _, err := m2.applyCollected(MeterCollected{Run: m2.run, Days: []MeterCollectedDay{}}); err != nil {
		t.Fatal(err)
	}
	rep, _ = m2.report(context.Background(), m2.run, "")
	if d := reportDay(t, rep, "2027-01-10"); !d.Closed || len(d.Defs) != 1 || d.Defs[0].Sent != 1 {
		t.Fatalf("the owed date once read: %+v", d)
	}
	if _, err := m2.applyCollected(MeterCollected{Run: m2.run, Days: []MeterCollectedDay{}, Owed: []string{"2027-01-10"}}); err != nil {
		t.Fatal(err)
	}
	m2.mu.Lock()
	defer m2.mu.Unlock()
	if o := m2.owed["2027-01-10"]; o == nil || !o.confirmed {
		t.Fatalf("not confirmed once read: %+v", o)
	}
}

// A restart that closes an owed date's hung call as assumed (the process died with it open) owes
// the changed final state: it is reported closed with the assumed call, not pruned with it. A date
// that was still in the window when the last run died and is past it now is owed the same way.
func TestMeterRestartOwesADateItsRecoveryClosed(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-05", "12:00"))
	m := startMeter()
	reserve(t, m, "t1", OriginTenant) // owed (still open) when the process dies
	tickTo(m, clock, at("2027-01-09", "12:00"))
	reserve(t, m, "t1", OriginTenant) // in the window when the process dies, past it at the start
	reserve(t, m, "u1", OriginUser)   // a user definition's date alone is never reported
	tickTo(m, clock, at("2027-01-10", "12:00"))
	reserve(t, m, "u1", OriginUser)
	m.seal()
	m.mu.Lock()
	saved := len(m.owed)
	m.mu.Unlock()
	if saved != 1 {
		t.Fatalf("owed %d dates before the restart, want 1", saved)
	}

	clock.set(at("2027-01-20", "12:00"))
	m2 := startMeter()
	rep, _ := m2.report(context.Background(), m2.run, "")
	for _, date := range []string{"2027-01-05", "2027-01-09"} {
		d := reportDay(t, rep, date)
		if !d.Closed || len(d.Defs) != 1 || d.Defs[0].Sent != 1 || d.Defs[0].Assumed != 1 {
			t.Fatalf("%s after the recovery: %+v", date, d)
		}
	}
	m2.mu.Lock()
	_, user := m2.owed["2027-01-10"]
	n := len(m2.owed)
	m2.mu.Unlock()
	if n != 2 || user {
		t.Fatalf("owed %d dates (2027-01-10 among them: %v), want the two with a tenant definition", n, user)
	}
}

// Owed-date paging follows what the CP stored: a date the CP has not confirmed goes before every
// confirmed one, so pulls whose folds failed on one page do not let that page expire unstored.
func TestMeterReportOwedPagingFollowsConfirmation(t *testing.T) {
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
	for _, r := range hung {
		m.settle(r, true, false)
	}
	today := m.open
	owedOf := func(rep MeterReport) []string {
		var out []string
		for _, d := range rep.Days {
			if d.Date < dateAdd(today, -meterRetention) {
				out = append(out, d.Date)
			}
		}
		return out
	}
	// The first page's fold fails: nothing is confirmed. The second page is stored and confirmed.
	first, _ := m.report(context.Background(), m.run, today)
	second, _ := m.report(context.Background(), m.run, today)
	if _, err := m.applyCollected(MeterCollected{Run: m.run, Days: []MeterCollectedDay{}, Owed: owedOf(second)}); err != nil {
		t.Fatal(err)
	}
	confirmed := uniq(owedOf(second))
	third, _ := m.report(context.Background(), m.run, today)
	got := uniq(owedOf(third))
	for _, date := range owedOf(first) {
		if !confirmed[date] && !got[date] {
			t.Fatalf("%s, never stored, was left out for a confirmed date: %v", date, owedOf(third))
		}
	}
	// Past meterOwedDays, only the confirmed ones expire.
	tickTo(m, clock, start.AddDate(0, 0, n+3+meterOwedDays+1))
	m.mu.Lock()
	defer m.mu.Unlock()
	for date := range m.owed {
		if confirmed[date] {
			t.Fatalf("confirmed %s kept past meterOwedDays", date)
		}
	}
	if len(m.owed) != n-len(confirmed) {
		t.Fatalf("owed %d, want the %d unconfirmed", len(m.owed), n-len(confirmed))
	}
}

// The hand-back's owed dates are bounded like its dates, and confirm only a closed owed date, in an
// answer to this run's report.
func TestMeterCollectedConfirmsOnlyClosedOwedDates(t *testing.T) {
	c := MeterCollected{Owed: make([]string, meterCollectedDays+1)}
	if c.check() == nil {
		t.Fatal("an unbounded owed list was taken")
	}
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	hung := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-14", "12:00"))
	if _, err := m.applyCollected(MeterCollected{Run: m.run, Days: []MeterCollectedDay{}, Owed: []string{"2027-01-10", "2027-01-13"}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if o := m.owed["2027-01-10"]; o == nil || o.confirmed {
		t.Fatalf("an open owed date was confirmed: %+v", o)
	}
	if m.owed["2027-01-13"] != nil {
		t.Fatal("a date that is not owed was made owed")
	}
	// Closed, it is confirmed by an answer to this run's report only.
	m.mu.Unlock()
	m.settle(hung, true, false)
	if _, err := m.applyCollected(MeterCollected{Run: "another-run", Days: []MeterCollectedDay{}, Owed: []string{"2027-01-10"}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if o := m.owed["2027-01-10"]; o == nil || o.confirmed {
		t.Fatalf("another run's answer confirmed %+v", o)
	}
	m.mu.Unlock()
	if _, err := m.applyCollected(MeterCollected{Run: m.run, Days: []MeterCollectedDay{}, Owed: []string{"2027-01-10"}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if o := m.owed["2027-01-10"]; o == nil || !o.confirmed {
		t.Fatalf("this run's answer did not confirm %+v", o)
	}
}

// The recovery marks a record before the window owed in the same write that closes its hung call,
// so a stop before anything else is written still owes the date at the next start.
func TestMeterRecoveryMarksOwedInTheSameWrite(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	withMeterHome(t, at("2027-01-20", "12:00"))
	m := startMeter()
	d := &meterDay{Date: "2027-01-10", Defs: map[string]*meterDef{
		"t1": {Origin: OriginTenant, Open: map[string]string{"dead-1": resvWriting}},
	}, Runs: []meterRun{{ID: "dead", Ended: true}}}
	b, _ := json.Marshal(d)
	if err := os.WriteFile(filepath.Join(meterDir(), "2027-01-10.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.recoverLocked([]string{"2027-01-10"}, "2027-01-18")
	m.mu.Unlock()
	got := diskDay(t, "2027-01-10")
	if got.Owed == nil || got.Defs["t1"].Assumed != 1 {
		t.Fatalf("the recovered record: owed %+v, %+v", got.Owed, got.Defs["t1"])
	}
}

// A record that cannot be read while its date is in the window, and is read again only after the
// date left it, is owed once read: the reconciliation that closes its hung call owes the date in
// the same write, and its final state is reported, not pruned.
func TestMeterReconcileOwesADateThatLeftTheWindowUnread(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	reserve(t, m, "t1", OriginTenant) // left open: the reconciliation closes it
	tickTo(m, clock, at("2027-01-11", "12:00"))
	m.stop()
	m.seal()

	rec := filepath.Join(meterDir(), "2027-01-10.json")
	if err := os.Chmod(rec, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(meterDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(meterDir(), 0o700); _ = os.Chmod(rec, 0o600) })
	m2 := startMeter() // 2027-01-10 is in the window
	m2.mu.Lock()
	unread := m2.unread["2027-01-10"]
	m2.mu.Unlock()
	if !unread {
		t.Fatal("the record was read or moved aside: the test does not reach the unread case")
	}
	tickTo(m2, clock, at("2027-01-14", "12:00")) // it leaves the window unread
	_ = os.Chmod(meterDir(), 0o700)
	_ = os.Chmod(rec, 0o600)
	if _, err := m2.applyCollected(MeterCollected{Run: m2.run, Days: []MeterCollectedDay{}}); err != nil {
		t.Fatal(err)
	}
	if mk := diskDay(t, "2027-01-10").Owed; mk == nil || mk.Closed != "2027-01-14" {
		t.Fatalf("the reconciled record's owed mark: %+v", mk)
	}
	tickTo(m2, clock, at("2027-01-15", "12:00"))
	rep, _ := m2.report(context.Background(), m2.run, "2027-01-15")
	if d := reportDay(t, rep, "2027-01-10"); !d.Closed || len(d.Defs) != 1 || d.Defs[0].Assumed != 1 {
		t.Fatalf("the reconciled date: %+v", d)
	}
}

// A start reads the clock once: one that crosses midnight takes the open date from the same read
// that decided which recovered records are marked owed.
func TestMeterStartReadsTheClockOnce(t *testing.T) {
	withMeterHome(t, at("2027-01-12", "23:59"))
	var mu sync.Mutex
	calls := 0
	old := meterNow
	meterNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return at("2027-01-12", "23:59")
		}
		return at("2027-01-13", "00:01")
	}
	t.Cleanup(func() { meterNow = old })
	m := startMeter()
	m.mu.Lock()
	open := m.open
	m.mu.Unlock()
	if open != "2027-01-12" {
		t.Fatalf("open date %s, from a second read of the clock", open)
	}
}

// A confirmed owed date whose record cannot be read at the start keeps its stored Closed and
// Confirmed once the record can be read: the placeholder owed state held while it is unread
// must not replace them.
func TestMeterOwedDateKeepsItsStoredStateAcrossAnUnreadStart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	hung := reserve(t, m, "t1", OriginTenant)
	tickTo(m, clock, at("2027-01-14", "12:00"))
	m.settle(hung, true, false)
	tickTo(m, clock, at("2027-01-15", "12:00"))
	m.stop()
	m.seal()
	clock.set(at("2027-01-16", "12:00"))
	m2 := startMeter()
	if _, err := m2.applyCollected(MeterCollected{Run: m2.run, Days: []MeterCollectedDay{}, Owed: []string{"2027-01-10"}}); err != nil {
		t.Fatal(err)
	}
	m2.stop()
	m2.seal()

	rec := filepath.Join(meterDir(), "2027-01-10.json")
	if err := os.Chmod(rec, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(rec, 0o600) })
	clock.set(at("2027-01-21", "12:00"))
	m3 := startMeter()
	m3.mu.Lock()
	unread := m3.unread["2027-01-10"]
	m3.mu.Unlock()
	if !unread {
		t.Fatal("the test does not reach the unread case")
	}
	if err := os.Chmod(rec, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m3.applyCollected(MeterCollected{Run: m3.run, Days: []MeterCollectedDay{}}); err != nil {
		t.Fatal(err)
	}
	m3.mu.Lock()
	o := m3.owed["2027-01-10"]
	m3.mu.Unlock()
	if o == nil || !o.confirmed || o.closed != "2027-01-14" {
		t.Fatalf("the stored state was replaced: %+v", o)
	}
	if d := diskDay(t, "2027-01-10"); d.Owed == nil || !d.Owed.Confirmed || d.Owed.Closed != "2027-01-14" {
		t.Fatalf("the stored state on disk: %+v", d.Owed)
	}
}
