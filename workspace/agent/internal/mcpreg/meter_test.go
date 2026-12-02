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
	r, ok := m.reserveWriting(def, origin)
	if !ok {
		t.Fatal("the store refused a reservation")
	}
	return r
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
	m.unclassifiable("d1", OriginTenant)
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Unclassifiable != 1 || !dd.Partial || dd.Sent != 0 {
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
	up.srv.Close() // connection refused: no byte of the call was written
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), nil)
	readAll(t, resp)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if dd := relayMeterDef(t); dd.Sent != 0 || len(dd.Open) != 0 {
		t.Fatalf("a call never written is released: %+v", dd)
	}
}

func TestRelayCountsAWrittenCallWhoseAnswerIsLost(t *testing.T) {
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
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Assumed != 0 || len(dd.Open) != 0 {
		t.Fatalf("a call the transport wrote is sent, whatever became of its answer: %+v", dd)
	}
}

func TestRelayWriteDeadlineReleasesACallStuckBeforeTheConnection(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	old, oldDeadline := relayHTTP, meterWriteDeadline
	t.Cleanup(func() { relayHTTP, meterWriteDeadline = old, oldDeadline })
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
	t.Cleanup(func() { meterWriteDeadline = oldDeadline })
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
	r = reserve(t, m, "d1", OriginUser) // the date moves on while the disk still fails
	m.settle(r, true, false)
	restore()
	m.stop()
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 || !dd.Partial || len(dd.Open) != 0 {
		t.Fatalf("the day before midnight lost its failed write: %+v", dd)
	}
	if dd := diskDef(t, "2027-01-11", "d1"); dd.Sent != 1 || !dd.Partial {
		t.Fatalf("the day after: %+v", dd)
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

func TestMeterMovesAnUnreadableRecordAside(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	startMeter().stop()
	orig, err := os.ReadFile(filepath.Join(meterDir(), "2027-01-10.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(meterDir(), "2027-01-10.json"), 0o000); err != nil {
		t.Fatal(err)
	}
	startMeter()
	matches, _ := filepath.Glob(filepath.Join(meterDir(), "2027-01-10.json.bad-*"))
	if len(matches) != 1 {
		t.Fatalf("the unreadable original was not kept: %v", matches)
	}
	_ = os.Chmod(matches[0], 0o600)
	if kept, _ := os.ReadFile(matches[0]); string(kept) != string(orig) {
		t.Fatalf("the original changed: %q", kept)
	}
	if !diskDay(t, "2027-01-10").PartialAll {
		t.Fatal("its date is partial")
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
	if _, ok := m1.reserveWriting("d1", OriginUser); ok {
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

func TestMeterWrittenRequestOutlivesTheDeadline(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	meterCur.Store(startMeter())
	t.Cleanup(func() { meterCur.Store(nil) })
	old := meterWriteDeadline
	t.Cleanup(func() { meterWriteDeadline = old })
	meterWriteDeadline = 50 * time.Millisecond

	c := newMeterCall(ServerDef{ID: "d1", Origin: OriginUser}, "x", true, false)
	ctx, done, p := c.firstAttempt(context.Background())
	if p != nil {
		t.Fatal(p.msg)
	}
	tr := traced(t, ctx)
	tr.GotConn(httptrace.GotConnInfo{})
	tr.WroteRequest(httptrace.WroteRequestInfo{})
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 || len(dd.Open) != 0 {
		t.Fatalf("a written request is sent before any answer: %+v", dd)
	}
	time.Sleep(150 * time.Millisecond)
	if ctx.Err() != nil || c.deadlineHit() {
		t.Fatal("the deadline cut a request that had been written")
	}
	done(nil, errors.New("the answer was lost"))
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 || dd.Assumed != 0 {
		t.Fatalf("a lost answer does not make a written call assumed or count it twice: %+v", dd)
	}
}

func TestMeterFailedWriteKeepsTheDeadline(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	meterCur.Store(startMeter())
	t.Cleanup(func() { meterCur.Store(nil) })
	old := meterWriteDeadline
	t.Cleanup(func() { meterWriteDeadline = old })
	meterWriteDeadline = 50 * time.Millisecond

	c := newMeterCall(ServerDef{ID: "d1", Origin: OriginUser}, "x", true, false)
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

func TestRelaySettlesSentBeforeTheAnswer(t *testing.T) {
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
		if dd.Sent == 1 && len(dd.Open) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a call the server has read is not counted as sent: %+v", dd)
		}
		time.Sleep(10 * time.Millisecond)
	}
	free()
	waitCall(t, ch)
	if dd := relayMeterDef(t); dd.Sent != 1 {
		t.Fatalf("counted twice: %+v", dd)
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
	up.srv.Close()
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(`[`+toolCallBody(1, "x")+`]`), nil)
	readAll(t, resp)
	if dd := relayMeterDef(t); dd.Unclassifiable != 0 || dd.Partial {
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

func TestRelayHeldCallThatCannotBeSortedIsAlsoUnclassifiable(t *testing.T) {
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
	if dd := relayMeterDef(t); dd.Sent != 1 || dd.Unclassifiable != 1 || !dd.Partial {
		t.Fatalf("the held path counts what it cannot sort like every other path: %+v", dd)
	}
}
