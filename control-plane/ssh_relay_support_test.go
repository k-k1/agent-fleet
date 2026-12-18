package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// fixtureMaster is the master secret of the contract fixture. It signs nothing real.
func fixtureMaster() []byte {
	sum := sha256.Sum256([]byte("agent-fleet ssh-stream contract fixture"))
	return sum[:]
}

const sshStreamFixturePath = "../scripts/fixtures/ssh-stream-header.json"

type sshStreamFixture struct {
	Comment string          `json:"comment"`
	Keys    string          `json:"keys"` // as the Agent reads AF_MEMBER_ORIGIN_KEYS
	Header  string          `json:"header"`
	Claims  sshStreamClaims `json:"claims"`
}

func fixtureClaims() sshStreamClaims {
	return sshStreamClaims{Method: "GET", Path: "/ws/ssh", Key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB0000000000000000000000000000000000000000",
		Workspace: "ws-fixture", Membership: "mb-fixture", Device: "dv-fixture", Incarnation: "inc-fixture",
		BootID: "boot-fixture", Stream: "st-fixture", Expires: 4102444800, Nonce: "AAAAAAAAAAAAAAAAAAAAAA"}
}

// The Agent verifies the header this side signs (workspace/agent/internal/sshx admission_test.go
// reads the same file). Run with UPDATE_SSH_STREAM_FIXTURE=1 to rewrite it after a deliberate change.
func TestSSHStreamHeaderMatchesTheContractFixture(t *testing.T) {
	master := fixtureMaster()
	keys := strings.TrimPrefix(memberOriginEnv(master, 1, "ws-fixture", "mb-fixture")[0], "AF_MEMBER_ORIGIN_KEYS=")
	want := sshStreamFixture{
		Comment: "Signed by control-plane/ssh_relay_support_test.go and verified by workspace/agent/internal/sshx. Test keys only.",
		Keys:    keys, Claims: fixtureClaims(),
		Header: signSSHStream(memberOriginKey(master, 1), memberOriginKID(1), fixtureClaims()),
	}
	if os.Getenv("UPDATE_SSH_STREAM_FIXTURE") == "1" {
		b, _ := json.MarshalIndent(want, "", "  ")
		if err := os.WriteFile(sshStreamFixturePath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(sshStreamFixturePath)
	if err != nil {
		t.Fatalf("%v (UPDATE_SSH_STREAM_FIXTURE=1 writes it)", err)
	}
	var got sshStreamFixture
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Header != want.Header || got.Keys != want.Keys || got.Claims != want.Claims {
		t.Fatalf("the contract fixture is out of date with what this side signs; if that is intended, run UPDATE_SSH_STREAM_FIXTURE=1 and check the Agent test still passes")
	}
}

// What the CP signs is checked here the way the Agent checks it: the key, the prefix and the
// claims, and neither side's mark can be presented as the other.
func TestSSHStreamSignatureIsItsOwnPurpose(t *testing.T) {
	master := fixtureMaster()
	priv := memberOriginKey(master, 1)
	pub := priv.Public().(ed25519.PublicKey)
	header := signSSHStream(priv, "v1", fixtureClaims())
	parts := strings.Split(header, ".")
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if !ed25519.Verify(pub, append([]byte("af-ssh-stream/v1\n"), payload...), sig) {
		t.Fatal("the stream signature does not verify under its own prefix")
	}
	if ed25519.Verify(pub, append([]byte("af-member-origin/v1\n"), payload...), sig) {
		t.Error("the stream signature verifies as a member-origin mark")
	}
	// And a member-origin mark is no stream signature.
	mark := signMemberOrigin(priv, "v1", memberOriginClaims{Method: "GET", Path: "/ws/ssh", Workspace: "ws-fixture", Membership: "mb-fixture", Subject: "x", Nonce: "AAAAAAAAAAAAAAAAAAAAAA", Expires: 1})
	mp := strings.Split(mark, ".")
	msig, _ := base64.RawURLEncoding.DecodeString(mp[2])
	mpay, _ := base64.RawURLEncoding.DecodeString(mp[1])
	if ed25519.Verify(pub, append([]byte("af-ssh-stream/v1\n"), mpay...), msig) {
		t.Error("a member-origin mark verifies as a stream signature")
	}
}

func TestSSHStreamHeaderFillsTheClaims(t *testing.T) {
	e := newSSHEnv(t, true, true)
	t.Setenv(memberOriginKeyVersionEnv, "1")
	ws := store.Workspace{ID: "ws-1", MembershipID: "mb-1", TenantID: e.tenant.ID}
	now := time.Unix(1_800_000_000, 0)
	h, err := e.mgr.sshStreamHeader(ws, "dv-1", "ssh-ed25519 AAAA", "inc-1", "boot-1", "st-1", now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(h, ".")
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var cl sshStreamClaims
	if err := json.Unmarshal(payload, &cl); err != nil {
		t.Fatal(err)
	}
	if cl.Method != "GET" || cl.Path != "/ws/ssh" || cl.Workspace != "ws-1" || cl.Membership != "mb-1" || cl.Device != "dv-1" ||
		cl.Incarnation != "inc-1" || cl.BootID != "boot-1" || cl.Stream != "st-1" || cl.Key != "ssh-ed25519 AAAA" ||
		cl.Expires != now.Add(sshStreamTTL).Unix() || len(cl.Nonce) < 16 {
		t.Errorf("claims = %+v", cl)
	}
	h2, _ := e.mgr.sshStreamHeader(ws, "dv-1", "ssh-ed25519 AAAA", "inc-1", "boot-1", "st-1", now)
	if h == h2 {
		t.Error("two headers share a nonce")
	}
	// The key version is the signing switch: 0 turns it off.
	t.Setenv(memberOriginKeyVersionEnv, "0")
	if _, err := e.mgr.sshStreamHeader(ws, "dv-1", "k", "inc-1", "boot-1", "st-1", now); err == nil {
		t.Error("a header was signed with signing off")
	}
}

func TestSSHIncarnationIsOpenedPerStartAndClosedOnEveryStop(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, true, true)
	ws := store.Workspace{ID: "ws-1", MembershipID: e.mem.ID, TenantID: e.tenant.ID}

	env := e.mgr.openSSHIncarnation(ctx, ws)
	inc, ok := strings.CutPrefix(env, sshIncarnationEnv+"=")
	if !ok || len(inc) != 32 {
		t.Fatalf("env = %q", env)
	}
	if got, _, _ := e.mgr.store.GetSSHWorkspace(ctx, ws.ID); got.Incarnation != inc {
		t.Fatalf("recorded %+v, want %s", got, inc)
	}
	// Another start is another incarnation.
	next := e.mgr.openSSHIncarnation(ctx, ws)
	if next == env {
		t.Error("two starts share an incarnation")
	}

	// A stop closes it, before the runtime is stopped.
	var sawOpen bool
	rt := stopProbe{stubRuntime: stubRuntime{}, onStop: func() {
		got, _, _ := e.mgr.store.GetSSHWorkspace(ctx, ws.ID)
		sawOpen = got.Incarnation != ""
	}}
	if err := e.mgr.stopRecordedAt(ctx, ws, rt, false, false); err != nil {
		t.Fatal(err)
	}
	if sawOpen {
		t.Error("the runtime was stopped while admission was still open")
	}
	if got, _, _ := e.mgr.store.GetSSHWorkspace(ctx, ws.ID); got.Incarnation != "" {
		t.Errorf("admission is still open after a stop: %+v", got)
	}
}

// stopProbe is a runtime that calls onStop when it is stopped.
type stopProbe struct {
	stubRuntime
	onStop func()
}

func (p stopProbe) Stop(ctx context.Context) error { p.onStop(); return nil }

func TestSSHIncarnationIsNotKeptWhereSSHIsNotServed(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, false, true)
	ws := store.Workspace{ID: "ws-1", MembershipID: e.mem.ID, TenantID: e.tenant.ID}
	if env := e.mgr.openSSHIncarnation(ctx, ws); env != "" {
		t.Errorf("an incarnation was issued with SSH off: %q", env)
	}
	if _, ok, _ := e.mgr.store.GetSSHWorkspace(ctx, ws.ID); ok {
		t.Error("a row was written with SSH off")
	}
	for _, kv := range e.mgr.workspaceExtraEnv(ctx, ws) {
		if strings.HasPrefix(kv, "AF_WS_SSH=") {
			t.Errorf("the Workspace was told to serve SSH: %q", kv)
		}
	}
}

func TestWorkspaceEnvTellsTheAgentToServeSSH(t *testing.T) {
	e := newSSHEnv(t, true, true)
	ws := store.Workspace{ID: "ws-1", MembershipID: e.mem.ID, TenantID: e.tenant.ID}
	var found bool
	for _, kv := range e.mgr.workspaceExtraEnv(context.Background(), ws) {
		if kv == "AF_WS_SSH=1" {
			found = true
		}
	}
	if !found {
		t.Error("AF_WS_SSH=1 is not in the Workspace env")
	}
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

	rt, stop := serve(200, `{"bootId":"b1","hostKey":"ssh-ed25519 AAAA"}`)
	defer stop()
	id, err := e.mgr.fetchSSHIdentity(ctx, rt)
	if err != nil || id.BootID != "b1" || id.HostKey != "ssh-ed25519 AAAA" {
		t.Fatalf("identity = %+v, %v", id, err)
	}
	for name, c := range map[string]struct {
		status int
		body   string
	}{
		"not found":         {404, `{}`},
		"not json":          {200, `nope`},
		"no boot id":        {200, `{"hostKey":"k"}`},
		"no host key":       {200, `{"bootId":"b"}`},
		"an unknown answer": {200, bytes.NewBufferString(strings.Repeat("x", 10000)).String()},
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
