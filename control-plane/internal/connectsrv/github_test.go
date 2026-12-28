package connectsrv

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

// The pair the device flow grants reaches the member's Agent whole: the refresh token and
// its lifetimes next to the access token, plus the app's client id — and nothing else. In
// particular there is no client_secret to send: GitHub's refresh grant for a device-flow
// token takes none, and the CP never holds one for this flow.
func TestPutGithubTokenSendsTheRefreshPairAndClientID(t *testing.T) {
	var got map[string]any
	var auth, method, path string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, auth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = w.Write([]byte(`{"connected":true,"renewable":true}`))
	}))
	defer agent.Close()

	renewable, aerr := putGithubToken(http.DefaultClient, agent.URL, "fake-agent-token", "fake-client-id", ghTokenPair{
		Access: "fake-access", Refresh: "fake-refresh", ExpiresIn: 28800, RefreshExpiresIn: 15811200,
	})
	if aerr != nil || !renewable {
		t.Fatalf("renewable=%v err=%v", renewable, aerr)
	}
	if method != "PUT" || path != "/connections/git/github.com" || auth != "Bearer fake-agent-token" {
		t.Fatalf("request: %s %s auth=%q", method, path, auth)
	}
	want := map[string]any{
		"token": "fake-access", "refresh_token": "fake-refresh", "client_id": "fake-client-id",
		"expires_in": float64(28800), "refresh_token_expires_in": float64(15811200),
	}
	if len(got) != len(want) {
		t.Fatalf("body fields: %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("body[%s] = %v, want %v", k, got[k], v)
		}
	}
}

// A token with no refresh token (a PAT-like OAuth App token, or an app that does not expire
// its tokens) is sent exactly as before.
func TestPutGithubTokenWithoutARefreshTokenIsUnchanged(t *testing.T) {
	var got map[string]any
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = w.Write([]byte(`{"connected":true}`))
	}))
	defer agent.Close()
	renewable, aerr := putGithubToken(http.DefaultClient, agent.URL, "", "fake-client-id", ghTokenPair{Access: "fake-access"})
	if aerr != nil || renewable {
		t.Fatalf("renewable=%v err=%v", renewable, aerr)
	}
	if len(got) != 1 || got["token"] != "fake-access" {
		t.Fatalf("body: %v", got)
	}
}

// An Agent from before renewal stores the access token and ignores the rest; its answer
// has no "renewable", which is what keeps the Console's "this will expire" warning alive.
func TestPutGithubTokenToAnOlderAgentIsNotRenewable(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"connected":true,"host":"github.com","username":"x-access-token"}`))
	}))
	defer agent.Close()
	renewable, aerr := putGithubToken(http.DefaultClient, agent.URL, "", "fake-client-id", ghTokenPair{Access: "a", Refresh: "r", ExpiresIn: 1})
	if aerr != nil || renewable {
		t.Fatalf("renewable=%v err=%v", renewable, aerr)
	}
}

func TestPutGithubTokenErrorsCarryNoToken(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "store is read-only", http.StatusInternalServerError)
	}))
	defer agent.Close()
	_, aerr := putGithubToken(http.DefaultClient, agent.URL, "", "fake-client-id", ghTokenPair{Access: "fake-access", Refresh: "fake-refresh"})
	if aerr == nil || strings.Contains(aerr.Message, "fake-access") || strings.Contains(aerr.Message, "fake-refresh") {
		t.Fatalf("err=%+v", aerr)
	}
}

// storeOnly is a Control Plane that has a store and nothing else.
type storeOnly struct {
	CP
	st store.Store
}

func (c storeOnly) Store() store.Store { return c.st }

func storeAPI(t *testing.T) (*store.SQL, API) {
	t.Helper()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, New(storeOnly{st: st})
}

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

func TestAfterGithubGrantCorrectsTheTypeAndReportsWhatTheMemberMustDo(t *testing.T) {
	ctx := context.Background()
	st, api := storeAPI(t)
	tn, err := st.CreateTenant(context.Background(), "sub", "sub")
	if err != nil {
		t.Fatal(err)
	}
	// Saved while GitHub was unreachable: guessed GitHub App from the prefix.
	if err := st.PutTenantGitOAuth(ctx, store.TenantGitOAuth{
		ID: store.NewID(), TenantID: tn.ID, Provider: GitHub, ClientID: "Iv23guess",
		Source: githubapp.SourceCustom, AppType: githubapp.TypeGitHubApp, AppTypeBy: githubapp.TypeByPrefix,
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	app := githubapp.App{Source: githubapp.SourceCustom, ClientID: "Iv23guess", Type: githubapp.TypeGitHubApp, TypeBy: githubapp.TypeByPrefix}
	flow := &ghDeviceFlow{tenantID: tn.ID, clientID: "Iv23guess", app: app}

	out := api.afterGithubGrant(ctx, flow, "gho_abc", false)
	row, _, _ := st.GetTenantGitOAuth(ctx, tn.ID, GitHub)
	if row.AppType != githubapp.TypeOAuthApp || row.AppTypeBy != githubapp.TypeByToken {
		t.Fatalf("the token's prefix must correct the guess: %+v", row)
	}
	if out["not_installed"] != nil || out["token_expires"] != nil {
		t.Fatalf("an OAuth App token has nothing to warn about: %v", out)
	}

	// A GitHub App installed nowhere, with token expiration on.
	prev := githubapp.HasInstallation
	githubapp.HasInstallation = func(context.Context, string) (bool, bool) { return false, true }
	t.Cleanup(func() { githubapp.HasInstallation = prev })
	flow.app = githubapp.App{Source: githubapp.SourceCustom, ClientID: "Iv23guess", Type: githubapp.TypeGitHubApp,
		TypeBy: githubapp.TypeByToken, InstallURL: "https://github.com/apps/acme/installations/new"}
	out = api.afterGithubGrant(ctx, flow, "ghu_abc", true)
	if out["not_installed"] != true || out["token_expires"] != true ||
		out["install_url"] != "https://github.com/apps/acme/installations/new" {
		t.Fatalf("got %v", out)
	}
	// The row is compared as it is now, not as the flow saw it at start.
	row, _, _ = st.GetTenantGitOAuth(ctx, tn.ID, GitHub)
	if row.AppType != githubapp.TypeGitHubApp {
		t.Fatalf("a ghu_ token must record github_app: %+v", row)
	}

	audits, _ := st.ListAuditByTenant(ctx, tn.ID, 10)
	found := false
	for _, a := range audits {
		if a.Action == "git_oauth.github_connect" && strings.Contains(a.Detail, "client_id=Iv23guess") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no connect audit row: %+v", audits)
	}
}

// The token is stored before these checks run, so a member who closes the tab while GitHub
// is being asked about installations must still leave the audit row behind.
func TestAfterGithubGrantAuditsEvenWhenTheRequestIsGone(t *testing.T) {
	st, api := storeAPI(t)
	tn, err := st.CreateTenant(context.Background(), "sub", "sub")
	if err != nil {
		t.Fatal(err)
	}
	prev := githubapp.HasInstallation
	githubapp.HasInstallation = func(ctx context.Context, _ string) (bool, bool) { return false, ctx.Err() == nil }
	t.Cleanup(func() { githubapp.HasInstallation = prev })

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the browser went away
	flow := &ghDeviceFlow{tenantID: tn.ID, clientID: "Iv23app",
		app: githubapp.App{Source: githubapp.SourceBuiltinApp, ClientID: "Iv23app", Type: githubapp.TypeGitHubApp}}
	out := api.afterGithubGrant(ctx, flow, "ghu_abc", false)
	if out["not_installed"] != nil {
		t.Fatalf("an unanswered installation check must say nothing: %v", out)
	}
	audits, _ := st.ListAuditByTenant(context.Background(), tn.ID, 10)
	for _, a := range audits {
		if a.Action == "git_oauth.github_connect" {
			return
		}
	}
	t.Fatalf("no connect audit row after the request was cancelled: %+v", audits)
}
