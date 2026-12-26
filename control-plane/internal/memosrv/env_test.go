package memosrv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/k-k1/agent-fleet/control-plane/internal/inmemagent"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The memo family's own test environment: its routes over a real store and a fake Control Plane
// (fakeMemoCP), with no manager. What the real adapter adds (sign-in, tenant rules, waking a
// container) is tested where it lives; memo_wiring_test.go runs the family through it.

const memoTestEmailHeader = "X-Test-Email"

// memoEnv names its members a, b and c of tenant T1, x of T2 only, and b2, which is b's
// membership of T2.
type memoEnv struct {
	t       *testing.T
	st      *store.SQL
	cp      *fakeMemoCP
	mux     *http.ServeMux
	t1, t2  store.Tenant
	members map[string]string // name -> membership id
}

func newMemoEnv(t *testing.T) *memoEnv {
	t.Helper()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return newMemoEnvOn(t, st)
}

func newMemoEnvOn(t *testing.T, st *store.SQL) *memoEnv {
	t.Helper()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	t1, err := st.EnsureDefaultTenant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t2, err := st.CreateTenant(ctx, "t2", "T2")
	if err != nil {
		t.Fatal(err)
	}
	cp := &fakeMemoCP{store: st, rts: map[string]fakeMemoRT{}}
	e := &memoEnv{t: t, st: st, cp: cp, mux: http.NewServeMux(), t1: t1, t2: t2, members: map[string]string{}}
	for _, m := range []struct{ name, email, tenant string }{
		{"a", "a", t1.ID}, {"b", "b", t1.ID}, {"c", "c", t1.ID}, {"x", "x", t2.ID}, {"b2", "b", t2.ID},
	} {
		e.members[m.name] = e.addMember(m.email, m.tenant)
	}
	RegisterRoutes(e.mux, cp)
	return e
}

// memoUserKey is the user key of the member who signs in as name@example.com.
func memoUserKey(name string) string { return name + "-example-com" }

func (e *memoEnv) addMember(name, tenantID string) string {
	e.t.Helper()
	ctx := context.Background()
	id, err := e.st.UpsertIdentity(ctx, name+"@example.com", memoUserKey(name), "")
	if err != nil {
		e.t.Fatal(err)
	}
	mem, err := e.st.EnsureMembership(ctx, id.ID, tenantID, "member")
	if err != nil {
		e.t.Fatal(err)
	}
	return mem.ID
}

var memoQueuePutPath = regexp.MustCompile(`^/api/memo-queues/[^/]+$`)

// do sends one request as `who` ("" = nobody signed in). tenant goes into X-AF-Tenant.
func (e *memoEnv) do(who, method, path string, body any, tenant ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	// A settings PUT whose body names no revision is sent with the current one, as a form just
	// opened does. A body that is not a map (json.RawMessage) is sent as it is.
	if m, ok := body.(map[string]any); ok && method == http.MethodPut && memoQueuePutPath.MatchString(path) {
		if _, has := m["revision"]; !has {
			m = maps.Clone(m)
			m["revision"] = e.queueRevision(who, path[strings.LastIndex(path, "/")+1:], tenant...)
			body = m
		}
	}
	req := httptest.NewRequest(method, path, memoBody(body))
	if who != "" {
		req.Header.Set(memoTestEmailHeader, who+"@example.com")
	}
	if len(tenant) > 0 {
		req.Header.Set("X-AF-Tenant", tenant[0])
	} else if who == "b" {
		// b belongs to both tenants, so an unqualified request would be 409
		// tenant_selection_required and every refusal would look like a pass.
		req.Header.Set("X-AF-Tenant", e.t1.Slug)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func memoBody(body any) io.Reader {
	if body == nil {
		return nil
	}
	b, _ := json.Marshal(body)
	return strings.NewReader(string(b))
}

// memoTokenDo sends one request on the token face with the bridge token of `who`.
func (e *memoEnv) memoTokenDo(who, method, path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, memoBody(body))
	req.Header.Set("Authorization", "Bearer "+MintToken(SignKey(e.cp.SigningRoot()), e.members[who]))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

// queueRevision is the revision of a category's settings as the list answers it, "" for none.
func (e *memoEnv) queueRevision(who, categoryID string, tenant ...string) string {
	e.t.Helper()
	var list QueuesWire
	_ = json.Unmarshal(e.do(who, "GET", "/api/memo-queues", nil, tenant...).Body.Bytes(), &list)
	for _, q := range list.Queues {
		if q.CategoryID == categoryID {
			return q.Revision
		}
	}
	return ""
}

func (e *memoEnv) count(table string) int {
	e.t.Helper()
	var n int
	if err := e.st.DB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *memoEnv) workspaceFor(who string, agent *capturingAgent) store.Workspace {
	e.t.Helper()
	ws := store.Workspace{ID: "ws-" + who, TenantID: e.t1.ID, MembershipID: e.members[who], ContainerName: who,
		Network: "n", DataDir: "/d", AgentPort: "1", AgentToken: "tok", State: "running", CreatedAt: store.NowTS()}
	if err := e.st.CreateWorkspace(context.Background(), ws); err != nil {
		e.t.Fatal(err)
	}
	e.cp.setRT(e.members[who], fakeMemoRT{rt: stubRuntime{endpoint: agent.srv.URL, token: "tok"}, ws: ws})
	return ws
}

// memoTestClient reaches the in-memory Agents and, for a test that wants a socket, the network.
var memoTestClient = &http.Client{Transport: inmemagent.Transport{Next: http.DefaultTransport}}

// memoTestTextMax is how much of an Agent's text the fake reads.
const memoTestTextMax = 1 << 20

// fakeMemoRT is a member's runtime and the workspace row it was made for.
type fakeMemoRT struct {
	rt runtime.Runtime
	ws store.Workspace
}

// fakeMemoCP is a Control Plane with members and their runtimes, and nothing else. It keeps the
// parts of the real one that the family's rules rest on: membership and tenant selection are read
// from the store at each call, a build holds a lock per member, and the Agent is asked over HTTP.
type fakeMemoCP struct {
	mu         sync.Mutex
	store      store.Store
	rts        map[string]fakeMemoRT // membership id -> runtime
	buildLocks map[string]*sync.Mutex
	// newRT makes the runtime of a member that has none in rts. nil is a running workspace whose
	// Agent does not answer.
	newRT            func(store.Workspace) runtime.Runtime
	memoRepoSettings bool
}

func (c *fakeMemoCP) setRT(membershipID string, rt fakeMemoRT) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rts[membershipID] = rt
}

func (c *fakeMemoCP) cachedRTFor(membershipID string) (fakeMemoRT, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rt, ok := c.rts[membershipID]
	return rt, ok
}

func (c *fakeMemoCP) buildLockFor(membershipID string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buildLocks == nil {
		c.buildLocks = map[string]*sync.Mutex{}
	}
	if c.buildLocks[membershipID] == nil {
		c.buildLocks[membershipID] = &sync.Mutex{}
	}
	return c.buildLocks[membershipID]
}

func (c *fakeMemoCP) Store() store.Store  { return c.store }
func (c *fakeMemoCP) RepoSettings() bool  { return c.memoRepoSettings }
func (c *fakeMemoCP) NativeRuntime() bool { return false }
func (c *fakeMemoCP) SigningRoot() []byte { return []byte("memo-test-signing-root") }

func (c *fakeMemoCP) member(r *http.Request) (store.Identity, store.MembershipView, *APIError) {
	name, ok := strings.CutSuffix(r.Header.Get(memoTestEmailHeader), "@example.com")
	if !ok {
		return store.Identity{}, store.MembershipView{}, &APIError{http.StatusUnauthorized, "unauthenticated", "no identity"}
	}
	ident, err := c.store.UpsertIdentity(r.Context(), name+"@example.com", memoUserKey(name), "")
	if err != nil {
		return store.Identity{}, store.MembershipView{}, internalErr(err)
	}
	ms, err := c.store.ListMemberships(r.Context(), ident.ID)
	if err != nil {
		return store.Identity{}, store.MembershipView{}, internalErr(err)
	}
	sel := r.Header.Get("X-AF-Tenant")
	if sel == "" && len(ms) == 1 {
		return ident, ms[0], nil
	}
	for _, mv := range ms {
		if sel == mv.TenantSlug || sel == mv.TenantID {
			return ident, mv, nil
		}
	}
	if sel != "" {
		return store.Identity{}, store.MembershipView{}, &APIError{http.StatusForbidden, "forbidden_tenant", "not a member of tenant " + sel}
	}
	return store.Identity{}, store.MembershipView{}, &APIError{http.StatusConflict, "tenant_selection_required", "specify X-AF-Tenant"}
}

func (c *fakeMemoCP) WithMembership(h func(http.ResponseWriter, *http.Request, store.Identity, store.MembershipView)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ident, mv, aerr := c.member(r)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		h(w, r, ident, mv)
	}
}

func (c *fakeMemoCP) WithResolved(h func(http.ResponseWriter, *http.Request, *Workspace)) http.HandlerFunc {
	return c.WithMembership(func(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView) {
		res, aerr := c.build(r.Context(), ident, mv, true)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		h(w, r, res)
	})
}

// JSONSameOriginOnly passes everything: the check is the real Control Plane's own, and
// memo_wiring_test.go sees that the route has it.
func (c *fakeMemoCP) JSONSameOriginOnly(h http.HandlerFunc) http.HandlerFunc { return h }

func (c *fakeMemoCP) VerifyBridge(_ context.Context, signKey []byte, token string, verify func([]byte, string) (string, bool)) (string, bool) {
	return verify(signKey, token)
}

func (c *fakeMemoCP) build(ctx context.Context, ident store.Identity, mv store.MembershipView, wait bool) (*Workspace, *APIError) {
	if rt, ok := c.cachedRTFor(mv.MembershipID); ok {
		return &Workspace{RT: rt.rt, WS: rt.ws, Ident: ident, MV: mv}, nil
	}
	bl := c.buildLockFor(mv.MembershipID)
	if wait {
		bl.Lock()
	} else if !bl.TryLock() {
		return nil, &APIError{http.StatusServiceUnavailable, "build_in_progress", "workspace is being built"}
	}
	defer bl.Unlock()
	ws, ok, err := c.store.GetWorkspaceByMembership(ctx, mv.MembershipID)
	if err != nil {
		return nil, internalErr(err)
	}
	if !ok {
		// The first use of a workspace creates its record, as the real one does.
		ws = store.Workspace{ID: store.NewID(), TenantID: mv.TenantID, MembershipID: mv.MembershipID, ContainerName: "af-ws-" + ident.UserKey,
			Network: "n", DataDir: "/d", AgentPort: "1", AgentToken: "tok", State: "stopped", CreatedAt: store.NowTS()}
		if err := c.store.CreateWorkspace(ctx, ws); err != nil {
			return nil, internalErr(err)
		}
	}
	rt := fakeMemoRT{rt: c.newRuntime(ws), ws: ws}
	c.setRT(mv.MembershipID, rt)
	return &Workspace{RT: rt.rt, WS: ws, Ident: ident, MV: mv}, nil
}

func (c *fakeMemoCP) newRuntime(ws store.Workspace) runtime.Runtime {
	if c.newRT != nil {
		return c.newRT(ws)
	}
	return stubRuntime{}
}

func (c *fakeMemoCP) Resolve(ctx context.Context, identityID, membershipID string) (*Workspace, *APIError) {
	return c.resolve(ctx, identityID, membershipID, true)
}

func (c *fakeMemoCP) ResolveNoWait(ctx context.Context, identityID, membershipID string) (*Workspace, *APIError) {
	return c.resolve(ctx, identityID, membershipID, false)
}

func (c *fakeMemoCP) resolve(ctx context.Context, identityID, membershipID string, wait bool) (*Workspace, *APIError) {
	ident, mv, aerr := c.ActiveMembership(ctx, identityID, membershipID)
	if aerr != nil {
		return nil, aerr
	}
	return c.build(ctx, ident, mv, wait)
}

func (c *fakeMemoCP) ActiveMembership(ctx context.Context, identityID, membershipID string) (store.Identity, store.MembershipView, *APIError) {
	ident, ok, err := c.store.GetIdentityByID(ctx, identityID)
	if err != nil {
		return store.Identity{}, store.MembershipView{}, internalErr(err)
	}
	ms, err := c.store.ListMemberships(ctx, identityID)
	if err != nil {
		return store.Identity{}, store.MembershipView{}, internalErr(err)
	}
	for _, mv := range ms {
		if ok && mv.MembershipID == membershipID {
			return ident, mv, nil
		}
	}
	return store.Identity{}, store.MembershipView{}, &APIError{http.StatusForbidden, "forbidden_tenant", "membership not active"}
}

func (c *fakeMemoCP) ReadRuntime(membershipID string, ws store.Workspace) runtime.Runtime {
	if rt, ok := c.cachedRTFor(membershipID); ok && rt.ws.ID == ws.ID {
		return rt.rt
	}
	return c.newRuntime(ws)
}

func (c *fakeMemoCP) AgentSessions(ctx context.Context, rt runtime.Runtime) (agentsession.Envelope, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rt.Endpoint()+"/sessions", nil)
	if err != nil {
		return agentsession.Envelope{}, err
	}
	req.Header.Set("Authorization", "Bearer "+rt.Token())
	resp, err := memoTestClient.Do(req)
	if err != nil {
		return agentsession.Envelope{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return agentsession.Envelope{}, fmt.Errorf("agent /sessions: %s", resp.Status)
	}
	var env agentsession.Envelope
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return agentsession.Envelope{}, err
	}
	return env, nil
}

// CountSessions counts what takes a session slot: live sessions that are not plain terminals.
func (c *fakeMemoCP) CountSessions(ctx context.Context, rt runtime.Runtime) (int, error) {
	env, err := c.AgentSessions(ctx, rt)
	n := 0
	for _, s := range env.Sessions {
		if s.Alive && s.Kind != "shell" && s.Kind != "ssm" {
			n++
		}
	}
	return n, err
}

// SessionLimit is the member's own cap, else the tenant's, as the admin screens store them.
func (c *fakeMemoCP) SessionLimit(ctx context.Context, res *Workspace) int {
	if ul, ok, _ := c.store.GetUserLimit(ctx, res.MV.MembershipID); ok && ul.MaxSessions > 0 {
		return ul.MaxSessions
	}
	t, err := c.store.GetTenant(ctx, res.WS.TenantID)
	if err != nil {
		return 0
	}
	var limits struct {
		MaxSessions int `json:"max_sessions"`
	}
	_ = json.Unmarshal([]byte(t.Limits), &limits)
	return limits.MaxSessions
}

func (c *fakeMemoCP) AgentClient() *http.Client         { return memoTestClient }
func (c *fakeMemoCP) AgentRelayClient() *http.Client    { return memoTestClient }
func (c *fakeMemoCP) AgentLongCallClient() *http.Client { return memoTestClient }

func (c *fakeMemoCP) AgentText(ctx context.Context, rt runtime.Runtime, method, path string, body []byte) (string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, method, rt.Endpoint()+path, bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+rt.Token())
	resp, err := memoTestClient.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, memoTestTextMax))
	if resp.StatusCode >= 400 {
		return "", false, &agentsession.HTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	return string(b), err == nil && len(b) < memoTestTextMax, nil
}

func (c *fakeMemoCP) AgentNotice(membershipID string, n AgentNotice) store.Notification {
	return store.Notification{EventID: "agent:" + n.ID, MembershipID: membershipID, Kind: n.Kind, TargetType: "session",
		TargetID: n.SessionName, TargetKind: n.SessionKind, DisplayName: n.DisplayName, Payload: "{}", CreatedAt: n.At.UTC().Format(time.RFC3339),
		OriginRoot: "autorun"}
}

func (c *fakeMemoCP) ProvidedRouteRefusal(context.Context, string, string) *APIError { return nil }

func (c *fakeMemoCP) TrackConnection(context.Context, string) (func(), error) {
	return func() {}, nil
}

func (c *fakeMemoCP) TouchWorkspace(context.Context, string) error { return nil }

// fakeMemoWaker starts the runtime and polls its Agent, for at most ready.
type fakeMemoWaker struct {
	cp    *fakeMemoCP
	ready time.Duration
}

func (w fakeMemoWaker) ScheduleRelease(release func()) { release() }

func (w fakeMemoWaker) StartUnattended(ctx context.Context, res *Workspace) *APIError {
	if res.RT.State(ctx) == "running" {
		return nil
	}
	if err := res.RT.Start(ctx); err != nil {
		return internalErr(err)
	}
	if err := w.cp.store.SetWorkspaceState(ctx, res.WS.ID, "running"); err != nil {
		return internalErr(err)
	}
	return nil
}

func (w fakeMemoWaker) AwaitAgentReady(ctx context.Context, rt runtime.Runtime) error {
	deadline := time.Now().Add(w.ready)
	for {
		_, err := w.cp.AgentSessions(ctx, rt)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for agent: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
