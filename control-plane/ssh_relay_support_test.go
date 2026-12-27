package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// fixtureMaster is the master secret of the contract fixture. It signs nothing real.
func fixtureMaster() []byte {
	sum := sha256.Sum256([]byte("agent-fleet ssh-stream contract fixture"))
	return sum[:]
}

const sshStreamFixturePath = "../scripts/fixtures/ssh-stream-header.json"

type sshStreamFixture struct {
	Comment string              `json:"comment"`
	Keys    string              `json:"keys"` // as the Agent reads AF_MEMBER_ORIGIN_KEYS
	Header  string              `json:"header"`
	Claims  sshsrv.StreamClaims `json:"claims"`
	// TTLSeconds is how long the Control Plane signs a stream request for. The Agent test checks
	// the Agent accepts at least that.
	TTLSeconds int `json:"ttlSeconds"`
	// WrongPurposeHeader is the same claims signed with the key but under the member-origin
	// prefix: the Agent must refuse it.
	WrongPurposeHeader string `json:"wrongPurposeHeader"`
}

func fixtureClaims() sshsrv.StreamClaims {
	return sshsrv.StreamClaims{Method: "GET", Path: "/ws/ssh", Key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB0000000000000000000000000000000000000000",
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
		Keys:    keys, Claims: fixtureClaims(), TTLSeconds: int(sshsrv.StreamTTL / time.Second),
		Header:             sshsrv.SignStream(memberOriginKey(master, 1), memberOriginKID(1), fixtureClaims()),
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
func signMemberOriginPayload(priv ed25519.PrivateKey, kid string, c sshsrv.StreamClaims) string {
	payload, _ := json.Marshal(c)
	sig := ed25519.Sign(priv, append([]byte("af-member-origin/v1\n"), payload...))
	return kid + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestSSHStreamSignatureIsItsOwnPurpose(t *testing.T) {
	master := fixtureMaster()
	priv := memberOriginKey(master, 1)
	pub := priv.Public().(ed25519.PublicKey)
	header := sshsrv.SignStream(priv, "v1", fixtureClaims())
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

func TestSSHIncarnationIsOpenedPerStartAndClosedOnEveryStop(t *testing.T) {
	ctx := context.Background()
	e := newSSHEnv(t, true, true)
	ws := e.workspace()

	env, issued := e.mgr.ssh().OpenIncarnation(ctx, ws)
	inc, ok := strings.CutPrefix(env, "AF_WS_INCARNATION"+"=")
	if !ok || len(inc) != 32 || inc != issued {
		t.Fatalf("env = %q, incarnation %q", env, issued)
	}
	got, found, err := e.mgr.store.GetSSHWorkspace(ctx, ws.ID)
	if err != nil || !found || got.Incarnation != inc {
		t.Fatalf("recorded %+v found=%v err=%v, want %s", got, found, err, inc)
	}
	// Another start is another incarnation.
	next, _ := e.mgr.ssh().OpenIncarnation(ctx, ws)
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
	if env, inc := e.mgr.ssh().OpenIncarnation(ctx, ws); env != "" || inc != "" {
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
		if env, _ := e.mgr.ssh().OpenIncarnation(ctx, ws); env == "" {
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
	// Three attempts inside five seconds: the bounds internal/sshsrv/admission.go sets.
	if tried := 100 - lookups.fail; tried != 3 || time.Since(start) > 5*time.Second {
		t.Errorf("a failing lookup made %d attempts in %s", tried, time.Since(start))
	}
	if !isOpen() {
		t.Error("admission was closed without knowing whose it is")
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
			serveSSH(t, mgr, true)
			ctx := context.Background()
			ws := victimWorkspace(t, st, victim, tn)
			wsID = ws.ID
			if _, inc := mgr.ssh().OpenIncarnation(ctx, ws); inc == "" {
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

func incarnationIn(envs [][]string) []string {
	var out []string
	for _, e := range envs {
		for _, kv := range e {
			if v, ok := strings.CutPrefix(kv, "AF_WS_INCARNATION"+"="); ok {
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
	serveSSH(t, mgr, true)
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
	serveSSH(t, mgr, true)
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
	if env, _ := e.mgr.ssh().OpenIncarnation(ctx, ws); env == "" {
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
	if env, _ := e.mgr.ssh().OpenIncarnation(ctx, ws); env == "" {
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
