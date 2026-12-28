package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/memosrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslease"
)

// The memo family's tests run on a fake Control Plane (internal/memosrv/env_test.go). These run it, or its
// adapter, on the real manager: they hold what the fake leaves out.

// The token face (AF_MEMO_TOKEN) is in the environment of every session of a workspace. Under
// /internal/memo-queues it carries exactly two reads; a write, a release, a return, a fire, a
// resume or an end there would let a run that read an injected memo do what only the person's
// Console login may do (ADR 0137, addendum 2026-11-21). Exact allowlist, so a new route fails
// here until someone argues for it.
func TestMemoQueueTokenFaceIsTheReadOnlyAllowlist(t *testing.T) {
	_, mux := smokeEnvWith(t, allRouteSwitches(t)...)
	var got []string
	for _, r := range muxRoutes(t, mux) {
		if strings.Contains(r, " /internal/memo-queues") {
			got = append(got, r)
		}
	}
	want := []string{
		"GET /internal/memo-queues",
		"GET /internal/memo-queues/{categoryId}/deliveries",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("routes under /internal/memo-queues:\n got %v\nwant %v", got, want)
	}
	for _, r := range muxRoutes(t, mux) {
		if strings.Contains(r, " /internal/") && (strings.Contains(r, "release") || strings.Contains(r, "/return")) {
			t.Errorf("release or return on the token face: %s", r)
		}
	}
}

// Confirming a prerequisite is a write that a page of a same-site preview must not be able to
// forge. The unknown message is the control: the same request from the Console gets that far.
func TestMemoConfirmPrerequisiteTakesTheConsolesOwnRequestsOnly(t *testing.T) {
	t.Parallel()
	e := newInboxEnv(t)
	for _, c := range []struct {
		site, contentType string
		want              int
	}{
		{"same-origin", "application/json", http.StatusNotFound},
		{"same-site", "application/json", http.StatusForbidden},
		{"cross-site", "application/json", http.StatusForbidden},
		{"same-origin", "text/plain", http.StatusUnsupportedMediaType},
	} {
		req := httptest.NewRequest("POST", "/api/memos/none/confirm-prerequisite", strings.NewReader(`{"prerequisiteId":"p","deliveryId":"d"}`))
		req.Header.Set(inboxTestEmailHeader, "a@example.com")
		req.Header.Set("Content-Type", c.contentType)
		req.Header.Set("Sec-Fetch-Site", c.site)
		rec := httptest.NewRecorder()
		e.mux.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s %s: %d %s, want %d", c.site, c.contentType, rec.Code, rec.Body.String(), c.want)
		}
	}
}

// The /mcp tools reach the memo core with their own face: the row keeps the connection as its
// producer, and a message for an enabled queue waits for the member's release.
func TestMemoMCPToolsKeepTheirFace(t *testing.T) {
	t.Parallel()
	e := newInboxEnv(t)
	ctx := context.Background()
	mv, ok, err := e.st.GetMembershipByID(ctx, e.members["a"])
	if err != nil || !ok {
		t.Fatalf("membership: %v %v", ok, err)
	}
	d := cpDeps{e.mgr}
	if _, err := d.MemoCreate(ctx, mv, "conn-1", "", "", "text", "from a tool", "", nil, nil, "", mcpsrv.MemoRecipe{}, false); err != nil {
		t.Fatal(err)
	}
	ms, err := e.st.ListMemos(ctx, e.members["a"], "")
	if err != nil || len(ms) != 1 || ms[0].Body != "from a tool" || ms[0].Producer != "conn-1" || ms[0].Provenance != store.MemoProvenanceMCP {
		t.Fatalf("rows %+v, err %v", ms, err)
	}
	for _, c := range []struct {
		member string
		kept   bool
	}{{"b", true}, {"a", false}} {
		if err := d.MemoDelete(ctx, e.members[c.member], ms[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := e.st.GetMemo(ctx, ms[0].ID); err != nil || ok != c.kept {
			t.Fatalf("after %s's delete: kept %v, want %v, err %v", c.member, ok, c.kept, err)
		}
	}
}

// A queue run's failed turn and the Agent's own event of it are one notification, whichever is
// stored first: the row AgentNotice builds is the row the outbox drain builds.
func TestMemoAgentNoticeIsTheOutboxRow(t *testing.T) {
	t.Parallel()
	e := newInboxEnv(t)
	at := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	notice := newMemoCP(e.mgr).AgentNotice("m1", memosrv.AgentNotice{ID: "turn-failed:s1:x", Kind: "turn-failed", SessionName: "s1",
		SessionKind: "codex", DisplayName: "run", At: at})
	outbox := agentNotificationRow(agentNotification{ID: "turn-failed:s1:x", Kind: "turn-failed", SessionName: "s1", SessionKind: "codex",
		DisplayName: "run", CreatedAt: "2026-12-26T09:00:00Z", OriginRoot: json.RawMessage(`"autorun"`)}, "m1")
	if !reflect.DeepEqual(notice, outbox) {
		t.Errorf("notice %+v\noutbox %+v", notice, outbox)
	}

}

// The git token and the memo token do not cross-verify (separate credentials).
func TestMemoTokenIsNotAGitToken(t *testing.T) {
	master := []byte("master-key-under-test")
	key := memosrv.SignKey(master)
	if _, ok := memosrv.VerifyToken(key, memosrv.MintToken(key, "mem-123")); !ok {
		t.Fatal("verify refused its own token")
	}
	if _, ok := memosrv.VerifyToken(key, mintGitToken(gitSignKey(master), "mem-123", 0)); ok {
		t.Fatal("verify accepted a git token as a memo token")
	}
}

// An enabled queue blocks deleting its repository, a disabled one does not.
func TestMemoQueueGuardsItsRepository(t *testing.T) {
	eachDialect(t, func(t *testing.T, e *inboxEnv) {
		ctx, member := context.Background(), e.members["a"]
		rec := e.do("a", "POST", "/api/memo-categories", map[string]any{"repo": "app", "name": "impl"})
		id := decode[struct {
			ID string `json:"id"`
		}](t, rec).ID
		enable := func(on bool, revision string) string {
			t.Helper()
			rec := e.do("a", "PUT", "/api/memo-queues/"+id, map[string]any{"instruction": "implement it", "enabled": on, "revision": revision})
			if rec.Code != http.StatusOK {
				t.Fatalf("put queue: %d %s", rec.Code, rec.Body.String())
			}
			return decode[struct {
				Revision string `json:"revision"`
			}](t, rec).Revision
		}
		revision := enable(true, "")
		err := schedsrv.GuardErr(ctx, e.st, member, "app", "")
		if err == nil || !strings.Contains(err.Error(), "auto-run") {
			t.Fatalf("an enabled queue did not block: %v", err)
		}
		if err := schedsrv.GuardErr(ctx, e.st, member, "other", ""); err != nil {
			t.Fatalf("another repo blocked: %v", err)
		}
		enable(false, revision)
		if err := schedsrv.GuardErr(ctx, e.st, member, "app", ""); err != nil {
			t.Fatalf("a disabled queue blocked: %v", err)
		}
	})
}

// wakeableRuntime is stopped until Start.
type wakeableRuntime struct {
	stubRuntime
	starts *int
}

func (r wakeableRuntime) Start(context.Context) error { *r.starts++; return nil }
func (r wakeableRuntime) State(context.Context) string {
	if *r.starts > 0 {
		return "running"
	}
	return "stopped"
}

type fixedFactory struct{ rt runtime.Runtime }

func (f fixedFactory) New(runtime.Workspace, runtime.SecretKeys, []string) runtime.Runtime {
	return f.rt
}

// The adapter over the real manager: what a queue run asks of it, from the member to a woken
// workspace whose Agent answers.
func TestMemoCPAdapterOnTheManager(t *testing.T) {
	t.Parallel()
	e := newInboxEnv(t)
	ctx := context.Background()
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"queueReport":1,"sessions":[{"name":"s1","kind":"claude","alive":true},{"name":"s2","kind":"shell","alive":true},{"name":"s3","kind":"claude"}]}`)
	}))
	t.Cleanup(agent.Close)
	starts := 0
	rt := wakeableRuntime{stubRuntime{endpoint: agent.URL, token: "tok"}, &starts}
	e.mgr.rtFactory = fixedFactory{rt}
	cp, member := newMemoCP(e.mgr), e.members["a"]
	identity, ok, err := e.st.IdentityIDForMembership(ctx, member)
	if err != nil || !ok {
		t.Fatalf("identity: %v %v", ok, err)
	}

	if _, aerr := cp.Resolve(ctx, identity, e.members["b"]); aerr == nil {
		t.Fatal("a's identity resolved b's membership")
	}
	bl := e.mgr.buildLockFor(member)
	bl.Lock()
	_, aerr := cp.ResolveNoWait(ctx, identity, member)
	bl.Unlock()
	if aerr == nil || aerr.Status != http.StatusServiceUnavailable {
		t.Fatalf("ResolveNoWait during a build: %+v", aerr)
	}
	ws := store.Workspace{ID: "ws-a", TenantID: e.t1.ID, MembershipID: member, ContainerName: "a", Network: "n", DataDir: "/d",
		AgentPort: "1", AgentToken: "tok", State: "stopped", CreatedAt: store.NowTS()}
	if err := e.st.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if cp.ReadRuntime(member, ws) == nil {
		t.Fatal("no runtime to read with")
	}
	if _, cached := e.mgr.cachedRTFor(member); cached {
		t.Fatal("ReadRuntime published a runtime in the cache")
	}
	res, aerr := cp.Resolve(ctx, identity, member)
	if aerr != nil {
		t.Fatalf("resolve: %+v", aerr)
	}
	if res.WS.ID != "ws-a" || res.MV.MembershipID != member || res.Ident.ID != identity || res.MV.TenantID != e.t1.ID {
		t.Fatalf("resolved %+v", res)
	}
	if back := resolvedOf(res); back.ws != res.WS || back.ident != res.Ident || back.mv != res.MV || back.rt != res.RT {
		t.Fatalf("the workspace changed on its way back: %+v", back)
	}
	if got := memoWorkspaceOf(&resolved{gitEpoch: 7}).GitEpoch; got != 7 || resolvedOf(&memosrv.Workspace{GitEpoch: 7}).gitEpoch != 7 {
		t.Fatal("the git epoch is lost between the two forms")
	}

	f := schedsrv.NewWakeFirer(newScheduleCP(e.mgr), time.Millisecond, 10*time.Second)
	t.Cleanup(f.WaitReleases)
	waker := memoWakerAdapter{e.mgr, f}
	release, err := cp.TrackConnection(ctx, res.WS.ID)
	if err != nil {
		t.Fatal(err)
	}
	waker.ScheduleRelease(release)
	if aerr := waker.StartUnattended(ctx, res); aerr != nil {
		t.Fatalf("start: %+v", aerr)
	}
	if starts != 1 {
		t.Fatalf("%d starts, want 1", starts)
	}
	if err := waker.AwaitAgentReady(ctx, res.RT); err != nil {
		t.Fatal(err)
	}
	env, err := cp.AgentSessions(ctx, res.RT)
	if err != nil || len(env.Sessions) != 3 || !env.ReportsQueue() {
		t.Fatalf("sessions %+v, err %v", env, err)
	}
	if n, err := cp.CountSessions(ctx, res.RT); err != nil || n != 1 {
		t.Fatalf("counted %d sessions, err %v; want the one live agent session", n, err)
	}

	// The keep-alive holds off an idle stop until its last write has lapsed after the release, and
	// is refused once a stop began.
	now := time.Now()
	if ok, err := e.st.AcquireSessionShareOwnerLease(ctx, member, "op", wslease.TS(now), wslease.TS(now.Add(time.Hour))); err != nil || !ok {
		t.Fatalf("lease: %v %v", ok, err)
	}
	claim := func(now time.Time) bool {
		t.Helper()
		won, err := e.st.ClaimWorkspaceIdleStop(ctx, res.WS.ID, member, "op", wslease.TS(now.Add(time.Hour)), wslease.TS(now))
		if err != nil {
			t.Fatal(err)
		}
		return won
	}
	f.WaitReleases()
	if release, err = cp.TrackConnection(ctx, res.WS.ID); err != nil {
		t.Fatal(err)
	}
	if claim(time.Now()) {
		t.Fatal("the idle stop took a workspace that is kept alive")
	}
	release()
	if !claim(time.Now().Add(workspacePresenceTTL + time.Second)) {
		t.Fatal("the released keep-alive still holds the workspace")
	}
	if _, err := cp.TrackConnection(ctx, res.WS.ID); !errors.Is(err, agentsession.ErrWorkspaceStopping) {
		t.Fatalf("keep-alive of a stopping workspace: %v, want agentsession.ErrWorkspaceStopping", err)
	}
}
