package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv/sshtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// A signed-out visitor is not sent to the login page for a page that does not exist.
func TestSSHSigninOffIsA404BehindTheAuthGate(t *testing.T) {
	cfg := oauthTestConfig(t)
	cfg.mgr.publicBaseURL = testBase
	cfg.mgr.store = brandTestStore(t)
	serveSSH(t, cfg.mgr, false)
	mux := http.NewServeMux()
	registerSSHSigninRoutes(mux, cfg)
	for _, p := range []string{sshsrv.LoginPath, "/ssh/login/allow"} {
		req := httptest.NewRequest(http.MethodGet, testBase+p, nil)
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		cfg.authGate(mux).ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("signed-out %s with sign-in off: %d, want 404", p, rec.Code)
		}
		// Through the browser write gate as well, from another origin: not the gate's 403.
		for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			req := httptest.NewRequest(m, testBase+p, strings.NewReader("a=b"))
			req.Header.Set("Origin", "https://evil.example")
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			cfg.authGate(browserWriteGate(mux)).ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Errorf("cross-origin %s %s with sign-in off: %d, want 404", m, p, rec.Code)
			}
		}
	}
	// Switched on, a signed-out visitor meets the login.
	serveSSH(t, cfg.mgr, true)
	req := httptest.NewRequest(http.MethodGet, testBase+sshsrv.LoginPath, nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	cfg.authGate(mux).ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("signed-out page with sign-in on: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// With the sign-in off, the write gate's 403 must not be what a cross-origin write meets,
// whatever the auth mode: the 404 comes from the chain every mode has.
func TestSSHSigninGateIsAheadOfTheWriteGate(t *testing.T) {
	for _, served := range []bool{false, true} {
		e := newSSHEnv(t, served, true)
		h := e.mgr.ssh().Gate(browserWriteGate(e.mux))
		for _, p := range []string{sshsrv.LoginPath, "/ssh/login/allow"} {
			req := httptest.NewRequest(http.MethodPost, testBase+p, strings.NewReader("a=b"))
			req.Header.Set("Origin", "https://evil.example")
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if served && rec.Code != http.StatusForbidden {
				t.Errorf("served: cross-origin POST %s got %d, want the write gate's 403", p, rec.Code)
			}
			if !served && rec.Code != http.StatusNotFound {
				t.Errorf("not served: cross-origin POST %s got %d, want 404", p, rec.Code)
			}
		}
	}
}

func TestSSHDevicesAreA404WhileNotServedAndKeepTheWriteGateOtherwise(t *testing.T) {
	r := newRelayEnv(t)
	chain := r.mgr.ssh().Gate(browserWriteGate(r.mux))
	revoked := func() bool {
		d, ok, err := r.base.GetSSHDevice(context.Background(), r.device)
		if err != nil || !ok {
			t.Fatalf("device: %v %v", ok, err)
		}
		return d.RevokedAt != 0
	}
	do := func(method, target string, h map[string]string) int {
		req := httptest.NewRequest(method, testBase+target, nil)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		chain.ServeHTTP(rec, req)
		return rec.Code
	}
	cross := map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}
	if got := do(http.MethodDelete, "/api/ssh/devices"+"/"+r.device, cross); got != http.StatusForbidden {
		t.Errorf("a cross-origin DELETE: %d, want 403 from the write gate", got)
	}
	if revoked() {
		t.Error("a cross-origin DELETE revoked the device")
	}
	serveSSH(t, r.mgr, false)
	for _, h := range []map[string]string{nil, cross} {
		for _, c := range []struct{ method, target string }{{http.MethodGet, "/api/ssh/devices"}, {http.MethodDelete, "/api/ssh/devices" + "/" + r.device}} {
			if got := do(c.method, c.target, h); got != http.StatusNotFound {
				t.Errorf("%s %s while not served: %d, want 404", c.method, c.target, got)
			}
		}
	}
	// The handlers answer 404 on their own too, without the gate in front of them.
	for _, c := range []struct{ method, target string }{{http.MethodGet, "/api/ssh/devices"}, {http.MethodDelete, "/api/ssh/devices" + "/" + r.device}} {
		if rec := r.requestAt("", c.method, c.target, "", nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s while not served, without the gate: %d, want 404", c.method, c.target, rec.Code)
		}
	}
	if revoked() {
		t.Error("a deployment that serves no SSH revoked a device")
	}
}

// agentRT is a runtime whose Agent is the fake one.
type agentRT struct {
	*recordedHomeRuntime
	endpoint string
}

func (a *agentRT) Endpoint() string { return a.endpoint }

func (a *agentRT) Token() string { return "tok" }

// A start records the host key of the Agent it started, so `trust` can pin it before any stream
// exists: the lookup is only a read, and the helper refuses to connect with nothing pinned.
func TestStartRecordsTheHostKeyOfItsAgent(t *testing.T) {
	ctx := context.Background()
	st, ws, mgr := reaperLifecycleFixture(t)
	serveSSH(t, mgr, true)
	key := sshtest.NewKey(t).Line
	agent := sshtest.NewAgent(t, "", key)
	rt := &agentRT{recordedHomeRuntime: newRecordedHomeRuntime("stopped"), endpoint: agent.Srv.URL}
	close(rt.gate)
	var envs [][]string
	mgr.rtFactory = captureFactory{rt: rt, envs: &envs}
	mv := store.MembershipView{MembershipID: ws.MembershipID, TenantID: ws.TenantID}
	if aerr := newWorkspaceAPI(mgr, false).ensureWorkspaceStarted(ctx, &resolved{rt: rt, ws: ws, mv: mv}); aerr != nil {
		t.Fatalf("start: %+v", aerr)
	}
	in := incarnationIn(envs)
	if len(in) == 0 {
		t.Fatal("no incarnation was issued")
	}
	// The Agent comes up with the incarnation it was handed.
	agent.Set(in[len(in)-1], key)
	sshtest.Wait(t, "the host key to be recorded", func() bool {
		w, _, _ := st.GetSSHWorkspace(ctx, ws.ID)
		return w.HostKey == key
	})
}

func TestSSHDevicesAreA404BehindTheAuthGateWhileNotServed(t *testing.T) {
	cfg := oauthTestConfig(t)
	cfg.mgr.publicBaseURL = testBase
	cfg.mgr.store = brandTestStore(t)
	serveSSH(t, cfg.mgr, false)
	mux := http.NewServeMux()
	registerSSHSigninRoutes(mux, cfg)
	chain := cfg.authGate(cfg.mgr.ssh().Gate(browserWriteGate(mux))) // the order main.go builds
	for _, c := range []struct{ method, target string }{{http.MethodGet, "/api/ssh/devices"}, {http.MethodDelete, "/api/ssh/devices" + "/dv-1"},
		{http.MethodGet, "/api/ssh/workspace"}, {http.MethodPost, "/api/ssh/workspace/hold"}, {http.MethodDelete, "/api/ssh/workspace/hold"}, {http.MethodPost, "/api/ssh/workspace/host-key"}} {
		for _, hdr := range []map[string]string{{"Accept": "text/html"}, {}, {"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}} {
			req := httptest.NewRequest(c.method, testBase+c.target, nil)
			for k, v := range hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			chain.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Errorf("signed-out %s %s %v with SSH off: %d, want 404", c.method, c.target, hdr, rec.Code)
			}
		}
	}
	// Served, a signed-out caller meets the login like any other API route.
	serveSSH(t, cfg.mgr, true)
	rec := httptest.NewRecorder()
	chain.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testBase+"/api/ssh/devices", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("signed-out list with SSH on: %d, want 401", rec.Code)
	}
}

// countingSettings counts the reads of the branding setting.
type countingSettings struct {
	store.Store
	reads atomic.Int32
}

func (c *countingSettings) GetSetting(ctx context.Context, key string) (string, error) {
	c.reads.Add(1)
	return c.Store.GetSetting(ctx, key)
}

// An old helper's link is refused by the auth gate ahead of the login, without the database; a
// current helper goes on to the login as before.
func TestSSHLoginRefusesAnOldHelperAheadOfTheLogin(t *testing.T) {
	cfg := oauthTestConfig(t)
	cfg.mgr.publicBaseURL = testBase
	cs := &countingSettings{Store: brandTestStore(t)}
	cfg.mgr.store = cs
	cfg.brand = newBrandResolver(brandConfig{}, cs) // nothing cached
	serveSSH(t, cfg.mgr, true)
	t.Setenv("AF_SSH_HELPER_MIN", "1.2.0")
	t.Setenv("AF_SSH_HELPER_LATEST", "1.3.0")
	mux := http.NewServeMux()
	registerSSHSigninRoutes(mux, cfg)
	chain := cfg.authGate(cfg.mgr.ssh().Gate(browserWriteGate(mux)))
	k := sshtest.NewKey(t)
	get := func(ver string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, testBase+sshtest.LoginQuery(k, func(q url.Values) { q.Set("version", ver) }), nil)
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		chain.ServeHTTP(rec, req)
		return rec
	}
	for _, ver := range []string{"1.1.0", "af-ssh-helper/1.1.0 (linux/amd64)", "junk", ""} {
		rec := get(ver)
		if rec.Code != http.StatusUpgradeRequired {
			t.Errorf("signed out, version %q: %d, want 426 ahead of the login", ver, rec.Code)
		}
		if rec.Header().Get("X-AF-SSH-Helper-Latest") != "1.3.0" {
			t.Errorf("version %q: no latest header", ver)
		}
	}
	if cs.reads.Load() != 0 {
		t.Errorf("the refusal read the database %d times", cs.reads.Load())
	}
	if rec := get("1.2.0"); rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("a current helper signed out: %d %q, want the login", rec.Code, rec.Header().Get("Location"))
	}
	// Every answer of the served page carries the latest version: the redirect and the API 401 too.
	if got := get("1.2.0").Header().Get("X-AF-SSH-Helper-Latest"); got != "1.3.0" {
		t.Errorf("the login redirect carries latest %q, want 1.3.0", got)
	}
	apiReq := httptest.NewRequest(http.MethodGet, testBase+sshtest.LoginQuery(k, func(q url.Values) { q.Set("version", "1.2.0") }), nil)
	apiRec := httptest.NewRecorder()
	chain.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusUnauthorized || apiRec.Header().Get("X-AF-SSH-Helper-Latest") != "1.3.0" {
		t.Errorf("signed-out API request: %d latest %q, want 401 with 1.3.0", apiRec.Code, apiRec.Header().Get("X-AF-SSH-Helper-Latest"))
	}
}

// main.go is one long function that cannot be run in a test, so this reads its source: the
// recovery of a first pin must stay started from there, not from the sampler or the reaper,
// which can be switched off.
func TestMainStartsTheHostKeyRecoveryLoop(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if g, ok := n.(*ast.GoStmt); ok {
			if sel, ok := g.Call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "RunHostKeyRecovery" {
				found = true
			}
		}
		return true
	})
	if !found {
		t.Error("main.go no longer starts `go mgr.ssh().RunHostKeyRecovery(...)`")
	}
}

func TestSSHHelperInstallIsAPlainText404WhileNotServed(t *testing.T) {
	cfg := oauthTestConfig(t)
	cfg.mgr.publicBaseURL = testBase
	cfg.mgr.store = brandTestStore(t)
	serveSSH(t, cfg.mgr, false)
	mux := http.NewServeMux()
	registerSSHSigninRoutes(mux, cfg)
	chain := cfg.authGate(cfg.mgr.ssh().Gate(browserWriteGate(mux))) // the order main.go builds
	// Plain text, not JSON: the Console tells "not served" from a real fault by that.
	for _, hdr := range []map[string]string{{"Accept": "text/html"}, {}, {"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}} {
		req := httptest.NewRequest(http.MethodGet, testBase+"/api/ssh/helper", nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		chain.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") ||
			strings.Contains(rec.Body.String(), "channel_url") {
			t.Errorf("signed-out %v with SSH off: %d %q %q", hdr, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	// Even handed to the route table directly (the gate in front is missing), the route is a 404.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testBase+"/api/ssh/helper", nil))
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "channel_url") {
		t.Errorf("route with SSH off: %d %q", rec.Code, rec.Body)
	}
	// Served, a signed-out caller meets the login like any other API route: no channel for strangers.
	serveSSH(t, cfg.mgr, true)
	rec = httptest.NewRecorder()
	chain.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, testBase+"/api/ssh/helper", nil))
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "channel_url") {
		t.Errorf("signed-out with SSH on: %d %q, want 401", rec.Code, rec.Body)
	}
}
