package mcpreg

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// limitDef is a tenant OAuth definition id with a daily limit of n (0: none).
func limitDef(id string, n int64) ServerDef {
	return ServerDef{ID: id, Name: "srv-" + id, Origin: OriginTenant, Transport: TransportHTTP,
		URL: "https://" + id + ".example/mcp", Auth: AuthOAuth, Enabled: true, DailyCallLimit: n}
}

// setLimits writes defs as the tenant cache, which the meter adopts at its next admission.
func setLimits(t *testing.T, defs ...ServerDef) {
	t.Helper()
	if err := writeTenantCache(defs, time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
}

// resetLimitsRead forgets the tenant cache the limits were last read from: a test's own home may
// reuse a file identity of an earlier one's.
func resetLimitsRead(t *testing.T) {
	t.Helper()
	clear := func() {
		limitsRead.mu.Lock()
		limitsRead.fi, limitsRead.set = nil, nil
		limitsRead.mu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

// cleanStart starts a run after a clean run of the day before, so the date is complete.
func cleanStart(t *testing.T, clock *meterClock) *meterStore {
	t.Helper()
	now := clock.get()
	clock.set(now.Add(-24 * time.Hour))
	startMeter().stop()
	clock.set(now)
	return startMeter()
}

func admit(m *meterStore, def string) meterAdmission { return m.reserveWriting(def, OriginTenant) }

func breakDisk(t *testing.T) func() {
	t.Helper()
	if err := os.Chmod(meterDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	fix := func() {
		if err := os.Chmod(meterDir(), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(fix)
	return fix
}

func TestMeterLimitRefusesAtTheLimitUntilTheNextDate(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 2))
	m := cleanStart(t, clock)
	a := admit(m, "g")
	if a.verdict != meterAdmitted || a.limit != 2 {
		t.Fatalf("first call: %+v", a)
	}
	m.settle(a.resv, true, false)
	open := admit(m, "g") // unsettled: it holds the last slot
	if open.verdict != meterAdmitted {
		t.Fatalf("second call: %+v", open)
	}
	got := admit(m, "g")
	if got.verdict != meterAtLimit || !got.resets.Equal(at("2027-01-11", "00:00")) {
		t.Fatalf("third call: %+v, want refused at the limit until the next midnight", got)
	}
	dd := diskDef(t, "2027-01-10", "g")
	if dd.Sent != 1 || dd.Limited != 1 || len(dd.Open) != 1 {
		t.Fatalf("counters %+v", dd)
	}
	// A member's own definition with the same id is never limited.
	if a := m.reserveWriting("g", OriginUser); a.verdict != meterAdmitted || a.limit != 0 {
		t.Fatalf("a user definition was limited: %+v", a)
	} else {
		m.settle(a.resv, false, false)
	}
	m.settle(open.resv, false, false) // released: its slot comes back
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("a released slot is free again: %+v", a)
	}
	clock.set(at("2027-01-11", "00:01"))
	if a := admit(m, "g"); a.verdict != meterAdmitted || a.resv.date != "2027-01-11" {
		t.Fatalf("the next date starts again: %+v", a)
	}
}

func TestMeterLimitIsWriteAhead(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	fix := breakDisk(t)
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("a reservation that cannot be written must refuse the call: %+v", a)
	}
	if a := m.reserveWriting("u", OriginTenant); a.verdict != meterAdmitted {
		t.Fatalf("an unlimited definition stays best-effort: %+v", a)
	}
	fix()
	a := admit(m, "g")
	if a.verdict != meterAdmitted {
		t.Fatalf("once the disk is back: %+v", a)
	}
	d := diskDay(t, "2027-01-10")
	if dd := d.Defs["g"]; dd == nil || len(dd.Open) != 1 || dd.Open[a.resv.id] != resvWriting || dd.Partial {
		t.Fatalf("only the written reservation is open, and g stays complete: %+v", dd)
	}
	if !d.Defs["u"].Partial {
		t.Fatal("the best-effort definition's failed write makes it partial")
	}
}

func TestMeterLimitRefusesOnAPartialDay(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := startMeter() // metering begins after the date opened
	if a := admit(m, "g"); a.verdict != meterPartialDay {
		t.Fatalf("a partial day refuses a limited definition: %+v", a)
	}
	if a := m.reserveWriting("u", OriginTenant); a.verdict != meterAdmitted {
		t.Fatalf("an unlimited definition keeps working: %+v", a)
	}
	if dd := diskDef(t, "2027-01-10", "g"); dd.Limited != 1 || dd.Sent != 0 {
		t.Fatalf("the refusal is counted: %+v", dd)
	}
	clock.set(at("2027-01-11", "00:00"))
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("the next open date is complete: %+v", a)
	}
}

func TestMeterLimitRefusesAnUnclassifiablePOST(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	if a := m.reserve("g", OriginTenant, resvUnclassifiable, 0); a.verdict != meterUnsortable {
		t.Fatalf("got %+v", a)
	}
	if a := m.reserve("u", OriginTenant, resvUnclassifiable, 0); a.verdict != meterAdmitted {
		t.Fatalf("an unlimited definition still forwards it: %+v", a)
	}
}

func TestMeterLimitSurvivesARestartWhileWriting(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 1))
	m := cleanStart(t, clock)
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatal(a)
	}
	if a := m.reserveWriting("u", OriginTenant); a.verdict != meterAdmitted {
		t.Fatal(a)
	}
	// The Agent dies with both calls being written.
	m2 := startMeter()
	d := diskDay(t, "2027-01-10")
	if dd := d.Defs["g"]; dd.Sent != 1 || dd.Assumed != 1 {
		t.Fatalf("the call left writing is assumed sent: %+v", dd)
	}
	if d.partialFor("g") || !d.partialFor("u") || !d.partialFor("absent") {
		t.Fatalf("the run without an end leaves only its best-effort definitions partial: %+v", d)
	}
	if a := admit(m2, "g"); a.verdict != meterAtLimit {
		t.Fatalf("the assumed call holds the only slot: %+v", a)
	}
}

func TestMeterLimitCrashAcrossDates(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	a := admit(m, "g")
	m.settle(a.resv, true, false)
	// The run crashes, and the Agent is down for two days.
	clock.set(at("2027-01-13", "09:00"))
	m2 := startMeter()
	for _, date := range []string{"2027-01-10", "2027-01-11", "2027-01-12", "2027-01-13"} {
		d := diskDay(t, date)
		if d.partialFor("g") || !d.partialFor("u") {
			t.Fatalf("%s: the crashed run sent g write-ahead only, everything else is partial: %+v", date, d)
		}
	}
	if a := admit(m2, "g"); a.verdict != meterAdmitted {
		t.Fatalf("a limited definition keeps working after a crash: %+v", a)
	}
	// A run from before limits existed has no list: everything is partial.
	clock.set(at("2027-01-14", "09:00"))
	startMeter()
	d := diskDay(t, "2027-01-13")
	d.Runs = append(d.Runs, meterRun{ID: "old", Started: time.Now()})
	b, _ := json.Marshal(d)
	if err := os.WriteFile(m2.path("2027-01-13"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	m3 := startMeter()
	if d := diskDay(t, "2027-01-13"); !d.partialFor("g") {
		t.Fatalf("an entry without a list made every definition partial: %+v", d)
	}
	_ = m3
}

func TestMeterLimitSeveralUncleanRunsKeepOnlyWhatAllMeteredWriteAhead(t *testing.T) {
	d := &meterDay{Date: "2027-01-10"}
	d.markUnclean([]string{"a", "b"})
	d.markUnclean([]string{"b", "c"})
	if d.partialFor("b") || !d.partialFor("a") || !d.partialFor("c") {
		t.Fatalf("got %+v", d)
	}
	d.markAll()
	if !d.partialFor("b") {
		t.Fatal("another cause makes every definition partial")
	}
	d.markUnclean([]string{"b"})
	if !d.partialFor("b") {
		t.Fatal("an unclean run never takes a definition out of a partial day")
	}
}

func TestMeterLimitAdoptedMidDayCountsWhatWasSent(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := cleanStart(t, clock)
	for range 2 {
		a := admit(m, "g")
		m.settle(a.resv, true, false)
	}
	setLimits(t, limitDef("g", 2))
	if a := admit(m, "g"); a.verdict != meterAtLimit {
		t.Fatalf("calls sent before the limit count: %+v", a)
	}
	d := diskDay(t, "2027-01-10")
	if e := d.Runs[len(d.Runs)-1]; e.ID != m.run || !slices.Equal(e.Exact, []string{"g"}) {
		t.Fatalf("the run entry names g as write-ahead once its coverage is written: %+v", e)
	}
	// Raised: takes effect on the counter as it stands.
	setLimits(t, limitDef("g", 3))
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("raised limit: %+v", a)
	}
}

func TestMeterLimitAdoptedWithAFailedWriteRefusesUntilTheNextDate(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := cleanStart(t, clock)
	a := admit(m, "g")
	m.settle(a.resv, true, false)
	fix := breakDisk(t)
	a = admit(m, "g") // best-effort: its write fails, so g is partial in memory
	m.settle(a.resv, true, false)
	setLimits(t, limitDef("g", 100))
	if a := admit(m, "g"); a.verdict != meterUnrecorded && a.verdict != meterPartialDay {
		t.Fatalf("a limit adopted while its coverage cannot be written refuses: %+v", a)
	}
	fix()
	if a := admit(m, "g"); a.verdict == meterAdmitted {
		t.Fatalf("still refused until the next date, the disk being back: %+v", a)
	}
	clock.set(at("2027-01-11", "00:00"))
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("the next date: %+v", a)
	}
}

func TestMeterLimitAdoptedWithoutAWriteIsBlockedEvenWhenComplete(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := cleanStart(t, clock)
	fix := breakDisk(t)
	setLimits(t, limitDef("g", 100))
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("got %+v", a)
	}
	fix()
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("a limit whose coverage was not written refuses until the next date: %+v", a)
	}
	m.mu.Lock()
	exact := m.exact["g"]
	m.mu.Unlock()
	if exact {
		t.Fatal("g must not count as write-ahead")
	}
	if e := diskDay(t, "2027-01-10").Runs; slices.Contains(e[len(e)-1].Exact, "g") {
		t.Fatalf("the run entry must not name g as write-ahead: %+v", e)
	}
	// Another definition's limit, adopted with its write, leaves g where it was.
	setLimits(t, limitDef("g", 100), limitDef("h", 100))
	if a := admit(m, "h"); a.verdict != meterAdmitted {
		t.Fatalf("h: %+v", a)
	}
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("g is still refused until the next date: %+v", a)
	}
	if e := diskDay(t, "2027-01-10").Runs; !slices.Equal(e[len(e)-1].Exact, []string{"h"}) {
		t.Fatalf("the run entry names h only: %+v", e[len(e)-1])
	}
}

func TestMeterLimitRemovedOnlyOnceTheEntryIsWritten(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	fix := breakDisk(t)
	setLimits(t, limitDef("g", 0))
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("the limit stays until the run entry without it is written: %+v", a)
	}
	fix()
	a := admit(m, "g")
	if a.verdict != meterAdmitted || a.limit != 0 {
		t.Fatalf("got %+v", a)
	}
	e := diskDay(t, "2027-01-10").Runs
	if last := e[len(e)-1]; last.ID != m.run || len(last.Exact) != 0 {
		t.Fatalf("the entry no longer names g: %+v", last)
	}
	// The run now crashes: g, best-effort since, is partial.
	startMeter()
	if !diskDay(t, "2027-01-10").partialFor("g") {
		t.Fatal("g was best-effort when the run crashed")
	}
}

func TestMeterLimitDeadlineReleasesTheSlot(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 1))
	m := cleanStart(t, clock)
	old := meterWriteDeadline
	t.Cleanup(func() { meterWriteDeadline = old })
	meterWriteDeadline = time.Nanosecond
	c := newMeterCall(m, limitDef("g", 1), "x", true, json.RawMessage(`1`), nil, nil)
	if _, _, p := c.firstAttempt(t.Context()); p != relayTooSlow {
		t.Fatalf("got %+v", p)
	}
	meterWriteDeadline = old
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("a reservation released at its deadline frees its slot: %+v", a)
	}
}

func TestLimitTextNamesTheServerTheLimitAndTheReset(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skip(err)
	}
	a := meterAdmission{verdict: meterAtLimit, limit: 300, resets: time.Date(2027, 1, 11, 0, 0, 0, 0, loc)}
	got := limitText("gmail", a)
	for _, want := range []string{`"gmail"`, "300", "2027-01-11 00:00 PST (America/Los_Angeles)", "not sent"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
}

func TestValidateDailyCallLimit(t *testing.T) {
	ok := limitDef("g", 10)
	ok.Name = "gmail"
	if err := Validate(ok); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(d *ServerDef){
		"negative":       func(d *ServerDef) { d.DailyCallLimit = -1 },
		"too large":      func(d *ServerDef) { d.DailyCallLimit = maxDailyCallLimit + 1 },
		"static headers": func(d *ServerDef) { d.Auth = "" },
		"user":           func(d *ServerDef) { d.Origin = OriginUser },
	}
	for name, change := range cases {
		d := ok
		change(&d)
		if err := Validate(d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTenantLimitChangeIsAdoptedWithoutAConfigChange(t *testing.T) {
	withTempCLIHomes(t)
	resetLimitsRead(t)
	d := limitDef("g", 0)
	d.Name = "gmail"
	kept, _ := acceptTenant([]ServerDef{d})
	if _, err := saveTenantCache(kept, 1, tenantSwitches{Watch: false}); err != nil {
		t.Fatal(err)
	}
	d.DailyCallLimit = 7
	kept, dropped := acceptTenant([]ServerDef{d})
	if dropped != 0 {
		t.Fatal("a limited OAuth definition was dropped")
	}
	changed, err := saveTenantCache(kept, 2, tenantSwitches{Watch: false})
	if err != nil || changed {
		t.Fatalf("a limit alone must not re-materialize the CLI configurations: changed=%v err=%v", changed, err)
	}
	if got := currentLimits().limits["g"]; got != 7 {
		t.Fatalf("the meter's next set has %d", got)
	}
}

// limitRelayEnv is a relay whose server is a tenant definition limited to n calls a day, on a
// complete date.
func limitRelayEnv(t *testing.T, n int64, elicitation string) *relayEnv {
	t.Helper()
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	resetLimitsRead(t)
	if err := secrets.Update(func(s *secrets.Data) error {
		s.MCP = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	td := tenantDef("hosted")
	td.ID, td.URL, td.Auth, td.DailyCallLimit = relayTestID, up.srv.URL+"/mcp?tenant=a", AuthOAuth, n
	td.Elicitation = elicitation
	kept, dropped := acceptTenant([]ServerDef{td})
	if dropped != 0 {
		t.Fatal("dropped")
	}
	if err := writeTenantCache(kept, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	// The relay's store began metering mid-day; this test starts from a complete one.
	m := meterCur.Load()
	m.mu.Lock()
	d := m.dayLocked(m.open)
	d.PartialAll, d.Exact = false, nil
	m.persistLocked(d)
	m.mu.Unlock()
	return e
}

func TestRelayLimitAnswersWithAToolResult(t *testing.T) {
	e := limitRelayEnv(t, 1, "")
	post := func(body string, hdr map[string]string) (*http.Response, string) {
		t.Helper()
		if hdr == nil {
			hdr = map[string]string{}
		}
		hdr["Content-Type"] = "application/json"
		resp := e.do(http.MethodPost, relayPath(), strings.NewReader(body), hdr)
		return resp, readAll(t, resp)
	}
	if resp, body := post(toolCallBody(1, "x"), nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("first call: %d %s", resp.StatusCode, body)
	}
	resp, body := post(`{"jsonrpc":"2.0","id":"call-2","method":"tools/call","params":{"name":"x"}}`, nil)
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &msg); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("at the limit: %d %s", resp.StatusCode, body)
	}
	if string(msg.ID) != `"call-2"` || !msg.Result.IsError || len(msg.Result.Content) != 1 ||
		!strings.Contains(msg.Result.Content[0].Text, `"hosted"`) || !strings.Contains(msg.Result.Content[0].Text, "1 tool calls") {
		t.Fatalf("a complete isError result for the call's id, naming the server and limit: %s", body)
	}
	if e.up.count() != 1 {
		t.Fatalf("the refused call reached the server: %d", e.up.count())
	}
	// Valid messages that are not tool calls pass even at the limit.
	if resp, body := post(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list: %d %s", resp.StatusCode, body)
	}
	if resp, _ := post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil); resp.StatusCode >= 300 {
		t.Fatalf("a notification: %d", resp.StatusCode)
	}
	// What the relay cannot sort is refused on a limited definition.
	if resp, _ := post(`[`+toolCallBody(4, "x")+`]`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a batch: %d", resp.StatusCode)
	}
	if resp, _ := post(toolCallBody(5, "x"), map[string]string{"Content-Encoding": "gzip"}); resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("a compressed body: %d", resp.StatusCode)
	}
	if resp, _ := post(`{"jsonrpc":"2.0","id":6,"Method":"tools/call"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("an ambiguous body: %d", resp.StatusCode)
	}
	if e.up.count() != 3 {
		t.Fatalf("only the first call, tools/list and the notification reach the server: %d", e.up.count())
	}
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Limited != 1 || dd.Unclassifiable != 0 || dd.Partial {
		t.Fatalf("counters %+v", dd)
	}
}

func TestRelayLimitAnswersAHeldCallWithAToolResult(t *testing.T) {
	resetElicitations(t)
	e := limitRelayEnv(t, 1, ElicitationRelay)
	for i, want := range []bool{false, true} {
		resp := e.do(http.MethodPost, relayPath(), strings.NewReader(`{"jsonrpc":"2.0","id":"c`+strconv.Itoa(i)+`","method":"tools/call","params":{"name":"x","arguments":{}}}`),
			map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream"})
		body := readAll(t, resp)
		refused := strings.Contains(body, `"isError":true`) && strings.Contains(body, `"id":"c1"`)
		if resp.StatusCode != http.StatusOK || refused != want {
			t.Fatalf("call %d: %d %s", i, resp.StatusCode, body)
		}
	}
	if e.up.count() != 1 {
		t.Fatalf("the refused call reached the server: %d", e.up.count())
	}
}

func TestMeterLimitReadsTheCacheAgainAfterAFailedRead(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	if err := os.Chmod(tenantCachePath(), 0); err != nil {
		t.Fatal(err)
	}
	m := cleanStart(t, clock)
	// Nothing adopted: the limit the relay resolved refuses, an unlimited definition passes.
	if a := m.reserve("g", OriginTenant, resvWriting, 5); a.verdict != meterUnrecorded {
		t.Fatalf("a limit that could not be adopted must refuse: %+v", a)
	}
	if a := m.reserve("u", OriginTenant, resvWriting, 0); a.verdict != meterAdmitted || a.limit != 0 {
		t.Fatalf("an unlimited definition: %+v", a)
	}
	if err := os.Chmod(tenantCachePath(), 0o600); err != nil {
		t.Fatal(err)
	}
	// Readable again: adopted with its entry written, whatever the relay's copy says.
	if a := m.reserve("g", OriginTenant, resvWriting, 0); a.verdict != meterAdmitted || a.limit != 5 {
		t.Fatalf("got %+v", a)
	}
	// A later failed read keeps what was adopted.
	if err := os.Chmod(tenantCachePath(), 0); err != nil {
		t.Fatal(err)
	}
	resetLimitsRead(t)
	if a := m.reserve("g", OriginTenant, resvWriting, 0); a.verdict != meterAdmitted || a.limit != 5 {
		t.Fatalf("the adopted limit stays while the cache cannot be read: %+v", a)
	}
}

func TestMeterLimitWaitsForAnUnsortedPOSTAdmittedBeforeIt(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := cleanStart(t, clock)
	// Admitted while g had no limit, and not yet sent.
	u := m.reserve("g", OriginTenant, resvUnclassifiable, 0)
	if u.verdict != meterAdmitted {
		t.Fatal(u)
	}
	setLimits(t, limitDef("g", 2))
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("a tool call must wait while the unsorted POST may still carry calls: %+v", a)
	}
	m.settleUnclassifiable(u.resv, false) // never had a connection
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("released, it carried nothing: %+v", a)
	}
	u = m.reserve("u", OriginTenant, resvUnclassifiable, 0)
	m.settleUnclassifiable(u.resv, true)
	setLimits(t, limitDef("g", 2), limitDef("u", 2))
	if a := admit(m, "u"); a.verdict != meterPartialDay {
		t.Fatalf("sent, it leaves the day partial: %+v", a)
	}
}

func TestMeterLimitRefusesWhenTheWriteCannotBeSynced(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	meterDirSync = func(string) error { return errors.New("I/O error") }
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("a reservation not synced must refuse the call: %+v", a)
	}
	if a := m.reserveWriting("u", OriginTenant); a.verdict != meterAdmitted {
		t.Fatalf("an unlimited definition does not sync: %+v", a)
	}
	meterDirSync = old
	oldFile := meterFileSync
	t.Cleanup(func() { meterFileSync = oldFile })
	meterFileSync = func(*os.File) error { return errors.New("I/O error") }
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("content not synced: %+v", a)
	}
	meterFileSync = oldFile
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("synced: %+v", a)
	}
}

func TestMeterLimitDeadlineWhileWritingKeepsTheSlot(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 1))
	m := cleanStart(t, clock)
	old, oldFile, oldDir := meterWriteDeadline, meterFileSync, meterDirSync
	t.Cleanup(func() { meterWriteDeadline, meterFileSync, meterDirSync = old, oldFile, oldDir })
	// The deadline must come after GotConn, so the reservation's write must not spend it: the
	// syncs are skipped, and the deadline leaves the write a generous margin.
	meterFileSync = func(*os.File) error { return nil }
	meterDirSync = func(string) error { return nil }
	meterWriteDeadline = time.Second
	c := newMeterCall(m, limitDef("g", 1), "x", true, json.RawMessage(`1`), nil, nil)
	ctx, done, p := c.firstAttempt(t.Context())
	if p != nil {
		t.Fatal(p)
	}
	// The transport has a connection and is writing the request when the deadline comes.
	httptrace.ContextClientTrace(ctx).GotConn(httptrace.GotConnInfo{})
	<-ctx.Done()
	done(nil, ctx.Err())
	if !c.deadlineHit() {
		t.Fatal("the deadline did not cut the write")
	}
	if dd := diskDef(t, "2027-01-10", "g"); dd.Sent != 1 || dd.Assumed != 1 || len(dd.Open) != 0 {
		t.Fatalf("a call cut while being written is assumed sent: %+v", dd)
	}
	if a := admit(m, "g"); a.verdict != meterAtLimit {
		t.Fatalf("the assumed call holds the only slot: %+v", a)
	}
}

func TestRelayLimitPassesAClientResponse(t *testing.T) {
	e := limitRelayEnv(t, 1, "")
	readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil))
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(`{"jsonrpc":"2.0","id":7,"result":{}}`),
		map[string]string{"Content-Type": "application/json", "Mcp-Protocol-Version": "2025-06-18"})
	if body := readAll(t, resp); resp.StatusCode >= 300 {
		t.Fatalf("a client response at the limit: %d %s", resp.StatusCode, body)
	}
	if e.up.count() != 2 {
		t.Fatalf("the response did not reach the server: %d", e.up.count())
	}
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Limited != 0 || dd.Unclassifiable != 0 {
		t.Fatalf("a response changes no counter: %+v", dd)
	}
}

// A limit adopted while its write failed refuses until the next date in that run. A clean stop
// writes every record whole, so a run started after it finds the definition's full count, with a
// failed best-effort write already marked partial, and can meter it write-ahead at once.
func TestMeterLimitBlockedThenCleanRestartUsesTheWrittenCount(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := cleanStart(t, clock)
	for range 2 {
		a := admit(m, "g")
		m.settle(a.resv, true, false)
	}
	fix := breakDisk(t)
	setLimits(t, limitDef("g", 3))
	if a := admit(m, "g"); a.verdict != meterUnrecorded {
		t.Fatalf("got %+v", a)
	}
	fix()
	m.stop()
	m2 := startMeter()
	if dd := diskDef(t, "2027-01-10", "g"); dd.Sent != 2 || dd.Partial {
		t.Fatalf("the count on disk is whole: %+v", dd)
	}
	if a := admit(m2, "g"); a.verdict != meterAdmitted {
		t.Fatalf("third call: %+v", a)
	}
	if a := admit(m2, "g"); a.verdict != meterAtLimit {
		t.Fatalf("the restarted run counts what was sent before: %+v", a)
	}

	// The same with a best-effort write that failed before the limit came: partial, refused.
	clock.set(at("2027-01-11", "08:00"))
	setLimits(t)
	m2.stop()
	m3 := startMeter()
	fix = breakDisk(t)
	a := admit(m3, "g")
	m3.settle(a.resv, true, false)
	fix()
	setLimits(t, limitDef("g", 3))
	m3.stop()
	m4 := startMeter()
	if a := admit(m4, "g"); a.verdict != meterPartialDay {
		t.Fatalf("a failed best-effort write leaves the day partial for the limit: %+v", a)
	}
}

func TestMeterLimitKeepsWhatWasAdoptedWhenTheCacheIsGone(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 1))
	m := cleanStart(t, clock)
	a := admit(m, "g")
	m.settle(a.resv, true, false)
	if err := os.Remove(tenantCachePath()); err != nil {
		t.Fatal(err)
	}
	if a := m.reserve("g", OriginTenant, resvWriting, 1); a.verdict != meterAtLimit {
		t.Fatalf("a cache that is gone must not lift an adopted limit: %+v", a)
	}
}

func TestMeterLimitHonoursTheRelaysLimitWhileTheCacheCannotBeRead(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 0))
	m := cleanStart(t, clock)
	if a := m.reserve("g", OriginTenant, resvWriting, 0); a.verdict != meterAdmitted || a.limit != 0 {
		t.Fatalf("unlimited: %+v", a)
	}
	// The relay already resolved a limit the admission cannot read yet.
	if err := os.Chmod(tenantCachePath(), 0); err != nil {
		t.Fatal(err)
	}
	resetLimitsRead(t)
	if a := m.reserve("g", OriginTenant, resvWriting, 1); a.verdict != meterUnrecorded {
		t.Fatalf("a limit the relay resolved must refuse until it is adopted: %+v", a)
	}
	if a := m.reserve("u", OriginTenant, resvWriting, 0); a.verdict != meterAdmitted {
		t.Fatalf("without a limit anywhere the call passes: %+v", a)
	}
}

// heldTenantCP stands in for the CP: the first request's answer is held until release, the
// others answer at once. Each answer is the next of answers, the last repeating.
func heldTenantCP(t *testing.T, answers ...map[string]any) (firstIn <-chan struct{}, release func()) {
	t.Helper()
	var calls atomic.Int32
	in, held := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(held) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		if n == 1 {
			close(in)
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answers[min(n, len(answers))-1])
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(release) // runs before srv.Close, which waits for the held handler
	t.Setenv("AF_CP_BASE_URL", srv.URL)
	t.Setenv("AF_MCP_TOKEN", "tok")
	return in, release
}

// startHeldFetch starts the fetch whose answer heldTenantCP holds and waits until the CP has it.
func startHeldFetch(t *testing.T, firstIn <-chan struct{}) <-chan fetchOutcome {
	t.Helper()
	out := make(chan fetchOutcome, 1)
	go func() {
		res, err := FetchTenant()
		out <- fetchOutcome{res, err}
	}()
	select {
	case <-firstIn:
	case o := <-out:
		t.Fatalf("the first fetch ended before the CP answered: %v", o.err)
	}
	return out
}

type fetchOutcome struct {
	res TenantFetchResult
	err error
}

func TestFetchTenantNeverWritesAnOlderAnswerOverANewerOne(t *testing.T) {
	withTempCLIHomes(t)
	resetLimitsRead(t)
	limited := limitDef("g", 1)
	limited.Name = "gmail"
	unlimited := limited
	unlimited.DailyCallLimit = 0
	stdio := ServerDef{ID: "bad", Name: "bad", Transport: TransportStdio, Command: "/bin/sh"}
	firstIn, release := heldTenantCP(t,
		// The older answer, read before the limit was set: one definition refused here.
		map[string]any{"servers": []ServerDef{unlimited, stdio}, "watchSources": true},
		map[string]any{"servers": []ServerDef{limited}})
	first := startHeldFetch(t, firstIn)
	// The later fetch is not held behind the first one's request.
	newer, err := FetchTenant()
	if err != nil {
		t.Fatal(err)
	}
	if got := currentLimits(); got == nil || got.limits["g"] != 1 {
		t.Fatalf("the later fetch's answer is written: %+v", got)
	}
	release()
	o := <-first
	if o.err != nil {
		t.Fatal(o.err)
	}
	if got := currentLimits(); got == nil || got.limits["g"] != 1 {
		t.Fatalf("the older answer must not replace the newer one: %+v", got)
	}
	if WatchSourcesAllowed() {
		t.Fatal("the older answer's switch must not be written either")
	}
	// It reports the answer in force, and nothing for its caller to do again.
	if o.res.Dropped != 0 || o.res.Servers != 1 || o.res.FetchedAt != newer.FetchedAt || o.res.Changed || o.res.EndedOAuth != nil {
		t.Fatalf("the older fetch reported its own answer: %+v", o.res)
	}
}

func TestFetchTenantWritesTheSetAndTheSwitchTogether(t *testing.T) {
	withTempCLIHomes(t)
	resetLimitsRead(t)
	d := limitDef("g", 0)
	d.Name = "gmail"
	kept, _ := acceptTenant([]ServerDef{d})
	if _, err := saveTenantCache(kept, 1, tenantSwitches{Watch: false}); err != nil {
		t.Fatal(err)
	}
	d.DailyCallLimit = 1
	_, release := heldTenantCP(t, map[string]any{"servers": []ServerDef{d}, "watchSources": true})
	release() // no answer is held here
	dir := filepath.Dir(tenantCachePath())
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := FetchTenant(); err == nil {
		t.Fatal("a cache that cannot be written must fail the fetch")
	}
	if got := currentLimits(); got == nil || got.limits["g"] != 0 || WatchSourcesAllowed() {
		t.Fatalf("a failed write leaves the whole previous cache: limits=%+v switch=%v", got, WatchSourcesAllowed())
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := FetchTenant(); err != nil {
		t.Fatal(err)
	}
	if got := currentLimits(); got == nil || got.limits["g"] != 1 || !WatchSourcesAllowed() {
		t.Fatalf("the set and the switch arrive together: limits=%+v switch=%v", got, WatchSourcesAllowed())
	}
	// The switch alone moving is a write whose failure is reported, not a stamp.
	kept, _ = acceptTenant([]ServerDef{d})
	_ = os.Chmod(dir, 0o700)
	if _, err := saveTenantCache(kept, 3, tenantSwitches{Watch: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if _, err := saveTenantCache(kept, 4, tenantSwitches{Watch: false}); err == nil {
		t.Fatal("a switch that could not be written was reported as written")
	}
}

// One answer that moves both the limit and the switch is written once, with both: were they two
// writes, a failure of the second would leave the new limit in force with the fetch not counted
// as written, and an older answer could take the limit back.
func TestFetchTenantWritesALimitAndASwitchChangeInOneWrite(t *testing.T) {
	withTempCLIHomes(t)
	resetLimitsRead(t)
	d := limitDef("g", 0)
	d.Name = "gmail"
	kept, _ := acceptTenant([]ServerDef{d})
	if _, err := saveTenantCache(kept, 1, tenantSwitches{Watch: false}); err != nil {
		t.Fatal(err)
	}
	d.DailyCallLimit = 1
	_, release := heldTenantCP(t, map[string]any{"servers": []ServerDef{d}, "watchSources": true})
	release() // no answer is held here
	old := tenantCacheWrite
	t.Cleanup(func() { tenantCacheWrite = old })
	var writes []tenantCache
	tenantCacheWrite = func(path string, b []byte, mode os.FileMode) error {
		var c tenantCache
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		writes = append(writes, c)
		if len(writes) > 1 {
			return errors.New("I/O error") // only a second write fails
		}
		return old(path, b, mode)
	}
	if _, err := FetchTenant(); err != nil {
		t.Fatal(err)
	}
	if len(writes) != 1 {
		t.Fatalf("the answer took %d writes", len(writes))
	}
	if w := writes[0]; !w.WatchSources || len(w.Servers) != 1 || w.Servers[0].DailyCallLimit != 1 {
		t.Fatalf("the write lacks part of the answer: %+v", w)
	}
}
