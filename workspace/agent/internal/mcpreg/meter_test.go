package mcpreg

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func TestClassifyPOST(t *testing.T) {
	plain := http.Header{}
	cases := []struct {
		name string
		hdr  http.Header
		body string
		want postClass
	}{
		{"tool call", plain, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send_mail","arguments":{}}}`,
			postClass{kind: postRequest, method: "tools/call", tool: "send_mail"}},
		{"tool call with a string id", plain, `{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"x"}}`,
			postClass{kind: postRequest, method: "tools/call", tool: "x"}},
		{"tool call without a readable name is still one", plain, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"Name":"x","name":"y"}}`,
			postClass{kind: postRequest, method: "tools/call"}},
		{"another request", plain, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, postClass{kind: postRequest, method: "tools/list"}},
		{"notification", plain, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, postClass{kind: postNotification, method: "notifications/initialized"}},
		{"response, older era", http.Header{"Mcp-Protocol-Version": {"2025-06-18"}}, `{"jsonrpc":"2.0","id":3,"result":{}}`, postClass{kind: postResponse}},
		{"error response, no era header", plain, `{"jsonrpc":"2.0","id":3,"error":{"code":1,"message":"x"}}`, postClass{kind: postResponse}},
		{"response in the MRTR era", http.Header{"Mcp-Protocol-Version": {"2026-07-28"}}, `{"jsonrpc":"2.0","id":3,"result":{}}`, postClass{}},
		{"batch", plain, `[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x"}}]`, postClass{}},
		{"compressed", http.Header{"Content-Encoding": {"gzip"}}, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x"}}`, postClass{}},
		{"method in another case", plain, `{"jsonrpc":"2.0","id":1,"Method":"tools/call","params":{"name":"x"}}`, postClass{}},
		{"two methods", plain, `{"jsonrpc":"2.0","id":1,"method":"tools/list","method":"tools/call"}`, postClass{}},
		{"folded duplicate", plain, `{"jsonrpc":"2.0","id":1,"method":"tools/list","METHOD":"tools/call"}`, postClass{}},
		{"trailing data", plain, `{"jsonrpc":"2.0","id":1,"method":"tools/call"} {}`, postClass{}},
		{"no jsonrpc", plain, `{"id":1,"method":"tools/call","params":{"name":"x"}}`, postClass{}},
		{"null id", plain, `{"jsonrpc":"2.0","id":null,"method":"tools/call","params":{"name":"x"}}`, postClass{}},
		{"method and result", plain, `{"jsonrpc":"2.0","id":1,"method":"tools/call","result":{}}`, postClass{}},
		{"result and error", plain, `{"jsonrpc":"2.0","id":1,"result":{},"error":{}}`, postClass{}},
		{"not JSON", plain, `tools/call`, postClass{}},
		{"tool call without an id", plain, `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"x"}}`, postClass{}},
		{"notification with array params", plain, `{"jsonrpc":"2.0","method":"notifications/progress","params":[1]}`, postClass{}},
		{"notification with integer params", plain, `{"jsonrpc":"2.0","method":"notifications/progress","params":1}`, postClass{}},
		{"response with a non-object result", plain, `{"jsonrpc":"2.0","id":3,"result":1}`, postClass{}},
		{"error without a code", plain, `{"jsonrpc":"2.0","id":3,"error":{"message":"x"}}`, postClass{}},
		{"error with a string code", plain, `{"jsonrpc":"2.0","id":3,"error":{"code":"1","message":"x"}}`, postClass{}},
		{"error with a fractional code", plain, `{"jsonrpc":"2.0","id":3,"error":{"code":1.5,"message":"x"}}`, postClass{}},
		{"error with a null code", plain, `{"jsonrpc":"2.0","id":3,"error":{"code":null,"message":"x"}}`, postClass{}},
		{"error without a message", plain, `{"jsonrpc":"2.0","id":3,"error":{"code":1}}`, postClass{}},
		{"empty", plain, ``, postClass{}},
	}
	for _, c := range cases {
		if got := classifyPOST(c.hdr, []byte(c.body)); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func reserve(t *testing.T, m *meterStore, def, origin string) meterResv {
	t.Helper()
	a := m.reserveWriting(def, origin)
	if a.verdict != meterAdmitted {
		t.Fatalf("the store refused a reservation: %v", a.verdict)
	}
	return a.resv
}

// meterClock is a settable clock for the meter.
type meterClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *meterClock) get() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *meterClock) set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

// withMeterHome gives a test its own home, UTC metering and a clock it moves.
func withMeterHome(t *testing.T, start time.Time) *meterClock {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(MeterTZEnv, "UTC")
	c := &meterClock{now: start}
	old := meterNow
	meterNow = c.get
	resetLimitsRead(t)
	t.Cleanup(func() { meterNow = old })
	return c
}

func at(date string, hm string) time.Time {
	ts, err := time.Parse("2006-01-02 15:04", date+" "+hm)
	if err != nil {
		panic(err)
	}
	return ts
}

// diskDay reads date's record as it is on disk.
func diskDay(t *testing.T, date string) *meterDay {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(meterDir(), date+".json"))
	if err != nil {
		t.Fatalf("record %s: %v", date, err)
	}
	var d meterDay
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return &d
}

func diskDef(t *testing.T, date, def string) meterDef {
	t.Helper()
	dd := diskDay(t, date).Defs[def]
	if dd == nil {
		return meterDef{}
	}
	return *dd
}

func TestMeterCountsSentReleasedAndAssumed(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "12:00"))
	m := startMeter()
	r1 := reserve(t, m, "d1", OriginTenant)
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Open[r1.id] != resvWriting {
		t.Fatalf("the reservation was not persisted as writing before the write: %+v", dd)
	}
	m.settle(r1, true, false)
	m.settle(r1, true, false) // a late second settlement changes nothing
	r2 := reserve(t, m, "d1", OriginTenant)
	m.settle(r2, false, false) // released: nothing was written
	r3 := reserve(t, m, "d1", OriginTenant)
	m.settle(r3, false, true)
	dd := diskDef(t, "2027-01-10", "d1")
	if dd.Sent != 2 || dd.Assumed != 1 || len(dd.Open) != 0 || dd.Origin != OriginTenant || dd.Partial {
		t.Fatalf("counters %+v", dd)
	}
}

func TestMeterKeepsTheAdmissionDateAndNeverMovesBack(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "23:59"))
	m := startMeter()
	late := reserve(t, m, "d1", OriginUser)
	clock.set(at("2027-01-11", "00:01"))
	m.settle(late, true, false)
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 {
		t.Fatalf("a call admitted at 23:59 belongs to its day: %+v", dd)
	}
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	if dd := diskDef(t, "2027-01-11", "d1"); dd.Sent != 1 {
		t.Fatalf("the next day %+v", dd)
	}
	// A clock moved back cannot reopen a closed date, in this run or the next.
	clock.set(at("2027-01-10", "12:00"))
	r = reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	m.stop()
	m2 := startMeter()
	r = reserve(t, m2, "d1", OriginUser)
	m2.settle(r, true, false)
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 {
		t.Fatalf("a closed date was admitted under again: %+v", dd)
	}
	if dd := diskDef(t, "2027-01-11", "d1"); dd.Sent != 3 {
		t.Fatalf("calls after the clock moved back belong to the open date: %+v", dd)
	}
}

func TestMeterRunsAndCoverage(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	if !diskDay(t, "2027-01-10").PartialAll {
		t.Fatal("metering that began after the date opened must leave the date partial")
	}
	clock.set(at("2027-01-11", "08:00"))
	m.mu.Lock()
	m.advanceLocked() // midnight passes with no call
	m.mu.Unlock()
	d := diskDay(t, "2027-01-11")
	if d.PartialAll || len(d.Runs) != 1 || d.Runs[0].ID != m.run {
		t.Fatalf("the new date's record must carry the run before any call: %+v", d)
	}
	m.stop()
	for _, date := range []string{"2027-01-10", "2027-01-11"} {
		if d := diskDay(t, date); !d.Runs[0].Ended {
			t.Fatalf("%s: a clean stop marks the end in every record the run touched: %+v", date, d)
		}
	}
	if diskDay(t, "2027-01-11").PartialAll {
		t.Fatal("a clean run leaves its date complete")
	}

	// A run that never stops (a crash), with a call still being written.
	m2 := startMeter()
	r := reserve(t, m2, "d1", OriginUser)
	_ = r
	m3 := startMeter() // the next start
	d = diskDay(t, "2027-01-11")
	if !d.PartialAll || !d.Runs[1].Unclean || d.Runs[0].Unclean {
		t.Fatalf("an entry without its end marks the date partial: %+v", d)
	}
	if dd := d.Defs["d1"]; dd.Sent != 1 || dd.Assumed != 1 || len(dd.Open) != 0 {
		t.Fatalf("a reservation left writing is assumed sent: %+v", dd)
	}
	// m3 crashes too, and the Agent is down for three days.
	_ = m3
	clock.set(at("2027-01-14", "09:00"))
	startMeter()
	for _, date := range []string{"2027-01-12", "2027-01-13", "2027-01-14"} {
		if !diskDay(t, date).PartialAll {
			t.Fatalf("%s: the run without an end may have forwarded calls on dates after its last record", date)
		}
	}
}

func TestMeterCleanGapIsNotPartial(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	startMeter().stop()
	clock.set(at("2027-01-13", "08:00"))
	startMeter()
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-12.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a clean stop leaves no record for the days the Agent was down: %v", err)
	}
	if diskDay(t, "2027-01-13").PartialAll {
		t.Fatal("after a clean run the next date is complete")
	}
}

func TestMeterGapAfterACleanRunFollowingACrashIsNotPartial(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	startMeter()        // crashes
	startMeter().stop() // finds it, and ends cleanly itself
	clock.set(at("2027-01-13", "08:00"))
	startMeter()
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-12.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("only the last run decides the gap: %v", err)
	}
}

func TestMeterFailedWriteMarksTheDefinitionPartial(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	m.stop()
	m = startMeter()
	if err := os.Chmod(meterDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	if err := os.Chmod(meterDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	r = reserve(t, m, "d2", OriginUser)
	m.settle(r, true, false)
	d := diskDay(t, "2027-01-10")
	if dd := d.Defs["d1"]; dd == nil || dd.Sent != 1 || !dd.Partial {
		t.Fatalf("the failed write is kept in memory and the definition is partial: %+v", dd)
	}
	if dd := d.Defs["d2"]; dd.Sent != 1 || dd.Partial {
		t.Fatalf("another definition is not touched: %+v", dd)
	}
}

func TestMeterUnclassifiableIsCountedAndPartial(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	r := m.reserve("d1", OriginTenant, resvUnclassifiable, 0).resv
	m.settleUnclassifiable(r, true)
	r = m.reserve("d1", OriginTenant, resvUnclassifiable, 0).resv
	m.settleUnclassifiable(r, false) // never had a connection
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Unclassifiable != 1 || !dd.Partial || dd.Sent != 0 || len(dd.Open) != 0 {
		t.Fatalf("counters %+v", dd)
	}
}

func TestMeterUnreadableRecordIsPartial(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	startMeter().stop()
	if err := os.WriteFile(filepath.Join(meterDir(), "2027-01-09.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	startMeter()
	if !diskDay(t, "2027-01-09").PartialAll {
		t.Fatal("an unreadable record is replaced by a partial one")
	}
}

func TestMeterPrunesPastTheWindow(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	m.stop()
	clock.set(at("2027-04-11", "08:00")) // 91 days later
	m = startMeter()
	if _, err := os.Stat(filepath.Join(meterDir(), "2027-01-10.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a closed date past the window is deleted: %v", err)
	}
	diskDay(t, "2027-04-11")
	m.stop()
}

func TestMeterUsesTheDeploymentTimeZone(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "05:00")) // 21:00 on the 9th in Los Angeles
	t.Setenv(MeterTZEnv, "")
	m := startMeter()
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	if dd := diskDef(t, "2027-01-09", "d1"); dd.Sent != 1 {
		t.Fatalf("the default zone is Pacific: %+v", dd)
	}
}

func TestMeterMeteringAfterStopUndoesTheEnd(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	m.stop()
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	if d := diskDay(t, "2027-01-10"); d.Runs[0].Ended {
		t.Fatalf("a call after the end mark must leave the run unended: %+v", d)
	}
}

// --- through the relay ------------------------------------------------------------------------

func toolCallBody(id int, tool string) string {
	return `{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"method":"tools/call","params":{"name":"` + tool + `","arguments":{}}}`
}

// relayMeterDef is the relay test server's counters on the open date.
func relayMeterDef(t *testing.T) meterDef {
	t.Helper()
	m := meterCur.Load()
	m.mu.Lock()
	date := m.open
	m.mu.Unlock()
	return diskDef(t, date, relayTestID)
}

func TestRelayMetersToolCalls(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	post := func(body string) {
		t.Helper()
		resp := e.do(http.MethodPost, relayPath(), strings.NewReader(body), map[string]string{"Content-Type": "application/json"})
		readAll(t, resp)
	}
	post(toolCallBody(1, "send_mail"))
	post(toolCallBody(2, "send_mail"))
	post(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if dd := relayMeterDef(t); dd.Sent != 2 || dd.Unclassifiable != 0 || dd.Partial || dd.Origin != OriginUser || len(dd.Open) != 0 {
		t.Fatalf("two tool calls, nothing else: %+v", dd)
	}
	post(`[` + toolCallBody(4, "x") + `]`)
	if dd := relayMeterDef(t); dd.Sent != 2 || dd.Unclassifiable != 1 || !dd.Partial {
		t.Fatalf("a forwarded batch is unclassifiable and makes the day partial: %+v", dd)
	}
	if up.count() != 5 {
		t.Fatalf("metering must not change what is forwarded: %d", up.count())
	}
}

func TestRelayMetersARetriedCallOnce(t *testing.T) {
	up := newUpstream(t, okFor("at-0")) // the initial token is refused, the renewed one passes
	e := newRelayEnv(t, up)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, readAll(t, resp))
	}
	readAll(t, resp)
	if up.count() != 2 {
		t.Fatalf("upstream saw %d attempts, want 2", up.count())
	}
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Assumed != 0 {
		t.Fatalf("one call, however many attempts: %+v", dd)
	}
}

func TestRelayReleasesACallNeverWritten(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	e.refuseUpstream() // connection refused: no byte of the call was written
	wantUnreachable(t, e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil))
	if dd := relayMeterDef(t); dd.Sent != 0 || len(dd.Open) != 0 {
		t.Fatalf("a call never written is released: %+v", dd)
	}
}

func TestRelayAssumesACallWhoseAnswerIsLost(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		// The request arrived; the connection breaks before any answer.
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	})
	e := newRelayEnv(t, up)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil)
	readAll(t, resp)
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Assumed != 1 || len(dd.Open) != 0 {
		t.Fatalf("a call whose answer never came is assumed sent: %+v", dd)
	}
}

func TestRelayWriteDeadlineReleasesACallStuckBeforeTheConnection(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	old, oldDeadline := relayHTTP, meterWriteDeadline
	cleanupAfterRelays(t, func() { relayHTTP, meterWriteDeadline = old, oldDeadline })
	meterWriteDeadline = 100 * time.Millisecond
	tr := relayTransport()
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done() // a dial that never completes
		return nil, ctx.Err()
	}
	relayHTTP = &http.Client{Transport: tr, CheckRedirect: old.CheckRedirect}
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil)
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusGatewayTimeout || !strings.Contains(body, "in time") {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if dd := relayMeterDef(t); dd.Sent != 0 || len(dd.Open) != 0 {
		t.Fatalf("a reservation that never got a connection is released at the deadline: %+v", dd)
	}
}

func TestRelayDeadlineDoesNotCutTheAnswer(t *testing.T) {
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		http.NewResponseController(w).Flush()
		time.Sleep(300 * time.Millisecond) // a slow answer, past the write deadline
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	})
	e := newRelayEnv(t, up)
	oldDeadline := meterWriteDeadline
	cleanupAfterRelays(t, func() { meterWriteDeadline = oldDeadline })
	meterWriteDeadline = 100 * time.Millisecond
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil)
	if body := readAll(t, resp); !strings.Contains(body, `"result"`) {
		t.Fatalf("the deadline covers the first write only, never the answer: %q", body)
	}
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Assumed != 0 {
		t.Fatalf("counters %+v", dd)
	}
}

func TestRelayMetersTheConfirmationLoopOnce(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, jsonAnswer(askThenComplete))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	ch := e.startCall(elicitCallBody, sseHeaders)
	p := waitPending(t, 1)[0]
	if _, err := AnswerElicitation(p.ID, allowOnce); err != nil {
		t.Fatal(err)
	}
	waitCall(t, ch)
	if up.count() != 2 {
		t.Fatalf("server got %d requests, want 2", up.count())
	}
	if dd := relayMeterDef(t); dd.Sent != 1 {
		t.Fatalf("the held call and its retry are one call: %+v", dd)
	}
}

func TestRelayDoesNotMeterWhatItRefuses(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(`[`+toolCallBody(1, "x")+`]`), nil)
	readAll(t, resp)
	if resp.StatusCode != http.StatusBadRequest || up.count() != 0 {
		t.Fatalf("status %d, forwarded %d", resp.StatusCode, up.count())
	}
	if dd := relayMeterDef(t); dd.Unclassifiable != 0 || dd.Partial {
		t.Fatalf("a refused POST is not counted as forwarded: %+v", dd)
	}
}

// --- review round 1: faults one at a time ------------------------------------------------------

// unwritable makes the meter's directory refuse new files until the returned func is called.
func unwritable(t *testing.T) func() {
	t.Helper()
	if err := os.Chmod(meterDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if !restored {
			restored = true
			if err := os.Chmod(meterDir(), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(restore)
	return restore
}

func TestMeterKeepsAFailedDayAcrossMidnight(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "23:58"))
	m := startMeter()
	restore := unwritable(t)
	r := reserve(t, m, "d1", OriginUser) // fails to persist
	m.settle(r, true, false)             // fails too
	clock.set(at("2027-01-11", "00:01"))
	// The date moves on while the disk still fails: the new date's record cannot take this run's
	// entry, so nothing is forwarded under it.
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterNoEntry {
		t.Fatalf("a call under a date without the run's entry: %+v", a)
	}
	restore()
	r = reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	m.stop()
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 || !dd.Partial || len(dd.Open) != 0 {
		t.Fatalf("the day before midnight lost its failed write: %+v", dd)
	}
	// Nothing went out under the new date before its entry was written, so the failed entry
	// write marks nothing there.
	if d := diskDay(t, "2027-01-11"); d.Defs["d1"].Sent != 1 || d.partialFor("d1") || !d.hasRun(m.run) {
		t.Fatalf("the day after: %+v", d)
	}
}

func TestMeterSettlesAfterMidnightWithAFailedWrite(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "23:59"))
	m := startMeter()
	r := reserve(t, m, "d1", OriginUser)
	clock.set(at("2027-01-11", "00:01"))
	reserve(t, m, "d2", OriginUser) // the date moves on with the first call still open
	restore := unwritable(t)
	m.settle(r, true, false) // the settlement of the earlier date cannot be written
	restore()
	m.stop()
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 || !dd.Partial || len(dd.Open) != 0 {
		t.Fatalf("the earlier date's late settlement was dropped: %+v", dd)
	}
}

func TestMeterKeepsARecoveryItCouldNotWrite(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	reserve(t, m, "d1", OriginUser) // left writing by a crash
	restore := unwritable(t)
	m2 := startMeter() // its recovery cannot be written
	restore()
	r := reserve(t, m2, "d2", OriginUser)
	m2.settle(r, true, false)
	d := diskDay(t, "2027-01-10")
	if dd := d.Defs["d1"]; dd.Sent != 1 || dd.Assumed != 1 || len(dd.Open) != 0 || !d.PartialAll {
		t.Fatalf("the recovered state was lost: %+v %+v", d, dd)
	}
}

func TestMeterMovesACorruptRecordAside(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	startMeter().stop()
	p := filepath.Join(meterDir(), "2027-01-10.json")
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	startMeter()
	matches, _ := filepath.Glob(p + ".bad-*")
	if len(matches) != 1 {
		t.Fatalf("the corrupt original was not kept: %v", matches)
	}
	if kept, _ := os.ReadFile(matches[0]); string(kept) != "{not json" {
		t.Fatalf("the original changed: %q", kept)
	}
	if !diskDay(t, "2027-01-10").PartialAll {
		t.Fatal("its date is partial")
	}
}

// Only the day file is unreadable (its directory stays writable): it is not moved aside, and
// once it can be read again its counts are back.
func TestMeterKeepsARecordThatWasOnlyUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a file with mode 000")
	}
	clock := withMeterHome(t, at("2027-01-09", "08:00"))
	startMeter().stop() // the first start of a home marks its date partial: use the next one
	clock.set(at("2027-01-10", "08:00"))
	m := startMeter()
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	m.stop()
	if diskDay(t, "2027-01-10").PartialAll {
		t.Fatal("the test needs a complete record to start from")
	}
	p := filepath.Join(meterDir(), "2027-01-10.json")
	if err := os.Chmod(p, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(p); err == nil {
		t.Fatal("the file is still readable")
	}
	restore := func() { _ = os.Chmod(p, 0o600) }
	t.Cleanup(restore)
	m2 := startMeter()
	if matches, _ := filepath.Glob(filepath.Join(meterDir(), "*.bad-*")); len(matches) != 0 {
		t.Fatalf("an unreadable record was moved aside: %v", matches)
	}
	restore()
	r = reserve(t, m2, "d1", OriginUser)
	m2.settle(r, true, false)
	m2.stop()
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 2 {
		t.Fatalf("the original counts were lost: %+v", dd)
	}
	if d := diskDay(t, "2027-01-10"); d.PartialAll {
		t.Fatalf("a date that was only unreadable for a while reads partial: %+v", d)
	}
	if matches, _ := filepath.Glob(filepath.Join(meterDir(), "*.bad-*")); len(matches) != 0 {
		t.Fatalf("moved aside after it became readable: %v", matches)
	}
}

func TestMeterRefusesARecordWithANullDefinition(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	startMeter().stop()
	bad := `{"date":"2027-01-10","defs":{"d1":null},"runs":[{"id":"r","started":"2027-01-10T08:00:00Z","ended":true}]}`
	if err := os.WriteFile(filepath.Join(meterDir(), "2027-01-10.json"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	m := startMeter() // must not panic
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	if d := diskDay(t, "2027-01-10"); !d.PartialAll || d.Defs["d1"].Sent != 1 {
		t.Fatalf("%+v", d)
	}
}

func TestMeterLostOpenRecordIsPartial(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-09", "08:00"))
	startMeter().stop()
	clock.set(at("2027-01-10", "08:00"))
	m := startMeter()
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	m.stop()
	if diskDay(t, "2027-01-10").PartialAll {
		t.Fatal("precondition: the date is complete")
	}
	if err := os.Remove(filepath.Join(meterDir(), "2027-01-10.json")); err != nil {
		t.Fatal(err)
	}
	startMeter()
	if !diskDay(t, "2027-01-10").PartialAll {
		t.Fatal("a metered date whose record was lost must not come back complete")
	}
}

func TestMeterSealedStoreCannotOverwriteItsSuccessor(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m1 := startMeter()
	r1 := reserve(t, m1, "d1", OriginUser)
	closeMeter(m1)
	m2 := startMeter() // closes r1 as assumed sent
	r2 := reserve(t, m2, "d1", OriginUser)
	m2.settle(r2, true, false)
	m1.settle(r1, true, false) // the old relay's handler finishes late
	m1.stop()
	if m1.reserveWriting("d1", OriginUser).verdict != meterSealed {
		t.Fatal("a sealed store took a reservation")
	}
	d := diskDay(t, "2027-01-10")
	if dd := d.Defs["d1"]; dd.Sent != 2 || dd.Assumed != 1 {
		t.Fatalf("counters %+v", dd)
	}
	found := false
	for _, run := range d.Runs {
		found = found || run.ID == m2.run
	}
	if !found {
		t.Fatalf("the successor's run entry was overwritten: %+v", d.Runs)
	}
}

// traced is the trace firstAttempt attached to its context.
func traced(t *testing.T, ctx context.Context) *httptrace.ClientTrace {
	t.Helper()
	tr := httptrace.ContextClientTrace(ctx)
	if tr == nil || tr.WroteRequest == nil {
		t.Fatal("no trace")
	}
	return tr
}

func TestMeterHandedRequestOutlivesTheDeadline(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	old := meterWriteDeadline
	t.Cleanup(func() { meterWriteDeadline = old })
	meterWriteDeadline = 50 * time.Millisecond

	c := newMeterCall(m, ServerDef{ID: "d1", Origin: OriginUser}, "x", true, nil, nil, nil)
	ctx, done, p := c.firstAttempt(context.Background())
	if p != nil {
		t.Fatal(p.msg)
	}
	tr := traced(t, ctx)
	tr.GotConn(httptrace.GotConnInfo{})
	tr.WroteRequest(httptrace.WroteRequestInfo{})
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 0 || dd.Open == nil {
		t.Fatalf("a request in the connection's buffer is not proof it was sent: %+v", dd)
	}
	time.Sleep(150 * time.Millisecond)
	if ctx.Err() != nil || c.deadlineHit() {
		t.Fatal("the deadline cut a request the transport had taken")
	}
	done(nil, errors.New("the answer was lost"))
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 || dd.Assumed != 1 || len(dd.Open) != 0 {
		t.Fatalf("an attempt with a connection and no answer is assumed sent: %+v", dd)
	}
}

func TestMeterFailedWriteKeepsTheDeadline(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	old := meterWriteDeadline
	t.Cleanup(func() { meterWriteDeadline = old })
	meterWriteDeadline = 50 * time.Millisecond

	c := newMeterCall(m, ServerDef{ID: "d1", Origin: OriginUser}, "x", true, nil, nil, nil)
	ctx, done, _ := c.firstAttempt(context.Background())
	tr := traced(t, ctx)
	tr.GotConn(httptrace.GotConnInfo{})
	tr.WroteRequest(httptrace.WroteRequestInfo{Err: errors.New("broken pipe")}) // the transport may retry
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a failed write stopped the deadline")
	}
	if !c.deadlineHit() {
		t.Fatal("the deadline is reported")
	}
	tr.WroteRequest(httptrace.WroteRequestInfo{}) // too late: the deadline decided first
	done(nil, ctx.Err())
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 || dd.Assumed != 1 {
		t.Fatalf("an attempt that had a connection and hit the deadline is assumed sent: %+v", dd)
	}
}

func TestRelayHoldsTheReservationUntilTheAnswer(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		<-release // the request has been read in full; no header yet
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	})
	e := newRelayEnv(t, up)
	t.Cleanup(free) // before the upstream's own cleanup, which waits for this handler
	ch := e.startCall(toolCallBody(1, "x"), nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		dd := relayMeterDef(t)
		if up.count() == 1 && len(dd.Open) == 1 && dd.Sent == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a call the server holds is an open reservation, written ahead: %+v", dd)
		}
		time.Sleep(10 * time.Millisecond)
	}
	free()
	waitCall(t, ch)
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Assumed != 0 || len(dd.Open) != 0 {
		t.Fatalf("settled as sent on the answer: %+v", dd)
	}
}

func TestRelayDoesNotCountAnUnclassifiablePOSTNeverSent(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	batch := `[` + toolCallBody(1, "x") + `]`
	// No grant: refused before any connection.
	if err := secrets.Update(func(s *secrets.Data) error { s.MCPOAuth = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(batch), nil)
	readAll(t, resp)
	if resp.StatusCode != http.StatusBadGateway || up.count() != 0 {
		t.Fatalf("status %d, forwarded %d", resp.StatusCode, up.count())
	}
	if dd := relayMeterDef(t); dd.Unclassifiable != 0 || dd.Partial {
		t.Fatalf("a POST refused before the connection changed the counters: %+v", dd)
	}
}

func TestRelayDoesNotCountAnUnclassifiablePOSTRefusedByTheServer(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	e.refuseUpstream()
	wantUnreachable(t, e.do(http.MethodPost, relayPath(), strings.NewReader(`[`+toolCallBody(1, "x")+`]`), nil))
	if dd := relayMeterDef(t); dd.Unclassifiable != 0 || dd.Partial || len(dd.Open) != 0 {
		t.Fatalf("a POST whose connection was refused changed the counters: %+v", dd)
	}
}

func TestRelayCountsAToolCallWithoutAnIDAsUnclassifiable(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial")) // a lenient server that answers anything
	e := newRelayEnv(t, up)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"x"}}`), nil)
	readAll(t, resp)
	if dd := relayMeterDef(t); dd.Sent != 0 || dd.Unclassifiable != 1 || !dd.Partial {
		t.Fatalf("%+v", dd)
	}
}

func TestRelayHeldCallThatCannotBeSortedIsUnclassifiable(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, jsonAnswer(func(_ int, id string) string { return completeFor(id) }))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	body := strings.Replace(elicitCallBody, `"jsonrpc":"2.0",`, "", 1)
	if c := classifyPOST(http.Header{}, []byte(body)); c.kind != postUnclassifiable {
		t.Fatalf("precondition: %+v", c)
	}
	waitCall(t, e.startCall(body, sseHeaders))
	if up.count() != 1 {
		t.Fatalf("forwarded %d", up.count())
	}
	if dd := relayMeterDef(t); dd.Sent != 0 || dd.Unclassifiable != 1 || !dd.Partial {
		t.Fatalf("what the held path sends unsorted is unclassifiable, never a tool call: %+v", dd)
	}
}

// --- review round 2 ----------------------------------------------------------------------------

func TestRelaySendsNothingWhenTheDeadlinePassedWhilePersisting(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	// A first call leaves a kept-alive connection, on which a request would go out at once.
	readAll(t, e.do(http.MethodPost, relayPath(), strings.NewReader(`{"jsonrpc":"2.0","id":0,"method":"tools/list"}`), nil))
	old := meterWriteDeadline
	cleanupAfterRelays(t, func() { meterWriteDeadline = old })
	meterWriteDeadline = time.Nanosecond // spent before the reservation is persisted
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil)
	readAll(t, resp)
	if resp.StatusCode != http.StatusGatewayTimeout || up.count() != 1 {
		t.Fatalf("status %d, upstream saw %d", resp.StatusCode, up.count())
	}
	if dd := relayMeterDef(t); dd.Sent != 0 || len(dd.Open) != 0 {
		t.Fatalf("a call never sent is released: %+v", dd)
	}
}

// failingConn is a connection whose every write fails, as a socket reset under the final flush.
type failingConn struct{ net.Conn }

func (failingConn) Write([]byte) (int, error) { return 0, errors.New("connection reset by peer") }

func TestRelayAssumesACallWhoseFinalWriteFails(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	old := relayHTTP
	cleanupAfterRelays(t, func() { relayHTTP = old })
	tr := relayTransport()
	var d net.Dialer
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return failingConn{c}, nil
	}
	relayHTTP = &http.Client{Transport: tr, CheckRedirect: old.CheckRedirect}
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil)
	readAll(t, resp)
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Assumed != 1 || len(dd.Open) != 0 {
		t.Fatalf("a call whose write failed on a connection is assumed sent, not sent and not released: %+v", dd)
	}
}

func TestMeterWaitsForADirectoryItCannotRead(t *testing.T) {
	withMeterHome(t, at("2027-01-09", "08:00"))
	startMeter().stop()
	m := startMeter()
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	m.stop()
	if err := os.Chmod(meterDir(), 0o000); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if !restored {
			restored = true
			_ = os.Chmod(meterDir(), 0o700)
		}
	}
	t.Cleanup(restore)
	m2 := startMeter() // nothing can be listed, read or moved aside
	// Its entry is not on disk: no call is forwarded until it is.
	if a := m2.reserveWriting("d1", OriginUser); a.verdict != meterNoEntry {
		t.Fatalf("a call without the run's entry on disk: %+v", a)
	}
	restore()
	r = reserve(t, m2, "d1", OriginUser) // the next call finds the directory back
	m2.settle(r, true, false)
	m2.stop()
	d := diskDay(t, "2027-01-09")
	if dd := d.Defs["d1"]; dd.Sent != 2 || !d.PartialAll {
		t.Fatalf("the original's counts were lost or the date reads complete: %+v %+v", d, dd)
	}
	if len(d.Runs) != 3 {
		t.Fatalf("every run's entry is kept: %+v", d.Runs)
	}
	if matches, _ := filepath.Glob(filepath.Join(meterDir(), "*.bad-*")); len(matches) != 0 {
		t.Fatalf("a record that was only unreadable for a while is not moved aside: %v", matches)
	}
}

func TestMeterLostClosedRecordIsPartial(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-08", "08:00"))
	startMeter().stop()
	clock.set(at("2027-01-09", "08:00"))
	m := startMeter()
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	clock.set(at("2027-01-10", "08:00"))
	r = reserve(t, m, "d1", OriginUser) // the 9th is closed and dropped from memory
	m.settle(r, true, false)
	m.stop()
	if err := os.Remove(filepath.Join(meterDir(), "2027-01-09.json")); err != nil {
		t.Fatal(err)
	}
	startMeter()
	if !diskDay(t, "2027-01-09").PartialAll {
		t.Fatal("a closed date whose record was lost must not read complete or vanish")
	}
	if diskDay(t, "2027-01-10").PartialAll {
		t.Fatal("the other dates are not touched")
	}
}

func TestMeterUnknownReservationStateIsAssumedAndPartial(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-09", "08:00"))
	startMeter().stop()
	clock.set(at("2027-01-10", "08:00"))
	m := startMeter()
	reserve(t, m, "d1", OriginUser)
	m.stop() // a clean stop leaves the reservation open
	p := filepath.Join(meterDir(), "2027-01-10.json")
	b, _ := os.ReadFile(p)
	b = []byte(strings.Replace(string(b), `"writing"`, `"wr1ting"`, 1))
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	startMeter()
	d := diskDay(t, "2027-01-10")
	if dd := d.Defs["d1"]; dd.Sent != 1 || dd.Assumed != 1 || len(dd.Open) != 0 || !d.PartialAll {
		t.Fatalf("%+v %+v", d, dd)
	}
}

func TestRelaySupersededRelayRefusesToolCalls(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	a := newRelayEnv(t, up)
	stopB, err := StartRelay() // a second relay while the first still listens
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopB)
	resp := a.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil)
	readAll(t, resp)
	if resp.StatusCode != http.StatusServiceUnavailable || up.count() != 0 {
		t.Fatalf("the superseded relay sent a call it cannot meter: status %d, upstream %d", resp.StatusCode, up.count())
	}
	baseB, keyB, _ := relayEndpoint()
	req, _ := http.NewRequest(http.MethodPost, baseB+relayTestID, strings.NewReader(toolCallBody(2, "x")))
	req.Header.Set(RelayKeyHeader, keyB)
	respB, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, respB)
	if dd := relayMeterDef(t); dd.Sent != 1 {
		t.Fatalf("the current relay counts in its own store: %+v", dd)
	}
}

func TestMeterOpensOneStoreAtATime(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	var wg sync.WaitGroup
	stores := make([]*meterStore, 4)
	for i := range stores {
		wg.Add(1)
		go func(i int) { defer wg.Done(); stores[i] = openMeter() }(i)
	}
	wg.Wait()
	cur := meterCur.Load()
	t.Cleanup(func() { closeMeter(cur) })
	for _, s := range stores {
		s.mu.Lock()
		sealed := s.sealed
		s.mu.Unlock()
		if (s == cur) == sealed {
			t.Fatalf("every store but the current one is sealed (current %p, %p sealed=%v)", cur, s, sealed)
		}
	}
	if d := diskDay(t, "2027-01-10"); len(d.Runs) != 4 {
		t.Fatalf("every store recovered after the one before it closed: %+v", d.Runs)
	}
}

// --- review round 3 ----------------------------------------------------------------------------

func TestMeterMakesTheDirectoryWhenALaterWriteCan(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	parent := filepath.Dir(meterDir())
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	m := startMeter() // the directory cannot be made now
	if _, err := os.Stat(meterDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("precondition: %v", err)
	}
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterNoEntry {
		t.Fatalf("a call without the run's entry on disk: %+v", a)
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	m.stop()
	d := diskDay(t, "2027-01-10")
	if dd := d.Defs["d1"]; dd == nil || dd.Sent != 1 || len(d.Runs) != 1 || !d.Runs[0].Ended {
		t.Fatalf("what was metered in memory is written once the directory can be made: %+v", d)
	}
	if st, err := m.readState(); err != nil || st.Open != "2027-01-10" {
		t.Fatalf("state.json is written too: %+v %v", st, err)
	}
	if err := os.RemoveAll(meterDir()); err != nil {
		t.Fatal(err)
	}
	m2 := startMeter()
	if err := os.RemoveAll(meterDir()); err != nil { // gone after state.json was written
		t.Fatal(err)
	}
	r = reserve(t, m2, "d1", OriginUser)
	m2.settle(r, true, false)
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 {
		t.Fatalf("a record is written into a directory made again: %+v", dd)
	}
}

func TestMeterKeepsCompleteDatesItCannotList(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-09", "08:00"))
	startMeter().stop()
	clock.set(at("2027-01-10", "08:00"))
	m := startMeter()
	r := reserve(t, m, "d1", OriginUser)
	m.settle(r, true, false)
	m.stop()
	if diskDay(t, "2027-01-10").PartialAll {
		t.Fatal("precondition: the 10th is complete")
	}
	if err := os.Chmod(meterDir(), 0o300); err != nil { // writable and searchable, not listable
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(meterDir(), 0o700) })
	startMeter().stop()
	if err := os.Chmod(meterDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if d := diskDay(t, "2027-01-10"); d.PartialAll || d.Defs["d1"].Sent != 1 {
		t.Fatalf("a record that could not be listed but could be read is not lost: %+v", d)
	}
}

func TestMeterIgnoresDatesThatAreNotOnTheCalendar(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	startMeter().stop()
	if err := os.WriteFile(filepath.Join(meterDir(), "state.json"), []byte(`{"open":"2027-13-45","dates":["2027-13-45","2027-01-10"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(meterDir(), "2027-02-30.json"), []byte(`{"date":"2027-02-30"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := startMeter()
	if m.open != "2027-01-10" {
		t.Fatalf("the open date moved to %s", m.open)
	}
	if d := diskDay(t, "2027-01-10"); len(d.Runs) != 2 {
		t.Fatalf("the second run meters under the real date: %+v", d.Runs)
	}
	if st, err := m.readState(); err != nil || st.Open != "2027-01-10" {
		t.Fatalf("state.json is rewritten from the records: %+v %v", st, err)
	}
}

func TestRelaySupersededRelayRefusesUnclassifiablePOSTs(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	a := newRelayEnv(t, up)
	stopB, err := StartRelay()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopB)
	resp := a.do(http.MethodPost, relayPath(), strings.NewReader(`[`+toolCallBody(1, "x")+`]`), nil)
	readAll(t, resp)
	if resp.StatusCode != http.StatusServiceUnavailable || up.count() != 0 {
		t.Fatalf("the superseded relay sent a POST it cannot meter: status %d, upstream %d", resp.StatusCode, up.count())
	}
}

func TestRelaySupersededWhileConnectingLeavesItsCallsToTheNextStore(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	a := newRelayEnv(t, up)
	old := relayHTTP
	cleanupAfterRelays(t, func() { relayHTTP = old })
	release, dialing := make(chan struct{}), make(chan struct{}, 2)
	open := sync.OnceFunc(func() { close(release) })
	t.Cleanup(open) // before the stop, which a handler still dialing would keep waiting
	tr := relayTransport()
	var d net.Dialer
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialing <- struct{}{}
		<-release
		return d.DialContext(ctx, network, addr)
	}
	relayHTTP = &http.Client{Transport: tr, CheckRedirect: old.CheckRedirect}
	var wg sync.WaitGroup
	for _, body := range []string{toolCallBody(1, "x"), `[` + toolCallBody(2, "x") + `]`} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			readAll(t, a.do(http.MethodPost, relayPath(), strings.NewReader(body), nil))
		}()
	}
	<-dialing
	<-dialing
	stopB, err := StartRelay() // seals A's store while both wait for their connection
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopB)
	open()
	wg.Wait()
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Assumed != 1 || dd.Unclassifiable != 1 || !dd.Partial || len(dd.Open) != 0 {
		t.Fatalf("what A had in flight is counted by B's recovery: %+v", dd)
	}
}

func TestRelayPublishesOnlyAMeteringRelay(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	newRelayEnv(t, up)
	hold, entered := make(chan struct{}), make(chan struct{})
	var first atomic.Bool // not a sync.Once: its Do would hold B too
	relayBeforePublish = func() {
		if first.CompareAndSwap(false, true) {
			close(entered)
			<-hold
		}
	}
	t.Cleanup(func() { relayBeforePublish = nil })
	aDone, bDone := make(chan func()), make(chan func())
	start := func(done chan func()) {
		stop, err := StartRelay()
		if err != nil {
			t.Error(err)
		}
		done <- stop
	}
	go start(aDone)
	<-entered // A has opened its store and not published yet
	go start(bDone)
	var stopB func()
	select {
	case stopB = <-bDone: // B finished first: only possible if it did not wait for A
	case <-time.After(300 * time.Millisecond):
	}
	close(hold)
	stopA := <-aDone
	if stopB == nil {
		stopB = <-bDone
	}
	t.Cleanup(func() { stopA(); stopB() })
	base, key, ok := relayEndpoint()
	if !ok {
		t.Fatal("no endpoint")
	}
	req, _ := http.NewRequest(http.MethodPost, base+relayTestID, strings.NewReader(toolCallBody(1, "x")))
	req.Header.Set(RelayKeyHeader, key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if resp.StatusCode != http.StatusOK || up.count() != 1 {
		t.Fatalf("the published endpoint refuses tool calls: status %d, upstream %d", resp.StatusCode, up.count())
	}
}

// --- review round 4 ----------------------------------------------------------------------------

func TestMeterRemembersEarlierDatesWhenTheDirectoryIsMadeAgain(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-08", "08:00"))
	startMeter().stop()
	clock.set(at("2027-01-09", "08:00"))
	m := startMeter() // a later run; the 8th is closed and known only from state.json
	if err := os.RemoveAll(meterDir()); err != nil {
		t.Fatal(err)
	}
	r := reserve(t, m, "d1", OriginUser) // makes the directory again
	m.settle(r, true, false)
	m.stop()
	startMeter()
	if !diskDay(t, "2027-01-08").PartialAll {
		t.Fatal("a metered date whose record went with the directory must come back partial")
	}
	if d := diskDay(t, "2027-01-09"); d.Defs["d1"].Sent != 1 {
		t.Fatalf("the open date is written from memory: %+v", d)
	}
}

func TestNextDayStartIsAlwaysAhead(t *testing.T) {
	for _, name := range []string{"America/Santiago", "America/Los_Angeles", "UTC"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Skipf("no zone data for %s: %v", name, err)
		}
		for ts := time.Date(2027, 1, 1, 0, 30, 0, 0, loc); ts.Year() == 2027; ts = ts.Add(time.Hour) {
			next := nextDayStart(ts)
			if !next.After(ts) || next.Format(time.DateOnly) == ts.Format(time.DateOnly) || next.Sub(ts) > 25*time.Hour {
				t.Fatalf("%s: after %v comes %v", name, ts, next)
			}
			if prev := next.Add(-time.Minute); prev.Format(time.DateOnly) == next.Format(time.DateOnly) {
				t.Fatalf("%s: %v is not where the day begins", name, next)
			}
		}
	}
	loc, _ := time.LoadLocation("America/Santiago")
	late := time.Date(2027, 9, 4, 23, 30, 0, 0, loc)
	if time.Date(2027, 9, 5, 0, 0, 0, 0, loc).After(late) {
		t.Skip("this zone data has a midnight on 2027-09-05")
	}
	if next := nextDayStart(late); next.Sub(late) != 30*time.Minute {
		t.Fatalf("the day without a midnight begins at 01:00 summer time: %v", next)
	}
}

func TestRelayEndpointIsNeverASealedRelay(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	newRelayEnv(t, up)
	_, keyA, _ := relayEndpoint()
	hold, entered := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	relayBeforePublish = func() { close(entered); <-hold }
	t.Cleanup(func() { relayBeforePublish = nil })
	t.Cleanup(release) // a failure must not leave B holding the lifecycle that A's stop needs
	bDone := make(chan func(), 1)
	go func() {
		stop, err := StartRelay()
		if err != nil {
			t.Error(err)
		}
		bDone <- stop
	}()
	<-entered // B has sealed A's store and not published yet
	type ep struct{ base, key string }
	got := make(chan ep, 1)
	go func() { b, k, _ := relayEndpoint(); got <- ep{b, k} }()
	select {
	case e := <-got:
		t.Fatalf("the endpoint was read mid-handover: %+v (A's key %v)", e, e.key == keyA)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	t.Cleanup(<-bDone)
	e := <-got
	req, _ := http.NewRequest(http.MethodPost, e.base+relayTestID, strings.NewReader(toolCallBody(1, "x")))
	req.Header.Set(RelayKeyHeader, e.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if resp.StatusCode != http.StatusOK || up.count() != 1 {
		t.Fatalf("the endpoint read during the handover refuses tool calls: status %d", resp.StatusCode)
	}
}

func TestRelayStaleStopKeepsTheCurrentEndpoint(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	a := newRelayEnv(t, up)
	a.stop()
	stopB, err := StartRelay() // takes A's saved port again
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopB)
	a.stop()
	if _, _, ok := relayEndpoint(); !ok {
		t.Fatal("a stop run again withdrew the relay that replaced it")
	}
}
