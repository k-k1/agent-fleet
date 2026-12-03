package mcpreg

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func viewDates(v MeterView) []string {
	out := []string{}
	for _, d := range v.Days {
		out = append(out, d.Date)
	}
	return out
}

func viewDef(t *testing.T, d MeterViewDay, id string) MeterViewDef {
	t.Helper()
	for _, dd := range d.Defs {
		if dd.ID == id {
			return dd
		}
	}
	t.Fatalf("no %s on %s: %+v", id, d.Date, d.Defs)
	return MeterViewDef{}
}

// The member sees every definition, their own included, newest date first, with what is still
// under way and where the count may fall short.
func TestMeterViewShowsEveryDefinitionNewestFirst(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	m.settle(reserve(t, m, "t1", OriginTenant), true, false)
	m.settle(reserve(t, m, "u1", OriginUser), false, true)
	m.mu.Lock()
	d := m.days["2027-01-10"]
	d.def("u1", "").Unclassifiable = 2
	d.def("u1", "").Partial = true
	d.def("u1", "").LogOmitted = 4
	d.Exact = []string{"t1"} // as if t1 were metered write-ahead under every unclean run
	m.writeLocked(d, "")
	m.mu.Unlock()

	tickTo(m, clock, at("2027-01-12", "10:00"))
	open := reserve(t, m, "u1", OriginUser)

	v, err := m.view(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v.Open != "2027-01-12" || v.TimeZone != "UTC" {
		t.Fatalf("open %s zone %s", v.Open, v.TimeZone)
	}
	// 2027-01-11 has no record: nothing was metered under it, so it is left out, never zero.
	if got := viewDates(v); strings.Join(got, ",") != "2027-01-12,2027-01-10" {
		t.Fatalf("newest first, only dates with a record: %v", got)
	}
	d12, d10 := v.Days[0], v.Days[1]
	if d12.Closed || viewDef(t, d12, "u1").Unsettled != 1 {
		t.Fatalf("the open date, with the call under way: %+v", d12)
	}
	if !d10.Closed || !d10.Partial || strings.Join(d10.Exact, ",") != "t1" {
		t.Fatalf("a passed date, partial but for its write-ahead definition: %+v", d10)
	}
	if got := viewDef(t, d10, "t1"); got != (MeterViewDef{ID: "t1", Origin: OriginTenant, Sent: 1}) {
		t.Fatalf("the write-ahead definition is not partial: %+v", got)
	}
	if got := viewDef(t, d10, "u1"); got != (MeterViewDef{ID: "u1", Origin: OriginUser, Sent: 1, Assumed: 1, Unclassifiable: 2, LogOmitted: 4, Partial: true}) {
		t.Fatalf("the member's own definition, with everything its record holds: %+v", got)
	}
	m.settle(open, true, false)
}

// The view never holds the meter's lock while it reads a record from disk: a member reading their
// history cannot hold up a tool call.
func TestMeterViewReadsOutsideTheLock(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	m.settle(reserve(t, m, "u1", OriginUser), true, false)
	tickTo(m, clock, at("2027-01-11", "12:00"))
	m.mu.Lock()
	m.evictLocked("2027-01-10")
	m.mu.Unlock()

	reading, release := make(chan struct{}), make(chan struct{})
	old := meterReportRead
	meterReportRead = func(m *meterStore, date string) (*meterDay, error) {
		if date == "2027-01-10" {
			close(reading)
			<-release
		}
		return old(m, date)
	}
	t.Cleanup(func() { meterReportRead = old })

	done := make(chan MeterView)
	go func() {
		v, _ := m.view(context.Background())
		done <- v
	}()
	<-reading
	admitted := make(chan struct{})
	go func() {
		m.settle(reserve(t, m, "u1", OriginUser), true, false)
		close(admitted)
	}()
	select {
	case <-admitted:
	case <-time.After(5 * time.Second):
		t.Fatal("a tool call waited on the view's read")
	}
	close(release)
	if v := <-done; strings.Join(viewDates(v), ",") != "2027-01-11,2027-01-10" {
		t.Fatalf("%v", viewDates(v))
	}
}

func logRowAt(date, def, tool, caller, session, outcome string, n int) meterLogRow {
	return meterLogRow{
		Time: at(date, "10:00").Add(time.Duration(n) * time.Minute), Date: date, Def: def, Origin: OriginUser,
		Tool: tool, Caller: caller, Session: session, Outcome: outcome,
	}
}

// One date in detail: the record, the log grouped by definition, tool, caller and outcome, and
// the rows newest first, a page at a time. A line that is not a row of that date is skipped, and
// a last line still being written is not a row.
func TestMeterViewDateGroupsAndPagesRows(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	date := "2027-01-10"
	for i := range 3 {
		m.logCall(logRowAt(date, "d1", "search", callerSessionKind, "s1", outcomeOK, i))
	}
	m.logCall(logRowAt(date, "d1", "search", callerSessionKind, "s1", outcomeToolError, 3))
	m.logCall(logRowAt(date, "d2", "send", callerAssistant, "", outcomeUnknown, 4))
	f, err := os.OpenFile(filepath.Join(meterLogDir(), date+".jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := json.Marshal(logRowAt("2027-01-09", "d1", "x", "", "", outcomeOK, 0))
	fmt.Fprintf(f, "not json\n%s\n", other)
	last, _ := json.Marshal(logRowAt(date, "d1", "late", "", "", outcomeOK, 9))
	f.Write(last[:len(last)/2])
	f.Close()

	v, err := m.viewDate(context.Background(), date, 2, -1)
	if err != nil {
		t.Fatal(err)
	}
	if v.Date != date || v.Open != date || v.Day == nil || v.LogRows != 7 {
		t.Fatalf("%+v", v)
	}
	if len(v.Breakdown) != 3 || v.Breakdown[0].Calls != 3 || v.Breakdown[0].Tool != "search" || v.Breakdown[0].Outcome != outcomeOK ||
		v.Breakdown[0].Session != "s1" || v.Breakdown[1].Def != "d1" || v.Breakdown[2].Caller != callerAssistant {
		t.Fatalf("grouped, largest first: %+v", v.Breakdown)
	}
	// The two lines that are not rows sit at the end; the page skips them.
	if len(v.Rows) != 2 || v.Rows[0].Def != "d2" || v.Rows[1].Outcome != outcomeToolError || v.Next == nil || *v.Next != 3 {
		t.Fatalf("newest first, then the place to go on from: %+v next %v", v.Rows, v.Next)
	}
	v, _ = m.viewDate(context.Background(), date, 2, *v.Next)
	if len(v.Rows) != 2 || v.Next == nil || *v.Next != 1 {
		t.Fatalf("second page: %+v next %v", v.Rows, v.Next)
	}
	v, _ = m.viewDate(context.Background(), date, 2, *v.Next)
	if len(v.Rows) != 1 || v.Next != nil {
		t.Fatalf("last page: %+v next %v", v.Rows, v.Next)
	}

	// Only lines that are not rows left before the page: it is the last one.
	row, _ := json.Marshal(logRowAt("2027-01-07", "d1", "x", "", "", outcomeOK, 0))
	os.WriteFile(filepath.Join(meterLogDir(), "2027-01-07.jsonl"), append([]byte("garbage\n{}\n"), append(row, '\n')...), 0o600)
	v, err = m.viewDate(context.Background(), "2027-01-07", 1, -1)
	if err != nil || len(v.Rows) != 1 || v.Next != nil || v.LogRows != 3 {
		t.Fatalf("%+v next %v: %v", v.Rows, v.Next, err)
	}

	// A date with neither a record nor a log is empty, not an error.
	v, err = m.viewDate(context.Background(), "2027-01-05", 10, -1)
	if err != nil || v.Day != nil || v.LogRows != 0 || len(v.Rows) != 0 || len(v.Breakdown) != 0 || v.Next != nil {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestMeterViewDateKeepsTheLargestGroups(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	old := meterViewGroupsMax
	meterViewGroupsMax = 2
	t.Cleanup(func() { meterViewGroupsMax = old })
	m := startMeter()
	date := "2027-01-10"
	n := 0
	for tool, calls := range map[string]int{"a": 3, "b": 2, "c": 1, "d": 1} {
		for range calls {
			m.logCall(logRowAt(date, "d1", tool, "", "", outcomeOK, n))
			n++
		}
	}
	v, err := m.viewDate(context.Background(), date, 1, -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Breakdown) != 2 || v.Breakdown[0].Tool != "a" || v.Breakdown[1].Tool != "b" || v.BreakdownOmitted != 2 {
		t.Fatalf("%+v omitted %d", v.Breakdown, v.BreakdownOmitted)
	}
}

// The log is the member's own to edit: the view reads only a regular file in it, follows no link
// and never blocks on a FIFO.
func TestMeterViewDateReadsOnlyARegularFile(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	if err := os.MkdirAll(meterLogDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	row, _ := json.Marshal(logRowAt("2027-01-08", "d1", "x", "", "", outcomeOK, 0))
	os.WriteFile(secret, append(row, '\n'), 0o600)
	if err := os.Symlink(secret, filepath.Join(meterLogDir(), "2027-01-08.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(meterLogDir(), "2027-01-09.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, date := range []string{"2027-01-08", "2027-01-09"} {
		done := make(chan error, 1)
		go func() {
			_, err := m.viewDate(context.Background(), date, 10, -1)
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s: read through a link or a FIFO", date)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the view blocked", date)
		}
	}
}

func TestHandleMeterView(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	get := func(target string) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /usage/mcp-calls", HandleMeterView)
		mux.HandleFunc("GET /usage/mcp-calls/{date}", HandleMeterViewDate)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		return w
	}
	if w := get("/usage/mcp-calls"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no relay, no counter: %d %s", w.Code, w.Body)
	}
	if w := get("/usage/mcp-calls/2027-01-10"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no relay, no counter: %d %s", w.Code, w.Body)
	}
	m := openMeter()
	t.Cleanup(func() { closeMeter(m) })
	m.settle(reserve(t, m, "u1", OriginUser), true, false)
	for _, bad := range []string{"/usage/mcp-calls/2027-1-10", "/usage/mcp-calls/2027-01-10?limit=0", "/usage/mcp-calls/2027-01-10?limit=x", "/usage/mcp-calls/2027-01-10?before=-1"} {
		if w := get(bad); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, w.Code)
		}
	}
	w := get("/usage/mcp-calls")
	var v MeterView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v.Days) != 1 || v.Days[0].Defs[0].Sent != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = get("/usage/mcp-calls/2027-01-10?limit=100000&before=0")
	var vd MeterViewDate
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &vd) != nil || vd.Day == nil || vd.Rows == nil || vd.Breakdown == nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	closeMeter(m)
	if w := get("/usage/mcp-calls"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a closed counter: %d", w.Code)
	}
}
