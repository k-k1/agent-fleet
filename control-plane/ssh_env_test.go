package main

// What the SSH tests of package main stand on. The behaviour of the routes themselves is tested in
// internal/sshsrv against a stand-in; the tests here run them on a real manager, for what the seam
// (ssh_wiring.go) and main's own middleware decide.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv/sshtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

var sameSite = map[string]string{"Origin": testBase, "Sec-Fetch-Site": "same-origin"}

// serveSSH switches Workspace SSH on or off for mgr, the way main settles it at start.
func serveSSH(t *testing.T, mgr *manager, on bool) {
	t.Helper()
	v := ""
	if on {
		v = "1"
	}
	t.Setenv("AF_SSH", v)
	mgr.ssh().InitServed(testBase)
	if mgr.ssh().Served() != on {
		t.Fatalf("SSH served = %v, want %v", !on, on)
	}
}

// sshEnv is a manager with one signed-in member and the SSH routes as buildMux mounts them.
type sshEnv struct {
	t      *testing.T
	mgr    *manager
	mux    *http.ServeMux
	ident  store.Identity
	tenant store.Tenant
	mem    store.Membership
	base   *store.SQL // the database itself, whatever a test has put around mgr.store
}

func newSSHEnv(t *testing.T, served, optIn bool) *sshEnv {
	t.Helper()
	ctx := context.Background()
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tn, err := st.EnsureDefaultTenant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ident, err := st.UpsertIdentity(ctx, "", "dev-user", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
	if err != nil {
		t.Fatal(err)
	}
	if optIn {
		if err := st.SetTenantSSH(ctx, tn.ID, true, ident.ID, 1); err != nil {
			t.Fatal(err)
		}
	}
	mgr := &manager{
		rts: map[string]cachedRT{}, store: st, authMode: "dev", devUser: "dev-user", emailHeader: "X-Forwarded-Email",
		provisionMode: "auto", defaultTenantID: tn.ID, conns: newConnRegistry(), tenantLogin: newTenantLoginCache(st),
		publicBaseURL: testBase,
	}
	t.Setenv(memberOriginKeyVersionEnv, "1")
	serveSSH(t, mgr, served)
	e := &sshEnv{t: t, mgr: mgr, mux: http.NewServeMux(), ident: ident, tenant: tn, mem: mem, base: st}
	registerSSHSigninRoutes(e.mux, config{mgr: mgr, publicBaseURL: testBase, brand: newBrandResolver(brandConfig{}, nil)})
	return e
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

// setRule stores a tenant rule the store's own setters would not let through.
func (e *sshEnv) setRule(column, value string) {
	e.t.Helper()
	if _, err := e.base.DB().Exec(`UPDATE tenant SET `+column+`=? WHERE id=?`, value, e.tenant.ID); err != nil {
		e.t.Fatal(err)
	}
}

func (e *sshEnv) audits(action string) (out []store.AuditLog) {
	e.t.Helper()
	rows, err := e.base.ListAuditByTenant(context.Background(), e.tenant.ID, 200)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, a := range rows {
		if a.Action == action {
			out = append(out, a)
		}
	}
	return out
}

// approve opens the page and presses Allow, returning the redirect's code.
func (e *sshEnv) approve(k sshtest.Key) string { return e.approveIn(k, e.tenant) }

// approveIn is approve for the tenant tn, which the helper names in its request.
func (e *sshEnv) approveIn(k sshtest.Key, tn store.Tenant) string {
	e.t.Helper()
	page := e.requestAt("", http.MethodGet, sshtest.LoginQuery(k, func(q url.Values) { q.Set("tenant_slug", tn.Slug) }), "", nil)
	form := sshtest.AllowForm(page.Body.String())
	if form == "" {
		e.t.Fatalf("no ticket on the page: %d %s", page.Code, page.Body)
	}
	rec := e.requestAt("", http.MethodPost, "/ssh/login/allow", form, sameSite)
	loc, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil || loc.Query().Get("code") == "" {
		e.t.Fatalf("approve: %d %q %v", rec.Code, rec.Header().Get("Location"), err)
	}
	return loc.Query().Get("code")
}

// relayEnv is a signed-in device and an open Workspace whose Agent answers.
type relayEnv struct {
	*sshEnv
	agent  *sshtest.Agent
	key    sshtest.Key
	device string
	ws     store.Workspace
}

func newRelayEnv(t *testing.T) *relayEnv {
	t.Helper()
	e := newSSHEnv(t, true, true)
	e.mgr.rtFactory = agentFactory{}
	return e.signIn(e.tenant, e.mem)
}

// inAnotherTenant is the same person signed in from a second device, in another tenant that allows
// SSH and with a Workspace there. It shares r's manager and routes.
func (r *relayEnv) inAnotherTenant(slug string) *relayEnv {
	r.t.Helper()
	ctx := context.Background()
	tn, err := r.base.CreateTenant(ctx, slug, slug)
	if err != nil {
		r.t.Fatal(err)
	}
	mem, err := r.base.EnsureMembership(ctx, r.ident.ID, tn.ID, "member")
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.base.SetTenantSSH(ctx, tn.ID, true, r.ident.ID, 1); err != nil {
		r.t.Fatal(err)
	}
	return r.signIn(tn, mem)
}

// signIn makes a device of mem, and its Workspace with an Agent that answers.
func (e *sshEnv) signIn(tn store.Tenant, mem store.Membership) *relayEnv {
	e.t.Helper()
	own := *e
	own.tenant, own.mem = tn, mem
	r := &relayEnv{sshEnv: &own, key: sshtest.NewKey(e.t)}
	ex := r.requestAt("", http.MethodPost, "/ssh/login/exchange", sshtest.ExchangeBody(r.key, r.approveIn(r.key, tn), testBase),
		map[string]string{"Content-Type": "application/json"})
	var resp struct {
		DeviceID string `json:"device_id"`
	}
	if ex.Code != http.StatusOK || json.Unmarshal(ex.Body.Bytes(), &resp) != nil || resp.DeviceID == "" {
		e.t.Fatalf("exchange: %d %s", ex.Code, ex.Body)
	}
	r.device = resp.DeviceID
	r.ws = r.workspace()
	_, inc := r.mgr.ssh().OpenIncarnation(context.Background(), r.ws)
	if inc == "" {
		e.t.Fatal("no incarnation was opened")
	}
	r.agent = sshtest.NewAgent(e.t, inc, sshtest.NewKey(e.t).Line)
	r.mgr.rtFactory.(agentFactory)[mem.ID] = stubRuntime{endpoint: r.agent.Srv.URL, token: sshtest.AgentToken}
	return r
}

// agentFactory is the runtime of each Workspace by its membership.
type agentFactory map[string]runtime.Runtime

func (f agentFactory) New(ws runtime.Workspace, _ runtime.SecretKeys, _ []string) runtime.Runtime {
	return f[ws.MembershipID]
}

func (r *relayEnv) streamHeader() http.Header {
	return sshtest.StreamHeader(r.key, testBase, r.device)
}

// openStream connects r's device to edge.
func (r *relayEnv) openStream(edge *httptest.Server) *websocket.Conn {
	r.t.Helper()
	c, resp, err := websocket.DefaultDialer.Dial(streamURL(edge), r.streamHeader())
	if err != nil {
		r.t.Fatalf("dial: %v %v", err, resp)
	}
	r.t.Cleanup(func() { c.Close() })
	return c
}

func streamURL(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/ssh/stream"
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
