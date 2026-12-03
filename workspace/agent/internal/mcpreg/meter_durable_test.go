package mcpreg

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// syncedNames records the files meterFileSync is asked to sync, and lets fail refuse some.
func syncedNames(t *testing.T, fail func(name string) bool) func() []string {
	t.Helper()
	old := meterFileSync
	t.Cleanup(func() { meterFileSync = old })
	var mu sync.Mutex
	var names []string
	meterFileSync = func(f *os.File) error {
		mu.Lock()
		names = append(names, f.Name())
		mu.Unlock()
		if fail != nil && fail(f.Name()) {
			return errors.New("I/O error")
		}
		return old(f)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), names...)
	}
}

func anySuffix(names []string, suffix string) bool {
	for _, n := range names {
		if strings.HasSuffix(n, suffix) {
			return true
		}
	}
	return false
}

// A run entry a host reset could take back does not let calls through: what they forwarded would
// sit behind a record that reads as never metered by this run.
func TestMeterRunEntryWaitsForTheSync(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	meterDirSync = func(string) error { return errors.New("I/O error") }
	m := startMeter()
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterNoEntry {
		t.Fatalf("an entry renamed into place but not synced let a call through: %v", a.verdict)
	}
	meterDirSync = old
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterAdmitted {
		t.Fatalf("synced: %v", a.verdict)
	}
}

// The open date and the list of metered dates are synced: an open date taken back could reopen a
// closed date.
func TestMeterStateIsSynced(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	names := syncedNames(t, nil)
	startMeter().stop()
	got := names()
	if !anySuffix(got, "state.json.af-tmp") || !anySuffix(got, "2027-01-10.json.af-tmp") {
		t.Fatalf("synced %v", got)
	}
}

// A run end claims the detail log whole only once the log is synced: the record and the log are
// separate files, and a host reset may keep the claim without the rows.
func TestMeterStopClaimsTheLogOnlyOnceSynced(t *testing.T) {
	date := completeDate(t)
	real := meterFileSync
	names := syncedNames(t, func(name string) bool { return strings.HasSuffix(name, ".jsonl") })
	m := startMeter()
	countWithRow(t, m, date)
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("a log that could not be synced was claimed whole: %+v", r)
	}
	if !anySuffix(names(), date+".jsonl") {
		t.Fatalf("the log was not synced: %v", names())
	}

	meterFileSync = real
	m2 := startMeter()
	countWithRow(t, m2, date)
	m2.close()
	if r := ownRun(t, date, m2.run); !r.Ended || !r.Logged {
		t.Fatalf("a synced log is claimed whole: %+v", r)
	}
}

func TestDirSyncErrIgnoresAFileSystemThatCannotSyncADirectory(t *testing.T) {
	for _, e := range []error{syscall.EINVAL, syscall.ENOTSUP} {
		if err := dirSyncErr(&os.PathError{Op: "sync", Path: "/x", Err: e}); err != nil {
			t.Errorf("%v: %v", e, err)
		}
	}
	if err := dirSyncErr(&os.PathError{Op: "sync", Path: "/x", Err: syscall.EIO}); err == nil {
		t.Error("an I/O error is an error")
	}
}

// The relay has the whole body: the server is never asked whether it wants it, so a refusal it
// sends before reading the body cannot leave a call counted that was never sent.
func TestRelayDropsExpect(t *testing.T) {
	up := newUpstream(t, okFor("tok-initial"))
	e := newRelayEnv(t, up)
	resp := e.do(http.MethodPost, relayPath(), strings.NewReader(toolCallBody(1, "x")), map[string]string{"Expect": "100-continue"})
	readAll(t, resp)
	if up.count() != 1 {
		t.Fatalf("forwarded %d", up.count())
	}
	if v := up.at(0).Header.Values("Expect"); len(v) != 0 {
		t.Fatalf("Expect reached the server: %q", v)
	}
}

// pipeTransport dials a net.Pipe whose other end reads nothing: the request's last flush blocks
// until a write deadline cuts it.
func pipeTransport(t *testing.T) *http.Transport {
	t.Helper()
	tr := relayTransport()
	tr.Proxy = nil
	var mu sync.Mutex
	var ends []net.Conn
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range ends {
			_ = c.Close()
		}
	})
	tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		mu.Lock()
		ends = append(ends, a, b)
		mu.Unlock()
		return a, nil
	}
	return tr
}

// A request the transport took whole but whose last flush hangs is cut at the write deadline and
// assumed sent; before, it had no deadline at all.
func TestMeterDeadlineCutsAHungLastFlush(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	old := meterWriteDeadline
	t.Cleanup(func() { meterWriteDeadline = old })
	meterWriteDeadline = 200 * time.Millisecond
	c := newMeterCall(m, ServerDef{ID: "d1", Origin: OriginUser}, "x", true, nil, nil, nil)
	ctx, done, p := c.firstAttempt(context.Background())
	if p != nil {
		t.Fatal(p.msg)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.invalid/mcp", strings.NewReader(toolCallBody(1, "x")))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: pipeTransport(t)}
	errc := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		done(resp, err)
		errc <- err
	}()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("a request nobody read was answered")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a hung last flush has no deadline")
	}
	if c.write.Load() != writeHanded || !c.deadlineHit() {
		t.Fatalf("not cut after WroteRequest: write state %d, deadline hit %v", c.write.Load(), c.deadlineHit())
	}
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 || dd.Assumed != 1 || len(dd.Open) != 0 {
		t.Fatalf("a call cut in its last flush is assumed sent: %+v", dd)
	}
}

// The write deadline is lifted at the answer: the kept-alive connection serves the next request
// after the deadline has passed.
func TestMeterFlushDeadlineIsLiftedForTheNextRequest(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	old := meterWriteDeadline
	t.Cleanup(func() { meterWriteDeadline = old })
	meterWriteDeadline = 100 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if r.URL.Path == "/slow" {
			time.Sleep(300 * time.Millisecond) // the answer comes after the deadline
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	t.Cleanup(srv.Close)
	tr := relayTransport()
	tr.Proxy = nil
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr}

	c := newMeterCall(m, ServerDef{ID: "d1", Origin: OriginUser}, "x", true, nil, nil, nil)
	ctx, done, p := c.firstAttempt(context.Background())
	if p != nil {
		t.Fatal(p.msg)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/slow", strings.NewReader(toolCallBody(1, "x")))
	resp, err := client.Do(req)
	done(resp, err)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	var conns []httptrace.GotConnInfo
	next := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		GotConn: func(i httptrace.GotConnInfo) { conns = append(conns, i) },
	})
	req, _ = http.NewRequestWithContext(next, http.MethodPost, srv.URL+"/fast", strings.NewReader(toolCallBody(2, "x")))
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(conns) != 1 || !conns[0].Reused {
		t.Fatalf("the kept-alive connection failed the next request (connections taken: %+v)", conns)
	}
}

// deadlineConn records the write deadlines set on it.
type deadlineConn struct {
	net.Conn
	proto string
	mu    sync.Mutex
	set   []time.Time
}

func (c *deadlineConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set = append(c.set, t)
	return nil
}

func (c *deadlineConn) ConnectionState() tls.ConnectionState {
	return tls.ConnectionState{NegotiatedProtocol: c.proto}
}

func TestFlushBoundLeavesHTTP2Alone(t *testing.T) {
	b := &flushBound{}
	conn := &deadlineConn{proto: "h2"}
	b.got(conn, func() {})
	b.handed(time.Now().Add(time.Minute))
	b.answer()
	if len(conn.set) != 0 {
		t.Fatalf("a shared HTTP/2 connection got write deadlines: %v", conn.set)
	}
	h1 := &deadlineConn{proto: "http/1.1"}
	b = &flushBound{}
	b.got(h1, func() {})
	at := time.Now().Add(time.Minute)
	b.handed(at)
	b.answer()
	if len(h1.set) != 2 || !h1.set[0].Equal(at) || !h1.set[1].IsZero() {
		t.Fatalf("HTTP/1: set and lifted, got %v", h1.set)
	}
}

// An answer that comes before WroteRequest leaves no deadline behind on the connection.
func TestFlushBoundAnswerBeforeHandedSetsNothing(t *testing.T) {
	b := &flushBound{}
	conn := &deadlineConn{}
	b.got(conn, func() {})
	b.answer()
	b.handed(time.Now().Add(time.Minute))
	if len(conn.set) != 0 {
		t.Fatalf("a deadline was left on a connection that may serve another request: %v", conn.set)
	}
}

// A connection taken after the request was handed over is the transport's retry: it gets the same
// deadline, and the call is cut when that has passed.
func TestFlushBoundRetryKeepsTheDeadline(t *testing.T) {
	b := &flushBound{}
	at := time.Now().Add(time.Minute)
	b.got(&deadlineConn{}, func() {})
	b.handed(at)
	retry := &deadlineConn{}
	b.got(retry, func() { t.Fatal("cut before the deadline") })
	if len(retry.set) != 1 || !retry.set[0].Equal(at) {
		t.Fatalf("the retry's connection: %v", retry.set)
	}
	b = &flushBound{}
	b.handed(time.Now().Add(-time.Second))
	cancelled := false
	b.got(&deadlineConn{}, func() { cancelled = true })
	if !cancelled || !b.cut.Load() {
		t.Fatal("a retry after the deadline was not cut")
	}
}
