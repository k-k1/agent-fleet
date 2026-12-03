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
	clock.set(at("2027-01-12", "00:05"))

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
	clock.set(at("2027-01-11", "00:05"))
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
	clock.set(at("2027-01-12", "12:00"))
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

// A date that waited past the retention window for its reservation is still reported, and its
// record is not pruned before the report that hands out a later cursor.
func TestMeterReportKeepsADateOlderThanTheWindowUntilCollected(t *testing.T) {
	old := meterRetention
	meterRetention = 2
	t.Cleanup(func() { meterRetention = old })
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	hung := reserve(t, m, "t1", OriginTenant)
	advance := func(date string) {
		clock.set(at(date, "12:00"))
		m.mu.Lock()
		m.advanceLocked()
		m.mu.Unlock()
	}
	advance("2027-01-14")
	rep, _ := m.report(context.Background(), m.run, "")
	if d := reportDay(t, rep, "2027-01-10"); d.Closed || rep.Cursor != "2027-01-10" {
		t.Fatalf("an open date older than the window: %+v cursor %s", d, rep.Cursor)
	}
	m.settle(hung, true, false)
	advance("2027-01-15") // prunes what is past the window, except from the cursor on
	rep, _ = m.report(context.Background(), m.run, rep.Cursor)
	d := reportDay(t, rep, "2027-01-10")
	if !d.Closed || len(d.Defs) != 1 || d.Defs[0].Sent != 1 {
		t.Fatalf("the final state of the old date: %+v", d)
	}
	if rep.Cursor != "2027-01-15" {
		t.Fatalf("cursor %s", rep.Cursor)
	}
	// Collected: the next advance prunes it.
	advance("2027-01-16")
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-10.json")); !os.IsNotExist(err) {
		t.Fatalf("the collected old record was kept: %v", err)
	}
}

func TestMeterReportHoldsTheCursorWhileRecoveryWaits(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	clock.set(at("2027-01-11", "12:00"))
	// A directory that can be written by name but not listed: the recovery cannot finish.
	if err := os.Chmod(meterDir(), 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(meterDir(), 0o700) })
	m.mu.Lock()
	m.needRecover = true
	m.mu.Unlock()
	rep, _ := m.report(context.Background(), m.run, "")
	if rep.Cursor != dateAdd("2027-01-11", -meterRetention) {
		t.Fatalf("cursor %s", rep.Cursor)
	}
}
