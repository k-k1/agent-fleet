package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// fakeSSHAgent answers /ssh/identity and /ws/ssh the way the Agent does, and echoes every binary
// frame back. It keeps the stream header it was given.
type fakeSSHAgent struct {
	identityReads atomic.Int64
	srv           *httptest.Server

	mu          sync.Mutex
	incarnation string
	hostKey     string
	headers     []string
	dials       atomic.Int32
	ended       atomic.Int32  // /ws/ssh handlers that have returned: the Agent's side of a stream is gone
	handoff     time.Duration // delay before /ws/ssh answers
	refuseWS    int           // when set, /ws/ssh answers with this status
	done        chan struct{} // closed handlers wait on it to end their streams
}

func newFakeSSHAgent(t *testing.T, incarnation, hostKey string) *fakeSSHAgent {
	t.Helper()
	f := &fakeSSHAgent{incarnation: incarnation, hostKey: hostKey, done: make(chan struct{})}
	up := websocket.Upgrader{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/ssh/identity":
			f.identityReads.Add(1)
			f.mu.Lock()
			defer f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"bootId": "boot-1", "hostKey": f.hostKey, "incarnation": f.incarnation})
		case "/ws/ssh":
			f.dials.Add(1)
			if f.handoff > 0 {
				time.Sleep(f.handoff)
			}
			if f.refuseWS != 0 {
				http.Error(w, "no", f.refuseWS)
				return
			}
			f.mu.Lock()
			f.headers = append(f.headers, r.Header.Get("X-AF-SSH-Stream"))
			f.mu.Unlock()
			c, err := up.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			defer f.ended.Add(1)
			for {
				mt, data, err := c.ReadMessage()
				if err != nil {
					return
				}
				if mt == websocket.BinaryMessage {
					if c.WriteMessage(websocket.BinaryMessage, data) != nil {
						return
					}
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSSHAgent) set(incarnation, hostKey string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.incarnation, f.hostKey = incarnation, hostKey
}

// relayEnv is a signed-in device, an open Workspace and a Control Plane that serves the relay.
type relayEnv struct {
	*sshEnv
	relay  *sshRelayAPI
	srv    *httptest.Server
	agent  *fakeSSHAgent
	key    sshKey
	device string
	ws     store.Workspace
	// base is the database itself, for checks on raw tables after a test has wrapped mgr.store.
	base *store.SQL
}

func newRelayEnv(t *testing.T) *relayEnv {
	t.Helper()
	return newRelayEnvOn(t, newSSHEnv(t, true, true))
}

// newRelayEnvOn is newRelayEnv on a sign-in environment the caller built, on any database.
func newRelayEnvOn(t *testing.T, e *sshEnv) *relayEnv {
	t.Helper()
	t.Setenv(memberOriginKeyVersionEnv, "1")
	r := &relayEnv{sshEnv: e, base: e.mgr.store.(*store.SQL)}
	r.relay = newSSHRelayAPI(e.mgr, e.api.origin, true, func() time.Time { return e.clock })
	r.relay.mount(e.mux)
	r.srv = httptest.NewServer(e.mux)
	t.Cleanup(r.srv.Close)

	r.key = newSSHKey(t)
	code, rec := e.approve(r.key)
	if code == "" {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	ex := e.exchange(r.key, code, nil)
	var resp sshExchangeResponse
	if ex.Code != http.StatusOK || json.Unmarshal(ex.Body.Bytes(), &resp) != nil || resp.DeviceID == "" {
		t.Fatalf("exchange: %d %s", ex.Code, ex.Body)
	}
	r.device = resp.DeviceID

	r.ws = e.workspace()
	if err := e.mgr.store.BeginSSHIncarnation(context.Background(), r.ws.ID, r.ws.MembershipID, r.ws.TenantID, "inc-1", e.clock.Unix()); err != nil {
		t.Fatal(err)
	}
	r.agent = newFakeSSHAgent(t, "inc-1", newSSHKey(t).line)
	var envs [][]string
	e.mgr.rtFactory = captureFactory{rt: stubRuntime{endpoint: r.agent.srv.URL, token: "tok"}, envs: &envs}
	return r
}

func freshRelayNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// signedHeaders is a request the device would send now, with room for a case to damage it.
type signedHeaders struct {
	device, nonce string
	expires       int64
	origin        string
	key           ed25519.PrivateKey
}

func (r *relayEnv) signed() signedHeaders {
	return signedHeaders{device: r.device, nonce: freshRelayNonce(), expires: r.clock.Add(20 * time.Second).Unix(), origin: r.api.origin, key: r.key.priv}
}

func (s signedHeaders) header() http.Header {
	sig := ed25519.Sign(s.key, sshConnectMessage(s.origin, s.device, s.nonce, s.expires))
	h := http.Header{}
	h.Set("X-AF-SSH-Device", s.device)
	h.Set("X-AF-SSH-Nonce", s.nonce)
	h.Set("X-AF-SSH-Expires", strconv.FormatInt(s.expires, 10))
	h.Set("X-AF-SSH-Signature", base64.StdEncoding.EncodeToString(sig))
	return h
}

func (r *relayEnv) dial(h http.Header) (*websocket.Conn, *http.Response, error) {
	u := "ws" + strings.TrimPrefix(r.srv.URL, "http") + sshStreamPath
	return (&websocket.Dialer{HandshakeTimeout: 5 * time.Second}).Dial(u, h)
}

func (r *relayEnv) open(t *testing.T) *websocket.Conn {
	t.Helper()
	c, resp, err := r.dial(r.signed().header())
	if err != nil {
		body := ""
		if resp != nil {
			body = resp.Status
		}
		t.Fatalf("dial: %v %s", err, body)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func echoes(t *testing.T, c *websocket.Conn, msg string) {
	t.Helper()
	_ = c.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if err := c.WriteMessage(websocket.BinaryMessage, []byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	mt, data, err := c.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage || string(data) != msg {
		t.Fatalf("echo = %d %q %v, want %q", mt, data, err, msg)
	}
}

// ends reports whether the connection is closed from the other side within d.
func ends(c *websocket.Conn, d time.Duration) bool {
	err := readStreamEnd(c, d)
	ne, timeout := err.(interface{ Timeout() bool })
	return !(timeout && ne.Timeout())
}

func readStreamEnd(c *websocket.Conn, d time.Duration) error {
	_ = c.SetReadDeadline(time.Now().Add(d))
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return err
		}
	}
}

func checkSSHRevokedClose(t *testing.T, c *websocket.Conn, d time.Duration) {
	t.Helper()
	err := readStreamEnd(c, d)
	if e, ok := err.(*websocket.CloseError); !ok || e.Code != 4403 || e.Text != "device_revoked" {
		t.Fatalf("stream ended with %v, want close 4403 device_revoked", err)
	}
}

func (r *relayEnv) auditActions(t *testing.T) []string {
	t.Helper()
	rows, err := r.mgr.store.ListAuditByTenant(context.Background(), r.tenant.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range rows {
		if strings.HasPrefix(a.Action, "ssh.stream.") {
			out = append(out, a.Action)
		}
	}
	return out
}

func waitSSH(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestSSHRelayCarriesBytesBothWaysAndSignsForTheAgent(t *testing.T) {
	r := newRelayEnv(t)
	c := r.open(t)
	echoes(t, c, "hello")
	echoes(t, c, strings.Repeat("x", 200_000))
	// A text frame is not part of the stream: it is dropped, and the stream goes on.
	_ = c.WriteMessage(websocket.TextMessage, []byte("not ssh"))
	echoes(t, c, "after")

	r.agent.mu.Lock()
	hdr := r.agent.headers
	r.agent.mu.Unlock()
	if len(hdr) != 1 {
		t.Fatalf("the Agent was dialled %d times", len(hdr))
	}
	parts := strings.Split(hdr[0], ".")
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var cl sshStreamClaims
	if err := json.Unmarshal(payload, &cl); err != nil {
		t.Fatal(err)
	}
	if cl.Device != r.device || cl.Workspace != r.ws.ID || cl.Incarnation != "inc-1" || cl.BootID != "boot-1" || cl.Key != r.key.line || cl.Path != "/ws/ssh" {
		t.Errorf("the Agent was given %+v", cl)
	}
	c.Close()
	waitSSH(t, "the close to be audited", func() bool { return len(r.auditActions(t)) == 2 })
	if got := strings.Join(r.auditActions(t), " "); got != "ssh.stream.open ssh.stream.close" && got != "ssh.stream.close ssh.stream.open" {
		t.Errorf("audit = %q, want one open and one close", got)
	}
	if n := r.mgr.sshStreams.countDevice(r.device); n != 0 {
		t.Errorf("%d streams left in the registry", n)
	}
}

func TestSSHRelayRefusesBeforeItSpendsAnything(t *testing.T) {
	r := newRelayEnv(t)
	other := newSSHKey(t)
	cases := []struct {
		name   string
		mutate func(s *signedHeaders, h http.Header)
		status int
	}{
		{"no headers at all", func(_ *signedHeaders, h http.Header) {
			for k := range h {
				h.Del(k)
			}
		}, 401},
		{"an unknown device", func(s *signedHeaders, _ http.Header) { s.device = "dv-nope" }, 401},
		{"a signature by another key", func(s *signedHeaders, _ http.Header) { s.key = other.priv }, 401},
		{"a signature for another deployment", func(s *signedHeaders, _ http.Header) { s.origin = "https://elsewhere.example" }, 401},
		{"the sign-in's signature", func(_ *signedHeaders, h http.Header) {
			h.Set("X-AF-SSH-Signature", base64.StdEncoding.EncodeToString(ed25519.Sign(r.key.priv, sshExchangeMessage("code", r.api.origin))))
		}, 401},
		{"an expired request", func(s *signedHeaders, _ http.Header) { s.expires = r.clock.Add(-time.Second).Unix() }, 401},
		{"a request good for too long", func(s *signedHeaders, _ http.Header) { s.expires = r.clock.Add(5 * time.Minute).Unix() }, 401},
		{"a nonce that is too short", func(s *signedHeaders, _ http.Header) { s.nonce = "short" }, 401},
		{"a damaged signature", func(_ *signedHeaders, h http.Header) { h.Set("X-AF-SSH-Signature", "AAAA") }, 401},
	}
	for _, c := range cases {
		s := r.signed()
		var h http.Header
		if c.name == "no headers at all" || c.name == "the sign-in's signature" || c.name == "a damaged signature" {
			h = s.header()
			c.mutate(&s, h)
		} else {
			c.mutate(&s, nil)
			h = s.header()
		}
		_, resp, err := r.dial(h)
		if err == nil || resp == nil || resp.StatusCode != c.status {
			t.Errorf("%s: %v %v, want %d", c.name, err, resp, c.status)
		}
		if resp != nil && resp.Header.Get("X-AF-Server-Time") == "" {
			t.Errorf("%s: the answer does not carry the server's time", c.name)
		}
	}
	if r.agent.dials.Load() != 0 {
		t.Error("the Agent was dialled for a refused request")
	}
	// None of those spent a nonce: a good request still goes through.
	r.open(t)
}

func TestSSHRelayAcceptsARequestOnce(t *testing.T) {
	r := newRelayEnv(t)
	s := r.signed()
	c, _, err := r.dial(s.header())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, resp, err := r.dial(s.header()); err == nil || resp == nil || resp.StatusCode != 401 {
		t.Errorf("the same request twice: %v %v, want 401", err, resp)
	}
}

func TestSSHRelayRefusesWhatAdmissionRefuses(t *testing.T) {
	status := func(r *relayEnv) int {
		_, resp, err := r.dial(r.signed().header())
		if err == nil {
			t.Error("a stream was admitted")
			return 0
		}
		return resp.StatusCode
	}
	t.Run("not served", func(t *testing.T) {
		r := newRelayEnv(t)
		r.relay.served = false
		if got := status(r); got != 404 {
			t.Errorf("%d, want 404", got)
		}
	})
	t.Run("the tenant opted out", func(t *testing.T) {
		r := newRelayEnv(t)
		r.setRule("ssh_enabled", "0")
		if got := status(r); got != 403 {
			t.Errorf("%d, want 403", got)
		}
		if a := r.auditActions(t); len(a) != 1 || a[0] != "ssh.stream.deny" {
			t.Errorf("audit = %v", a)
		}
	})
	t.Run("a network the rule refuses", func(t *testing.T) {
		r := newRelayEnv(t)
		r.setRule("allowed_cidrs", "198.51.100.0/24")
		// The test client is not in it, and neither is an address that is unknown.
		if got := status(r); got != 403 {
			t.Errorf("%d, want 403", got)
		}
	})
	t.Run("a stopped Workspace", func(t *testing.T) {
		r := newRelayEnv(t)
		if err := r.mgr.store.CloseSSHIncarnation(context.Background(), r.ws.ID); err != nil {
			t.Fatal(err)
		}
		if got := status(r); got != 409 {
			t.Errorf("%d, want 409", got)
		}
		if r.agent.dials.Load() != 0 {
			t.Error("the Agent was dialled for a closed Workspace")
		}
	})
	t.Run("a runtime that is not running", func(t *testing.T) {
		r := newRelayEnv(t)
		var envs [][]string
		r.mgr.rtFactory = captureFactory{rt: stubRuntime{endpoint: r.agent.srv.URL, token: "tok", state: "stopped"}, envs: &envs}
		if got := status(r); got != 409 {
			t.Errorf("%d, want 409", got)
		}
	})
	t.Run("an Agent of another incarnation", func(t *testing.T) {
		r := newRelayEnv(t)
		r.agent.set("inc-other", r.agent.hostKey)
		if got := status(r); got != 503 {
			t.Errorf("%d, want 503", got)
		}
		if r.agent.dials.Load() != 0 {
			t.Error("a stream was handed to an Agent of another incarnation")
		}
	})
	t.Run("a host key that changed", func(t *testing.T) {
		r := newRelayEnv(t)
		r.open(t) // trusted the first time
		r.agent.set("inc-1", newSSHKey(t).line)
		if got := status(r); got != 503 {
			t.Errorf("%d, want 503", got)
		}
		if n := r.agent.dials.Load(); n != 1 {
			t.Errorf("the Agent was dialled %d times, want only the first", n)
		}
	})
	t.Run("too many streams", func(t *testing.T) {
		r := newRelayEnv(t)
		for i := 0; i < sshStreamsPerDevice; i++ {
			r.open(t)
		}
		if got := status(r); got != 429 {
			t.Errorf("%d, want 429", got)
		}
	})
}

func TestSSHRelayEndsAStreamWhenItIsNoLongerAllowed(t *testing.T) {
	for name, undo := range map[string]func(r *relayEnv){
		"the device is revoked": func(r *relayEnv) {
			if _, err := r.mgr.store.RevokeSSHDeviceOf(context.Background(), r.device, r.mem.ID, r.ident.ID, "lost", r.clock.Unix()); err != nil {
				t.Fatal(err)
			}
		},
		"the tenant opts out":     func(r *relayEnv) { r.setRule("ssh_enabled", "0") },
		"the network rule closes": func(r *relayEnv) { r.setRule("allowed_cidrs", "198.51.100.0/24") },
		"the Workspace stops": func(r *relayEnv) {
			if err := r.mgr.store.CloseSSHIncarnation(context.Background(), r.ws.ID); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRelayEnv(t)
			r.relay.reauthEvery = 50 * time.Millisecond
			c := r.open(t)
			echoes(t, c, "x")
			undo(r)
			if name == "the device is revoked" {
				checkSSHRevokedClose(t, c, 3*time.Second)
			} else if err := readStreamEnd(c, 3*time.Second); !websocket.IsCloseError(err, websocket.CloseAbnormalClosure) {
				t.Fatalf("stream ended with %v, want an abnormal close", err)
			}
		})
	}
}

func TestSSHRelayEndsLocalStreamsAtOnceOnAStop(t *testing.T) {
	r := newRelayEnv(t)
	r.relay.reauthEvery = time.Hour // only the stop's own close can end it in time
	c := r.open(t)
	echoes(t, c, "x")
	r.mgr.closeSSHAdmission(context.Background(), r.ws)
	if !ends(c, 2*time.Second) {
		t.Fatal("a stream on this replica survived the close of admission")
	}
}

func TestSSHRelayEndsAStreamWhoseRecheckKeepsFailing(t *testing.T) {
	r := newRelayEnv(t)
	r.relay.reauthEvery = 30 * time.Millisecond
	r.relay.deadline = 200 * time.Millisecond
	c := r.open(t)
	echoes(t, c, "x")
	// The database stops answering the re-check: a failure extends nothing.
	r.mgr.store.(*store.SQL).DB().SetMaxOpenConns(1)
	conn, err := r.mgr.store.(*store.SQL).DB().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if !ends(c, 5*time.Second) {
		t.Fatal("a stream whose re-check cannot run was kept")
	}
}

func TestSSHRelayStopsWhenTheDeviceHangsUp(t *testing.T) {
	r := newRelayEnv(t)
	c := r.open(t)
	echoes(t, c, "x")
	c.Close()
	waitSSH(t, "the registry to empty", func() bool { return r.mgr.sshStreams.countDevice(r.device) == 0 })
}

// A store whose chosen calls can be made to wait or to do something extra.
type relayStore struct {
	store.Store
	audit     func(ctx context.Context, a store.AuditLog) error
	reauth    func(ctx context.Context) error
	closeHook func()
	activity  *atomic.Int32 // counts RecordWorkspaceActivity calls
	// onActivity runs before the write of the Workspace's presence and may wait.
	onActivity func(ctx context.Context)
}

func (s relayStore) RecordWorkspaceActivity(ctx context.Context, ws, lastSeen, connectedUntil, now string) (bool, error) {
	if s.activity != nil {
		s.activity.Add(1)
	}
	if s.onActivity != nil {
		s.onActivity(ctx)
	}
	return s.Store.RecordWorkspaceActivity(ctx, ws, lastSeen, connectedUntil, now)
}

func (s relayStore) InsertAudit(ctx context.Context, a store.AuditLog) error {
	if s.audit != nil {
		if err := s.audit(ctx, a); err != nil {
			return err
		}
	}
	return s.Store.InsertAudit(ctx, a)
}

func (s relayStore) ReauthorizeSSHStream(ctx context.Context, d, inc string, now int64, c store.SSHRuleCheck) (int64, error) {
	if s.reauth != nil {
		if err := s.reauth(ctx); err != nil {
			return 0, err
		}
	}
	return s.Store.ReauthorizeSSHStream(ctx, d, inc, now, c)
}

func (s relayStore) CloseSSHIncarnation(ctx context.Context, ws string) error {
	if s.closeHook != nil {
		s.closeHook()
	}
	return s.Store.CloseSSHIncarnation(ctx, ws)
}

// The last place of a device goes to one request however many ask at once, and a stream that is
// still being handed to the Agent holds its place.
func TestSSHRelayCapIsExactUnderConcurrency(t *testing.T) {
	r := newRelayEnv(t)
	r.agent.handoff = 150 * time.Millisecond
	const asks = 20
	var ok, full atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < asks; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, resp, err := r.dial(r.signed().header())
			switch {
			case err == nil:
				ok.Add(1)
				t.Cleanup(func() { c.Close() })
			case resp != nil && resp.StatusCode == http.StatusTooManyRequests:
				full.Add(1)
			default:
				t.Errorf("dial: %v %v", err, resp)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != sshStreamsPerDevice || full.Load() != asks-sshStreamsPerDevice {
		t.Errorf("%d admitted and %d refused, want %d and %d", ok.Load(), full.Load(), sshStreamsPerDevice, asks-sshStreamsPerDevice)
	}
}

// A stream that files itself while the stop is writing its close is admitted, and the stop must
// still end it: the sweep that counts is the one after the close.
func TestSSHStopEndsAStreamThatRegisteredDuringTheClose(t *testing.T) {
	r := newRelayEnv(t)
	cancelled := make(chan struct{})
	r.mgr.store = relayStore{Store: r.mgr.store, closeHook: func() {
		ctx, cancel := context.WithCancelCause(context.Background())
		go func() { <-ctx.Done(); close(cancelled) }()
		r.mgr.sshStreams.addIfRoom("late", sshStreamEntry{device: r.device, workspace: r.ws.ID, cancel: cancel}, 99)
	}}
	r.mgr.closeSSHAdmission(context.Background(), r.ws)
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("a stream filed during the close outlived the stop")
	}
}

// The re-check's first 60 s run from the start of admission, not from the end of a slow hand-off.
func TestSSHRelayDeadlineRunsFromTheStartOfAdmission(t *testing.T) {
	r := newRelayEnv(t)
	r.relay.reauthEvery = time.Hour
	r.relay.deadline = 500 * time.Millisecond
	r.agent.handoff = 350 * time.Millisecond
	start := time.Now()
	c := r.open(t)
	if !ends(c, 3*time.Second) {
		t.Fatal("the stream was never ended")
	}
	if got := time.Since(start); got > 800*time.Millisecond {
		t.Errorf("the stream lived %s, want about 500ms from the start of admission, not 500ms after a 350ms hand-off", got)
	}
}

// A look that answers after the deadline revives nothing.
func TestSSHRelayALateSuccessRevivesNothing(t *testing.T) {
	r := newRelayEnv(t)
	r.relay.reauthEvery = 20 * time.Millisecond
	r.relay.deadline = 250 * time.Millisecond
	release := make(chan struct{})
	r.mgr.store = relayStore{Store: r.mgr.store, reauth: func(ctx context.Context) error {
		select {
		case <-release:
		case <-time.After(600 * time.Millisecond):
		}
		return nil
	}}
	c := r.open(t)
	start := time.Now()
	if !ends(c, 3*time.Second) {
		t.Fatal("a stream whose only answer came late was kept")
	}
	if got := time.Since(start); got > 450*time.Millisecond {
		t.Errorf("the stream lived %s past its open, the deadline is 250ms", got)
	}
}

// The database waiting on an audit write must not keep a stopped stream open or its place taken.
func TestSSHRelayDoesNotWaitOnTheAuditToLetGo(t *testing.T) {
	r := newRelayEnv(t)
	unblock := make(chan struct{})
	defer close(unblock)
	r.mgr.store = relayStore{Store: r.mgr.store, audit: func(ctx context.Context, a store.AuditLog) error {
		select {
		case <-unblock:
		case <-ctx.Done(): // the audit's own deadline
		}
		return nil
	}}
	c := r.open(t)
	echoes(t, c, "x")
	r.mgr.sshStreams.closeWorkspace(r.ws.ID)
	if !ends(c, time.Second) {
		t.Fatal("the stream stayed open behind a stuck audit write")
	}
	waitSSH(t, "the stream's place to be freed", func() bool { return r.mgr.sshStreams.countDevice(r.device) == 0 })
}

// An expired lease holds nothing and registers no presence: not a connection, and not one write
// to the Workspace's activity, which is what would restart the ordinary idle clock on every
// reconnect.
func TestSSHRelayAnExpiredLeaseHoldsNothing(t *testing.T) {
	r := newRelayEnv(t)
	var writes atomic.Int32
	r.mgr.store = relayStore{Store: r.mgr.store, activity: &writes}
	if _, err := r.mgr.store.(relayStore).Store.(*store.SQL).DB().Exec(`UPDATE ssh_workspace SET lease_until=1 WHERE workspace_id=?`, r.ws.ID); err != nil {
		t.Fatal(err)
	}
	c := r.open(t)
	echoes(t, c, "x")
	if n, _, _ := r.mgr.conns.snapshot(r.ws.ID); n != 0 || writes.Load() != 0 {
		t.Errorf("past the lease: %d connections held and %d activity writes", n, writes.Load())
	}
	c.Close()
	waitSSH(t, "the stream to end", func() bool { return r.mgr.sshStreams.countDevice(r.device) == 0 })
	if writes.Load() != 0 {
		t.Errorf("%d activity writes after the close of a stream that held nothing", writes.Load())
	}

	r2 := newRelayEnv(t)
	var inside atomic.Int32
	r2.mgr.store = relayStore{Store: r2.mgr.store, activity: &inside}
	c2 := r2.open(t)
	echoes(t, c2, "x")
	if n, _, _ := r2.mgr.conns.snapshot(r2.ws.ID); n != 1 || inside.Load() == 0 {
		t.Errorf("inside its lease: %d connections held and %d activity writes, want 1 and some", n, inside.Load())
	}
}

// Every refusal carries the server's time, the Agent's too.
func TestSSHRelayEveryAnswerCarriesTheServerTime(t *testing.T) {
	r := newRelayEnv(t)
	r.agent.refuseWS = http.StatusForbidden
	_, resp, err := r.dial(r.signed().header())
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-AF-Server-Time") == "" {
		t.Errorf("the Agent's refusal: %v %v", err, resp)
	}
}

func TestSSHRegistryClosesByDeviceAndTenant(t *testing.T) {
	var reg sshStreamRegistry
	var closed []string
	add := func(id, dev, ten string) {
		reg.addIfRoom(id, sshStreamEntry{device: dev, tenant: ten, cancel: func(error) { closed = append(closed, id) }}, 9)
	}
	add("a", "d1", "t1")
	add("b", "d2", "t1")
	add("c", "d3", "t2")
	if n := reg.closeDevice("d1"); n != 1 || len(closed) != 1 || closed[0] != "a" {
		t.Errorf("closeDevice: %d %v", n, closed)
	}
	if n := reg.closeTenant("t1"); n != 2 {
		t.Errorf("closeTenant: %d, want both of t1 (a is still filed)", n)
	}
}

// A hand-off that is not done by the deadline is refused before the upgrade, whichever step is
// slow, and the Agent's socket does not stay open.
func TestSSHRelayAHandoffPastTheDeadlineIsRefused(t *testing.T) {
	t.Run("a slow Agent", func(t *testing.T) {
		r := newRelayEnv(t)
		r.relay.deadline = 200 * time.Millisecond
		r.agent.handoff = 600 * time.Millisecond
		c, resp, err := r.dial(r.signed().header())
		if err == nil {
			c.Close()
			t.Fatal("a stream whose hand-off ran past the deadline was upgraded")
		}
		if resp != nil && resp.StatusCode == http.StatusSwitchingProtocols {
			t.Errorf("status %d", resp.StatusCode)
		}
	})
	t.Run("a presence write that returns late", func(t *testing.T) {
		r := newRelayEnv(t)
		r.relay.deadline = 300 * time.Millisecond
		r.mgr.store = relayStore{Store: r.mgr.store, onActivity: func(ctx context.Context) {
			time.Sleep(600 * time.Millisecond) // does not look at ctx: the write came back after the deadline
		}}
		c, resp, err := r.dial(r.signed().header())
		if err == nil {
			c.Close()
			t.Fatal("a stream whose presence write ran past the deadline was upgraded")
		}
		if resp == nil || resp.StatusCode == http.StatusSwitchingProtocols {
			t.Errorf("response %v", resp)
		}
	})
}

// The lease's end is an instant: a presence write that returns after it leaves nothing held,
// instead of holding for the whole remaining time counted from before the write.
func TestSSHRelayAPresenceWriteThatOutlastsTheLeaseHoldsNothing(t *testing.T) {
	r := newRelayEnv(t)
	var first atomic.Bool
	r.mgr.store = relayStore{Store: r.mgr.store, onActivity: func(ctx context.Context) {
		if first.CompareAndSwap(false, true) {
			time.Sleep(2500 * time.Millisecond) // only the registration is slow, not the release that follows
		}
	}}
	if _, err := r.mgr.store.(relayStore).Store.(*store.SQL).DB().Exec(`UPDATE ssh_workspace SET lease_until=? WHERE workspace_id=?`, time.Now().Unix()+2, r.ws.ID); err != nil {
		t.Fatal(err)
	}
	r.relay.deadline = time.Hour
	c := r.open(t)
	echoes(t, c, "x")
	if n, _, _ := r.mgr.conns.snapshot(r.ws.ID); n != 0 {
		t.Errorf("%d connections still hold the Workspace after the lease ran out during the write", n)
	}
}

// The relay hands the lease's end to the presence it registers: the shared row names that instant,
// and a registration still stuck when it comes holds nothing.
func TestSSHRelayBoundsThePresenceByTheLease(t *testing.T) {
	setLease := func(t *testing.T, r *relayEnv, end time.Time) {
		t.Helper()
		if _, err := r.base.DB().Exec(`UPDATE ssh_workspace SET lease_until=? WHERE workspace_id=?`, end.Unix(), r.ws.ID); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("the shared row", func(t *testing.T) {
		r := newRelayEnv(t)
		end := time.Unix(time.Now().Unix()+10, 0)
		setLease(t, r, end)
		c := r.open(t)
		echoes(t, c, "x")
		if got := connectedUntil(t, r.base, r.ws.ID); got != leaseTS(end) {
			t.Errorf("connected_until = %s, want the lease's end %s", got, leaseTS(end))
		}
	})
	t.Run("a stuck registration", func(t *testing.T) {
		r := newRelayEnv(t)
		r.relay.deadline = time.Hour
		stuck := make(chan struct{})
		var once sync.Once
		unstick := func() { once.Do(func() { close(stuck) }) }
		defer unstick()
		var calls atomic.Int32
		r.mgr.store = relayStore{Store: r.mgr.store, onActivity: func(context.Context) {
			if calls.Add(1) == 1 {
				<-stuck
			}
		}}
		end := time.Unix(time.Now().Unix()+2, 0)
		setLease(t, r, end)
		dialled := make(chan struct{})
		go func() {
			defer close(dialled)
			if c, _, err := r.dial(r.signed().header()); err == nil {
				c.Close()
			}
		}()
		waitSSH(t, "the registration to start", func() bool { return calls.Load() == 1 })
		if !r.mgr.conns.watched(r.ws.ID, presenceGrace, end.Add(-time.Millisecond)) {
			t.Error("the stream does not hold the Workspace inside its lease")
		}
		if r.mgr.conns.watched(r.ws.ID, presenceGrace, end) {
			t.Error("the stream still holds the Workspace at its lease's end")
		}
		unstick()
		<-dialled
	})
}

// A presence registration stuck on its lock must not keep the Agent's socket or the stream's place
// past the deadline of the hand-off.
func TestSSHRelayAStuckPresenceWriteDoesNotKeepTheHandoff(t *testing.T) {
	r := newRelayEnv(t)
	r.relay.deadline = 300 * time.Millisecond
	stuck := make(chan struct{})
	defer close(stuck)
	r.mgr.store = relayStore{Store: r.mgr.store, onActivity: func(context.Context) { <-stuck }}
	start := time.Now()
	c, resp, err := r.dial(r.signed().header())
	if err == nil {
		c.Close()
		t.Fatal("a stream was upgraded while its presence write was stuck")
	}
	if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("response %v", resp)
	}
	if got := time.Since(start); got > 2*time.Second {
		t.Errorf("the handler held the request for %s", got)
	}
	waitSSH(t, "the Agent's socket to be closed", func() bool { return r.agent.ended.Load() == 1 })
	waitSSH(t, "the place to be freed", func() bool { return r.mgr.sshStreams.countDevice(r.device) == 0 })
}

// A log sink that has stopped collects a bounded number of writers, however many errors follow.
func TestSSHLogAsyncIsBounded(t *testing.T) {
	block := make(chan struct{})
	var writes atomic.Int32
	log.SetOutput(sshSinkFunc(func(p []byte) (int, error) { writes.Add(1); <-block; return len(p), nil }))
	defer log.SetOutput(os.Stderr)
	for i := 0; i < 200; i++ {
		sshLogAsync("x %d", i)
	}
	time.Sleep(100 * time.Millisecond)
	if got := writes.Load(); got > int32(cap(sshLogSlots)) {
		t.Errorf("%d writers waiting on a stuck sink, at most %d allowed", got, cap(sshLogSlots))
	}
	close(block)
	waitSSH(t, "the slots to come back", func() bool { return len(sshLogSlots) == 0 })
}

type sshSinkFunc func([]byte) (int, error)

func (f sshSinkFunc) Write(p []byte) (int, error) { return f(p) }
