package main

// Acceptance of the SSH relay across replicas on Postgres (ADR 0152, #6544): the same signed
// request sent to two Control Plane instances passes once, a signature that was never used is
// refused after a revocation, and a replica whose database is partitioned, hangs or is blocked on
// a write refuses rather than admits and still ends the streams it holds within the re-check's
// deadline. Two replicas are two managers with their own pools on one schema, as two Control
// Plane processes are; the run skips without AF_TEST_DATABASE_URL, like the other Postgres tests
// (the control-plane job of ci.yml has the database).

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

// pgProxy sits between a replica's pool and the database, and stands for the network: it passes
// bytes, holds them back (a partition that drops packets: queries hang), or refuses and closes
// everything (a partition that resets connections).
type pgProxy struct {
	ln     net.Listener
	target func() (net.Conn, error)
	wg     sync.WaitGroup // the accept loop and every pipe

	mu     sync.Mutex
	conns  []net.Conn
	cut    bool          // new connections are refused
	closed bool          // the test is over: nothing is registered any more
	gate   chan struct{} // closed while bytes flow
	open   bool          // gate is closed
}

func startPGProxy(t *testing.T, dsn string) (*pgProxy, string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	// Where the database really is, read before the URL is pointed at the proxy.
	socketDir, port, host := q.Get("host"), q.Get("port"), u.Host
	if port == "" {
		port = "5432"
	}
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), port)
	}
	target := func() (net.Conn, error) {
		if strings.HasPrefix(socketDir, "/") {
			return net.DialTimeout("unix", socketDir+"/.s.PGSQL."+port, 3*time.Second)
		}
		return net.DialTimeout("tcp", host, 3*time.Second)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &pgProxy{ln: ln, target: target, gate: make(chan struct{}), open: true}
	close(p.gate)
	p.wg.Add(1)
	go p.accept()
	t.Cleanup(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		ln.Close()
		p.heal()
		p.closeAll()
		done := make(chan struct{})
		go func() { p.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the proxy's goroutines did not end")
		}
	})
	u.Host = ln.Addr().String()
	q.Del("host")
	q.Del("port")
	if !q.Has("sslmode") {
		q.Set("sslmode", "disable")
	}
	u.RawQuery = q.Encode()
	return p, u.String()
}

func (p *pgProxy) refusing() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cut || p.closed
}

func (p *pgProxy) accept() {
	defer p.wg.Done()
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		if p.refusing() {
			c.Close()
			continue
		}
		up, err := p.target()
		if err != nil {
			c.Close()
			continue
		}
		// The partition or the end of the test may have come while the upstream was dialled: the
		// check and the registration are one step, so a connection is either refused here or is
		// in the list closeAll closes.
		p.mu.Lock()
		if p.cut || p.closed {
			p.mu.Unlock()
			c.Close()
			up.Close()
			continue
		}
		p.conns = append(p.conns, c, up)
		p.wg.Add(2)
		p.mu.Unlock()
		go p.pipe(up, c)
		go p.pipe(c, up)
	}
}

// pipe copies one direction. While the proxy holds bytes back, what was already read waits at the
// gate: the peer sees silence, not an error.
func (p *pgProxy) pipe(dst, src net.Conn) {
	defer p.wg.Done()
	defer dst.Close()
	defer src.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			p.mu.Lock()
			g := p.gate
			p.mu.Unlock()
			<-g
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *pgProxy) closeAll() {
	p.mu.Lock()
	cs := p.conns
	p.conns = nil
	p.mu.Unlock()
	for _, c := range cs {
		c.Close()
	}
}

// blackhole keeps every connection open and delivers nothing in either direction.
func (p *pgProxy) blackhole() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open {
		p.gate, p.open = make(chan struct{}), false
	}
}

// partition resets every connection and refuses new ones. Bytes that were held back are let go
// into closed connections, so no pipe stays parked at the gate.
func (p *pgProxy) partition() {
	p.mu.Lock()
	p.cut = true
	p.mu.Unlock()
	p.closeAll()
	p.release()
}

// heal lets bytes flow again and accepts connections.
func (p *pgProxy) heal() {
	p.mu.Lock()
	p.cut = false
	p.mu.Unlock()
	p.release()
}

func (p *pgProxy) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.open {
		close(p.gate)
		p.open = true
	}
}

// replica is one Control Plane instance: its own manager, pool and relay routes.
type replica struct {
	name  string
	mgr   *manager
	relay *sshRelayAPI
	srv   *httptest.Server
	st    *store.SQL
	// inflight counts the handlers of the relay routes that have not returned; traces tells when
	// the handler of one request (by its nonce) began and returned.
	inflight *atomic.Int64
	traces   sync.Map // nonce -> *requestTrace
}

// requestTrace is the life of one request inside a replica's handler.
type requestTrace struct {
	started, finished chan struct{}
	finishedAt        atomic.Int64 // unix nanoseconds
}

// trace is what the replica's handler did with the request carrying this nonce; it is only
// there once the request has reached the handler.
func (r *replica) trace(nonce string) *requestTrace {
	if v, ok := r.traces.Load(nonce); ok {
		return v.(*requestTrace)
	}
	return nil
}

func (r *replica) dial(h http.Header) (*websocket.Conn, *http.Response, error) {
	return r.dialWithin(h, 5*time.Second)
}

func (r *replica) dialWithin(h http.Header, d time.Duration) (*websocket.Conn, *http.Response, error) {
	u := "ws" + strings.TrimPrefix(r.srv.URL, "http") + sshStreamPath
	return (&websocket.Dialer{HandshakeTimeout: d}).Dial(u, h)
}

func (r *replica) open(t *testing.T, h http.Header) *websocket.Conn {
	t.Helper()
	c, resp, err := r.dial(h)
	if err != nil {
		t.Fatalf("%s: dial: %v %v", r.name, err, resp)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// status is the status a refused request got, 101 for one that was upgraded (and closed again).
func (r *replica) status(t *testing.T, h http.Header) int {
	t.Helper()
	c, resp, err := r.dial(h)
	if err == nil {
		c.Close()
		return http.StatusSwitchingProtocols
	}
	if resp == nil {
		t.Errorf("%s: dial: %v", r.name, err) // not Fatalf: callers run this in goroutines
		return 0
	}
	return resp.StatusCode
}

// replicaEnv is a signed-in device and an open Workspace, served by two replicas of the Control
// Plane on one Postgres schema. a is the relayEnv's own replica and talks to the database
// directly; b reaches it through proxy.
type replicaEnv struct {
	*relayEnv
	a, b  *replica
	proxy *pgProxy
}

func newReplicaEnv(t *testing.T) *replicaEnv {
	t.Helper()
	dsn, ok := storetest.MigratedPostgres(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run the Postgres half")
	}
	stA, err := store.OpenPostgres(dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { stA.Close() })
	r := newRelayEnvOn(t, newSSHEnvOn(t, stA, true, true))
	a := &replica{name: "a", mgr: r.mgr, relay: r.relay, st: stA, inflight: new(atomic.Int64)}

	proxy, dsnB := startPGProxy(t, dsn)
	stB, err := store.OpenPostgres(dsnB)
	if err != nil {
		t.Fatalf("open postgres through the proxy: %v", err)
	}
	t.Cleanup(func() { stB.Close() })
	var envs [][]string
	mgrB := &manager{
		rts: map[string]cachedRT{}, store: stB, authMode: "dev", devUser: "dev-user", emailHeader: "X-Forwarded-Email",
		provisionMode: "auto", defaultTenantID: r.tenant.ID, conns: newConnRegistry(), tenantLogin: newTenantLoginCache(stB),
		publicBaseURL: testBase,
		rtFactory:     captureFactory{rt: stubRuntime{endpoint: r.agent.srv.URL, token: "tok"}, envs: &envs},
	}
	b := &replica{name: "b", mgr: mgrB, st: stB, inflight: new(atomic.Int64)}
	b.relay = newSSHRelayAPI(mgrB, r.api.origin, true, func() time.Time { return r.clock })
	for _, rep := range []*replica{a, b} {
		rep.relay.reauthEvery = 50 * time.Millisecond
	}
	// Both replicas count the handlers that have not returned, to show a stuck database does not
	// strand them.
	mux := http.NewServeMux()
	b.relay.mount(mux)
	b.srv = httptest.NewServer(traceRequests(mux, b))
	t.Cleanup(b.srv.Close)
	a.srv = httptest.NewServer(traceRequests(r.mux, a))
	t.Cleanup(a.srv.Close)
	// Runs before the servers and pools close: the network is back, and every handler has
	// finished, its closing audit write included.
	t.Cleanup(func() {
		proxy.heal()
		waitSSH(t, "the handlers to return", func() bool { return a.inflight.Load() == 0 && b.inflight.Load() == 0 })
	})
	return &replicaEnv{relayEnv: r, a: a, b: b, proxy: proxy}
}

// traceRequests counts the replica's handlers in flight and records, per nonce, when each
// began and returned.
func traceRequests(h http.Handler, rep *replica) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tr := &requestTrace{started: make(chan struct{}), finished: make(chan struct{})}
		rep.traces.Store(r.Header.Get("X-AF-SSH-Nonce"), tr)
		rep.inflight.Add(1)
		close(tr.started)
		defer func() { rep.inflight.Add(-1); tr.finishedAt.Store(time.Now().UnixNano()); close(tr.finished) }()
		h.ServeHTTP(w, r)
	})
}

// closedWithin reports whether ch is closed within d.
func closedWithin(ch <-chan struct{}, d time.Duration) bool {
	select {
	case <-ch:
		return true
	case <-time.After(d):
		return false
	}
}

// receiveWithin takes one value from ch or fails the test after d: a worker that never answers
// must not hold the test, nor the locks it still holds, past its bound.
func receiveWithin[T any](t *testing.T, ch <-chan T, d time.Duration, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(d):
		t.Fatalf("%s: no answer within %s", what, d)
		panic("unreachable")
	}
}

// registerDevice signs another device in through replica a's sign-in routes.
func (r *relayEnv) registerDevice(t *testing.T) (string, sshKey) {
	t.Helper()
	k := newSSHKey(t)
	code, rec := r.approve(k)
	if code == "" {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	ex := r.exchange(k, code, nil)
	var resp sshExchangeResponse
	if ex.Code != http.StatusOK || json.Unmarshal(ex.Body.Bytes(), &resp) != nil || resp.DeviceID == "" {
		t.Fatalf("exchange: %d %s", ex.Code, ex.Body)
	}
	return resp.DeviceID, k
}

// signedFor is a request of the given device that is good for ttl, not yet sent.
func (r *relayEnv) signedFor(device string, k sshKey, ttl time.Duration) signedHeaders {
	return signedHeaders{device: device, nonce: freshRelayNonce(), expires: r.clock.Add(ttl).Unix(), origin: r.api.origin, key: k.priv}
}

func (r *relayEnv) nonceRowsOf(t *testing.T, device, nonce string) int {
	t.Helper()
	var n int
	if err := r.base.DB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM ssh_nonce WHERE device_id=? AND nonce=?`, device, nonce).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// holdLock opens a transaction on the database that takes these statements' locks and keeps them
// until release, which rolls it back. pid is its backend, for waitWaiters.
func holdLock(t *testing.T, st *store.SQL, stmts ...string) (pid int, release func()) {
	t.Helper()
	// Taking the lock is bounded too: it fails the test instead of hanging it, and the
	// transaction is rolled back with the test whatever happens.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The transaction's own context covers its life: five seconds to begin (a full pool would
	// otherwise wait for ever), then thirty to be released, after which the database rolls it
	// back by itself. Releasing or failing cancels it.
	txCtx, cancelTx := context.WithCancel(context.Background())
	watchdog := time.AfterFunc(5*time.Second, cancelTx)
	tx, err := st.DB().BeginTx(txCtx, nil)
	if err != nil {
		cancelTx()
		t.Fatal(err)
	}
	watchdog.Reset(30 * time.Second)
	var once sync.Once
	release = func() {
		once.Do(func() {
			watchdog.Stop()
			_ = tx.Rollback()
			cancelTx()
		})
	}
	t.Cleanup(release)
	// A statement's context ends with its timeout, which cancels the statement only.
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid, release
}

// waitWaiters returns once at least n statements wait, directly or behind each other, for a lock
// the backend holder holds. It fails after five seconds: a test that slept instead would pass on
// a busy host without ever having raced.
func waitWaiters(t *testing.T, st *store.SQL, holder, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(time.Second))
	defer cancel()
	var got int
	for {
		err := st.DB().QueryRowContext(ctx,
			`WITH RECURSIVE w(pid) AS (
			   SELECT pid FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))
			   UNION
			   SELECT a.pid FROM pg_stat_activity a JOIN w ON w.pid = ANY(pg_blocking_pids(a.pid)))
			 SELECT COUNT(*) FROM w`, holder).Scan(&got)
		if err != nil {
			t.Fatalf("counting lock waits: %v", err)
		}
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d statements wait for the lock, want %d", got, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitInsertBlocked returns once an INSERT into table waits for a lock the backend holder holds,
// and fails after five seconds: the write the test means to block has been reached.
func waitInsertBlocked(t *testing.T, st *store.SQL, holder int, table string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := st.DB().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pg_stat_activity WHERE query ILIKE ? AND ? = ANY(pg_blocking_pids(pid))`,
			"INSERT INTO "+table+"%", holder).Scan(&n); err != nil {
			t.Fatalf("looking for a blocked insert: %v", err)
		}
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no INSERT INTO %s waits for the lock: the write was never reached", table)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *replicaEnv) deviceRowLock(t *testing.T, device string) (int, func()) {
	return holdLock(t, r.a.st, `UPDATE ssh_device SET revoked_at=revoked_at WHERE id='`+device+`'`)
}

// The same signed request, sent to both replicas at once and again afterwards, is let in once:
// one 101, every other copy a 401, one nonce row, one dial of the Agent.
func TestSSHRelayTwoReplicasAcceptASignedRequestOnce(t *testing.T) {
	r := newReplicaEnv(t)
	s := r.signed()

	// Every copy is inside admission at the same moment: the device row is held, so each one is
	// waiting on a lock when it is let go, and the unique nonce decides.
	pid, release := r.deviceRowLock(t, r.device)
	const copies = 6
	type result struct {
		status int
		conn   *websocket.Conn
	}
	results := make(chan result, copies)
	for i := 0; i < copies; i++ {
		rep := []*replica{r.a, r.b}[i%2]
		go func() {
			c, resp, err := rep.dial(s.header())
			switch {
			case err == nil:
				results <- result{http.StatusSwitchingProtocols, c}
			case resp != nil:
				results <- result{resp.StatusCode, nil}
			default:
				results <- result{0, nil}
			}
		}()
	}
	waitWaiters(t, r.a.st, pid, copies)
	release()
	var passed, replays int
	for i := 0; i < copies; i++ {
		res := <-results
		switch res.status {
		case http.StatusSwitchingProtocols:
			passed++
			t.Cleanup(func() { res.conn.Close() })
		case http.StatusUnauthorized:
			replays++
		default:
			t.Errorf("a copy of the request got %d, want 101 or 401", res.status)
		}
	}
	if passed != 1 || replays != copies-1 {
		t.Fatalf("%d copies passed and %d were refused, want 1 and %d", passed, replays, copies-1)
	}
	if n := r.nonceRowsOf(t, r.device, s.nonce); n != 1 {
		t.Errorf("%d nonce rows for the request, want 1", n)
	}
	if n := r.agent.dials.Load(); n != 1 {
		t.Errorf("the Agent was dialled %d times for one request, want 1", n)
	}

	// Later, and the other way round: a request used on one replica is a replay on the other.
	// The relays share one injected clock that the test does not move, so the expiry is not what
	// refuses the repeats: the same nonce signed afresh with a later expiry is refused as well,
	// which only the spent nonce can do.
	for _, order := range [][2]*replica{{r.a, r.b}, {r.b, r.a}} {
		s := r.signed()
		first, second := order[0], order[1]
		if got := first.status(t, s.header()); got != http.StatusSwitchingProtocols {
			t.Fatalf("%s: a fresh request got %d, want 101", first.name, got)
		}
		for _, rep := range []*replica{second, first} {
			if got := rep.status(t, s.header()); got != http.StatusUnauthorized {
				t.Errorf("%s: the same request again got %d, want 401", rep.name, got)
			}
		}
		later := s
		later.expires++
		for _, rep := range []*replica{second, first} {
			if got := rep.status(t, later.header()); got != http.StatusUnauthorized {
				t.Errorf("%s: the spent nonce with a later expiry got %d, want 401", rep.name, got)
			}
		}
		fresh := r.signed()
		if got := second.status(t, fresh.header()); got != http.StatusSwitchingProtocols {
			t.Errorf("%s: a new nonce got %d, want 101: the refusals are not a blanket", second.name, got)
		}
	}
}

// A signature that was signed but never used stops working once the device, the tenant's switch
// or the membership is gone, on whichever replica it is sent to, and the refusal leaves its
// nonce unspent and the Agent undialled. A stream already open on the other replica ends with it.
func TestSSHRelayTwoReplicasRefuseAnUnusedSignatureAfterRevocation(t *testing.T) {
	r := newReplicaEnv(t)
	ctx := context.Background()
	r.b.relay.reauthEvery = 50 * time.Millisecond

	refused := func(what string, s signedHeaders, want int) {
		t.Helper()
		dials := r.agent.dials.Load()
		for _, rep := range []*replica{r.b, r.a} {
			if got := rep.status(t, s.header()); got != want {
				t.Errorf("%s: sent to %s it got %d, want %d", what, rep.name, got, want)
			}
		}
		if n := r.nonceRowsOf(t, s.device, s.nonce); n != 0 {
			t.Errorf("%s: the refusal spent the nonce (%d rows)", what, n)
		}
		if r.agent.dials.Load() != dials {
			t.Errorf("%s: the Agent was dialled for a refused request", what)
		}
	}

	// The device is revoked on replica a, with a stream of it open on replica b.
	live := r.b.open(t, r.signed().header())
	echoes(t, live, "x")
	unused := r.signed()
	if ok, err := r.a.mgr.store.RevokeSSHDeviceOf(ctx, r.device, r.mem.ID, r.ident.ID, "lost", r.clock.Unix()); err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	refused("a revoked device", unused, http.StatusUnauthorized)
	checkSSHRevokedClose(t, live, 3*time.Second)

	// The tenant's switch goes off: forbidden, and a deny on record, on both replicas.
	d1, k1 := r.registerDevice(t)
	unused = r.signedFor(d1, k1, 20*time.Second)
	if err := r.a.mgr.store.SetTenantSSH(ctx, r.tenant.ID, false, r.ident.ID, r.clock.Unix()); err != nil {
		t.Fatal(err)
	}
	refused("the tenant opted out", unused, http.StatusForbidden)
	if err := r.a.mgr.store.SetTenantSSH(ctx, r.tenant.ID, true, r.ident.ID, r.clock.Unix()); err != nil {
		t.Fatal(err)
	}
	// Switching it on again does not bring the device back.
	refused("the tenant opted out and in again", unused, http.StatusUnauthorized)

	// The member is removed.
	d2, k2 := r.registerDevice(t)
	unused = r.signedFor(d2, k2, 20*time.Second)
	if err := r.a.mgr.store.SetMembershipStatus(ctx, r.mem.ID, "inactive"); err != nil {
		t.Fatal(err)
	}
	refused("the member was removed", unused, http.StatusForbidden)
}

// A replica cut off from the database refuses new requests (it cannot judge them), spends no
// nonce, and ends the streams it holds within the deadline of its last good re-check; the other
// replica is not affected, and the same request works there. When the network is back so is the
// replica.
func TestSSHRelayAPartitionedReplicaRefusesAndItsStreamsEnd(t *testing.T) {
	r := newReplicaEnv(t)
	r.b.relay.deadline = time.Second
	r.b.relay.reauthEvery = 100 * time.Millisecond

	onB := r.b.open(t, r.signed().header())
	onA := r.a.open(t, r.signed().header())
	// Alive past the deadline of its first look: the re-checks are what keeps it.
	time.Sleep(r.b.relay.deadline + 300*time.Millisecond)
	echoes(t, onB, "kept alive by its re-checks")

	cutAt := time.Now()
	r.proxy.partition()
	time.Sleep(300 * time.Millisecond)
	echoes(t, onB, "not yet past the deadline") // the deadline runs from the last good look, so a cut does not end it at once
	dials := r.agent.dials.Load()
	pending := r.signed()
	if got := r.b.status(t, pending.header()); got != http.StatusServiceUnavailable {
		t.Errorf("a request to the partitioned replica got %d, want 503", got)
	}
	if !ends(onB, 4*time.Second) {
		t.Fatal("a stream of a replica that cannot reach its database was kept")
	}
	if got := time.Since(cutAt); got < 500*time.Millisecond || got > 3*time.Second {
		t.Errorf("the stream ended %s after the partition, want about the %s deadline", got, r.b.relay.deadline)
	}
	waitSSH(t, "the stream's place on the partitioned replica to be freed", func() bool { return r.b.mgr.sshStreams.countDevice(r.device) == 0 })
	if r.agent.dials.Load() != dials {
		t.Error("the partitioned replica dialled the Agent")
	}
	// The other replica is untouched, and the refused request was not burnt: it works there.
	echoes(t, onA, "a is fine")
	if got := r.a.status(t, pending.header()); got != http.StatusSwitchingProtocols {
		t.Errorf("the request the partitioned replica refused got %d on the healthy one, want 101", got)
	}

	r.proxy.heal()
	waitSSH(t, "the replica to serve again", func() bool {
		return r.b.status(t, r.signed().header()) == http.StatusSwitchingProtocols
	})
}

// A query that never answers is not an admission. Admission waits on a lock that is held: the
// request fails by its own expiry, nothing is let in, and its nonce is free once the lock is gone.
func TestSSHRelayAnAdmissionWaitingOnALockFailsClosedByItsOwnExpiry(t *testing.T) {
	r := newReplicaEnv(t)
	pid, release := r.deviceRowLock(t, r.device)
	s := r.signedFor(r.device, r.key, 2*time.Second)
	dials := r.agent.dials.Load()

	answered := make(chan int, 1)
	start := time.Now()
	go func() { answered <- r.a.status(t, s.header()) }()
	waitWaiters(t, r.a.st, pid, 1)
	var got int
	select {
	case got = <-answered:
	case <-time.After(6 * time.Second):
		t.Fatal("the request was still waiting on the lock long after its own expiry")
	}
	if got != http.StatusServiceUnavailable {
		t.Errorf("a request behind a held lock got %d, want 503", got)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the refusal took %s, want about the request's 2 s expiry", took)
	}
	if r.agent.dials.Load() != dials {
		t.Error("the Agent was dialled for a request that was never admitted")
	}
	release()
	if n := r.nonceRowsOf(t, r.device, s.nonce); n != 0 {
		t.Errorf("the failed admission spent its nonce (%d rows)", n)
	}
	if got := r.a.status(t, s.header()); got != http.StatusSwitchingProtocols {
		t.Errorf("the same request after the lock was released got %d, want 101", got)
	}
}

// The database goes quiet under an open stream: the re-check's read hangs. It extends nothing, so
// the stream ends by the deadline of the last read that permitted it, and what the read answers
// afterwards revives nothing. A request that meets the quiet database before admission is not
// admitted, and its handler lets go when its client does (the signed expiry bounds it as well:
// TestSSHRelayPreAdmissionReadsEndWithTheRequestsExpiry).
func TestSSHRelayAHangingDatabaseFailsClosed(t *testing.T) {
	r := newReplicaEnv(t)
	r.b.relay.deadline = time.Second
	r.b.relay.reauthEvery = 100 * time.Millisecond

	live := r.b.open(t, r.signed().header())
	time.Sleep(r.b.relay.deadline + 300*time.Millisecond)
	echoes(t, live, "kept alive by its re-checks")

	hungAt := time.Now()
	r.proxy.blackhole()
	time.Sleep(300 * time.Millisecond)
	echoes(t, live, "the stream carries on until its deadline") // the socket path does not wait on the database
	dials := r.agent.dials.Load()
	pending := r.signed()
	// A client that gives up after a second: the handler must let go of the request then.
	asked := time.Now()
	c, resp, err := r.b.dialWithin(pending.header(), time.Second)
	gaveUp := time.Now()
	if err == nil {
		c.Close()
		t.Fatalf("a request was admitted by a replica whose database does not answer (%v)", resp)
	}
	if resp != nil {
		t.Fatalf("the replica answered %d instead of waiting on its database", resp.StatusCode)
	}
	if waited := gaveUp.Sub(asked); waited < 800*time.Millisecond {
		t.Fatalf("the client was turned away after %s (%v): the request never waited on the quiet database", waited, err)
	}
	// The handler of that very request began, and returned while the network was still quiet.
	tr := r.b.trace(pending.nonce)
	if tr == nil || !closedWithin(tr.started, time.Second) {
		t.Fatal("the request never reached the replica's handler")
	}
	if !closedWithin(tr.finished, 3*time.Second) {
		t.Fatal("the handler of an abandoned request is still waiting on the quiet database")
	}
	if lag := time.Duration(tr.finishedAt.Load() - gaveUp.UnixNano()); lag > 2*time.Second {
		t.Errorf("the handler returned %s after its client gave up, want promptly", lag)
	}
	if !ends(live, 4*time.Second) {
		t.Fatal("a stream whose re-check read hangs was kept")
	}
	if got := time.Since(hungAt); got < 500*time.Millisecond || got > 3*time.Second {
		t.Errorf("the stream ended %s after the database went quiet, want about the %s deadline", got, r.b.relay.deadline)
	}
	if r.agent.dials.Load() != dials {
		t.Error("a replica whose database hangs dialled the Agent")
	}
	// The reads that were stuck now answer. The request that was abandoned was never admitted:
	// its nonce is free on the other replica.
	r.proxy.heal()
	if n := r.nonceRowsOf(t, r.device, pending.nonce); n != 0 {
		t.Errorf("the abandoned request spent its nonce (%d rows)", n)
	}
	if got := r.a.status(t, pending.header()); got != http.StatusSwitchingProtocols {
		t.Errorf("the abandoned request on the healthy replica got %d, want 101", got)
	}
}

// The two reads that come before admission, the device and the Workspace, end with the signed
// request's own expiry: a client that never gives up is answered 503 when the signature has lapsed,
// the handler returns, no pool connection stays checked out and no nonce is spent. A request is
// good for 2 s here, so the answer is due after about 2 s and long before the client's 8 s.
func TestSSHRelayPreAdmissionReadsEndWithTheRequestsExpiry(t *testing.T) {
	const ttl = 2 * time.Second
	// expect sends a request that is good for ttl through replica rep while stall holds the read
	// back, and checks it is refused when the signature lapses, with nothing left behind.
	expect := func(t *testing.T, r *replicaEnv, rep *replica, stall func()) {
		t.Helper()
		pending := r.signedFor(r.device, r.key, ttl)
		dials := r.agent.dials.Load()
		held := rep.st.DB().Stats().InUse // the lock's own transaction, where there is one
		asked := time.Now()
		c, resp, err := rep.dialWithin(pending.header(), 8*time.Second)
		took := time.Since(asked)
		if err == nil {
			c.Close()
			t.Fatal("a request was admitted while its read could not be answered")
		}
		if resp == nil {
			t.Fatalf("no answer after %s (%v): the request was held until its client gave up", took, err)
		}
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("got %d, want 503", resp.StatusCode)
		}
		// The expiry is whole seconds, so a request signed for 2 s lapses between 1 s and 2 s on.
		if took < 800*time.Millisecond || took > ttl+2*time.Second {
			t.Errorf("the refusal came after %s, want about the request's %s expiry", took, ttl)
		}
		tr := rep.trace(pending.nonce)
		if tr == nil || !closedWithin(tr.finished, time.Second) {
			t.Error("the handler of the request is still waiting on its read")
		}
		if n := rep.st.DB().Stats().InUse; n != held {
			t.Errorf("%d pool connections are checked out, %d before the request: the abandoned one keeps its slot", n, held)
		}
		if r.agent.dials.Load() != dials {
			t.Error("the Agent was dialled for a request that was never admitted")
		}
		stall() // the read is answered again
		if n := r.nonceRowsOf(t, r.device, pending.nonce); n != 0 {
			t.Errorf("the abandoned request spent its nonce (%d rows)", n)
		}
	}
	t.Run("the device read, on a network that drops packets", func(t *testing.T) {
		r := newReplicaEnv(t)
		r.proxy.blackhole()
		expect(t, r, r.b, r.proxy.heal)
	})
	t.Run("the device read, behind a lock", func(t *testing.T) {
		r := newReplicaEnv(t)
		_, release := holdLock(t, r.a.st, `LOCK TABLE ssh_device IN ACCESS EXCLUSIVE MODE`)
		defer release()
		expect(t, r, r.a, release)
	})
	t.Run("the Workspace read, behind a lock", func(t *testing.T) {
		r := newReplicaEnv(t)
		_, release := holdLock(t, r.a.st, `LOCK TABLE workspace IN ACCESS EXCLUSIVE MODE`)
		defer release()
		expect(t, r, r.a, release)
	})
}

// The host-key lookup's own transaction ends with the signed request's expiry too: held on any of
// its locks, it answers 503 when the signature lapses, returns, keeps no pool connection, spends no
// nonce and lets go of the rows it had already locked.
func TestSSHHostKeyReadEndsWithTheRequestsExpiry(t *testing.T) {
	const ttl = 2 * time.Second
	for _, c := range []struct{ name, lock string }{
		{"behind a lock on the tenant, its first", `UPDATE tenant SET id=id`},
		{"behind a lock on the Workspace row's table, its last", `LOCK TABLE ssh_workspace IN ACCESS EXCLUSIVE MODE`},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newReplicaEnv(t)
			r.recordHostKey(t, newSSHKey(t).line)
			ask := func(q helperReq) (int, error) {
				req, err := http.NewRequest(http.MethodGet, r.a.srv.URL+sshHostKeyPath, nil)
				if err != nil {
					return 0, err
				}
				req.Header = q.header()
				resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
				if err != nil {
					return 0, err
				}
				resp.Body.Close()
				return resp.StatusCode, nil
			}
			_, release := holdLock(t, r.a.st, c.lock)
			defer release()
			pending := helperReq{r.signedFor(r.device, r.key, ttl), sshTrustMessage}
			held := r.a.st.DB().Stats().InUse // the lock's own transaction
			asked := time.Now()
			status, err := ask(pending)
			took := time.Since(asked)
			if err != nil {
				t.Fatalf("no answer after %s (%v): the request was held until its client gave up", took, err)
			}
			if status != http.StatusServiceUnavailable {
				t.Errorf("got %d, want 503", status)
			}
			if took < 800*time.Millisecond || took > ttl+2*time.Second {
				t.Errorf("the refusal came after %s, want about the request's %s expiry", took, ttl)
			}
			tr := r.a.trace(pending.nonce)
			if tr == nil || !closedWithin(tr.finished, time.Second) {
				t.Fatal("the handler of the request is still waiting on its read")
			}
			// database/sql rolls a lapsed transaction back on its own goroutine, so the slot can
			// come back just after the handler does.
			waitSSH(t, "the abandoned transaction's pool slot", func() bool { return r.a.st.DB().Stats().InUse == held })
			// The abandoned transaction keeps no row of its own: a write to the device, which the
			// read had locked by the time it reached the Workspace, goes through.
			wctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if _, err := r.a.st.DB().ExecContext(wctx, `UPDATE ssh_device SET revoked_at=revoked_at WHERE id=?`, r.device); err != nil {
				t.Errorf("the device row stayed locked: %v", err)
			}
			release()
			if n := r.nonceRowsOf(t, r.device, pending.nonce); n != 0 {
				t.Errorf("the abandoned request spent its nonce (%d rows)", n)
			}
			// The control: with the lock gone the same route answers.
			if status, err := ask(helperReq{r.signed(), sshTrustMessage}); err != nil || status != http.StatusOK {
				t.Errorf("a lookup after the lock was released got %d (%v), want 200", status, err)
			}
		})
	}
}

// A revocation whose write is blocked is not yet a revocation, and until it commits nothing may be
// admitted behind it: admission waits on the device row the revocation holds and fails closed by
// its own expiry, and the streams stay where they were. When the write goes through, the open
// stream ends at its next look, and the request that was refused meanwhile is refused for good.
func TestSSHRelayABlockedRevocationWriteAdmitsNothingAndTheStreamsEndWhenItLands(t *testing.T) {
	r := newReplicaEnv(t)
	ctx := context.Background()
	live := r.b.open(t, r.signed().header())
	echoes(t, live, "x")
	waitSSH(t, "the stream's open to be audited", func() bool { return len(r.auditActions(t)) >= 1 })

	// The revocation updates the device and then writes its audit row, which waits on this lock.
	pid, release := holdLock(t, r.a.st, `LOCK TABLE audit_log IN ACCESS EXCLUSIVE MODE`)
	revoked := make(chan error, 1)
	go func() {
		// Bounded: a stuck SQL statement or pool wait ends the write instead of the test run.
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		_, err := r.a.mgr.store.RevokeSSHDeviceOf(wctx, r.device, r.mem.ID, r.ident.ID, "lost", r.clock.Unix())
		revoked <- err
	}()
	waitWaiters(t, r.a.st, pid, 1)

	dials := r.agent.dials.Load()
	pending := r.signedFor(r.device, r.key, 2*time.Second)
	waiting := make(chan int, 1)
	go func() { waiting <- r.b.status(t, pending.header()) }()
	waitWaiters(t, r.a.st, pid, 2) // the admission now waits behind the revocation
	select {
	case got := <-waiting:
		if got != http.StatusServiceUnavailable {
			t.Errorf("an admission behind a blocked revocation got %d, want 503", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("an admission behind a blocked revocation was still waiting long after its own expiry")
	}
	if r.agent.dials.Load() != dials {
		t.Error("the Agent was dialled while the revocation was blocked")
	}
	echoes(t, live, "the revocation has not committed, so the stream stands")

	release()
	if err := receiveWithin(t, revoked, 17*time.Second, "the revocation write"); err != nil {
		t.Fatalf("revocation: %v", err)
	}
	if !ends(live, 3*time.Second) {
		t.Error("the stream on the other replica outlived the revocation that landed")
	}
	if got := r.b.status(t, pending.header()); got != http.StatusUnauthorized {
		t.Errorf("the refused request after the revocation got %d, want 401", got)
	}
}

// A write that cannot finish does not hold a closed stream's place or keep the Agent's socket past
// the hand-off's deadline: the audit table is locked while a stream is revoked from outside (as
// another replica's revocation would), and the Workspace's row is locked while a stream is
// handed over.
func TestSSHRelayBlockedWritesDoNotHoldWhatTheStreamReleases(t *testing.T) {
	t.Run("the audit write", func(t *testing.T) {
		r := newReplicaEnv(t)
		live := r.a.open(t, r.signed().header())
		echoes(t, live, "x")
		waitSSH(t, "the stream's open to be audited", func() bool { return len(r.auditActions(t)) >= 1 })
		pid, release := holdLock(t, r.a.st, `LOCK TABLE audit_log IN ACCESS EXCLUSIVE MODE`)
		defer release()
		// Another replica's revocation reaches this one only through the database.
		if _, err := r.base.DB().ExecContext(context.Background(), `UPDATE ssh_device SET revoked_at=?, revoked_reason='lost' WHERE id=?`, r.clock.Unix(), r.device); err != nil {
			t.Fatal(err)
		}
		if !ends(live, 3*time.Second) {
			t.Fatal("a stream whose audit write is blocked outlived its revocation")
		}
		// The closing audit write is stuck on the lock, and only then is the place checked: well
		// inside the three seconds that write is allowed, it is already given back.
		waitInsertBlocked(t, r.a.st, pid, "audit_log")
		freedBy := time.Now().Add(1500 * time.Millisecond)
		for r.a.mgr.sshStreams.countDevice(r.device) != 0 {
			if time.Now().After(freedBy) {
				t.Fatal("the stream's place was held while its audit write was blocked")
			}
			time.Sleep(10 * time.Millisecond)
		}
		// Within its own bound the write lets go, or lands once the lock is gone; with the lock
		// released a closing row is written only if the stream did call for it.
		release()
		waitSSH(t, "the closing audit row", func() bool {
			for _, a := range r.auditActions(t) {
				if a == "ssh.stream.close" {
					return true
				}
			}
			return false
		})
	})

	t.Run("the presence write", func(t *testing.T) {
		r := newReplicaEnv(t)
		r.a.relay.deadline = 600 * time.Millisecond
		pid, release := holdLock(t, r.a.st, `UPDATE workspace SET id=id WHERE id='`+r.ws.ID+`'`)
		start := time.Now()
		answered := make(chan int, 1)
		go func() { answered <- r.a.status(t, r.signed().header()) }()
		waitWaiters(t, r.a.st, pid, 1)
		select {
		case got := <-answered:
			if got != http.StatusServiceUnavailable {
				t.Errorf("a hand-off whose presence write is blocked got %d, want 503", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the hand-off was held by a blocked presence write")
		}
		if took := time.Since(start); took > 3*time.Second {
			t.Errorf("the refusal took %s, want about the %s deadline", took, r.a.relay.deadline)
		}
		waitSSH(t, "the Agent's socket to be closed", func() bool { return r.agent.ended.Load() == 1 })
		waitSSH(t, "the place to be freed", func() bool { return r.a.mgr.sshStreams.countDevice(r.device) == 0 })
		// The registration that was left waiting is undone when it finally returns.
		release()
		waitSSH(t, "the late presence registration to be undone", func() bool {
			n, _, _ := r.a.mgr.conns.snapshot(r.ws.ID)
			return n == 0
		})
	})
}

// armConn is the relay's end of the device's socket. Once armed, its next Write does not return
// until the socket is closed: the peer has stopped reading and the kernel has no room, made exact
// instead of left to buffer sizes and timing.
type armConn struct {
	net.Conn
	armed    atomic.Bool
	entered  chan struct{} // a Write began while armed
	released chan struct{} // that Write returned
	closed   chan struct{}
	once     sync.Once
}

func newArmConn(c net.Conn) *armConn {
	return &armConn{Conn: c, entered: make(chan struct{}, 1), released: make(chan struct{}, 1), closed: make(chan struct{})}
}

func (c *armConn) Write(p []byte) (int, error) {
	if !c.armed.Load() {
		return c.Conn.Write(p)
	}
	select {
	case c.entered <- struct{}{}:
	default:
	}
	defer func() {
		select {
		case c.released <- struct{}{}:
		default:
		}
	}()
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	case <-time.After(30 * time.Second): // a leak guard; the relay's own write deadline is ignored on purpose
		return 0, errors.New("blocked write timed out")
	}
}

func (c *armConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// armListener hands out armConns, and keeps the one the test cares about.
type armListener struct {
	net.Listener
	conns chan *armConn
}

func (l *armListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	a := newArmConn(c)
	select {
	case l.conns <- a:
	default:
	}
	return a, nil
}

// The deadline closes both sockets while a write is blocked: the relay's write to the device (the
// Agent's echo) or to the Agent (the device's frame) cannot return, so the pump holds that
// socket's write lock, and the re-check that never permits again ends the stream by its deadline
// anyway. A close frame, which would queue behind the blocked write, is not what ends it. The
// test sees the write begin, then the Agent's socket close, the blocked write return and the
// device's own socket end, all before it closes anything. No database is needed.
func TestSSHRelayTheDeadlineClosesBothSocketsWhileAWriteIsBlocked(t *testing.T) {
	for _, toAgent := range []bool{false, true} {
		name := "the write to the device"
		if toAgent {
			name = "the write to the Agent"
		}
		t.Run(name, func(t *testing.T) { deadlineWithABlockedWrite(t, toAgent) })
	}
}

func deadlineWithABlockedWrite(t *testing.T, toAgent bool) {
	r := newRelayEnv(t)
	r.relay.reauthEvery = 50 * time.Millisecond
	r.relay.deadline = 3 * time.Second
	r.mgr.store = relayStore{Store: r.mgr.store, reauth: func(context.Context) error { return errors.New("the database does not answer") }}

	// The relay's socket to the Agent is made by its dialer, and the one to the device by the
	// listener of a server of the test's own: both come out as armConns.
	agentConns := make(chan *armConn, 4)
	dial := r.relay.dialer.NetDialContext
	r.relay.dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		a := newArmConn(c)
		agentConns <- a
		return a, nil
	}
	rep := &replica{inflight: new(atomic.Int64)}
	srv := httptest.NewUnstartedServer(traceRequests(r.mux, rep))
	ln := &armListener{Listener: srv.Listener, conns: make(chan *armConn, 8)}
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close) // runs last, after the handlers have returned
	// The relay writes its closing audit row after the stream is gone, so the store must not be
	// closed under it. On a failure the blocked writes are released first, so that the handlers
	// can return; a handler that still does not is reported, not waited for.
	t.Cleanup(func() {
		for _, ch := range []chan *armConn{agentConns, ln.conns} {
			for len(ch) > 0 {
				_ = (<-ch).Close()
			}
		}
		for i := 0; i < 200 && rep.inflight.Load() != 0; i++ {
			time.Sleep(25 * time.Millisecond)
		}
		if rep.inflight.Load() != 0 {
			t.Error("a relay handler did not return")
		}
	})

	opened := time.Now()
	c, resp, err := (&websocket.Dialer{HandshakeTimeout: 5 * time.Second}).Dial(
		"ws"+strings.TrimPrefix(srv.URL, "http")+sshStreamPath, r.signed().header())
	if err != nil {
		t.Fatalf("dial: %v %v", err, resp)
	}
	defer c.Close()
	echoes(t, c, "x")
	devSock := receiveWithin(t, ln.conns, time.Second, "the relay's socket to the device")
	agentSock := receiveWithin(t, agentConns, time.Second, "the relay's socket to the Agent")
	// Put back for the failure path's cleanup above.
	ln.conns <- devSock
	agentConns <- agentSock

	// From now on the next write on that socket blocks. A frame from the device is written to
	// the Agent first, and the Agent's echo of it then to the device.
	sock := devSock
	if toAgent {
		sock = agentSock
	}
	sock.armed.Store(true)
	_ = c.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if err := c.WriteMessage(websocket.BinaryMessage, []byte("y")); err != nil {
		t.Fatalf("write: %v", err)
	}
	receiveWithin(t, sock.entered, time.Second, "the relay's write to begin")
	if r.agent.ended.Load() != 0 {
		t.Fatal("the Agent's socket was already closed when the write blocked")
	}
	if time.Since(opened) > r.relay.deadline-time.Second {
		t.Fatal("the host was too slow to block the write well before the deadline; the case was not reached")
	}

	waitSSH(t, "the Agent's socket to be closed by the deadline", func() bool { return r.agent.ended.Load() == 1 })
	receiveWithin(t, sock.released, 2*time.Second, "the blocked write to end")
	if !ends(c, 2*time.Second) {
		t.Error("the device's socket was not ended by the relay")
	}
	if got := time.Since(opened); got < r.relay.deadline-300*time.Millisecond || got > r.relay.deadline+1500*time.Millisecond {
		t.Errorf("both sockets were closed %s after the stream opened, want its %s deadline: a close behind a blocked write waits for the write", got, r.relay.deadline)
	}
	waitSSH(t, "the stream's place to be freed", func() bool { return r.mgr.sshStreams.countDevice(r.device) == 0 })
}
