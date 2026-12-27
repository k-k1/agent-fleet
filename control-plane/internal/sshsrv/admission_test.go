package sshsrv

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestSSHStreamHeaderFillsTheClaims(t *testing.T) {
	e := newSSHEnv(t, true, true)
	ws := store.Workspace{ID: "ws-1", MembershipID: "mb-1", TenantID: e.tenant.ID}
	now := time.Unix(1_800_000_000, 0)
	h, err := e.mgr.sshStreamHeader(ws, "dv-1", "ssh-ed25519 AAAA", "inc-1", "boot-1", "st-1", now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h, ".")
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var cl StreamClaims
	if err := json.Unmarshal(payload, &cl); err != nil {
		t.Fatal(err)
	}
	if cl.Method != "GET" || cl.Path != "/ws/ssh" || cl.Workspace != "ws-1" || cl.Membership != "mb-1" || cl.Device != "dv-1" ||
		cl.Incarnation != "inc-1" || cl.BootID != "boot-1" || cl.Stream != "st-1" || cl.Key != "ssh-ed25519 AAAA" ||
		cl.Expires != now.Add(StreamTTL).Unix() || len(cl.Nonce) < 16 {
		t.Errorf("claims = %+v", cl)
	}
	h2, _ := e.mgr.sshStreamHeader(ws, "dv-1", "ssh-ed25519 AAAA", "inc-1", "boot-1", "st-1", now)
	if h == h2 {
		t.Error("two headers share a nonce")
	}
	// The key version is the signing switch: 0 turns it off.
	e.mgr.signingOff = true
	if _, err := e.mgr.sshStreamHeader(ws, "dv-1", "k", "inc-1", "boot-1", "st-1", now); err == nil {
		t.Error("a header was signed with signing off")
	}
}

// workspace makes the Workspace row an incarnation is recorded against.
func (e *sshEnv) workspace() store.Workspace {
	e.t.Helper()
	ws := store.Workspace{ID: store.NewID(), TenantID: e.tenant.ID, MembershipID: e.mem.ID, ContainerName: "c-" + store.NewID()[:8],
		Network: "n", DataDir: "d", AgentPort: "1", AgentToken: "t", State: "running", CreatedAt: store.NowTS()}
	if err := e.mgr.store.CreateWorkspace(context.Background(), ws); err != nil {
		e.t.Fatal(err)
	}
	return ws
}

func TestFetchSSHIdentity(t *testing.T) {
	serve := func(status int, body string) (stubRuntime, func()) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/ssh/identity" || r.Header.Get("Authorization") != "Bearer tok" {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		return stubRuntime{endpoint: srv.URL, token: "tok"}, srv.Close
	}
	e := newSSHEnv(t, true, true)
	ctx := context.Background()

	hostKey := newSSHKey(t).Line
	rt, stop := serve(200, `{"bootId":"b1","hostKey":"`+hostKey+`","incarnation":"inc-9"}`)
	defer stop()
	id, err := e.mgr.fetchSSHIdentity(ctx, rt)
	if err != nil || id.BootID != "b1" || id.HostKey != hostKey || id.Incarnation != "inc-9" {
		t.Fatalf("identity = %+v, %v", id, err)
	}
	for name, c := range map[string]struct {
		status int
		body   string
	}{
		"not found":          {404, `{}`},
		"not json":           {200, `nope`},
		"no boot id":         {200, `{"hostKey":"k"}`},
		"no host key":        {200, `{"bootId":"b"}`},
		"a damaged host key": {200, `{"bootId":"b","hostKey":"ssh-ed25519 not-a-key"}`},
		"a weak host key":    {200, `{"bootId":"b","hostKey":"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`},
		"an unknown answer":  {200, bytes.NewBufferString(strings.Repeat("x", 10000)).String()},
	} {
		rt, stop := serve(c.status, c.body)
		if _, err := e.mgr.fetchSSHIdentity(ctx, rt); err == nil {
			t.Errorf("%s was accepted", name)
		}
		stop()
	}
	if _, err := e.mgr.fetchSSHIdentity(ctx, stubRuntime{}); err == nil {
		t.Error("an endpoint-less runtime was asked")
	}
}

// closing admission is retried, runs on a context of its own, does not depend on the switch, and
// never holds a stop for long.
type flakyCloseStore struct {
	store.Store
	fail  int // how many closes fail before one works; -1 = all
	calls int
}

func (f *flakyCloseStore) CloseSSHIncarnation(ctx context.Context, wsID string) error {
	f.calls++
	if f.fail != 0 {
		if f.fail > 0 {
			f.fail--
		}
		return context.DeadlineExceeded
	}
	return f.Store.CloseSSHIncarnation(ctx, wsID)
}

func TestSSHAdmissionCloseIsRetriedAndIndependent(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, true, true)
	ws := e.workspace()
	open := func() {
		if env, _ := e.mgr.OpenIncarnation(ctx, ws); env == "" {
			t.Fatal("no incarnation")
		}
	}
	isOpen := func() bool {
		got, _, err := e.mgr.store.GetSSHWorkspace(ctx, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Incarnation != ""
	}
	real := e.mgr.store

	// Two failed writes, then one that works.
	flaky := &flakyCloseStore{Store: real, fail: 2}
	e.mgr.store = flaky
	open()
	e.mgr.CloseAdmission(ctx, ws)
	if isOpen() || flaky.calls != 3 {
		t.Errorf("after two failures: open=%v calls=%d, want closed on the third", isOpen(), flaky.calls)
	}

	// A cancelled context, which is what a stop in the middle of being cancelled has.
	e.mgr.store = real
	open()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	e.mgr.CloseAdmission(cancelled, ws)
	if isOpen() {
		t.Error("a cancelled context left admission open")
	}

	// The deployment switch is not what decides whether to close what is open.
	open()
	e.mgr.sshSigninServed.Store(false)
	e.mgr.CloseAdmission(ctx, ws)
	if isOpen() {
		t.Error("a replica that serves no SSH left another one's incarnation open")
	}
	e.mgr.sshSigninServed.Store(true)

	// Always failing: it gives up after its attempts, in a bounded time, without a panic.
	always := &flakyCloseStore{Store: real, fail: -1}
	e.mgr.store = always
	open()
	start := time.Now()
	e.mgr.CloseAdmission(ctx, ws)
	// Three attempts wait 100ms and 300ms between them, and nothing after the last.
	if always.calls != sshCloseAttempts || time.Since(start) > 700*time.Millisecond {
		t.Errorf("a failing close made %d attempts in %s", always.calls, time.Since(start))
	}
}

// A failed start takes back its own incarnation, and a newer one is left alone.
func TestSSHFailedStartClosesOnlyItsOwnIncarnation(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, true, true)
	ws := e.workspace()
	_, first := e.mgr.OpenIncarnation(ctx, ws)
	_, second := e.mgr.OpenIncarnation(ctx, ws)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	e.mgr.CloseIncarnationIf(cancelled, ws, first) // a late cleanup of the earlier start
	if got, _, _ := e.mgr.store.GetSSHWorkspace(ctx, ws.ID); got.Incarnation != second {
		t.Fatalf("the earlier start's cleanup took the newer incarnation: %+v", got)
	}
	e.mgr.CloseIncarnationIf(cancelled, ws, second)
	if got, _, _ := e.mgr.store.GetSSHWorkspace(ctx, ws.ID); got.Incarnation != "" {
		t.Errorf("a start could not take back its own incarnation on a cancelled context: %+v", got)
	}
}

// The deployment switch is settled from the public URL once, before anything runs.
func TestInitSSHServed(t *testing.T) {
	t.Setenv("AF_SSH", "1")
	m := New(&fakeCP{}, &State{})
	m.InitServed("https://af.example.com")
	if !m.Served() {
		t.Error("AF_SSH=1 with an https URL is not served")
	}
	m.InitServed("http://af.example.com")
	if m.Served() {
		t.Error("served over plain http")
	}
	t.Setenv("AF_SSH", "")
	m.InitServed("https://af.example.com")
	if m.Served() {
		t.Error("served with AF_SSH unset")
	}
}
