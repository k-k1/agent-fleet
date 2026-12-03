package mcpreg

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

// failDirSyncOnce makes meterDirSync fail its next call only, and reports whether it has.
func failDirSyncOnce(t *testing.T) *atomic.Bool {
	t.Helper()
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	failed := &atomic.Bool{}
	meterDirSync = func(dir string) error {
		if failed.CompareAndSwap(false, true) {
			return errors.New("I/O error")
		}
		return old(dir)
	}
	return failed
}

// One failed sync of the run entry at the start marks nothing: no call went through, and the
// limited definition is admitted once the entry is written.
func TestMeterEntrySyncFailureAtStartMarksNothing(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	clock.set(at("2027-01-09", "08:00"))
	startMeter().stop()
	clock.set(at("2027-01-10", "08:00"))
	failed := failDirSyncOnce(t)
	m := startMeter()
	if !failed.Load() || m.entered["2027-01-10"] {
		t.Fatal("precondition: the entry's sync at the start failed")
	}
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("a failed entry sync at the start left the day refusing: %v", a.verdict)
	}
	if d := diskDay(t, "2027-01-10"); d.PartialAll || d.Defs["g"].Partial {
		t.Fatalf("marked partial: %+v", d)
	}
}

// The same at the date's advance.
func TestMeterEntrySyncFailureAtAdvanceMarksNothing(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	m := cleanStart(t, clock)
	if a := admit(m, "g"); a.verdict != meterAdmitted {
		t.Fatalf("precondition: %v", a.verdict)
	}
	clock.set(at("2027-01-11", "08:00"))
	failed := failDirSyncOnce(t)
	// The advance's entry write fails; the admission writes it again before it decides.
	if a := admit(m, "g"); a.verdict != meterAdmitted || !failed.Load() {
		t.Fatalf("the entry written again admits: %v (sync failed: %v)", a.verdict, failed.Load())
	}
	if d := diskDay(t, "2027-01-11"); d.PartialAll || d.Defs["g"].Partial {
		t.Fatalf("marked partial: %+v", d)
	}
}

// A file system that cannot sync a directory: the run entry is taken as written, as the rename
// was all main did, but a limited definition's reservation is refused, as before.
func TestMeterDirectorySyncUnsupported(t *testing.T) {
	clock := withMeterHome(t, at("2027-01-10", "08:00"))
	setLimits(t, limitDef("g", 5))
	old := meterDirSync
	t.Cleanup(func() { meterDirSync = old })
	meterDirSync = func(string) error { return &os.PathError{Op: "sync", Path: "/x", Err: syscall.EINVAL} }
	m := cleanStart(t, clock)
	if a := m.reserveWriting("d1", OriginUser); a.verdict != meterAdmitted {
		t.Fatalf("an unlimited call: %v", a.verdict)
	}
	if a := admit(m, "g"); a.verdict == meterAdmitted {
		t.Fatal("a limited reservation without a synced directory was admitted")
	}
}

func TestDirSyncUnsupported(t *testing.T) {
	dir := t.TempDir()
	old, oldFile := meterDirSync, meterFileSync
	t.Cleanup(func() { meterDirSync, meterFileSync = old, oldFile })
	for _, e := range []error{syscall.EINVAL, syscall.ENOTSUP} {
		meterDirSync = func(string) error { return &os.PathError{Op: "sync", Path: dir, Err: e} }
		err := writeFileDurable(dir+"/f", []byte("x"), 0o600)
		if err == nil || !dirSyncUnsupported(err) {
			t.Errorf("%v: %v", e, err)
		}
	}
	meterDirSync = func(string) error { return syscall.EIO }
	if err := writeFileDurable(dir+"/f", []byte("x"), 0o600); err == nil || dirSyncUnsupported(err) {
		t.Errorf("an I/O error: %v", err)
	}
	meterDirSync = old
	meterFileSync = func(*os.File) error { return syscall.EINVAL }
	if err := writeFileDurable(dir+"/g", []byte("x"), 0o600); err == nil || dirSyncUnsupported(err) {
		t.Errorf("a file that could not be synced is not written: %v", err)
	}
}

// A log whose sync failed at the first stop is not claimed whole by a second stop of the same run
// whose sync succeeds: the kernel reports a lost write-back once.
func TestMeterLogSyncFailureStaysForTheRun(t *testing.T) {
	date := completeDate(t)
	real := meterFileSync
	syncedNames(t, func(name string) bool { return strings.HasSuffix(name, ".jsonl") })
	m := startMeter()
	countWithRow(t, m, date)
	m.stop()
	meterFileSync = real
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("claimed whole after a failed sync: %+v", r)
	}
}

// A log this run wrote rows to and that is gone is not claimed whole; a date without rows is.
func TestMeterLogMissingFileIsNotClaimed(t *testing.T) {
	date := completeDate(t)
	m := startMeter()
	countWithRow(t, m, date)
	if err := os.Remove(filepath.Join(meterLogDir(), date+".jsonl")); err != nil {
		t.Fatal(err)
	}
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || r.Logged {
		t.Fatalf("a log gone since its rows were written was claimed whole: %+v", r)
	}

	date = completeDate(t)
	m = startMeter()
	m.close()
	if r := ownRun(t, date, m.run); !r.Ended || !r.Logged {
		t.Fatalf("a date without rows: %+v", r)
	}
}

// pipeTransport dials net.Pipes, metered as the relay's are. serve runs the far end of the n-th
// connection (from 0); without it, the far end reads nothing, so the request's last flush blocks.
func pipeTransport(t *testing.T, serve func(n int, c net.Conn)) *http.Transport {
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
	tr.DialContext = meteredDial(func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		mu.Lock()
		n := len(ends) / 2
		ends = append(ends, a, b)
		mu.Unlock()
		if serve != nil {
			go serve(n, b)
		}
		return a, nil
	})
	return tr
}

// meteredAttempt sends a tool call's first attempt through client and waits at most 5 s for it.
func meteredAttempt(t *testing.T, m *meterStore, client *http.Client) (*meterCall, error) {
	t.Helper()
	c := newMeterCall(m, ServerDef{ID: "d1", Origin: OriginUser}, "x", true, nil, nil, nil)
	ctx, done, p := c.firstAttempt(context.Background())
	if p != nil {
		t.Fatal(p.msg)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.invalid/mcp", strings.NewReader(toolCallBody(1, "x")))
	if err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		if resp != nil {
			_, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
		}
		done(resp, err)
		errc <- err
	}()
	select {
	case err := <-errc:
		return c, err
	case <-time.After(5 * time.Second):
		t.Fatal("a hung last flush has no deadline")
		return nil, nil
	}
}

func shortDeadline(t *testing.T, d time.Duration) {
	t.Helper()
	old := meterWriteDeadline
	t.Cleanup(func() { meterWriteDeadline = old })
	meterWriteDeadline = d
}

func assertCutAndAssumed(t *testing.T, c *meterCall, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("a request nobody read was answered")
	}
	if c.write.Load() != writeHanded || !c.deadlineHit() {
		t.Fatalf("not cut after WroteRequest: write state %d, deadline hit %v", c.write.Load(), c.deadlineHit())
	}
	if dd := diskDef(t, "2027-01-10", "d1"); dd.Sent != 1 || dd.Assumed != 1 || len(dd.Open) != 0 {
		t.Fatalf("a call cut in its last flush is assumed sent: %+v", dd)
	}
}

// A request the transport took whole but whose last flush hangs is cut at the deadline and
// assumed sent; before, it had no deadline at all.
func TestMeterDeadlineCutsAHungLastFlush(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	shortDeadline(t, 200*time.Millisecond)
	c, err := meteredAttempt(t, startMeter(), &http.Client{Transport: pipeTransport(t, nil)})
	assertCutAndAssumed(t, c, err)
}

// An early 1xx answer does not stand for the request having been read: the flush that hangs after
// it is cut all the same.
func TestMeterDeadlineCutsAFlushHungAfterEarlyHints(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	shortDeadline(t, 200*time.Millisecond)
	tr := pipeTransport(t, func(_ int, c net.Conn) {
		_, _ = io.WriteString(c, "HTTP/1.1 103 Early Hints\r\nLink: </x>; rel=preload\r\n\r\n")
	})
	c, err := meteredAttempt(t, startMeter(), &http.Client{Transport: tr})
	assertCutAndAssumed(t, c, err)
}

// A request whose flush was cut on a kept-alive connection may be retried by the transport on a
// fresh one: the retry's connection is closed before a byte of the request reaches it.
func TestMeterRetryAfterACutFlushSendsNothing(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	shortDeadline(t, 200*time.Millisecond)
	var got [8]atomic.Int64
	tr := pipeTransport(t, func(n int, c net.Conn) {
		if n == 0 {
			// The first request is answered; then the connection is kept and read no more.
			req, err := http.ReadRequest(bufio.NewReader(c))
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, req.Body)
			_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
			return
		}
		buf := make([]byte, 4096)
		for {
			k, err := c.Read(buf)
			got[min(n, len(got)-1)].Add(int64(k))
			if err != nil {
				return
			}
		}
	})
	client := &http.Client{Transport: tr}
	resp, err := client.Post("http://upstream.invalid/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	c, err := meteredAttempt(t, startMeter(), client)
	assertCutAndAssumed(t, c, err)
	time.Sleep(50 * time.Millisecond)
	for n := 1; n < len(got); n++ {
		if b := got[n].Load(); b != 0 {
			t.Fatalf("connection %d got %d bytes after the deadline", n, b)
		}
	}
}

// An answer after the deadline is not cut, and the kept-alive connection serves the next request:
// nothing is left on it.
func TestMeterFlushBoundLeavesAnAnsweredConnectionAlone(t *testing.T) {
	withMeterHome(t, at("2027-01-10", "08:00"))
	m := startMeter()
	shortDeadline(t, 100*time.Millisecond)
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
	var first net.Conn
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { first = i.Conn }})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/slow", strings.NewReader(toolCallBody(1, "x")))
	resp, err := client.Do(req)
	done(resp, err)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if rawMeterConn(first) == nil {
		t.Fatal("the relay's transport does not dial metered connections")
	}
	if c.deadlineHit() {
		t.Fatal("a flush that ended was cut")
	}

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

// closeConn records whether it was closed.
type closeConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *closeConn) Close() error { c.closed.Store(true); return nil }

// tlsOver stands for a TLS connection over raw, with the protocol it negotiated.
type tlsOver struct {
	net.Conn
	raw   net.Conn
	proto string
}

func (c *tlsOver) NetConn() net.Conn { return c.raw }
func (c *tlsOver) ConnectionState() tls.ConnectionState {
	return tls.ConnectionState{NegotiatedProtocol: c.proto}
}

func TestFlushBound(t *testing.T) {
	writing := func() (*meterConn, *closeConn) {
		cc := &closeConn{}
		mc := &meterConn{Conn: cc}
		mc.writing.Add(1)
		return mc, cc
	}
	nop := func() {}

	// HTTP/1 over TLS: a write under way at the deadline is cut.
	mc, cc := writing()
	b := &flushBound{}
	b.got(&tlsOver{raw: mc, proto: "http/1.1"}, nop)
	cancelled := false
	b.expire(func() { cancelled = true })
	if !cc.closed.Load() || !cancelled || !b.cut.Load() {
		t.Fatal("a hung flush under TLS was not cut")
	}

	// HTTP/2 is shared with other streams: never closed.
	mc, cc = writing()
	b = &flushBound{}
	b.got(&tlsOver{raw: mc, proto: "h2"}, nop)
	b.expire(nop)
	if cc.closed.Load() || b.cut.Load() {
		t.Fatal("a shared HTTP/2 connection was cut")
	}

	// No write under way: the flush ended, nothing is done.
	cc = &closeConn{}
	b = &flushBound{}
	b.got(&meterConn{Conn: cc}, nop)
	b.expire(nop)
	if cc.closed.Load() || b.cut.Load() {
		t.Fatal("a connection whose flush ended was cut")
	}

	// The attempt ended: a deadline firing meanwhile leaves the connection to its next request.
	mc, cc = writing()
	b = &flushBound{}
	b.got(mc, nop)
	b.end()
	b.expire(nop)
	if cc.closed.Load() {
		t.Fatal("a connection was cut after its attempt ended")
	}

	// A connection taken after the deadline is closed before anything is written to it.
	b = &flushBound{}
	b.got(&meterConn{Conn: &closeConn{}}, nop)
	b.expire(nop)
	retry := &closeConn{}
	cancelled = false
	b.got(&meterConn{Conn: retry}, func() { cancelled = true })
	if !retry.closed.Load() || !cancelled || !b.cut.Load() {
		t.Fatal("a retry after the deadline was not stopped")
	}
}
