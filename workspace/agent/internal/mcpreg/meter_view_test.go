package mcpreg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	old := meterViewRead
	meterViewRead = func(m *meterStore, date string) (*meterDay, error) {
		if date == "2027-01-10" {
			close(reading)
			<-release
		}
		return old(m, date)
	}
	t.Cleanup(func() { meterViewRead = old })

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
	// A later run reads what an earlier one left: this run only hides what it has in flight.
	m.stop()
	m = startMeter()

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

// A record the view cannot read is shown as unreadable, never left out, and a record turned into
// a FIFO or a link is not followed or waited on.
func TestMeterViewShowsAnUnreadableRecordWithoutBlocking(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-07", "12:00"))
	m := startMeter()
	for _, day := range []string{"2027-01-08", "2027-01-09", "2027-01-10"} {
		tickTo(m, clock, at(day, "12:00"))
		m.settle(reserve(t, m, "u1", OriginUser), true, false)
	}
	tickTo(m, clock, at("2027-01-11", "12:00"))
	m.mu.Lock()
	for _, day := range []string{"2027-01-07", "2027-01-08", "2027-01-09", "2027-01-10"} {
		m.evictLocked(day)
	}
	m.mu.Unlock()
	os.WriteFile(filepath.Join(meterDir(), "2027-01-08.json"), []byte("{not a record"), 0o600)
	os.Remove(filepath.Join(meterDir(), "2027-01-09.json"))
	if err := unix.Mkfifo(filepath.Join(meterDir(), "2027-01-09.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(meterDir(), "2027-01-10.json")
	moved := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.Rename(real, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, real); err != nil {
		t.Fatal(err)
	}
	done := make(chan MeterView, 1)
	go func() {
		v, _ := m.view(context.Background())
		done <- v
	}()
	var v MeterView
	select {
	case v = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the view blocked on a FIFO")
	}
	if got := strings.Join(viewDates(v), ","); got != "2027-01-11,2027-01-10,2027-01-09,2027-01-08,2027-01-07" {
		t.Fatalf("every metered date stays listed: %s", got)
	}
	for _, d := range v.Days[1:4] {
		if !d.Unreadable || len(d.Defs) != 0 {
			t.Fatalf("%s is shown as unreadable, with no counts: %+v", d.Date, d)
		}
	}
	if v.Days[4].Unreadable {
		t.Fatalf("a readable record: %+v", v.Days[4])
	}
	vd, err := m.viewDate(context.Background(), "2027-01-08", 10, -1)
	if err != nil || vd.Day == nil || !vd.Day.Unreadable {
		t.Fatalf("%+v %v", vd.Day, err)
	}
}

// A page holds at most meterViewRowsMax rows, whatever limit asks for, and next goes on from it.
func TestHandleMeterViewDateBoundsThePage(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	old := meterViewRowsMax
	meterViewRowsMax = 3
	t.Cleanup(func() { meterViewRowsMax = old })
	m := openMeter()
	t.Cleanup(func() { closeMeter(m) })
	for i := range 5 {
		m.logCall(logRowAt("2027-01-10", "d1", "x", "", "", outcomeOK, i))
	}
	get := func(target string) MeterViewDate {
		w := httptest.NewRecorder()
		mux := http.NewServeMux()
		mux.HandleFunc("GET /usage/mcp-calls/{date}", HandleMeterViewDate)
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		var v MeterViewDate
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return v
	}
	v := get("/usage/mcp-calls/2027-01-10?limit=100000")
	if len(v.Rows) != 3 || v.Next == nil || *v.Next != 2 {
		t.Fatalf("%d rows, next %v", len(v.Rows), v.Next)
	}
	v = get(fmt.Sprintf("/usage/mcp-calls/2027-01-10?limit=100000&before=%d", *v.Next))
	if len(v.Rows) != 2 || v.Next != nil {
		t.Fatalf("%d rows, next %v", len(v.Rows), v.Next)
	}
}

// A log larger than any writer makes is read only to its bounds, in one pass, and says so; a
// file of nothing but line breaks costs no row.
func TestMeterViewDateReadsALogOnlyToItsBounds(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	oldRows, oldBytes := meterLogMaxRows, meterLogMaxBytes
	t.Cleanup(func() { meterLogMaxRows, meterLogMaxBytes = oldRows, oldBytes })
	m := startMeter()
	date := "2027-01-10"
	for i := range 5 {
		m.logCall(logRowAt(date, "d1", "x", "", "", outcomeOK, i))
	}
	meterLogMaxRows = 3
	v, err := m.viewDate(context.Background(), date, 10, -1)
	if err != nil || !v.LogIncomplete || len(v.Rows) != 3 || v.Breakdown[0].Calls != 3 {
		t.Fatalf("past the row bound: %+v %v", v, err)
	}
	meterLogMaxRows = oldRows

	os.WriteFile(filepath.Join(meterLogDir(), "2027-01-09.jsonl"), bytes.Repeat([]byte("\n"), 4096), 0o600)
	meterLogMaxBytes = 1000
	v, err = m.viewDate(context.Background(), "2027-01-09", 10, -1)
	if err != nil || !v.LogIncomplete || v.LogRows != 1000 || len(v.Rows) != 0 || len(v.Breakdown) != 0 {
		t.Fatalf("past the byte bound: incomplete %v lines %d rows %d %v", v.LogIncomplete, v.LogRows, len(v.Rows), err)
	}
}

// A row whose close fails is taken back and counted as left out: the view never shows it, not
// even while the write is still under way.
func TestMeterViewDateHidesARowAFailedCloseTakesBack(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	date := "2027-01-10"
	m.logCall(logRowAt(date, "d1", "kept", "", "", outcomeOK, 0))
	// The next run has appended nothing yet when its first row goes out.
	m.stop()
	m = startMeter()

	written, release := make(chan struct{}), make(chan struct{})
	old := logFileClose
	logFileClose = func(f *os.File) error {
		close(written)
		<-release
		f.Close()
		return errors.New("write-back failed")
	}
	t.Cleanup(func() { logFileClose = old })
	done := make(chan struct{})
	go func() {
		m.logCall(logRowAt(date, "d1", "lost", "", "", outcomeOK, 1))
		close(done)
	}()
	<-written
	if b, _ := os.ReadFile(filepath.Join(meterLogDir(), date+".jsonl")); bytes.Count(b, []byte("\n")) != 2 {
		t.Fatalf("the second row is in the file while its close is held: %q", b)
	}
	v, err := m.viewDate(context.Background(), date, 10, -1)
	if err != nil || len(v.Rows) != 1 || v.Rows[0].Tool != "kept" || v.LogRows != 1 {
		t.Fatalf("a row in flight is shown: %+v %v", v.Rows, err)
	}
	close(release)
	<-done
	v, err = m.viewDate(context.Background(), date, 10, -1)
	if err != nil || len(v.Rows) != 1 || v.Rows[0].Tool != "kept" || v.Day == nil || v.Day.Defs[0].LogOmitted != 1 {
		t.Fatalf("a row taken back is shown: %+v %+v %v", v.Rows, v.Day, err)
	}
}

// Every slot still reading: a view waits a bounded time and is answered 503.
func TestHandleMeterViewIsBusyWhileEverySlotReads(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	oldWait := meterViewWait
	meterViewWait = 50 * time.Millisecond
	t.Cleanup(func() { meterViewWait = oldWait })
	m := openMeter()
	t.Cleanup(func() { closeMeter(m) })
	for range cap(meterViewSlots) {
		meterViewSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for range cap(meterViewSlots) {
			<-meterViewSlots
		}
	})
	w := httptest.NewRecorder()
	HandleMeterView(w, httptest.NewRequest(http.MethodGet, "/usage/mcp-calls", nil))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "busy") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// holdLogFileClose makes the next close of a log file wait for release, after its line is written,
// and then fail; later closes are untouched. written is closed once the line is in the file.
func holdLogFileClose(t *testing.T) (written, release chan struct{}) {
	t.Helper()
	return holdLogFileCloseThen(t, errors.New("write-back failed"))
}

// holdLogFileCloseThen is holdLogFileClose whose held close answers fail (nil: it succeeds).
func holdLogFileCloseThen(t *testing.T, fail error) (written, release chan struct{}) {
	t.Helper()
	written, release = make(chan struct{}), make(chan struct{})
	old := logFileClose
	var once bool
	logFileClose = func(f *os.File) error {
		if once {
			return old(f)
		}
		once = true
		close(written)
		<-release
		if fail == nil {
			return old(f)
		}
		f.Close()
		return fail
	}
	t.Cleanup(func() { logFileClose = old })
	return written, release
}

// A view that read a line still in flight never shows it, even when that line is then taken back
// and another append of the same date succeeds before the view goes on.
func TestMeterViewDateHidesALineTakenBackWhileItReads(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	date := "2027-01-10"
	written, releaseClose := holdLogFileClose(t)
	aDone := make(chan struct{})
	go func() {
		m.logCall(logRowAt(date, "d1", "aaaa", "", "", outcomeOK, 0))
		close(aDone)
	}()
	<-written

	read, resume := make(chan struct{}), make(chan struct{})
	old := viewReadLog
	reads := 0
	viewReadLog = func(dir, name string, max int64) ([]byte, unix.Stat_t, error) {
		b, st, err := old(dir, name, max)
		if reads++; reads > 1 {
			return b, st, err
		}
		close(read)
		<-resume
		return b, st, err
	}
	t.Cleanup(func() { viewReadLog = old })
	got := make(chan MeterViewDate, 1)
	go func() {
		v, _ := m.viewDate(context.Background(), date, 10, -1)
		got <- v
	}()
	<-read
	close(releaseClose) // A fails and is taken back
	<-aDone
	m.logCall(logRowAt(date, "d1", "bbbbbbbb", "", "", outcomeOK, 1)) // B succeeds, longer than A
	close(resume)
	if v := <-got; len(v.Rows) != 1 || v.Rows[0].Tool != "bbbbbbbb" || len(v.Breakdown) != 1 {
		t.Fatalf("a line taken back is shown: %+v", v.Rows)
	}
	viewReadLog = old
	if v, _ := m.viewDate(context.Background(), date, 10, -1); len(v.Rows) != 1 || v.Rows[0].Tool != "bbbbbbbb" {
		t.Fatalf("%+v", v.Rows)
	}
}

// An append that begins while a view reads a file this run had not written yet makes the view
// read again, and the line in flight is not shown.
func TestMeterViewDateReadsAgainWhenAnAppendBegins(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	date := "2027-01-10"
	m.logCall(logRowAt(date, "d1", "kept", "", "", outcomeOK, 0))
	m.stop()
	m = startMeter() // this run has published nothing for the date

	written, releaseClose := holdLogFileClose(t)
	aDone := make(chan struct{})
	old := viewReadLog
	reads := 0
	viewReadLog = func(dir, name string, max int64) ([]byte, unix.Stat_t, error) {
		if reads++; reads == 1 {
			go func() {
				m.logCall(logRowAt(date, "d1", "lost", "", "", outcomeOK, 1))
				close(aDone)
			}()
			<-written
		}
		return old(dir, name, max)
	}
	t.Cleanup(func() { viewReadLog = old })
	v, err := m.viewDate(context.Background(), date, 10, -1)
	if err != nil || reads != 2 || len(v.Rows) != 1 || v.Rows[0].Tool != "kept" {
		t.Fatalf("%d reads, %+v %v", reads, v.Rows, err)
	}
	close(releaseClose)
	<-aDone
}

// A day's log put in place of the one this run appends to is read whole, even while an append to
// the old file is in flight: what this run published applies to its own file only.
func TestMeterViewDateReadsAReplacedLogWhole(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	date := "2027-01-10"
	m.logCall(logRowAt(date, "d1", "x", "", "", outcomeOK, 0))
	written, releaseClose := holdLogFileClose(t)
	aDone := make(chan struct{})
	go func() {
		m.logCall(logRowAt(date, "d1", "in-flight", "", "", outcomeOK, 1))
		close(aDone)
	}()
	<-written
	defer func() { close(releaseClose); <-aDone }()
	var restored []byte
	for i := range 4 {
		b, _ := json.Marshal(logRowAt(date, "d1", "restored", "", "", outcomeOK, i))
		restored = append(append(restored, b...), '\n')
	}
	tmp := filepath.Join(meterLogDir(), "restore.tmp")
	os.WriteFile(tmp, restored, 0o600)
	if err := os.Rename(tmp, filepath.Join(meterLogDir(), date+".jsonl")); err != nil {
		t.Fatal(err)
	}
	v, err := m.viewDate(context.Background(), date, 10, -1)
	if err != nil || len(v.Rows) != 4 || v.Rows[0].Tool != "restored" || v.LogIncomplete {
		t.Fatalf("%+v %v", v.Rows, err)
	}
}

// A counter directory that cannot be opened fails the view: no date is shown as unreadable when
// whether it was metered is not known.
func TestMeterViewFailsWhenTheDirectoryCannotBeOpened(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := openMeter()
	t.Cleanup(func() { closeMeter(m) })
	m.settle(reserve(t, m, "u1", OriginUser), true, false)
	tickTo(m, clock, at("2027-01-11", "12:00"))
	if err := os.Rename(meterDir(), meterDir()+".moved"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(meterDir(), []byte("not a directory"), 0o600)
	if _, err := m.view(context.Background()); !errors.Is(err, errViewDir) {
		t.Fatalf("the view: %v", err)
	}
	if _, err := m.viewDate(context.Background(), "2027-01-10", 10, -1); !errors.Is(err, errViewDir) {
		t.Fatalf("a date: %v", err)
	}
	w := httptest.NewRecorder()
	HandleMeterView(w, httptest.NewRequest(http.MethodGet, "/usage/mcp-calls", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// The open date is held in memory and still answers.
	if _, err := m.viewDate(context.Background(), "2027-01-11", 10, -1); err != nil {
		t.Fatalf("the open date: %v", err)
	}
}

// A view that began after rows were written for good, and read a line an append began meanwhile,
// never shows that line once it is taken back: the next append reads the file again (a new
// epoch), and the view reads again too.
func TestMeterViewDateKeepsWhatWasWrittenWhenItBegan(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	date := "2027-01-10"
	m.logCall(logRowAt(date, "d1", "kept", "", "", outcomeOK, 0))
	written, releaseClose := holdLogFileClose(t)
	aDone := make(chan struct{})
	old := viewReadLog
	reads := 0
	viewReadLog = func(dir, name string, max int64) ([]byte, unix.Stat_t, error) {
		if reads++; reads > 1 {
			return old(dir, name, max)
		}
		go func() {
			m.logCall(logRowAt(date, "d1", "aaaa", "", "", outcomeOK, 1))
			close(aDone)
		}()
		<-written
		b, st, err := old(dir, name, max)
		close(releaseClose) // A fails and is taken back
		<-aDone
		m.logCall(logRowAt(date, "d1", "bbbbbbbb", "", "", outcomeOK, 2))
		return b, st, err
	}
	t.Cleanup(func() { viewReadLog = old })
	v, err := m.viewDate(context.Background(), date, 10, -1)
	if err != nil || reads != 2 || len(v.Rows) != 2 || v.Rows[0].Tool != "bbbbbbbb" || v.Rows[1].Tool != "kept" {
		t.Fatalf("%d reads: %+v %v", reads, v.Rows, err)
	}
}

// A log cut short in place, the same file, is no longer bounded by the size published before: the
// writer reads it again (a new epoch), and a view that straddles it reads again rather than show a
// line still in flight.
func TestMeterViewDateReadsAgainWhenTheLogIsCutInPlace(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	date := "2027-01-10"
	for i := range 3 {
		m.logCall(logRowAt(date, "d1", "before", "", "", outcomeOK, i))
	}
	path := filepath.Join(meterLogDir(), date+".jsonl")
	written, releaseClose := holdLogFileCloseThen(t, nil)
	aDone := make(chan struct{})
	old := viewReadLog
	reads := 0
	viewReadLog = func(dir, name string, max int64) ([]byte, unix.Stat_t, error) {
		if reads++; reads == 1 {
			if err := os.Truncate(path, 0); err != nil {
				t.Error(err)
			}
			go func() {
				m.logCall(logRowAt(date, "d1", "in-flight", "", "", outcomeOK, 3))
				close(aDone)
			}()
			<-written
		}
		return old(dir, name, max)
	}
	t.Cleanup(func() { viewReadLog = old })
	v, err := m.viewDate(context.Background(), date, 10, -1)
	if err != nil || reads != 2 || len(v.Rows) != 0 {
		t.Fatalf("%d reads: %+v %v", reads, v.Rows, err)
	}
	close(releaseClose)
	<-aDone
	viewReadLog = old
	if v, _ := m.viewDate(context.Background(), date, 10, -1); len(v.Rows) != 1 || v.Rows[0].Tool != "in-flight" {
		t.Fatalf("written for good: %+v", v.Rows)
	}
}

// A counter directory whose names cannot be looked up fails the view; a record that is there and
// cannot be read is listed as unreadable.
func TestMeterViewTellsAnUnsearchableDirectoryFromAnUnreadableRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads whatever the permissions say")
	}
	clock := withMeterHome(t, at("2027-01-09", "12:00"))
	m := startMeter()
	m.settle(reserve(t, m, "u1", OriginUser), true, false)
	tickTo(m, clock, at("2027-01-10", "12:00"))
	m.settle(reserve(t, m, "u1", OriginUser), true, false)
	tickTo(m, clock, at("2027-01-11", "12:00"))
	m.mu.Lock()
	m.evictLocked("2027-01-09")
	m.evictLocked("2027-01-10")
	m.mu.Unlock()
	t.Cleanup(func() { os.Chmod(meterDir(), 0o700) })

	if err := os.Chmod(filepath.Join(meterDir(), "2027-01-10.json"), 0); err != nil {
		t.Fatal(err)
	}
	v, err := m.view(context.Background())
	if err != nil || strings.Join(viewDates(v), ",") != "2027-01-11,2027-01-10,2027-01-09" || !v.Days[1].Unreadable || v.Days[2].Unreadable {
		t.Fatalf("%+v %v", v.Days, err)
	}

	if err := os.Chmod(meterDir(), 0o600); err != nil { // listable, not searchable
		t.Fatal(err)
	}
	if _, err := m.view(context.Background()); !errors.Is(err, errViewDir) {
		t.Fatalf("the view: %v", err)
	}
	if _, err := m.viewDate(context.Background(), "2027-01-05", 10, -1); !errors.Is(err, errViewDir) {
		t.Fatalf("a date never metered: %v", err)
	}
}

// A line whose close and take-back both failed stays hidden from the view and is cut before the
// file is read again: read as it is, it would come back as a row of a call counted as left out.
func TestMeterLogCutsALineItCouldNotTakeBackBeforeReadingAgain(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	defer m.close()
	date := "2027-01-10"
	m.logCall(logRowAt(date, "d1", "kept", "", "", outcomeOK, 0))

	oldClose, oldTrunc := logFileClose, logTruncate
	t.Cleanup(func() { logFileClose, logTruncate = oldClose, oldTrunc })
	logFileClose = func(f *os.File) error { _ = f.Close(); return errors.New("write-back failed") }
	logTruncate = func(*os.File, int64) error { return errors.New("truncate failed") }
	m.logCall(logRowAt(date, "d1", "lost", "", "", outcomeOK, 1))
	logFileClose = oldClose

	file := filepath.Join(meterLogDir(), date+".jsonl")
	lines := func() int {
		b, _ := os.ReadFile(file)
		return bytes.Count(b, []byte("\n"))
	}
	if n := lines(); n != 2 {
		t.Fatalf("the line that could not be taken back is not in the file: %d lines", n)
	}
	check := func(when string, rows int, omitted int64) {
		t.Helper()
		v, err := m.viewDate(context.Background(), date, 10, -1)
		if err != nil || len(v.Rows) != rows || v.Day == nil || v.Day.Defs[0].LogOmitted != omitted {
			t.Fatalf("%s: rows %d want %d, %+v %v", when, len(v.Rows), rows, v.Day, err)
		}
		for _, r := range v.Rows {
			if r.Tool == "lost" {
				t.Fatalf("%s: a row counted as left out is shown", when)
			}
		}
	}
	check("after the failed take-back", 1, 1)

	// The take-back fails again: the row is left out and the file is not read, so not appended to.
	m.logCall(logRowAt(date, "d1", "later", "", "", outcomeOK, 2))
	if n := lines(); n != 2 {
		t.Fatalf("a row was appended behind a line not taken back: %d lines", n)
	}
	check("while the take-back keeps failing", 1, 2)

	logTruncate = oldTrunc
	m.logCall(logRowAt(date, "d1", "after", "", "", outcomeOK, 3))
	if n := lines(); n != 2 {
		t.Fatalf("after the take-back: %d lines, want the kept row and the new one", n)
	}
	v, err := m.viewDate(context.Background(), date, 10, -1)
	if err != nil || len(v.Rows) != 2 || v.LogRows != 2 || v.Day.Defs[0].LogOmitted != 2 {
		t.Fatalf("after the take-back: %+v %+v %v", v.Rows, v.Day, err)
	}
	for _, r := range v.Rows {
		if r.Tool != "kept" && r.Tool != "after" {
			t.Fatalf("a row that was left out is shown: %q", r.Tool)
		}
	}
}

// leaveALineBehind appends a row to date's file whose close and take-back both fail, so its line
// stays in the file; the truncate hook is left failing and restored on cleanup.
func leaveALineBehind(t *testing.T, m *meterStore, row meterLogRow) {
	t.Helper()
	oldClose, oldTrunc := logFileClose, logTruncate
	t.Cleanup(func() { logFileClose, logTruncate = oldClose, oldTrunc })
	logFileClose = func(f *os.File) error { _ = f.Close(); return errors.New("write-back failed") }
	logTruncate = func(*os.File, int64) error { return errors.New("truncate failed") }
	m.logCall(row)
	logFileClose = oldClose
}

// A file restored over the one written (same dev and ino, past the size to cut back to) is not cut
// by the next append: only the line the failed append wrote is taken back.
func TestMeterLogDoesNotCutAFileRestoredOverTheOneWritten(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	defer m.close()
	date := "2027-01-10"
	m.logCall(logRowAt(date, "d1", "kept", "", "", outcomeOK, 0))
	leaveALineBehind(t, m, logRowAt(date, "d1", "lost", "", "", outcomeOK, 1))

	file := filepath.Join(meterLogDir(), date+".jsonl")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// The same length, other content, written in place (the same inode, as a restore over the
	// file does): the size alone cannot tell it from the line left behind.
	if err := os.WriteFile(file, bytes.Replace(b, []byte("lost"), []byte("rest"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	logTruncate = (*os.File).Truncate
	m.logCall(logRowAt(date, "d1", "after", "", "", outcomeOK, 5))
	rows := readLogRows(t, date)
	if len(rows) != 3 || rows[1].Tool != "rest" || rows[2].Tool != "after" {
		t.Fatalf("the restored file was cut or not appended to: %+v", rows)
	}
}

// What a failed take-back left behind is dropped with the date's log when the date leaves the
// retention window, even though nothing was appended to that date since.
func TestMeterLogDropsAFailedTakeBackWithItsDate(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	defer m.close()
	date := "2027-01-10"
	leaveALineBehind(t, m, logRowAt(date, "d1", "lost", "", "", outcomeOK, 0))
	m.logMu.Lock()
	pending := len(m.logTakeBack)
	m.logMu.Unlock()
	if pending != 1 {
		t.Fatalf("no record of the line left behind: %d", pending)
	}
	clock.set(at(dateAdd(date, meterRetention+1), "12:00"))
	m.mu.Lock()
	m.advanceLocked()
	m.mu.Unlock()
	m.pruneLog()
	m.logMu.Lock()
	pending = len(m.logTakeBack)
	m.logMu.Unlock()
	if pending != 0 {
		t.Fatalf("the record outlived its date's log: %d", pending)
	}
}

// While a record cannot be read it is listed as unreadable, not as a complete empty date, and
// its counts are back once it can be read.
func TestMeterViewShowsAnUnreadStartAsUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	clock := withMeterHome(t, at("2027-01-09", "08:00"))
	startMeter().stop()
	clock.set(at("2027-01-10", "08:00"))
	m := startMeter()
	m.settle(reserve(t, m, "u1", OriginUser), true, false)
	m.stop()
	m.seal()
	p := filepath.Join(meterDir(), "2027-01-10.json")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
	m2 := startMeter()
	v, err := m2.view(context.Background())
	if err != nil || len(v.Days) == 0 || v.Days[0].Date != "2027-01-10" || !v.Days[0].Unreadable || len(v.Days[0].Defs) != 0 {
		t.Fatalf("an unread date is shown as unreadable: %+v %v", v.Days, err)
	}
	vd, err := m2.viewDate(context.Background(), "2027-01-10", 10, -1)
	if err != nil || vd.Day == nil || !vd.Day.Unreadable {
		t.Fatalf("%+v %v", vd.Day, err)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	m2.settle(reserve(t, m2, "u1", OriginUser), true, false)
	v, err = m2.view(context.Background())
	if err != nil || v.Days[0].Unreadable || len(v.Days[0].Defs) != 1 || v.Days[0].Defs[0].Sent != 2 {
		t.Fatalf("the original counts are back: %+v %v", v.Days[0], err)
	}
}
