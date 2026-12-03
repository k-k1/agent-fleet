package mcpreg

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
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

	rep, err := m.report(m.run, "")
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
	rep, _ = m.report(m.run, rep.Cursor)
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
	if rep, _ := m2.report(m2.run, "2027-01-12"); len(rep.Days) != 1 {
		t.Fatalf("this run's cursor bounds the report: %v", reportDates(rep))
	}
	rep, _ := m2.report(m.run, "2027-01-12")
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
	rep, err := m.report(m.run, "")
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
