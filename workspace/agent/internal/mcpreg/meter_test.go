package mcpreg

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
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
		{"empty", plain, ``, postClass{}},
	}
	for _, c := range cases {
		if got := classifyPOST(c.hdr, []byte(c.body)); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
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
	r1 := m.reserveWriting("d1", OriginTenant)
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Open[r1.id] != resvWriting {
		t.Fatalf("the reservation was not persisted as writing before the write: %+v", dd)
	}
	m.settle(r1, true, false)
	m.settle(r1, true, false) // a late second settlement changes nothing
	r2 := m.reserveWriting("d1", OriginTenant)
	m.settle(r2, false, false) // released: nothing was written
	r3 := m.reserveWriting("d1", OriginTenant)
	m.settle(r3, false, true)
	dd := diskDef(t, "2027-01-10", "d1")
	if dd.Sent != 2 || dd.Assumed != 1 || len(dd.Open) != 0 || dd.Origin != OriginTenant || dd.Partial {
		t.Fatalf("counters %+v", dd)
	}
}

func TestMeterKeepsTheAdmissionDateAndNeverMovesBack(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "23:59"))
	m := startMeter()
	late := m.reserveWriting("d1", OriginUser)
	clock.set(at("2027-01-11", "00:01"))
	m.settle(late, true, false)
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 {
		t.Fatalf("a call admitted at 23:59 belongs to its day: %+v", dd)
	}
	r := m.reserveWriting("d1", OriginUser)
	m.settle(r, true, false)
	if dd := diskDef(t, "2027-01-11", "d1"); dd.Sent != 1 {
		t.Fatalf("the next day %+v", dd)
	}
	// A clock moved back cannot reopen a closed date, in this run or the next.
	clock.set(at("2027-01-10", "12:00"))
	r = m.reserveWriting("d1", OriginUser)
	m.settle(r, true, false)
	m.stop()
	m2 := startMeter()
	r = m2.reserveWriting("d1", OriginUser)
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
	r := m2.reserveWriting("d1", OriginUser)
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
	r := m.reserveWriting("d1", OriginUser)
	m.settle(r, true, false)
	if err := os.Chmod(meterDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	r = m.reserveWriting("d2", OriginUser)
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
	r := m.reserveWriting("d1", OriginUser)
	m.settle(r, true, false)
	if dd := diskDef(t, "2027-01-09", "d1"); dd.Sent != 1 {
		t.Fatalf("the default zone is Pacific: %+v", dd)
	}
}

func TestMeterMeteringAfterStopUndoesTheEnd(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	m.stop()
	r := m.reserveWriting("d1", OriginUser)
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

func TestRelayAssumesACallWhoseFateIsUnknown(t *testing.T) {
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
		t.Fatalf("a call that may have been written counts as assumed sent: %+v", dd)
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
