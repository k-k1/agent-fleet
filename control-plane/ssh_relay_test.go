package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	srv *httptest.Server

	mu          sync.Mutex
	incarnation string
	hostKey     string
	headers     []string
	dials       atomic.Int32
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
			f.mu.Lock()
			defer f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"bootId": "boot-1", "hostKey": f.hostKey, "incarnation": f.incarnation})
		case "/ws/ssh":
			f.dials.Add(1)
			f.mu.Lock()
			f.headers = append(f.headers, r.Header.Get("X-AF-SSH-Stream"))
			f.mu.Unlock()
			c, err := up.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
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
}

func newRelayEnv(t *testing.T) *relayEnv {
	t.Helper()
	t.Setenv(memberOriginKeyVersionEnv, "1")
	e := newSSHEnv(t, true, true)
	r := &relayEnv{sshEnv: e}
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
	_ = c.SetReadDeadline(time.Now().Add(d))
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			ne, timeout := err.(interface{ Timeout() bool })
			return !(timeout && ne.Timeout())
		}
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
			if !ends(c, 3*time.Second) {
				t.Fatal("the stream outlived the change")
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
