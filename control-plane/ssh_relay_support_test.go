package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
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
	// TTLSeconds is how long the Control Plane signs a stream request for. The Agent test checks
	// the Agent accepts at least that.
	TTLSeconds int `json:"ttlSeconds"`
	// WrongPurposeHeader is the same claims signed with the key but under the member-origin
	// prefix: the Agent must refuse it.
	WrongPurposeHeader string `json:"wrongPurposeHeader"`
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
		Keys:    keys, Claims: fixtureClaims(), TTLSeconds: int(sshStreamTTL / time.Second),
		Header:             signSSHStream(memberOriginKey(master, 1), memberOriginKID(1), fixtureClaims()),
		WrongPurposeHeader: signMemberOriginPayload(memberOriginKey(master, 1), memberOriginKID(1), fixtureClaims()),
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
	if got != want {
		t.Fatalf("the contract fixture is out of date with what this side signs; if that is intended, run UPDATE_SSH_STREAM_FIXTURE=1 and check the Agent test still passes")
	}
}

// What the CP signs is checked here the way the Agent checks it: the key, the prefix and the
// claims, and neither side's mark can be presented as the other.
// signMemberOriginPayload signs a stream's claims under the member-origin prefix, as a stand-in for
// "the same payload, another purpose".
func signMemberOriginPayload(priv ed25519.PrivateKey, kid string, c sshStreamClaims) string {
	payload, _ := json.Marshal(c)
	sig := ed25519.Sign(priv, append([]byte("af-member-origin/v1\n"), payload...))
	return kid + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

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

func TestSSHIncarnationIsOpenedPerStartAndClosedOnEveryStop(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, true, true)
	ws := e.workspace()

	env, issued := e.mgr.openSSHIncarnation(ctx, ws)
	inc, ok := strings.CutPrefix(env, sshIncarnationEnv+"=")
	if !ok || len(inc) != 32 || inc != issued {
		t.Fatalf("env = %q, incarnation %q", env, issued)
	}
	got, found, err := e.mgr.store.GetSSHWorkspace(ctx, ws.ID)
	if err != nil || !found || got.Incarnation != inc {
		t.Fatalf("recorded %+v found=%v err=%v, want %s", got, found, err, inc)
	}
	// Another start is another incarnation.
	next, _ := e.mgr.openSSHIncarnation(ctx, ws)
	if next == env {
		t.Error("two starts share an incarnation")
	}

	// A stop closes it, before the runtime is stopped.
	var sawOpen bool
	rt := stopProbe{stubRuntime: stubRuntime{}, onStop: func() {
		got, found, err := e.mgr.store.GetSSHWorkspace(ctx, ws.ID)
		if err != nil || !found {
			t.Errorf("reading the row while stopping: %v found=%v", err, found)
		}
		sawOpen = got.Incarnation != ""
	}}
	if err := e.mgr.stopRecordedAt(ctx, ws, rt, false, false); err != nil {
		t.Fatal(err)
	}
	if sawOpen {
		t.Error("the runtime was stopped while admission was still open")
	}
	got, found, err = e.mgr.store.GetSSHWorkspace(ctx, ws.ID)
	if err != nil || !found || got.Incarnation != "" {
		t.Errorf("admission is still open after a stop: %+v found=%v err=%v", got, found, err)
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
	ws := e.workspace()
	if env, inc := e.mgr.openSSHIncarnation(ctx, ws); env != "" || inc != "" {
		t.Errorf("an incarnation was issued with SSH off: %q", env)
	}
	if _, ok, err := e.mgr.store.GetSSHWorkspace(ctx, ws.ID); ok || err != nil {
		t.Errorf("a row was written with SSH off (%v)", err)
	}
	for _, kv := range e.mgr.workspaceExtraEnv(ctx, ws) {
		if strings.HasPrefix(kv, "AF_WS_SSH=") {
			t.Errorf("the Workspace was told to serve SSH: %q", kv)
		}
	}
}

func TestWorkspaceEnvTellsTheAgentToServeSSH(t *testing.T) {
	e := newSSHEnv(t, true, true)
	ws := e.workspace()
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

	hostKey := newSSHKey(t).line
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
		if env, _ := e.mgr.openSSHIncarnation(ctx, ws); env == "" {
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
	e.mgr.closeSSHAdmission(ctx, ws)
	if isOpen() || flaky.calls != 3 {
		t.Errorf("after two failures: open=%v calls=%d, want closed on the third", isOpen(), flaky.calls)
	}

	// A cancelled context, which is what a stop in the middle of being cancelled has.
	e.mgr.store = real
	open()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	e.mgr.closeSSHAdmission(cancelled, ws)
	if isOpen() {
		t.Error("a cancelled context left admission open")
	}

	// The deployment switch is not what decides whether to close what is open.
	open()
	e.mgr.sshSigninServed.Store(false)
	e.mgr.closeSSHAdmission(ctx, ws)
	if isOpen() {
		t.Error("a replica that serves no SSH left another one's incarnation open")
	}
	e.mgr.sshSigninServed.Store(true)

	// Always failing: it gives up after its attempts, in a bounded time, without a panic.
	always := &flakyCloseStore{Store: real, fail: -1}
	e.mgr.store = always
	open()
	start := time.Now()
	e.mgr.closeSSHAdmission(ctx, ws)
	// Three attempts wait 100ms and 300ms between them, and nothing after the last.
	if always.calls != sshCloseAttempts || time.Since(start) > 700*time.Millisecond {
		t.Errorf("a failing close made %d attempts in %s", always.calls, time.Since(start))
	}
}

// flakyLookupStore fails the first lookups of a Workspace by membership.
type flakyLookupStore struct {
	store.Store
	fail int
}

func (f *flakyLookupStore) GetWorkspaceByMembership(ctx context.Context, id string) (store.Workspace, bool, error) {
	if f.fail > 0 {
		f.fail--
		return store.Workspace{}, false, context.DeadlineExceeded
	}
	return f.Store.GetWorkspaceByMembership(ctx, id)
}

// The hook the runtime is given closes admission by what the pool knows of a Workspace: the
// membership and the name on its home volume.
func TestSSHPoolStopClosesAdmission(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, true, true)
	ws := e.workspace()
	stopping := runtimeConfig("ecs-ec2", e.mgr).OnWorkspaceStopping
	open := func() {
		if env, _ := e.mgr.openSSHIncarnation(ctx, ws); env == "" {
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

	open()
	stopping(ctx, ws.MembershipID, "another-name")
	stopping(ctx, "no-such-membership", ws.ContainerName)
	if !isOpen() {
		t.Fatal("a stop of another Workspace closed this one's admission")
	}
	stopping(ctx, ws.MembershipID, ws.ContainerName)
	if isOpen() {
		t.Fatal("admission is open after the pool said it is stopping the Workspace")
	}

	// The request that asked for the stop has ended, and the first lookup fails.
	open()
	e.mgr.store = &flakyLookupStore{Store: e.mgr.store, fail: 1}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	stopping(cancelled, ws.MembershipID, ws.ContainerName)
	if isOpen() {
		t.Fatal("a failed lookup or a cancelled context left admission open")
	}

	// Every lookup fails: it gives up in a bounded time, and the stop that waits for it goes on.
	open()
	lookups := &flakyLookupStore{Store: e.mgr.store, fail: 100}
	e.mgr.store = lookups
	start := time.Now()
	stopping(ctx, ws.MembershipID, ws.ContainerName)
	if tried := 100 - lookups.fail; tried != sshCloseAttempts || time.Since(start) > sshCloseTimeout {
		t.Errorf("a failing lookup made %d attempts in %s", tried, time.Since(start))
	}
	if !isOpen() {
		t.Error("admission was closed without knowing whose it is")
	}
}

// A failed start takes back its own incarnation, and a newer one is left alone.
func TestSSHFailedStartClosesOnlyItsOwnIncarnation(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, true, true)
	ws := e.workspace()
	_, first := e.mgr.openSSHIncarnation(ctx, ws)
	_, second := e.mgr.openSSHIncarnation(ctx, ws)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	e.mgr.closeSSHIncarnationIf(cancelled, ws, first) // a late cleanup of the earlier start
	if got, _, _ := e.mgr.store.GetSSHWorkspace(ctx, ws.ID); got.Incarnation != second {
		t.Fatalf("the earlier start's cleanup took the newer incarnation: %+v", got)
	}
	e.mgr.closeSSHIncarnationIf(cancelled, ws, second)
	if got, _, _ := e.mgr.store.GetSSHWorkspace(ctx, ws.ID); got.Incarnation != "" {
		t.Errorf("a start could not take back its own incarnation on a cancelled context: %+v", got)
	}
}

// The deployment switch is settled from the public URL once, before anything runs.
func TestInitSSHServed(t *testing.T) {
	t.Setenv("AF_SSH", "1")
	m := &manager{}
	m.initSSHServed("https://af.example.com")
	if !m.sshRelayServed() {
		t.Error("AF_SSH=1 with an https URL is not served")
	}
	m.initSSHServed("http://af.example.com")
	if m.sshRelayServed() {
		t.Error("served over plain http")
	}
	t.Setenv("AF_SSH", "")
	m.initSSHServed("https://af.example.com")
	if m.sshRelayServed() {
		t.Error("served with AF_SSH unset")
	}
}

// probeHomeRT reads the admission state at the moment the resumed operation stops or destroys the
// runtime.
type probeHomeRT struct {
	*recordedHomeRuntime
	look func() bool // whether admission is open right now
	open *[]bool
}

func (p probeHomeRT) note() { *p.open = append(*p.open, p.look()) }
func (p probeHomeRT) WipeHome(ctx context.Context, what runtime.HomeWipe) error {
	p.note()
	return p.recordedHomeRuntime.WipeHome(ctx, what)
}
func (p probeHomeRT) EraseHome(ctx context.Context) error {
	p.note()
	return p.recordedHomeRuntime.EraseHome(ctx)
}
func (p probeHomeRT) Destroy(ctx context.Context) ([]string, error) {
	p.note()
	return p.recordedHomeRuntime.Destroy(ctx)
}

// A CP lost before it closed admission leaves a home operation behind. The reconciler that
// resumes it stops or destroys the runtime, and closes admission first, whatever the kind.
func TestResumedHomeOperationsCloseSSHAdmissionBeforeTheyStopTheRuntime(t *testing.T) {
	t.Setenv("AF_SSH", "1")
	for _, kind := range []struct{ kind, op string }{
		{store.HomeOpDestroy, "destroy"},
		{store.HomeOpAdminErase, "erase"},
		{store.HomeOpMemberWipe, "repos"},
	} {
		t.Run(kind.kind, func(t *testing.T) {
			base := newRecordedHomeRuntime("stopped")
			close(base.gate)
			var wsID string
			var st *store.SQL
			var seen []bool
			rt := probeHomeRT{recordedHomeRuntime: base, open: &seen, look: func() bool {
				got, _, err := st.GetSSHWorkspace(context.Background(), wsID)
				if err != nil {
					t.Errorf("reading admission: %v", err)
				}
				return got.Incarnation != ""
			}}
			var mgr *manager
			var victim store.Identity
			var tn store.Tenant
			st, mgr, victim, tn = destroyFixture(t, fixedRuntimeFactory{rt})
			mgr.sshSigninServed.Store(true)
			ctx := context.Background()
			ws := victimWorkspace(t, st, victim, tn)
			wsID = ws.ID
			if _, inc := mgr.openSSHIncarnation(ctx, ws); inc == "" {
				t.Fatal("no incarnation was opened")
			}
			openRecord(t, st, ws, kind.kind, kind.op, nil, "arn:task/lost")
			reconcileNow(mgr)
			if len(seen) == 0 {
				t.Fatal("the resumed operation never reached the runtime")
			}
			if seen[0] {
				t.Errorf("the resumed %s reached the runtime with admission still open", kind.kind)
			}
		})
	}
}

// captureFactory hands out one runtime and keeps the env each build was given.
type captureFactory struct {
	rt   runtime.Runtime
	envs *[][]string
}

func (f captureFactory) New(_ runtime.Workspace, _ runtime.SecretKeys, env []string) runtime.Runtime {
	*f.envs = append(*f.envs, append([]string(nil), env...))
	return f.rt
}

func incarnationIn(envs [][]string) []string {
	var out []string
	for _, e := range envs {
		for _, kv := range e {
			if v, ok := strings.CutPrefix(kv, sshIncarnationEnv+"="); ok {
				out = append(out, v)
			}
		}
	}
	return out
}

// A start gives the container the incarnation it records, and a start that is a no-op (the
// runtime is up already) does not record one the container will never have.
func TestStartGivesTheContainerTheIncarnationItRecords(t *testing.T) {
	ctx := context.Background()
	st, ws, mgr := reaperLifecycleFixture(t)
	mgr.sshSigninServed.Store(true)
	mv := store.MembershipView{MembershipID: ws.MembershipID, TenantID: ws.TenantID}

	var envs [][]string
	rt := newRecordedHomeRuntime("stopped")
	close(rt.gate)
	mgr.rtFactory = captureFactory{rt: rt, envs: &envs}
	res := &resolved{rt: rt, ws: ws, mv: mv}
	if aerr := newWorkspaceAPI(mgr, false).ensureWorkspaceStarted(ctx, res); aerr != nil {
		t.Fatalf("start: %+v", aerr)
	}
	got, found, err := st.GetSSHWorkspace(ctx, ws.ID)
	if err != nil || !found || got.Incarnation == "" {
		t.Fatalf("nothing recorded: %+v found=%v err=%v", got, found, err)
	}
	if in := incarnationIn(envs); len(in) == 0 || in[len(in)-1] != got.Incarnation {
		t.Errorf("the container was built with %v, the record says %q", in, got.Incarnation)
	}

	// The runtime comes up between the check that lets a start through and the one that decides
	// on an incarnation: Start would then do nothing, so the record is left as it is.
	up := &comesUpRT{recordedHomeRuntime: newRecordedHomeRuntime("stopped")}
	close(up.gate)
	envs = nil
	mgr.rtFactory = captureFactory{rt: up, envs: &envs}
	if aerr := newWorkspaceAPI(mgr, false).ensureWorkspaceStarted(ctx, &resolved{rt: up, ws: ws, mv: mv}); aerr != nil {
		t.Fatalf("start of a runtime that came up: %+v", aerr)
	}
	if up.calls < 2 {
		t.Fatalf("the runtime was asked its state %d times: the guard was never reached", up.calls)
	}
	if after, _, _ := st.GetSSHWorkspace(ctx, ws.ID); after.Incarnation != got.Incarnation {
		t.Errorf("a no-op start replaced the incarnation: %q -> %q", got.Incarnation, after.Incarnation)
	}
	if in := incarnationIn(envs); len(in) != 0 {
		t.Errorf("a no-op start built a runtime with a new incarnation: %v", in)
	}
}

// comesUpRT reports "stopped" the first time it is asked and "running" after.
type comesUpRT struct {
	*recordedHomeRuntime
	calls int
}

func (r *comesUpRT) State(ctx context.Context) string {
	r.calls++
	if r.calls == 1 {
		return "stopped"
	}
	return "running"
}

// A start that fails takes its incarnation back, whichever ctx it holds.
func TestAFailedStartTakesBackItsIncarnation(t *testing.T) {
	ctx := context.Background()
	st, ws, mgr := reaperLifecycleFixture(t)
	mgr.sshSigninServed.Store(true)
	rt := newRecordedHomeRuntime("stopped")
	close(rt.gate)
	rt.startErr = errors.New("no capacity")
	var envs [][]string
	mgr.rtFactory = captureFactory{rt: rt, envs: &envs}
	res := &resolved{rt: rt, ws: ws, mv: store.MembershipView{MembershipID: ws.MembershipID, TenantID: ws.TenantID}}
	if aerr := newWorkspaceAPI(mgr, false).ensureWorkspaceStarted(ctx, res); aerr == nil {
		t.Fatal("the start did not fail")
	}
	got, found, err := st.GetSSHWorkspace(ctx, ws.ID)
	if err != nil || !found || got.Incarnation != "" {
		t.Errorf("a failed start left admission open: %+v found=%v err=%v", got, found, err)
	}
	if len(incarnationIn(envs)) == 0 {
		t.Error("the failed start never built the runtime with an incarnation, so the check proves nothing")
	}
}

// A stop that fails leaves admission closed. The error does not say the stop did not begin, and
// opening admission again while the old Agent may be on its way down is the unsafe failure.
func TestAFailedStopLeavesAdmissionClosed(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, true, true)
	ws := e.workspace()
	if env, _ := e.mgr.openSSHIncarnation(ctx, ws); env == "" {
		t.Fatal("no incarnation")
	}
	if err := e.mgr.stopRecordedAt(ctx, ws, stopFails{stubRuntime: stubRuntime{}}, false, false); err == nil {
		t.Fatal("the stop did not fail")
	}
	got, found, err := e.mgr.store.GetSSHWorkspace(ctx, ws.ID)
	if err != nil || !found || got.Incarnation != "" {
		t.Errorf("a failed stop opened admission again: %+v found=%v err=%v", got, found, err)
	}
	// The next start is a new incarnation, which opens it.
	if env, _ := e.mgr.openSSHIncarnation(ctx, ws); env == "" {
		t.Fatal("no incarnation for the next start")
	}
	if got, _, _ := e.mgr.store.GetSSHWorkspace(ctx, ws.ID); got.Incarnation == "" {
		t.Error("the next start did not open admission")
	}
}

type stopFails struct{ stubRuntime }

func (stopFails) Stop(context.Context) error { return errors.New("the runtime would not stop") }

// Nothing is asked of the runtime for SSH where SSH is not served.
func TestStartDoesNotAskTheRuntimeForSSHWhereItIsNotServed(t *testing.T) {
	ctx := context.Background()
	_, ws, mgr := reaperLifecycleFixture(t)
	rt := &comesUpRT{recordedHomeRuntime: newRecordedHomeRuntime("stopped")}
	close(rt.gate)
	var envs [][]string
	mgr.rtFactory = captureFactory{rt: rt, envs: &envs}
	res := &resolved{rt: rt, ws: ws, mv: store.MembershipView{MembershipID: ws.MembershipID, TenantID: ws.TenantID}}
	if aerr := newWorkspaceAPI(mgr, false).ensureWorkspaceStarted(ctx, res); aerr != nil {
		t.Fatalf("start: %+v", aerr)
	}
	if rt.calls != 1 {
		t.Errorf("the runtime was asked its state %d times, want the one that lets the start through", rt.calls)
	}
}
