package mcpreg

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

// revDef is limitDef carrying the CP's revision rev.
func revDef(id string, n, rev int64) ServerDef {
	d := limitDef(id, n)
	d.Revision = rev
	return d
}

func adoptedOf(t *testing.T, m *meterStore) map[string]int64 {
	t.Helper()
	rep, err := m.report(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, a := range rep.Adopted {
		out[a.ID] = a.Revision
	}
	return out
}

// --- the run-entry gate ------------------------------------------------------------------------

func TestMeterNoCallWithoutTheRunEntryOnDisk(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := cleanStart(t, clock)
	m.stop()
	fix := breakDisk(t)
	m2 := startMeter() // its entry cannot be written
	for _, origin := range []string{OriginTenant, OriginUser} {
		if a := m2.reserveWriting("u", origin); a.verdict != meterNoEntry {
			t.Fatalf("%s: a tool call without the run's entry on disk: %+v", origin, a)
		}
	}
	if a := m2.reserve("u", OriginTenant, resvUnclassifiable, 0); a.verdict != meterNoEntry {
		t.Fatalf("an unclassifiable POST without the run's entry on disk: %+v", a)
	}
	fix()
	a := m2.reserveWriting("u", OriginTenant)
	if a.verdict != meterAdmitted {
		t.Fatalf("the entry is written again at the next call: %+v", a)
	}
	if d := diskDay(t, "2027-01-10"); !d.hasRun(m2.run) || d.Defs["u"] == nil || len(d.Defs["u"].Open) != 1 {
		t.Fatalf("the record holds the entry and the reservation: %+v", d)
	}
}

// The record that held the run's entry is lost after the entry was written, and the write that
// would put it back fails: an unlimited call waits for the entry again instead of being forwarded
// on the earlier success. A failed write that leaves the record in place still admits it.
func TestMeterNoCallOnceTheRunEntryIsLost(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := cleanStart(t, clock)
	if a := m.reserveWriting("u", OriginTenant); a.verdict != meterAdmitted {
		t.Fatalf("first call: %+v", a)
	}
	fix := breakDisk(t)
	if a := m.reserveWriting("u", OriginTenant); a.verdict != meterAdmitted {
		t.Fatalf("a failed write that leaves the entry on disk admits the call: %+v", a)
	}
	fix()
	if err := os.Remove(m.path("2027-01-10")); err != nil {
		t.Fatal(err)
	}
	fix = breakDisk(t)
	a := m.reserveWriting("u", OriginTenant)
	if a.verdict != meterNoEntry {
		t.Fatalf("a call after the record with the entry was lost: %+v", a)
	}
	m.mu.Lock()
	open := len(m.days["2027-01-10"].Defs["u"].Open)
	m.mu.Unlock()
	if open != 2 {
		t.Fatalf("the refused call's reservation is kept: %d open", open)
	}
	fix()
	if a := m.reserveWriting("u", OriginTenant); a.verdict != meterAdmitted {
		t.Fatalf("the entry is written again at the next call: %+v", a)
	}
	if d := diskDay(t, "2027-01-10"); !d.hasRun(m.run) {
		t.Fatalf("the record holds the entry again: %+v", d.Runs)
	}
}

// A limit removed while the disk fails, then a restart whose entry cannot be written either, then
// a crash: the new run forwarded nothing, so nothing hides behind the old run's write-ahead list.
func TestMeterLimitRemovedAcrossARestartWithoutAnEntry(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	fix := breakDisk(t)
	setLimits(t, limitDef("g", 0))
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("the limit stays until the entry without it is written: %+v", a)
	}
	m2 := startMeter() // m crashed; m2's entry cannot be written
	if a := admit(m2, "g"); a.verdict != meterNoEntry {
		t.Fatalf("a best-effort call without the run's entry on disk was admitted: %+v", a)
	}
	fix()
	startMeter() // m2 crashes too
	d := diskDay(t, "2027-01-10")
	if d.hasRun(m2.run) {
		t.Fatalf("the run that never wrote its entry is not in the record: %+v", d.Runs)
	}
	if dd := d.Defs["g"]; dd != nil && (dd.Sent != 0 || len(dd.Open) != 0) {
		t.Fatalf("nothing was sent: %+v", dd)
	}
}

func TestRelayMeteringUnavailableWithoutTheRunEntry(t *testing.T) {
	e := limitRelayEnv(t, 0, "") // unlimited
	m := meterCur.Load()
	fix := breakDisk(t)
	m.mu.Lock()
	m.entered = map[string]bool{} // as if this run's entry could not be written
	m.mu.Unlock()
	post := func(body string) (*http.Response, string) {
		t.Helper()
		resp := e.do(http.MethodPost, relayPath(), strings.NewReader(body), map[string]string{"Content-Type": "application/json"})
		return resp, readAll(t, resp)
	}
	resp, body := post(`{"jsonrpc":"2.0","id":"c1","method":"tools/call","params":{"name":"x"}}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"isError":true`) || !strings.Contains(body, `"id":"c1"`) ||
		!strings.Contains(body, "metering is unavailable") {
		t.Fatalf("a tool call is answered with an isError result: %d %s", resp.StatusCode, body)
	}
	if resp, body := post(`[` + toolCallBody(2, "x") + `]`); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an unclassifiable POST is refused with 503: %d %s", resp.StatusCode, body)
	}
	if resp, _ := post(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("other methods pass: %d", resp.StatusCode)
	}
	if e.up.count() != 1 {
		t.Fatalf("only tools/list reached the server: %d", e.up.count())
	}
	fix()
	if resp, body := post(toolCallBody(4, "x")); resp.StatusCode != http.StatusOK || strings.Contains(body, `"isError":true`) {
		t.Fatalf("once the entry can be written: %d %s", resp.StatusCode, body)
	}
	if e.up.count() != 2 {
		t.Fatalf("the call reached the server: %d", e.up.count())
	}
}

// --- what the report carries -------------------------------------------------------------------

func TestMeterReportCarriesTheWriteAheadExceptions(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	a := admit(m, "g")
	m.settle(a.resv, true, false)
	m2 := startMeter() // m crashed: every best-effort definition is partial, g is not
	rep, err := m2.report(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if d := reportDay(t, rep, "2027-01-10"); !d.Partial || !slices.Equal(d.Exact, []string{"g"}) {
		t.Fatalf("the date is partial except for g: %+v", d)
	}
	if d := reportDay(t, rep, "2027-01-09"); !d.Partial || d.Exact != nil {
		t.Fatalf("a date partial for every definition (metering began on it) names no exception: %+v", d)
	}
}

func TestMeterReportsTheAdoptedRevisions(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, revDef("g", 5, 3), revDef("u", 0, 7))
	m := cleanStart(t, clock)
	if got := adoptedOf(t, m); got["g"] != 3 || got["u"] != 7 || len(got) != 2 {
		t.Fatalf("adopted at start: %v", got)
	}
	// A new revision with no call: adopted at the poll, not at the next admission.
	setLimits(t, revDef("g", 6, 4), revDef("u", 0, 7))
	if got := adoptedOf(t, m); got["g"] != 3 {
		t.Fatalf("not adopted before the poll: %v", got)
	}
	m.adoptNow()
	if got := adoptedOf(t, m); got["g"] != 4 {
		t.Fatalf("adopted by the poll: %v", got)
	}
	// A definition entering write-ahead whose entry cannot be written: not adopted, and the
	// report keeps the old revisions.
	fix := breakDisk(t)
	setLimits(t, revDef("g", 6, 4), revDef("u", 2, 8))
	m.adoptNow()
	if got := adoptedOf(t, m); got["u"] != 7 {
		t.Fatalf("a set whose entry was not written is not reported as adopted: %v", got)
	}
	fix()
	m.adoptNow()
	if got := adoptedOf(t, m); got["u"] != 8 || got["g"] != 4 {
		t.Fatalf("adopted once written: %v", got)
	}
}

func TestMeterReportOmitsAdoptedWhenNoSetWasRead(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	resetLimitsRead(t)
	_ = os.Remove(tenantCachePath())
	m := startMeter()
	rep, err := m.report(context.Background(), "", "")
	if err != nil || rep.Adopted != nil {
		t.Fatalf("no cache, nothing adopted: %+v %v", rep.Adopted, err)
	}
}

// --- the CP's stored totals --------------------------------------------------------------------

func TestMeterCollectedMarksTheDefinitionPartial(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	clock.set(at("2027-01-11", "08:00"))
	a := admit(m, "g")
	m.settle(a.resv, true, false)
	ans, err := m.applyCollected(MeterCollected{Run: m.run, Days: []MeterCollectedDay{
		{Date: "2027-01-11", Defs: []MeterCollectedDef{{ID: "g", Sent: 4}}},
		{Date: "2027-01-10", Defs: []MeterCollectedDef{{ID: "h", Sent: 2}}},
	}})
	if err != nil || ans.Marked != 2 || len(ans.Taken) != 2 || ans.Taken[0].All || ans.Taken[1].IDs[0] != "h" {
		t.Fatalf("marked %+v, %v", ans, err)
	}
	if d := diskDay(t, "2027-01-11"); !d.partialFor("g") || d.Defs["g"].Sent != 1 || d.PartialAll {
		t.Fatalf("g is partial on the open date, nothing else: %+v", d)
	}
	if d := diskDay(t, "2027-01-10"); !d.partialFor("h") || d.Defs["h"].Origin != OriginTenant || d.partialFor("x") {
		t.Fatalf("h is partial on a closed date, nothing else: %+v", d)
	}
	if a := admit(m, "g"); a.verdict != meterPartialDay {
		t.Fatalf("a limited definition refuses on a day marked partial: %+v", a)
	}
	// Applied again: nothing changes.
	if ans, _ := m.applyCollected(MeterCollected{Days: []MeterCollectedDay{{Date: "2027-01-11", Defs: []MeterCollectedDef{{ID: "g", Sent: 4}}}}}); ans.Marked != 0 || len(ans.Taken) != 1 {
		t.Fatalf("a second hand-back: %+v (changes nothing, takes the same)", ans)
	}
	clock.set(at("2027-01-12", "00:01"))
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("the next date starts complete: %+v", a)
	}
}

func TestMeterCollectedOnADateWithoutARecordIsLost(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := cleanStart(t, clock)
	ans, err := m.applyCollected(MeterCollected{Days: []MeterCollectedDay{
		{Date: "2027-01-05", Defs: []MeterCollectedDef{{ID: "g", Sent: 1}}},
		{Date: "2026-09-01", Defs: []MeterCollectedDef{{ID: "g", Sent: 1}}}, // before the window
		{Date: "2027-01-11", Defs: []MeterCollectedDef{{ID: "g", Sent: 1}}}, // after the open date
		{Date: "2027-1-6", Defs: []MeterCollectedDef{{ID: "g", Sent: 1}}},
		{Date: "2027-01-07", Defs: []MeterCollectedDef{{ID: "", Sent: 1}, {ID: "g", Sent: 0}}},
	}})
	if err != nil || ans.Marked != 1 || len(ans.Taken) != 1 || ans.Taken[0].Date != "2027-01-05" || !ans.Taken[0].All {
		t.Fatalf("marked %+v, %v (only the lost date is taken, whole)", ans, err)
	}
	// A retry answers the same: the CP stores what the first answer said even when it was lost.
	if again, err := m.applyCollected(MeterCollected{Days: []MeterCollectedDay{{Date: "2027-01-05", Defs: []MeterCollectedDef{{ID: "g", Sent: 1}}}}}); err != nil ||
		again.Marked != 0 || len(again.Taken) != 1 || !again.Taken[0].All {
		t.Fatalf("the retry: %+v %v", again, err)
	}
	if d := diskDay(t, "2027-01-05"); !d.PartialAll || len(d.Exact) != 0 {
		t.Fatalf("a date the CP collected and this counter has no record of is lost: %+v", d)
	}
	for _, date := range []string{"2026-09-01", "2027-01-11", "2027-01-07"} {
		if _, err := os.Stat(m.path(date)); !os.IsNotExist(err) {
			t.Fatalf("%s: written for an entry that is ignored (%v)", date, err)
		}
	}
}

// A hand-back whose mark cannot be written answers an error the CP retries, marks nothing beyond
// what it names, and is written with the dirty records once the disk is back.
func TestMeterCollectedUnsavedIsRetriedNotWidened(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	clock.set(at("2027-01-11", "08:00"))
	a := admit(m, "g")
	m.settle(a.resv, true, false)
	fix := breakDisk(t)
	hand := MeterCollected{Days: []MeterCollectedDay{{Date: "2027-01-11", Defs: []MeterCollectedDef{{ID: "h", Sent: 2}}}}}
	if _, err := m.applyCollected(hand); err != errCollectedUnsaved {
		t.Fatalf("an unsaved mark answered %v", err)
	}
	m.mu.Lock()
	d := m.days["2027-01-11"]
	widened, marked := d.partialFor("g"), d.partialFor("h")
	m.mu.Unlock()
	if widened || !marked {
		t.Fatalf("only h is partial in memory: g %v, h %v", widened, marked)
	}
	if _, err := m.applyCollected(hand); err != errCollectedUnsaved {
		t.Fatalf("the same hand-back while the mark is still unsaved answered %v", err)
	}
	fix()
	if ans, err := m.applyCollected(hand); err != nil || ans.Marked != 0 {
		t.Fatalf("the retry once the disk is back: %+v %v", ans, err)
	}
	if d := diskDay(t, "2027-01-11"); !d.partialFor("h") || d.partialFor("g") {
		t.Fatalf("on disk: %+v", d)
	}
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("g is not refused for h's mark: %+v", a)
	}
}

// A closed date the hand-back changes is reported again even when the CP's cursor is past it, and
// once a report has carried it the cursor no longer waits for it.
func TestMeterCollectedClosedDateIsReportedAgain(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := cleanStart(t, clock)
	a := m.reserveWriting("h", OriginTenant)
	m.settle(a.resv, true, false)
	clock.set(at("2027-01-12", "08:00"))
	m.mu.Lock()
	m.advanceLocked()
	m.mu.Unlock()
	report := func(since string) MeterReport {
		t.Helper()
		rep, err := m.report(context.Background(), m.run, since)
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	if rep := report("2027-01-11"); rep.Cursor != "2027-01-12" {
		t.Fatalf("cursor %s", rep.Cursor)
	}
	if _, err := m.applyCollected(MeterCollected{Days: []MeterCollectedDay{{Date: "2027-01-10", Defs: []MeterCollectedDef{{ID: "h", Sent: 3}}}}}); err != nil {
		t.Fatal(err)
	}
	if rep := report("2027-01-12"); rep.Cursor != "2027-01-10" {
		t.Fatalf("the changed date holds the cursor back: %s", rep.Cursor)
	}
	rep := report("2027-01-10")
	if len(rep.Days) == 0 || rep.Days[0].Date != "2027-01-10" || len(rep.Days[0].Defs) != 1 || !rep.Days[0].Defs[0].Partial {
		t.Fatalf("the report from the cursor carries the date partial: %+v", rep.Days)
	}
	if rep := report("2027-01-12"); rep.Cursor != "2027-01-12" {
		t.Fatalf("carried once, the date no longer holds the cursor: %s", rep.Cursor)
	}
}

func TestHandleMeterCollected(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "12:00"))
	put := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		HandleMeterCollected(w, httptest.NewRequest(http.MethodPut, "/workspace/mcp-calls/collected", strings.NewReader(body)))
		return w
	}
	if w := put(`{}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no relay, no counter: %d %s", w.Code, w.Body)
	}
	clock.set(at("2027-01-09", "12:00"))
	startMeter().stop() // so 2027-01-10 starts complete
	clock.set(at("2027-01-10", "12:00"))
	m := openMeter()
	t.Cleanup(func() { closeMeter(m) })
	many := `{"days":[` + strings.TrimSuffix(strings.Repeat(`{"date":"2027-01-01","defs":[]},`, meterCollectedDays+1), ",") + `]}`
	for name, body := range map[string]string{
		"bad JSON":       `{"days":`,
		"trailing JSON":  `{"days":[]} {"days":[]}`,
		"a date twice":   `{"days":[{"date":"2027-01-10","defs":[{"id":"a","sent":1}]},{"date":"2027-01-10","defs":[{"id":"b","sent":1}]}]}`,
		"too many dates": many,
		"a long id":      `{"days":[{"date":"2027-01-10","defs":[{"id":"` + strings.Repeat("x", meterCollectedID+1) + `","sent":1}]}]}`,
	} {
		if w := put(body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", name, w.Code)
		}
	}
	w := put(`{"run":"x","days":[{"date":"2027-01-10","defs":[{"id":"g","sent":3}]}]}`)
	var ans MeterCollectedAnswer
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &ans) != nil || ans.Marked != 1 || len(ans.Taken) != 1 || ans.Taken[0].IDs[0] != "g" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if d := diskDay(t, "2027-01-10"); !d.partialFor("g") {
		t.Fatalf("%+v", d)
	}
	closeMeter(m)
	if w := put(`{}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a closed counter: %d", w.Code)
	}
}

func TestFetchTenantAdoptsANewRevisionWithoutACall(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	resetLimitsRead(t)
	m := openMeter()
	t.Cleanup(func() { closeMeter(m) })
	serveTenant(t, map[string]any{"servers": []ServerDef{revDef("g", 3, 1)}})
	if _, err := FetchTenant(); err != nil {
		t.Fatal(err)
	}
	if got := adoptedOf(t, m); got["g"] != 1 {
		t.Fatalf("adopted after the first fetch: %v", got)
	}
	// Only the revision changes: no change to the set, adopted all the same.
	serveTenant(t, map[string]any{"servers": []ServerDef{revDef("g", 3, 2)}})
	res, err := FetchTenant()
	if err != nil || res.Changed {
		t.Fatalf("a revision alone is no change of the set: %+v %v", res, err)
	}
	if got := adoptedOf(t, m); got["g"] != 2 {
		t.Fatalf("adopted after a revision-only fetch: %v", got)
	}
}
