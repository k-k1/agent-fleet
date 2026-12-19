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

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// pgProxy sits between a replica's pool and the database, and stands for the network: it passes
// bytes, holds them back (a partition that drops packets: queries hang), or refuses and closes
// everything (a partition that resets connections).
type pgProxy struct {
	ln     net.Listener
	target func() (net.Conn, error)

	mu    sync.Mutex
	conns []net.Conn
	cut   bool
	gate  chan struct{} // closed while bytes flow
	open  bool          // gate is closed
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
			return net.Dial("unix", socketDir+"/.s.PGSQL."+port)
		}
		return net.Dial("tcp", host)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &pgProxy{ln: ln, target: target, gate: make(chan struct{}), open: true}
	close(p.gate)
	t.Cleanup(func() { p.heal(); ln.Close(); p.closeAll() })
	go p.accept()
	u.Host = ln.Addr().String()
	q.Del("host")
	q.Del("port")
	if !q.Has("sslmode") {
		q.Set("sslmode", "disable")
	}
	u.RawQuery = q.Encode()
	return p, u.String()
}

func (p *pgProxy) accept() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		refuse := p.cut
		p.mu.Unlock()
		if refuse {
			c.Close()
			continue
		}
		up, err := p.target()
		if err != nil {
			c.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, c, up)
		p.mu.Unlock()
		go p.pipe(up, c)
		go p.pipe(c, up)
	}
}

// pipe copies one direction. While the proxy holds bytes back, what was already read waits at the
// gate: the peer sees silence, not an error.
func (p *pgProxy) pipe(dst, src net.Conn) {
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

// partition resets every connection and refuses new ones.
func (p *pgProxy) partition() {
	p.mu.Lock()
	p.cut = true
	p.mu.Unlock()
	p.closeAll()
}

// heal lets bytes flow again and accepts connections.
func (p *pgProxy) heal() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = false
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
	// inflight counts the handlers of the relay routes that have not returned.
	inflight *atomic.Int64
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
	dsn, ok := pgtest.Schema(t)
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
	b.srv = httptest.NewServer(countInflight(mux, b.inflight))
	t.Cleanup(b.srv.Close)
	a.srv = httptest.NewServer(countInflight(r.mux, a.inflight))
	t.Cleanup(a.srv.Close)
	// Runs before the servers and pools close: the network is back, and every handler has
	// finished, its closing audit write included.
	t.Cleanup(func() {
		proxy.heal()
		waitSSH(t, "the handlers to return", func() bool { return a.inflight.Load() == 0 && b.inflight.Load() == 0 })
	})
	return &replicaEnv{relayEnv: r, a: a, b: b, proxy: proxy}
}

func countInflight(h http.Handler, n *atomic.Int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		defer n.Add(-1)
		h.ServeHTTP(w, r)
	})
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
	ctx := context.Background()
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() { once.Do(func() { _ = tx.Rollback() }) }
	t.Cleanup(release)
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
	var got int
	for {
		err := st.DB().QueryRowContext(context.Background(),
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
	if !ends(live, 3*time.Second) {
		t.Error("the stream on the other replica outlived the revocation")
	}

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
// afterwards revives nothing. A request that meets the quiet database before admission waits only
// as long as its client does, and is not admitted.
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
	if c, resp, err := r.b.dialWithin(pending.header(), time.Second); err == nil {
		c.Close()
		t.Fatalf("a request was admitted by a replica whose database does not answer (%v)", resp)
	}
	waitSSH(t, "the handler of the abandoned request to return", func() bool { return r.b.inflight.Load() <= 1 })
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
		_, err := r.a.mgr.store.RevokeSSHDeviceOf(ctx, r.device, r.mem.ID, r.ident.ID, "lost", r.clock.Unix())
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
	if err := <-revoked; err != nil {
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
		_, release := holdLock(t, r.a.st, `LOCK TABLE audit_log IN ACCESS EXCLUSIVE MODE`)
		defer release()
		// Another replica's revocation reaches this one only through the database.
		if _, err := r.base.DB().ExecContext(context.Background(), `UPDATE ssh_device SET revoked_at=?, revoked_reason='lost' WHERE id=?`, r.clock.Unix(), r.device); err != nil {
			t.Fatal(err)
		}
		if !ends(live, 3*time.Second) {
			t.Fatal("a stream whose audit write is blocked outlived its revocation")
		}
		// Well inside the three seconds the blocked audit write is allowed: the place is
		// given back before anything that waits on the database.
		freedBy := time.Now().Add(1500 * time.Millisecond)
		for r.a.mgr.sshStreams.countDevice(r.device) != 0 {
			if time.Now().After(freedBy) {
				t.Fatal("the stream's place was held while its audit write was blocked")
			}
			time.Sleep(10 * time.Millisecond)
		}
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

// The deadline closes both sockets while a write is blocked: the device stops reading, the Agent's
// echo fills the pipe back, and every hop is stuck in a write. A re-check that never permits
// again ends the stream by its deadline, and a close frame, which would queue behind the blocked
// write for the ten seconds a write may take, is not what ends it. No database is needed.
func TestSSHRelayTheDeadlineClosesBothSocketsWhileAWriteIsBlocked(t *testing.T) {
	r := newRelayEnv(t)
	r.relay.reauthEvery = 50 * time.Millisecond
	r.relay.deadline = 2 * time.Second
	r.mgr.store = relayStore{Store: r.mgr.store, reauth: func(context.Context) error { return errors.New("the database does not answer") }}
	opened := time.Now()
	c := r.open(t)
	echoes(t, c, "x")

	// The device writes and never reads.
	var sent atomic.Int64
	stop := make(chan struct{})
	flooded := make(chan struct{})
	go func() {
		defer close(flooded)
		frame := make([]byte, 64<<10)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = c.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if c.WriteMessage(websocket.BinaryMessage, frame) != nil {
				return
			}
			sent.Add(1)
		}
	}()
	defer func() { close(stop); c.Close(); <-flooded }()

	// Stuck: nothing more gets through, and the stream is still open, so what stopped the flood
	// is the blocked write and not the end of the stream.
	last, still := int64(-1), 0
	for still < 4 {
		time.Sleep(100 * time.Millisecond)
		if n := sent.Load(); n != last {
			last, still = n, 0
		} else {
			still++
		}
	}
	if r.agent.ended.Load() != 0 {
		t.Fatal("the stream ended before the writes were blocked, so the case was not reached")
	}
	waitSSH(t, "the Agent's socket to be closed by the deadline", func() bool { return r.agent.ended.Load() == 1 })
	if got := time.Since(opened); got > r.relay.deadline+1500*time.Millisecond {
		t.Errorf("the stream ended %s after it opened, want its %s deadline: a close behind a blocked write waits for the write", got, r.relay.deadline)
	}
	waitSSH(t, "the stream's place to be freed", func() bool { return r.mgr.sshStreams.countDevice(r.device) == 0 })
}
