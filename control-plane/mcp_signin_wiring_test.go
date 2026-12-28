package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin/agentsignintest"
	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The sign-in to registered MCP servers through the real Control Plane: sessions, sign-in by the
// gateway, routes and the brand. The flow itself is tested in internal/mcpsignin. The fixture also
// serves the tests of the other sign-ins that end in a member's Agent.

type mcpClientMember struct {
	ident   store.Identity
	mem     store.Membership
	session *http.Cookie
	agent   *agentsignintest.Agent
	email   string
	sub     string
}

type mcpClientFixture struct {
	cfg        config
	st         *store.SQL
	alice, bob *mcpClientMember
}

func newMCPClientFixture(t *testing.T) *mcpClientFixture {
	t.Helper()
	ctx := context.Background()
	idp := newStubIdP(t, &stubIdP{})
	st := p3Store(t)
	mgr := p4Manager(t, st)
	mgr.publicBaseURL = "https://af.example.com"
	cfg := oauthTestConfig(t, stubProvider(auth.GoogleProviderID, idp, auth.TrustEmailVerified))
	cfg.mgr = mgr
	for _, p := range cfg.providers {
		if op, ok := p.(*auth.OIDCProvider); ok {
			op.DeployAllowed, op.DBAllowed = cfg.emailAllowed, cfg.tenantEmailAllowed
		}
	}
	tn, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	f := &mcpClientFixture{cfg: cfg, st: st}
	mk := func(email, sub string) *mcpClientMember {
		ident, _, err := st.LinkIdentity(ctx, linkOf(auth.GoogleProviderID, sub, email, true))
		if err != nil {
			t.Fatal(err)
		}
		mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
		if err != nil {
			t.Fatal(err)
		}
		ws := store.Workspace{
			ID: "W-" + sub, TenantID: tn.ID, MembershipID: mem.ID, ContainerName: "af-ws-" + sub,
			DataDir: "/srv/" + sub, AgentPort: "7731", AgentToken: "tok", State: "running", CreatedAt: store.NowTS(),
		}
		if err := st.CreateWorkspace(ctx, ws); err != nil {
			t.Fatal(err)
		}
		agent := agentsignintest.NewAgent(t)
		mgr.rts[mem.ID] = cachedRT{rt: stubRuntime{endpoint: agent.Server.URL, token: "tok"}, ws: ws}
		b, _ := json.Marshal(sessionClaims{
			Email: email, Exp: time.Now().Add(time.Hour).Unix(), Prov: auth.GoogleProviderID, Sub: sub,
		})
		return &mcpClientMember{
			ident: ident, mem: mem, agent: agent, email: email, sub: sub,
			session: &http.Cookie{Name: sessionCookie, Value: cfg.signCookie(cookiePurposeSession, b)},
		}
	}
	f.alice = mk("alice@acme.co.jp", "g-alice")
	f.bob = mk("bob@acme.co.jp", "g-bob")
	return f
}

// asMember stamps what authGate stamps for a signed-in request: the email header and the
// proven login, so the handler resolves this member.
func (f *mcpClientFixture) asMember(r *http.Request, m *mcpClientMember) *http.Request {
	r.Header.Set(f.cfg.mgr.emailHeader, m.email)
	return r.WithContext(withLoginRef(r.Context(), loginRef{auth.GoogleProviderID, m.sub}))
}

func (f *mcpClientFixture) start(t *testing.T, m *mcpClientMember, body string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/mcp-servers/mcp-1/oauth/start", strings.NewReader(body))
	r.SetPathValue("id", "mcp-1")
	r = f.asMember(r, m)
	w := httptest.NewRecorder()
	newAgentProxyAPI(f.cfg.mgr).withResolved(onSignInWorkspace(newMCPSignIn(f.cfg).Start))(w, r)
	state := ""
	if calls := m.agent.CallsTo("/oauth/start"); len(calls) > 0 {
		state = calls[len(calls)-1].Body["state"]
	}
	return w, state
}

func (f *mcpClientFixture) callback(t *testing.T, session *http.Cookie, query string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/oauth2/mcp/callback?"+query, nil)
	if session != nil {
		r.AddCookie(session)
	}
	w := httptest.NewRecorder()
	newMCPSignIn(f.cfg).Callback(w, r)
	return w
}

func mcpClientLocation(t *testing.T, w *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 (%s)", w.Code, w.Body.String())
	}
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestMCPClientOAuthStatusRelaysGrantGeneration(t *testing.T) {
	t.Parallel()
	f := newMCPClientFixture(t)
	f.alice.agent.StatusBody = `{"serverId":"mcp-1","state":"connected","connectedAt":100,"grantGeneration":"generation"}`
	mux := http.NewServeMux()
	registerAgentRelays(mux, f.cfg)
	r := httptest.NewRequest(http.MethodGet, "/api/mcp-servers/mcp-1/oauth", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, f.asMember(r, f.alice))
	if w.Code != http.StatusOK || w.Body.String() != f.alice.agent.StatusBody {
		t.Fatalf("status relay = %d %s", w.Code, w.Body.String())
	}
}

// Exactly one path of /oauth/ is public. The callback rides the /oauth2/ prefix.
func TestMCPClientOAuthRoutesAndExemptions(t *testing.T) {
	_, mux := smokeEnvWith(t, allRouteSwitches(t)...)
	for path, want := range map[string]bool{
		"/oauth/mcp-client.json":         true,
		"/oauth/mcp-client.json/x":       false,
		"/oauth/":                        false,
		"/oauth/other":                   false,
		"/oauth":                         false,
		"/oauth2/mcp/callback":           true,
		"/api/mcp-servers/x/oauth/start": false,
	} {
		if got := isAuthExempt(path); got != want {
			t.Errorf("isAuthExempt(%q) = %v, want %v", path, got, want)
		}
	}
	have := map[string]bool{}
	for _, line := range muxRoutes(t, mux) {
		have[line] = true
	}
	for _, want := range []string{
		"POST /api/mcp-servers/{id}/oauth/start", "GET /api/mcp-servers/{id}/oauth",
		"DELETE /api/mcp-servers/{id}/oauth", "PUT /api/mcp-servers/{id}/oauth/client",
		"GET /oauth2/mcp/callback", "GET /oauth/mcp-client.json",
	} {
		if !have[want] {
			t.Errorf("route %q is not registered", want)
		}
	}
	// The Agent's own callback is not reachable from the Console.
	for line := range have {
		if strings.Contains(line, "/oauth/callback") {
			t.Errorf("the Agent callback is proxied: %s", line)
		}
	}
}

// Under AUTH=proxy there is no session cookie: the gateway's identity header is the proof, and
// the same binding applies.
func TestMCPClientOAuthCallbackUnderAuthProxy(t *testing.T) {
	t.Parallel()
	f := newMCPClientFixture(t)
	f.cfg.mgr.authMode = "proxy"
	call := func(state, email string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/oauth2/mcp/callback?code=c&state="+state, nil)
		if email != "" {
			r.Header.Set(f.cfg.mgr.emailHeader, email)
		}
		w := httptest.NewRecorder()
		newMCPSignIn(f.cfg).Callback(w, r)
		return w
	}
	_, state := f.start(t, f.alice, ``)
	if loc := mcpClientLocation(t, call(state, f.bob.email)); loc.Query().Get("reason") != "session" {
		t.Errorf("Bob with Alice's state: %s", loc)
	}
	_, state = f.start(t, f.alice, ``)
	if loc := mcpClientLocation(t, call(state, "")); loc.Query().Get("reason") != "session" {
		t.Errorf("no gateway identity must fail closed: %s", loc)
	}
	_, state = f.start(t, f.alice, ``)
	if loc := mcpClientLocation(t, call(state, f.alice.email)); loc.Query().Get("mcp_oauth") != "ok" {
		t.Errorf("Alice: %s", loc)
	}
}

// A session whose provider is gone is not enough: the exempt path skips
// authGate's per-request re-check, so the callback repeats it.
func TestMCPClientOAuthCallbackRechecksTheSessionIsStillAllowed(t *testing.T) {
	t.Parallel()
	f := newMCPClientFixture(t)
	_, state := f.start(t, f.alice, ``)
	// The operator removed the IdP the session was minted by.
	b, _ := json.Marshal(sessionClaims{
		Email: f.alice.email, Exp: time.Now().Add(time.Hour).Unix(), Prov: "retired-idp", Sub: f.alice.sub,
	})
	gone := &http.Cookie{Name: sessionCookie, Value: f.cfg.signCookie(cookiePurposeSession, b)}
	loc := mcpClientLocation(t, f.callback(t, gone, "code=c&state="+state))
	if loc.Query().Get("reason") != "session" {
		t.Errorf("Location = %s", loc)
	}
	for _, c := range f.alice.agent.CallsTo("/oauth/callback") {
		if c.Body["code"] != "" {
			t.Error("the code was forwarded for a session that is no longer allowed")
		}
	}
}

// The adapter's answers: the browser's own login decides, the code goes to the workspace of the
// membership that began the sign-in, and the brand names the client.
func TestMCPSignInThroughTheControlPlane(t *testing.T) {
	t.Parallel()
	f := newMCPClientFixture(t)
	f.cfg.brand = newBrandResolver(newBrandConfig("orange", "staging"), nil)
	outcome := func(session *http.Cookie) string {
		_, state := f.start(t, f.alice, ``)
		q := mcpClientLocation(t, f.callback(t, session, "code=c&state="+state)).Query()
		return q.Get("mcp_oauth") + " " + q.Get("reason")
	}
	for name, c := range map[string]struct {
		session *http.Cookie
		want    string
	}{"own": {f.alice.session, "ok "}, "another member's": {f.bob.session, "failed session"}, "none": {nil, "failed session"}} {
		if got := outcome(c.session); got != c.want {
			t.Errorf("%s session: %q, want %q", name, got, c.want)
		}
	}
	if n := len(f.bob.agent.Snapshot()); n != 0 {
		t.Errorf("another member's Agent got %d calls", n)
	}
	b := f.alice.agent.CallsTo("/oauth/start")[0].Body
	if b["clientName"] != "[staging] Agent Fleet" || b["redirectUri"] != "https://af.example.com/oauth2/mcp/callback" {
		t.Errorf("start body = %v", b)
	}
	// Leaving the tenant ends the sign-in still open.
	_, state := f.start(t, f.alice, ``)
	if _, err := f.st.DB().ExecContext(context.Background(), `UPDATE membership SET status='suspended' WHERE id=?`, f.alice.mem.ID); err != nil {
		t.Fatal(err)
	}
	if got := mcpClientLocation(t, f.callback(t, f.alice.session, "code=c&state="+state)).Query().Get("mcp_oauth"); got != "failed" {
		t.Errorf("callback without a membership = %q", got)
	}
}
