package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/teamsauth"
	"github.com/k-k1/agent-fleet/control-plane/internal/teamssignin"
)

// ADR 0154 decision 4, Control Plane half. What is pinned: the secret and the endpoint come from
// the tenant's app and nothing in a request moves them, the ID token is checked before an account
// is named, the browser must be the member who started, and no redirect or audit row carries a code
// or a token.

const (
	teamsTestDir    = "1a1b1c1d-2222-3333-4444-5555555555ef"
	teamsTestClient = "teams-client"
)

// fakeEntra stands in for the directory's token and key endpoints.
type fakeEntra struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	forms  []url.Values
	paths  []string
	status int
	body   string
	// claims edits the ID token before it is signed.
	claims func(m map[string]any)
	signer *rsa.PrivateKey
	nonce  string
}

// newFakeEntra replaces the package-wide login base, so its tests are not parallel.
func newFakeEntra(t *testing.T) *fakeEntra {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeEntra{key: key, signer: key}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.paths = append(f.paths, r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/keys") {
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &f.key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
			return
		}
		_ = r.ParseForm()
		f.forms = append(f.forms, r.PostForm)
		if f.status != 0 {
			w.WriteHeader(f.status)
			_, _ = w.Write([]byte(f.body))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "synthetic-access", "refresh_token": "synthetic-refresh", "expires_in": 3599,
			"scope": "ChannelMessage.Read.All", "id_token": f.idToken(t),
		})
	}))
	old := teamsauth.LoginBase
	teamsauth.LoginBase = f.srv.URL
	t.Cleanup(func() { teamsauth.LoginBase = old; f.srv.Close() })
	return f
}

func (f *fakeEntra) idToken(t *testing.T) string {
	now := time.Now().Unix()
	m := map[string]any{
		"iss": f.srv.URL + "/" + teamsTestDir + "/v2.0", "aud": teamsTestClient, "iat": now, "nbf": now, "exp": now + 3600,
		"tid": teamsTestDir, "oid": "synthetic-oid", "nonce": f.nonce, "name": "Alice", "preferred_username": "alice@example.com",
	}
	if f.claims != nil {
		f.claims(m)
	}
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: f.signer}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(s).Claims(m).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func putTeamsApp(t *testing.T, f *mcpClientFixture, clientID, groups string) {
	t.Helper()
	now := store.NowTS()
	if err := f.st.PutTenantGitOAuth(context.Background(), store.TenantGitOAuth{
		ID: store.NewID(), TenantID: f.alice.mem.TenantID, Provider: gitOAuthTeams, ClientID: clientID,
		SecretEnc: "synthetic-app-secret", DirectoryID: teamsTestDir, ScopeGroups: groups, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *mcpClientFixture) teamsStart(t *testing.T, m *mcpClientMember) (*httptest.ResponseRecorder, url.Values) {
	t.Helper()
	m.agent.StartBody = `{"codeChallenge":"synthetic-challenge"}`
	r := f.asMember(httptest.NewRequest(http.MethodPost, "/api/connections/teams/oauth/start", nil), m)
	w := httptest.NewRecorder()
	newAgentProxyAPI(f.cfg.mgr).withResolved(onSignInWorkspace(f.cfg.teams().Start))(w, r)
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	u, _ := url.Parse(out.AuthorizeURL)
	if u == nil {
		return w, nil
	}
	return w, u.Query()
}

func (f *mcpClientFixture) teamsCallback(session *http.Cookie, query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, teamssignin.CallbackPath+"?"+query, nil)
	if session != nil {
		r.AddCookie(session)
	}
	w := httptest.NewRecorder()
	f.cfg.teams().Callback(w, r)
	return w
}

func (f *mcpClientFixture) teamsBridge(m *mcpClientMember, in teamssignin.TokenIn) *httptest.ResponseRecorder {
	b, _ := json.Marshal(in)
	r := httptest.NewRequest(http.MethodPost, "/internal/teams/oauth/token", strings.NewReader(string(b)))
	r.Header.Set("Authorization", "Bearer "+mintGitOAuthToken(gitOAuthSignKey(f.cfg.mgr.tokenSigningRoot()), m.mem.ID))
	w := httptest.NewRecorder()
	newGitOAuthBridgeAPI(f.cfg.mgr).withGitOAuthToken(f.cfg.teams().Token)(w, r)
	return w
}

func teamsErrCode(w *httptest.ResponseRecorder) string {
	var e agentsignin.Error
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	return e.Error.Code
}

func TestTeamsOAuthStartURL(t *testing.T) {
	newFakeEntra(t)
	f := newMCPClientFixture(t)
	if w, _ := f.teamsStart(t, f.alice); teamsErrCode(w) != "not_configured" {
		t.Fatalf("no app: %d %s", w.Code, w.Body.String())
	}
	putTeamsApp(t, f, teamsTestClient, "")
	w, q := f.teamsStart(t, f.alice)
	if w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	if !strings.HasPrefix(w.Body.String(), `{"authorize_url":"`+teamsauth.LoginBase+"/"+teamsTestDir+"/oauth2/v2.0/authorize?") {
		t.Errorf("authorize url = %s", w.Body.String())
	}
	if q.Get("code_challenge") != "synthetic-challenge" || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != teamsTestClient ||
		q.Get("redirect_uri") != "https://af.example.com/oauth2/teams/callback" || q.Get("nonce") != teamsauth.Nonce(q.Get("state")) {
		t.Errorf("query = %v", q)
	}
	sc := q.Get("scope")
	if strings.Contains(sc, "ChannelMessage.Send") || strings.Contains(sc, "Chat.") || !strings.Contains(sc, "ChannelMessage.Read.All") || !strings.Contains(sc, "offline_access") {
		t.Errorf("scope without posting = %q", sc)
	}
	putTeamsApp(t, f, teamsTestClient, scopeGroupTeamsPost)
	if _, q := f.teamsStart(t, f.alice); !strings.Contains(q.Get("scope"), "ChannelMessage.Send") {
		t.Errorf("scope with posting = %q", q.Get("scope"))
	}
	putTeamsApp(t, f, teamsTestClient, scopeGroupTeamsMentions)
	if _, q := f.teamsStart(t, f.alice); !strings.HasSuffix(q.Get("scope"), "/Chat.Read") || strings.Contains(q.Get("scope"), "ChannelMessage.Send") {
		t.Errorf("scope with the mention search = %q", q.Get("scope"))
	}
	if app, _, err := f.cfg.mgr.teamsApp(context.Background(), f.alice.mem.TenantID); err != nil || !app.Mentions || app.Post {
		t.Errorf("app = %+v, %v", app, err)
	}
	// Files go with a post only, so without posting the permission is not asked for.
	putTeamsApp(t, f, teamsTestClient, scopeGroupTeamsFiles)
	if _, q := f.teamsStart(t, f.alice); strings.Contains(q.Get("scope"), "Files.") {
		t.Errorf("scope with files but no posting = %q", q.Get("scope"))
	}
	putTeamsApp(t, f, teamsTestClient, scopeGroupTeamsPost+","+scopeGroupTeamsFiles)
	if _, q := f.teamsStart(t, f.alice); !strings.HasSuffix(q.Get("scope"), "/Files.ReadWrite.All") {
		t.Errorf("scope with files = %q", q.Get("scope"))
	}
	putTeamsApp(t, f, teamsTestClient, scopeGroupTeamsMentions+","+scopeGroupTeamsChats)
	if _, q := f.teamsStart(t, f.alice); strings.Count(q.Get("scope"), "/Chat.Read") != 1 || !strings.HasSuffix(q.Get("scope"), "/ChatMessage.Send") {
		t.Errorf("scope with chats = %q", q.Get("scope"))
	}
}

func TestTeamsOAuthCallback(t *testing.T) {
	newFakeEntra(t)
	f := newMCPClientFixture(t)
	putTeamsApp(t, f, teamsTestClient, "")
	begin := func() string { _, q := f.teamsStart(t, f.alice); return q.Get("state") }
	reason := func(w *httptest.ResponseRecorder) string {
		loc := mcpClientLocation(t, w)
		if s := loc.String(); strings.Contains(s, "synthetic-code") || !strings.HasPrefix(s, "/?teams_oauth=") && !strings.HasPrefix(s, "/?reason=") {
			t.Errorf("location = %s", s)
		}
		if o := loc.Query().Get("teams_oauth"); o != "failed" {
			return o
		}
		return loc.Query().Get("reason")
	}
	delivered := func(m *mcpClientMember) int {
		n := 0
		for _, c := range m.agent.CallsTo("/connections/teams/oauth/callback") {
			if c.Body["code"] != "" {
				n++
			}
		}
		return n
	}

	// Another member's browser, and none, are refused, and the state is spent by the attempt.
	for _, s := range []*http.Cookie{f.bob.session, nil} {
		st := begin()
		if got := reason(f.teamsCallback(s, "code=synthetic-code&state="+st)); got != "session" {
			t.Errorf("foreign browser: %q", got)
		}
		if got := reason(f.teamsCallback(f.alice.session, "code=synthetic-code&state="+st)); got != "state_unknown" {
			t.Errorf("spent state: %q", got)
		}
	}
	// An MCP sign-in's state does not finish a Teams one.
	f.alice.agent.StartBody = `{"authorizeUrl":"https://as.example.com/a","serverName":"hosted","issuer":"https://as.example.com","registration":"cimd"}`
	_, mcpState := f.start(t, f.alice, "")
	if got := reason(f.teamsCallback(f.alice.session, "code=synthetic-code&state="+mcpState)); got != "state_unknown" {
		t.Errorf("mcp state: %q", got)
	}
	// It was not spent by that, and a Teams state does nothing at the MCP callback, however spelled.
	if _, ok, _, _ := f.st.TakeMCPClientOAuthState(context.Background(), mcpState, time.Now().Unix()); !ok {
		t.Error("the Teams callback spent an MCP sign-in's state")
	}
	for _, spell := range []func(string) string{func(s string) string { return s },
		func(s string) string { return agentsignin.TeamsServerID + "/" + s }} {
		r := httptest.NewRequest(http.MethodGet, "/oauth2/mcp/callback?code=synthetic-code&state="+url.QueryEscape(spell(begin())), nil)
		r.AddCookie(f.alice.session)
		w := httptest.NewRecorder()
		newMCPSignIn(f.cfg).Callback(w, r)
		if got := mcpClientLocation(t, w).Query().Get("reason"); got != "state_unknown" {
			t.Errorf("teams state at the MCP callback: %q", got)
		}
	}
	for _, c := range f.alice.agent.CallsTo("/oauth/callback") {
		if c.Body["code"] != "" {
			t.Error("a Teams code reached the Agent's MCP callback")
		}
	}
	if got := reason(f.teamsCallback(f.alice.session, "error=access_denied&error_description=AADSTS65001:+x&state="+begin())); got != "admin_consent_required" {
		t.Errorf("no admin consent: %q", got)
	}
	st := begin()
	putTeamsApp(t, f, "another-client", "")
	if got := reason(f.teamsCallback(f.alice.session, "code=synthetic-code&state="+st)); got != "app_changed" {
		t.Errorf("app replaced meanwhile: %q", got)
	}
	putTeamsApp(t, f, teamsTestClient, "")
	if delivered(f.alice)+delivered(f.bob) != 0 {
		t.Fatal("a refused callback delivered the code")
	}
	last := f.alice.agent.CallsTo("/connections/teams/oauth/callback")
	if n := len(last); n == 0 || last[n-1].Body["state"] != st || last[n-1].Body["error"] != "abandoned" {
		t.Error("the Agent was not told to drop the refused sign-in")
	}
	// A disconnect ends the sign-in still open in a tab.
	st = begin()
	relayed := false
	w := httptest.NewRecorder()
	newAgentProxyAPI(f.cfg.mgr).withResolved(f.cfg.teamsDisconnect(func(http.ResponseWriter, *http.Request) { relayed = true }))(
		w, f.asMember(httptest.NewRequest(http.MethodDelete, "/api/connections/teams", nil), f.alice))
	if got := reason(f.teamsCallback(f.alice.session, "code=synthetic-code&state="+st)); got != "state_unknown" || !relayed {
		t.Errorf("after a disconnect: %q, relayed %v", got, relayed)
	}
	f.alice.agent.CallbackBody = `{"connected":false,"pending":{"signInId":"in-1","ready":true}}`
	if got := reason(f.teamsCallback(f.alice.session, "code=synthetic-code&state="+begin())); got != "ok" {
		t.Errorf("own browser: %q", got)
	}
	if delivered(f.alice) != 1 || delivered(f.bob) != 0 {
		t.Error("the code must reach the starting member's Agent once")
	}
	var n int
	_ = f.st.DB().QueryRow(`SELECT count(*) FROM audit_log WHERE action='teams.oauth' AND detail LIKE '%synthetic-%'`).Scan(&n)
	var done int
	_ = f.st.DB().QueryRow(`SELECT count(*) FROM audit_log WHERE action='teams.oauth' AND detail LIKE 'event=completed%'`).Scan(&done)
	if n != 0 || done != 1 {
		t.Errorf("audit: %d rows with a secret, %d completed", n, done)
	}
}

// The Control Plane puts a sign-in to use by itself, except one that would replace another account.
func TestTeamsSignInConnects(t *testing.T) {
	newFakeEntra(t)
	f := newMCPClientFixture(t)
	putTeamsApp(t, f, teamsTestClient, "")
	agent := f.alice.agent
	for _, c := range []struct {
		name, answer, want string
		status, asked      int
	}{
		{"nothing else in use", `{"pending":{"signInId":"in-1","ready":true}}`, "ok", 0, 1},
		{"another account in use", `{"connected":true,"pending":{"signInId":"in-1"}}`, teamssignin.AskAccount, 0, 0},
		{"an Agent that names no sign-in", `{"pending":{"ready":true}}`, teamssignin.AskAccount, 0, 0},
		{"refused by the Agent", `{"pending":{"signInId":"in-1","ready":true}}`, teamssignin.AskAccount, http.StatusForbidden, 1},
	} {
		_, q := f.teamsStart(t, f.alice)
		agent.CallbackBody, agent.ConfirmStatus = c.answer, c.status
		before := len(agent.CallsTo("/connections/teams/confirm"))
		w := f.teamsCallback(f.alice.session, "code=synthetic-code&state="+q.Get("state"))
		if got := mcpClientLocation(t, w).Query(); got.Get("teams_oauth") != c.want || got.Has("reason") {
			t.Errorf("%s: %v", c.name, got)
		}
		calls := agent.CallsTo("/connections/teams/confirm")[before:]
		if len(calls) != c.asked {
			t.Errorf("%s: %d confirmations", c.name, len(calls))
		}
		for _, call := range calls {
			if call.Raw != `{"signInId":"in-1"}` || call.Header.Get(memberOriginHeader) == "" {
				t.Errorf("%s: confirmation %s, signed %v", c.name, call.Raw, call.Header.Get(memberOriginHeader) != "")
			}
			parts := strings.Split(call.Header.Get(memberOriginHeader), ".")
			var mark memberOriginClaims
			if raw, err := base64.RawURLEncoding.DecodeString(parts[min(1, len(parts)-1)]); err != nil || json.Unmarshal(raw, &mark) != nil {
				t.Fatalf("%s: mark = %v", c.name, parts)
			}
			if mark.Membership != f.alice.mem.ID || mark.Subject != f.alice.ident.ID || mark.Workspace != "W-g-alice" ||
				mark.Method != http.MethodPost || mark.Path != "/connections/teams/confirm" {
				t.Errorf("%s: marked as %+v", c.name, mark)
			}
		}
	}
	// A browser that is not the member's connects nothing.
	_, q := f.teamsStart(t, f.alice)
	before := len(agent.CallsTo("/connections/teams/confirm"))
	f.teamsCallback(f.bob.session, "code=synthetic-code&state="+q.Get("state"))
	if len(agent.CallsTo("/connections/teams/confirm")) != before {
		t.Error("a foreign browser's callback connected the account")
	}
}

func TestTeamsTokenBridgeExchange(t *testing.T) {
	e := newFakeEntra(t)
	f := newMCPClientFixture(t)
	putTeamsApp(t, f, teamsTestClient, "")
	in := teamssignin.TokenIn{GrantType: "authorization_code", State: "s1", Code: "synthetic-code", CodeVerifier: "v",
		ClientID: "someone-elses", DirectoryID: "99999999-2222-3333-4444-555555555555"}
	e.nonce = teamsauth.Nonce("s1")
	w := f.teamsBridge(f.alice, in)
	if w.Code != http.StatusOK {
		t.Fatalf("exchange: %d %s", w.Code, w.Body.String())
	}
	var out teamssignin.TokenOut
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if out.AccessToken != "synthetic-access" || out.Account == nil || out.Account.ObjectID != "synthetic-oid" || out.ClientID != teamsTestClient || out.DirectoryID != teamsTestDir {
		t.Errorf("answer = %+v", out)
	}
	if s := w.Body.String(); strings.Contains(s, "synthetic-app-secret") || strings.Contains(s, "id_token") {
		t.Error("the answer carries the app secret or the ID token")
	}
	form := e.forms[0]
	if form.Get("client_secret") != "synthetic-app-secret" || form.Get("client_id") != teamsTestClient || form.Get("code_verifier") != "v" ||
		form.Get("redirect_uri") != "https://af.example.com/oauth2/teams/callback" || form.Has("resource") || e.paths[0] != "/"+teamsTestDir+"/oauth2/v2.0/token" {
		t.Errorf("form = %v path = %s", form, e.paths[0])
	}

	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(m map[string]any){
		"nonce":     func(m map[string]any) { m["nonce"] = teamsauth.Nonce("s2") },
		"issuer":    func(m map[string]any) { m["iss"] = "https://login.example.com/x/v2.0" },
		"audience":  func(m map[string]any) { m["aud"] = "another-app" },
		"audiences": func(m map[string]any) { m["aud"] = []string{teamsTestClient, "another-app"} },
		"azp":       func(m map[string]any) { m["azp"] = "another-app" },
		"expired":   func(m map[string]any) { m["exp"] = time.Now().Add(-time.Hour).Unix() },
		"no expiry": func(m map[string]any) { delete(m, "exp") },
		"directory": func(m map[string]any) { m["tid"] = "99999999-2222-3333-4444-555555555555" },
		"no object": func(m map[string]any) { delete(m, "oid") },
		"signature": nil,
	} {
		e.claims, e.signer = edit, e.key
		if edit == nil {
			e.signer = other
		}
		if w := f.teamsBridge(f.alice, in); teamsErrCode(w) != "id_token_invalid" || strings.Contains(w.Body.String(), "synthetic-access") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}

func TestTeamsTokenBridgeRenewal(t *testing.T) {
	e := newFakeEntra(t)
	f := newMCPClientFixture(t)
	in := teamssignin.TokenIn{GrantType: "refresh_token", RefreshToken: "synthetic-refresh-0", ClientID: teamsTestClient, DirectoryID: teamsTestDir}
	if w := f.teamsBridge(f.alice, in); teamsErrCode(w) != "not_configured" {
		t.Errorf("no app: %s", w.Body.String())
	}
	putTeamsApp(t, f, teamsTestClient, "")
	if w := f.teamsBridge(f.alice, in); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"refreshToken":"synthetic-refresh"`) {
		t.Errorf("renewal: %d %s", w.Code, w.Body.String())
	}
	stale := in
	stale.ClientID = "old-client"
	if w := f.teamsBridge(f.alice, stale); teamsErrCode(w) != "app_changed" {
		t.Errorf("old app's grant: %s", w.Body.String())
	}
	if len(e.forms) != 1 {
		t.Errorf("token requests = %d, want 1: a refused renewal must not send the refresh token", len(e.forms))
	}
	for _, c := range []struct {
		status     int
		body, want string
	}{
		{400, `{"error":"invalid_grant","error_codes":[700082]}`, "invalid_grant"},
		{400, `{"error":"invalid_grant","error_codes":[65001]}`, "admin_consent_required"},
		{401, `{"error":"invalid_client","error_codes":[7000222],"error_description":"synthetic-detail"}`, "app_credentials"},
		{503, `x`, "microsoft_error"},
		{200, `{}`, "microsoft_error"},
	} {
		e.status, e.body = c.status, c.body
		w := f.teamsBridge(f.alice, in)
		if teamsErrCode(w) != c.want || strings.Contains(w.Body.String(), "synthetic-detail") {
			t.Errorf("%s: %s", c.want, w.Body.String())
		}
		if strings.Contains(c.body, "700082") && !strings.Contains(w.Body.String(), `"aadsts":700082`) {
			t.Errorf("the refusal does not carry Entra's number: %s", w.Body.String())
		}
	}
	if err := f.st.DeleteTenantGitOAuth(context.Background(), f.alice.mem.TenantID, gitOAuthTeams); err != nil {
		t.Fatal(err)
	}
	n := len(e.forms)
	if w := f.teamsBridge(f.alice, in); teamsErrCode(w) != "not_configured" || len(e.forms) != n {
		t.Errorf("app removed: %s, %d requests", w.Body.String(), len(e.forms)-n)
	}
}

func TestTeamsAppNeedsADirectoryGUID(t *testing.T) {
	st, _, api := gitOAuthEnv(t)
	seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")
	save := func(dir string) *httptest.ResponseRecorder {
		return gitOAuthCall(api, http.MethodPut, "sub", "teams", "admin@sub.co.jp",
			`{"client_id":"c","client_secret":"synthetic-app-secret","scope_groups":["teams_post"],"directory_id":"`+dir+`"}`)
	}
	for _, bad := range []string{"", "common", "organizations", "example.com", teamsTestDir + "/x"} {
		if w := save(bad); teamsErrCode(w) != "bad_directory_id" {
			t.Errorf("%q: %d %s", bad, w.Code, w.Body.String())
		}
	}
	w := save(" " + strings.ToUpper(teamsTestDir) + " ")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"directory_id":"`+teamsTestDir+`"`) || strings.Contains(w.Body.String(), "synthetic-app-secret") {
		t.Errorf("save: %d %s", w.Code, w.Body.String())
	}
	put := func(client, dir, secret string) *httptest.ResponseRecorder {
		return gitOAuthCall(api, http.MethodPut, "sub", "teams", "admin@sub.co.jp",
			`{"client_id":"`+client+`","client_secret":"`+secret+`","directory_id":"`+dir+`"}`)
	}
	other := "99999999-2222-3333-4444-555555555555"
	if w := put("c", teamsTestDir, ""); w.Code != http.StatusOK {
		t.Errorf("same app, kept secret: %d %s", w.Code, w.Body.String())
	}
	for _, c := range [][2]string{{"c2", teamsTestDir}, {"c", other}} {
		if w := put(c[0], c[1], ""); teamsErrCode(w) != "secret_required" {
			t.Errorf("%v with the old app's secret: %d %s", c, w.Code, w.Body.String())
		}
	}
	if w := put("c2", other, "synthetic-new"); w.Code != http.StatusOK {
		t.Errorf("new app: %d %s", w.Code, w.Body.String())
	}
}

// Entra's word that the app's secret has expired is told to the tenant's administrators, once and
// whatever date was entered (#6966). Another refusal is not.
func TestTeamsSecretRefusedTellsAdministrators(t *testing.T) {
	entra := newFakeEntra(t)
	f := newMCPClientFixture(t)
	ctx := context.Background()
	ident, err := f.st.UpsertIdentity(ctx, "boss@example.com", "boss", "")
	if err != nil {
		t.Fatal(err)
	}
	boss, err := f.st.EnsureMembership(ctx, ident.ID, f.alice.mem.TenantID, "tenant_admin")
	if err != nil {
		t.Fatal(err)
	}
	now := store.NowTS()
	if err := f.st.PutTenantGitOAuth(ctx, store.TenantGitOAuth{
		ID: store.NewID(), TenantID: f.alice.mem.TenantID, Provider: gitOAuthTeams, ClientID: teamsTestClient, SecretEnc: "synthetic-app-secret",
		DirectoryID: teamsTestDir, SecretExpiresOn: "2099-01-01", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	notices := func(membershipID string) []store.Notification {
		t.Helper()
		ns, err := f.st.ListNotifications(ctx, membershipID, "0000", 100)
		if err != nil {
			t.Fatal(err)
		}
		return ns
	}
	renew := func() *httptest.ResponseRecorder {
		return f.teamsBridge(f.alice, teamssignin.TokenIn{GrantType: "refresh_token", RefreshToken: "synthetic-refresh", ClientID: teamsTestClient, DirectoryID: teamsTestDir})
	}

	entra.status, entra.body = http.StatusUnauthorized, `{"error":"invalid_client","error_codes":[7000215]}`
	if w := renew(); teamsErrCode(w) != "app_credentials" {
		t.Fatalf("a wrong secret: %d %s", w.Code, w.Body.String())
	}
	if ns := notices(boss.ID); len(ns) != 0 {
		t.Fatalf("a wrong secret was told as expired: %+v", ns)
	}

	entra.body = `{"error":"invalid_client","error_codes":[7000222]}`
	for range 2 {
		if w := renew(); teamsErrCode(w) != "app_credentials" {
			t.Fatalf("an expired secret: %d %s", w.Code, w.Body.String())
		}
	}
	ns := notices(boss.ID)
	if len(ns) != 1 || ns[0].Kind != "oauth-secret-expiry" || !strings.Contains(ns[0].Payload, `"state":"refused"`) {
		t.Fatalf("notices = %+v", ns)
	}
	if ns := notices(f.alice.mem.ID); len(ns) != 0 {
		t.Fatalf("a member was told: %+v", ns)
	}
}
