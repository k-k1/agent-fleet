package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant"
)

// The Jira and Bitbucket connection callbacks are browser redirects served at
// /api/oauth/{provider}/callback behind authGate (the tests drive them through it, as routes.go
// registers them). What is pinned: the browser session must be the member who started the
// flow, the tokens go to the workspace of the membership recorded at start, that membership's
// tenant rules apply to the current session and address, and a refused callback exchanges and
// stores nothing.

type connProvider struct {
	name     string // gitOAuth provider id
	flows    *bbFlowRegistry
	start    func(connectAPI, http.ResponseWriter, *http.Request)
	callback func(connectAPI, http.ResponseWriter, *http.Request)
	savePath string
}

var connProviders = []connProvider{
	{"jira", jiraFlows, connectAPI.handleJiraOAuthStart, connectAPI.handleJiraOAuthCallback, "/connections/jira/oauth"},
	{"bitbucket", bbFlows, connectAPI.handleBitbucketOAuthStart, connectAPI.handleBitbucketOAuthCallback, "/connections/git/bitbucket/oauth"},
}

// connTokenServer stands in for the provider's token endpoint and counts exchanges.
func connTokenServer(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600}`))
	}))
	t.Cleanup(srv.Close)
	oldJ, oldB := tokengrant.JiraTokenURL, tokengrant.BitbucketTokenURL
	tokengrant.JiraTokenURL, tokengrant.BitbucketTokenURL = srv.URL, srv.URL
	t.Cleanup(func() { tokengrant.JiraTokenURL, tokengrant.BitbucketTokenURL = oldJ, oldB })
	return &n
}

func connSeedApps(t *testing.T, f *mcpClientFixture) {
	t.Helper()
	ms, err := f.st.ListMemberships(context.Background(), f.alice.ident.ID)
	if err != nil || len(ms) == 0 {
		t.Fatal(err)
	}
	for _, p := range []string{gitOAuthJira, gitOAuthBitbucket} {
		if err := f.st.PutTenantGitOAuth(context.Background(), store.TenantGitOAuth{
			ID: store.NewID(), TenantID: ms[0].TenantID, Provider: p, ClientID: "cid", SecretEnc: "sec",
			CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *mcpClientFixture) connStart(t *testing.T, p connProvider, m *mcpClientMember, email string) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/connections/"+p.name+"/oauth/start", nil)
	if m != nil {
		r = f.asMember(r, m)
	} else if email != "" {
		r.Header.Set(f.cfg.mgr.emailHeader, email)
	}
	r.RemoteAddr = "203.0.113.9:4444"
	w := httptest.NewRecorder()
	withClientIP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.start(f.cfg.connections(), w, r) })).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%s start: %d %s", p.name, w.Code, w.Body.String())
	}
	var out struct {
		URL string `json:"authorize_url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(out.URL)
	return u.Query().Get("state")
}

func (f *mcpClientFixture) connCallback(p connProvider, session *http.Cookie, email, state string) *httptest.ResponseRecorder {
	return f.connCallbackFrom(p, session, email, state, "203.0.113.9:4444")
}

// connCallbackFrom sends the redirect through withClientIP and, under AUTH=oauth, authGate,
// to the real callback path.
func (f *mcpClientFixture) connCallbackFrom(p connProvider, session *http.Cookie, email, state, remote string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/oauth/"+p.name+"/callback?code=c&state="+state, nil)
	r.RemoteAddr = remote
	r.Header.Set("Accept-Language", "en")
	r.Header.Set("Accept", "text/html")
	if session != nil {
		r.AddCookie(session)
	}
	if email != "" {
		r.Header.Set(f.cfg.mgr.emailHeader, email)
	}
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.callback(f.cfg.connections(), w, r) })
	if f.cfg.mgr.authMode == "oauth" {
		h = f.cfg.authGate(h)
	}
	w := httptest.NewRecorder()
	withClientIP(h).ServeHTTP(w, r)
	return w
}

func saves(m *mcpClientMember, path string) int {
	n := 0
	for _, c := range m.agent.Snapshot() {
		if c.Method == http.MethodPut && c.Path == path {
			n++
		}
	}
	return n
}

func TestConnectionCallbackAuthOAuth(t *testing.T) {
	for _, p := range connProviders {
		t.Run(p.name, func(t *testing.T) {
			f := newMCPClientFixture(t)
			connSeedApps(t, f)
			exchanges := connTokenServer(t)

			// Another member's session, no session: nothing exchanged, nothing stored.
			state := f.connStart(t, p, f.alice, "")
			for name, sess := range map[string]*http.Cookie{"bob": f.bob.session, "none": nil} {
				st := state
				if name == "none" {
					st = f.connStart(t, p, f.alice, "")
				}
				w := f.connCallback(p, sess, "", st)
				if name == "none" {
					// authGate answers first: sign in, then the redirect resumes.
					if loc := w.Header().Get("Location"); w.Code != http.StatusFound || !strings.HasPrefix(loc, "/login") {
						t.Errorf("none: status %d Location %q", w.Code, loc)
					}
				} else if !strings.Contains(w.Body.String(), "Nothing was saved") {
					t.Errorf("%s: expected the failure page, got %s", name, w.Body.String())
				}
				if exchanges.Load() != 0 || saves(f.alice, p.savePath)+saves(f.bob, p.savePath) != 0 {
					t.Fatalf("%s: tokens were exchanged or stored", name)
				}
			}
			// The refused state is spent.
			if w := f.connCallback(p, f.alice.session, "", state); !strings.Contains(w.Body.String(), "state mismatch") {
				t.Errorf("a refused state stayed usable: %s", w.Body.String())
			}

			// The member who started it connects, into their own workspace.
			state = f.connStart(t, p, f.alice, "")
			w := f.connCallback(p, f.alice.session, "", state)
			if !strings.Contains(w.Body.String(), "connection complete") {
				t.Fatalf("normal flow failed: %s", w.Body.String())
			}
			if saves(f.alice, p.savePath) != 1 || saves(f.bob, p.savePath) != 0 || exchanges.Load() != 1 {
				t.Errorf("alice=%d bob=%d exchanges=%d", saves(f.alice, p.savePath), saves(f.bob, p.savePath), exchanges.Load())
			}
		})
	}
}

// The destination comes from the recorded membership: once it is gone the callback stops
// before exchanging the code.
func TestConnectionCallbackInactiveMembershipFails(t *testing.T) {
	for _, p := range connProviders {
		t.Run(p.name, func(t *testing.T) {
			f := newMCPClientFixture(t)
			connSeedApps(t, f)
			exchanges := connTokenServer(t)
			state := f.connStart(t, p, f.alice, "")
			p.flows.mu.Lock()
			st := p.flows.states[state]
			st.membershipID = "gone"
			p.flows.states[state] = st
			p.flows.mu.Unlock()
			w := f.connCallback(p, f.alice.session, "", state)
			if strings.Contains(w.Body.String(), "connection complete") || exchanges.Load() != 0 || saves(f.alice, p.savePath) != 0 {
				t.Errorf("stored for a membership that is not active: %s", w.Body.String())
			}
		})
	}
}

func TestConnectionCallbackAuthProxy(t *testing.T) {
	for _, p := range connProviders {
		t.Run(p.name, func(t *testing.T) {
			f := newMCPClientFixture(t)
			f.cfg.mgr.authMode = "proxy"
			connSeedApps(t, f)
			exchanges := connTokenServer(t)
			for _, email := range []string{f.bob.email, ""} {
				state := f.connStart(t, p, nil, f.alice.email)
				w := f.connCallback(p, nil, email, state)
				if !strings.Contains(w.Body.String(), "Nothing was saved") {
					t.Errorf("%q: %s", email, w.Body.String())
				}
			}
			if exchanges.Load() != 0 {
				t.Fatal("exchanged for another member")
			}
			state := f.connStart(t, p, nil, f.alice.email)
			w := f.connCallback(p, nil, f.alice.email, state)
			if !strings.Contains(w.Body.String(), "connection complete") || saves(f.alice, p.savePath) != 1 {
				t.Errorf("normal flow: %s", w.Body.String())
			}
		})
	}
}

func TestConnectionCallbackAuthDev(t *testing.T) {
	for _, p := range connProviders {
		t.Run(p.name, func(t *testing.T) {
			f := newMCPClientFixture(t)
			connSeedApps(t, f)
			f.cfg.mgr.authMode = "dev"
			f.cfg.mgr.devUser = "dev"
			connTokenServer(t)
			// The one fixed user is both starter and caller; give it a workspace.
			ident, err := f.cfg.mgr.upsertIdentity(context.Background(), "", "dev", "")
			if err != nil {
				t.Fatal(err)
			}
			ms, _ := f.st.ListMemberships(context.Background(), f.alice.ident.ID)
			mem, err := f.st.EnsureMembership(context.Background(), ident.ID, ms[0].TenantID, "member")
			if err != nil {
				t.Fatal(err)
			}
			ws := store.Workspace{ID: "W-dev", TenantID: ms[0].TenantID, MembershipID: mem.ID, ContainerName: "af-ws-dev",
				DataDir: "/srv/dev", AgentPort: "7731", AgentToken: "tok", State: "running", CreatedAt: store.NowTS()}
			if err := f.st.CreateWorkspace(context.Background(), ws); err != nil {
				t.Fatal(err)
			}
			f.cfg.mgr.rts[mem.ID] = cachedRT{rt: stubRuntime{endpoint: f.alice.agent.Server.URL, token: "tok"}, ws: ws}
			state := f.connStart(t, p, nil, "")
			w := f.connCallback(p, nil, "", state)
			if !strings.Contains(w.Body.String(), "connection complete") || saves(f.alice, p.savePath) != 1 {
				t.Errorf("dev flow: %s", w.Body.String())
			}
		})
	}
}

func TestOAuthCallbackTextHasSessionMismatch(t *testing.T) {
	for _, lang := range []string{"en", "ja"} {
		if oauthCallbackText(lang, "Jira").sessionMismatch == "" {
			t.Errorf("%s: sessionMismatch is empty", lang)
		}
	}
}

// A session-less callback stops at authGate with the state untouched, so the member can sign
// in and finish: the login redirect resumes the same URL.
func TestConnectionCallbackWithoutSessionKeepsTheState(t *testing.T) {
	for _, p := range connProviders {
		t.Run(p.name, func(t *testing.T) {
			f := newMCPClientFixture(t)
			connSeedApps(t, f)
			exchanges := connTokenServer(t)
			state := f.connStart(t, p, f.alice, "")
			if w := f.connCallback(p, nil, "", state); w.Code != http.StatusFound {
				t.Fatalf("status %d", w.Code)
			}
			if exchanges.Load() != 0 || saves(f.alice, p.savePath) != 0 {
				t.Fatal("stored without a session")
			}
			w := f.connCallback(p, f.alice.session, "", state)
			if !strings.Contains(w.Body.String(), "connection complete") {
				t.Errorf("resumed flow: %s", w.Body.String())
			}
		})
	}
}

// The recorded membership's tenant rules are checked against the session and address that
// reach the callback, not the ones at start: a rule changed in between, or a different
// sign-in method or network, is refused before anything is exchanged.
func TestConnectionCallbackAppliesTheTenantRules(t *testing.T) {
	for _, p := range connProviders {
		t.Run(p.name, func(t *testing.T) {
			f := newMCPClientFixture(t)
			connSeedApps(t, f)
			exchanges := connTokenServer(t)
			ctx := context.Background()
			ms, _ := f.st.ListMemberships(ctx, f.alice.ident.ID)
			tid := ms[0].TenantID

			// Network rule.
			if err := f.st.SetTenantAllowedCIDRs(ctx, tid, "203.0.113.0/24"); err != nil {
				t.Fatal(err)
			}
			f.cfg.mgr.tenantLogin.invalidate()
			state := f.connStart(t, p, f.alice, "")
			w := f.connCallbackFrom(p, f.alice.session, "", state, "198.51.100.7:4444")
			if strings.Contains(w.Body.String(), "connection complete") || exchanges.Load() != 0 || saves(f.alice, p.savePath) != 0 {
				t.Fatalf("outside the network rule: %s", w.Body.String())
			}
			state = f.connStart(t, p, f.alice, "")
			w = f.connCallbackFrom(p, f.alice.session, "", state, "203.0.113.9:4444")
			if !strings.Contains(w.Body.String(), "connection complete") {
				t.Fatalf("inside the network rule: %s", w.Body.String())
			}
			if err := f.st.SetTenantAllowedCIDRs(ctx, tid, ""); err != nil {
				t.Fatal(err)
			}

			// Sign-in method rule, changed after the flow started.
			before := exchanges.Load()
			state = f.connStart(t, p, f.alice, "")
			if err := f.st.SetTenantLogin(ctx, tid, "some-other-idp", "", "", ""); err != nil {
				t.Fatal(err)
			}
			f.cfg.mgr.tenantLogin.invalidate()
			w = f.connCallback(p, f.alice.session, "", state)
			if strings.Contains(w.Body.String(), "connection complete") || exchanges.Load() != before {
				t.Fatalf("wrong sign-in method: %s", w.Body.String())
			}
			if err := f.st.SetTenantLogin(ctx, tid, "google", "", "", ""); err != nil {
				t.Fatal(err)
			}
			f.cfg.mgr.tenantLogin.invalidate()
			state = f.connStart(t, p, f.alice, "")
			w = f.connCallback(p, f.alice.session, "", state)
			if !strings.Contains(w.Body.String(), "connection complete") {
				t.Fatalf("allowed sign-in method: %s", w.Body.String())
			}
		})
	}
}

// The GitHub device flow from start to the stored token, through the handlers: only the member who
// started it may poll it, and the token goes to that member's workspace.
func TestGitHubDeviceFlowStoresInTheStartersWorkspace(t *testing.T) {
	f := newMCPClientFixture(t)
	ctx := context.Background()
	ms, err := f.st.ListMemberships(ctx, f.alice.ident.ID)
	if err != nil || len(ms) == 0 {
		t.Fatal(err)
	}
	if err := f.st.PutTenantGitOAuth(ctx, store.TenantGitOAuth{
		ID: store.NewID(), TenantID: ms[0].TenantID, Provider: gitOAuthGitHub, ClientID: "Ov23acme",
		Source: githubapp.SourceCustom, AppType: githubapp.TypeOAuthApp, AppTypeBy: githubapp.TypeByProbe,
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	var grants atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "Ov23acme" {
			t.Errorf("client_id = %q", r.Form.Get("client_id"))
		}
		if r.URL.Path == "/code" {
			_, _ = w.Write([]byte(`{"device_code":"dc","user_code":"UC","verification_uri":"https://github.com/login/device","expires_in":899,"interval":5}`))
			return
		}
		grants.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"gho_x"}`))
	}))
	t.Cleanup(gh.Close)
	oldC, oldT := githubapp.DeviceCodeURL, githubapp.AccessTokenURL
	githubapp.DeviceCodeURL, githubapp.AccessTokenURL = gh.URL+"/code", gh.URL+"/token"
	t.Cleanup(func() { githubapp.DeviceCodeURL, githubapp.AccessTokenURL = oldC, oldT })

	call := func(h http.HandlerFunc, m *mcpClientMember, body string) (int, map[string]any) {
		r := httptest.NewRequest(http.MethodPost, "/api/connections/git/github/oauth", strings.NewReader(body))
		w := httptest.NewRecorder()
		if m != nil {
			r = f.asMember(r, m)
		}
		h(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	conn := f.cfg.connections()
	if code, _ := call(conn.handleGithubDeviceStart, nil, ""); code != http.StatusUnauthorized {
		t.Errorf("start without a member answered %d", code)
	}
	code, out := call(conn.handleGithubDeviceStart, f.alice, "")
	id, _ := out["flow_id"].(string)
	if code != http.StatusOK || id == "" || out["user_code"] != "UC" {
		t.Fatalf("start: %d %v", code, out)
	}
	const save = "/connections/git/github.com"
	poll := `{"flow_id":"` + id + `"}`
	if code, _ := call(conn.handleGithubDevicePoll, f.bob, poll); code != http.StatusNotFound || grants.Load() != 0 {
		t.Errorf("another member's poll: %d, %d grants", code, grants.Load())
	}
	if code, out := call(conn.handleGithubDevicePoll, f.alice, poll); code != http.StatusOK || out["connected"] != true {
		t.Fatalf("poll: %d %v", code, out)
	}
	if saves(f.alice, save) != 1 || saves(f.bob, save) != 0 {
		t.Errorf("alice=%d bob=%d", saves(f.alice, save), saves(f.bob, save))
	}
	if code, _ := call(conn.handleGithubDevicePoll, f.alice, poll); code != http.StatusNotFound {
		t.Errorf("a finished flow stayed usable: %d", code)
	}
}
