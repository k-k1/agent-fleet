package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp"
	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp/githubapptest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Issue #1667: a tenant's GitHub button talks to a built-in app or its own, and the kind
// of its own app (OAuth App / GitHub App) is detected rather than asked for.

// stubGitHubProbe replaces the save-time probe so no test reaches github.com.
func stubGitHubProbe(t *testing.T, f func(string) (string, string, *githubapp.ProbeError)) {
	t.Helper()
	prev := githubapp.ProbeType
	githubapp.ProbeType = f
	t.Cleanup(func() { githubapp.ProbeType = prev })
}

// withBuiltinGitHubApps compiles in both built-in apps for the duration of a test.
func withBuiltinGitHubApps(t *testing.T) {
	t.Helper()
	setBuiltinGitHubApps(t, "Ov23builtin", "Iv23builtin", "af-builtin")
}

// setBuiltinGitHubApps pins the built-in apps, so a test does not depend on which ones the
// build carries.
func setBuiltinGitHubApps(t *testing.T, oauthID, appID, appSlug string) {
	t.Helper()
	o, a, s := builtinGitHubOAuthClientID, builtinGitHubAppClientID, builtinGitHubAppSlug
	builtinGitHubOAuthClientID, builtinGitHubAppClientID, builtinGitHubAppSlug = oauthID, appID, appSlug
	t.Cleanup(func() { builtinGitHubOAuthClientID, builtinGitHubAppClientID, builtinGitHubAppSlug = o, a, s })
}

// fakeDeviceCodeEndpoint points the probe at githubapptest.DeviceCodes.
func fakeDeviceCodeEndpoint(t *testing.T) {
	t.Helper()
	srv := githubapptest.DeviceCodes(t, "af_app_type_probe")
	prev := githubapp.DeviceCodeURL
	githubapp.DeviceCodeURL = srv.URL
	t.Cleanup(func() { githubapp.DeviceCodeURL = prev })
}

func TestGitHubSaveRecordsTheDetectedKindAndRefusesWhatCannotWork(t *testing.T) {
	ctx := context.Background()
	st, _, api := gitOAuthEnv(t)
	tn := seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")
	fakeDeviceCodeEndpoint(t)
	stubGitHubProbe(t, ghProbeAppTypeReal)

	put := func(body string) *httptest.ResponseRecorder {
		return gitOAuthCall(api, http.MethodPut, "sub", "github", "admin@sub.co.jp", body)
	}
	if w := put(`{"client_id":"github-app","install_url":"https://github.com/apps/acme-af/installations/new"}`); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	row, _, _ := st.GetTenantGitOAuth(ctx, tn.ID, gitOAuthGitHub)
	if row.Source != githubapp.SourceCustom || row.AppType != githubapp.TypeGitHubApp || row.AppTypeBy != githubapp.TypeByProbe ||
		row.InstallURL != "https://github.com/apps/acme-af" {
		t.Fatalf("row = %+v", row)
	}
	// An OAuth App has nothing to install; the URL left over from the GitHub App goes.
	if w := put(`{"client_id":"oauth-app","install_url":"https://github.com/apps/acme-af"}`); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	row, _, _ = st.GetTenantGitOAuth(ctx, tn.ID, gitOAuthGitHub)
	if row.AppType != githubapp.TypeOAuthApp || row.InstallURL != "" {
		t.Fatalf("row = %+v", row)
	}
	for body, code := range map[string]string{
		`{"client_id":"nobody"}`:         "github_client_not_found",
		`{"client_id":"no-device-flow"}`: "device_flow_disabled",
		`{"client_id":"github-app","install_url":"https://evil.example/apps/x"}`: "bad_install_url",
		`{"source":"whatever"}`:      "bad_source",
		`{"source":"builtin_oauth"}`: "builtin_unavailable",
	} {
		if w := put(body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), code) {
			t.Errorf("%s: want %s, got %d %s", body, code, w.Code, w.Body.String())
		}
	}
	// A refused save leaves the previous app in place.
	row, _, _ = st.GetTenantGitOAuth(ctx, tn.ID, gitOAuthGitHub)
	if row.ClientID != "oauth-app" {
		t.Fatalf("a refused save changed the row: %+v", row)
	}
}

// ghProbeAppTypeReal is the production probe, captured before any test stubs it.
var ghProbeAppTypeReal = githubapp.ProbeType

func TestGitHubBuiltinSourcesResolveFromTheBinary(t *testing.T) {
	ctx := context.Background()
	st, mgr, api := gitOAuthEnv(t)
	withBuiltinGitHubApps(t)
	tn := seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")

	if w := gitOAuthCall(api, http.MethodPut, "sub", "github", "admin@sub.co.jp",
		`{"source":"builtin_app","client_id":"ignored"}`); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	row, _, _ := st.GetTenantGitOAuth(ctx, tn.ID, gitOAuthGitHub)
	if row.ClientID != "" || row.Source != githubapp.SourceBuiltinApp {
		t.Fatalf("a built-in row must not copy the client_id: %+v", row)
	}
	app, ok, err := mgr.githubOAuthApp(ctx, tn.ID)
	if err != nil || !ok || app.ClientID != "Iv23builtin" || app.Type != githubapp.TypeGitHubApp ||
		app.InstallURL != "https://github.com/apps/af-builtin/installations/new" {
		t.Fatalf("resolve = %+v ok=%v err=%v", app, ok, err)
	}

	// The operator's switch takes the built-in apps away even from a tenant that chose one.
	mgr.githubBuiltinOff = true
	if _, ok, _ := mgr.githubOAuthApp(ctx, tn.ID); ok {
		t.Fatal("a built-in app resolved with AF_GITHUB_BUILTIN_APPS=off")
	}
	w := gitOAuthCall(api, http.MethodGet, "sub", "", "admin@sub.co.jp", "")
	var listed struct {
		Providers []gitOAuthBody `json:"providers"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &listed)
	for _, p := range listed.Providers {
		if p.Provider == gitOAuthGitHub &&
			(p.Source != githubapp.SourceBuiltinApp || p.Builtin == nil || !p.Builtin.OffByOperator || p.Builtin.GitHubApp) {
			t.Fatalf("github card must show the choice and why it does not work: %+v %+v", p, p.Builtin)
		}
	}
	if w := gitOAuthCall(api, http.MethodPut, "sub", "github", "admin@sub.co.jp",
		`{"source":"builtin_oauth"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("saving a switched-off built-in app: want 400, got %d %s", w.Code, w.Body.String())
	}
}

// The deployment's default tenant starts on the built-in OAuth App; every other tenant,
// and a default tenant that chose "none", has no GitHub button until somebody picks one.
func TestGitHubDefaultIsTheBuiltinOAuthAppForTheDefaultTenantOnly(t *testing.T) {
	ctx := context.Background()
	st, mgr, _ := gitOAuthEnv(t)
	dt, err := st.EnsureDefaultTenant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mgr.defaultTenantID = dt.ID
	other := seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")

	if _, ok, _ := mgr.githubOAuthApp(ctx, dt.ID); ok {
		t.Fatal("a build without built-in apps must not offer a default")
	}
	withBuiltinGitHubApps(t)
	app, ok, _ := mgr.githubOAuthApp(ctx, dt.ID)
	if !ok || !app.Default || app.Source != githubapp.SourceBuiltinOAuth || app.ClientID != "Ov23builtin" {
		t.Fatalf("default tenant = %+v ok=%v", app, ok)
	}
	if app, ok, _ := mgr.githubOAuthApp(ctx, other.ID); ok || app.Source != githubapp.SourceNone {
		t.Fatalf("another tenant = %+v ok=%v", app, ok)
	}

	if err := st.PutTenantGitOAuth(ctx, store.TenantGitOAuth{
		ID: store.NewID(), TenantID: dt.ID, Provider: gitOAuthGitHub, Source: githubapp.SourceNone,
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := mgr.githubOAuthApp(ctx, dt.ID); ok {
		t.Fatal(`"none" must override the default`)
	}
}

func TestAfterGithubGrantCorrectsTheTypeAndReportsWhatTheMemberMustDo(t *testing.T) {
	ctx := context.Background()
	st, mgr, _ := gitOAuthEnv(t)
	tn := seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")
	// Saved while GitHub was unreachable: guessed GitHub App from the prefix.
	if err := st.PutTenantGitOAuth(ctx, store.TenantGitOAuth{
		ID: store.NewID(), TenantID: tn.ID, Provider: gitOAuthGitHub, ClientID: "Iv23guess",
		Source: githubapp.SourceCustom, AppType: githubapp.TypeGitHubApp, AppTypeBy: githubapp.TypeByPrefix,
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	app, _, _ := mgr.githubOAuthApp(ctx, tn.ID)
	flow := &ghDeviceFlow{tenantID: tn.ID, clientID: "Iv23guess", app: app}

	out := config{mgr: mgr}.connections().afterGithubGrant(ctx, flow, "gho_abc", false)
	row, _, _ := st.GetTenantGitOAuth(ctx, tn.ID, gitOAuthGitHub)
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
	out = config{mgr: mgr}.connections().afterGithubGrant(ctx, flow, "ghu_abc", true)
	if out["not_installed"] != true || out["token_expires"] != true ||
		out["install_url"] != "https://github.com/apps/acme/installations/new" {
		t.Fatalf("got %v", out)
	}
	// The row is compared as it is now, not as the flow saw it at start.
	row, _, _ = st.GetTenantGitOAuth(ctx, tn.ID, gitOAuthGitHub)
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

func TestSetTenantGitOAuthAppTypeOnlyTouchesTheSameClientID(t *testing.T) {
	ctx := context.Background()
	st, _, _ := gitOAuthEnv(t)
	tn := seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")
	if err := st.PutTenantGitOAuth(ctx, store.TenantGitOAuth{
		ID: store.NewID(), TenantID: tn.ID, Provider: gitOAuthGitHub, ClientID: "new-app",
		Source: githubapp.SourceCustom, AppType: githubapp.TypeOAuthApp, AppTypeBy: githubapp.TypeByProbe,
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetTenantGitOAuthAppType(ctx, tn.ID, gitOAuthGitHub, "old-app", githubapp.TypeGitHubApp, githubapp.TypeByToken); err != nil {
		t.Fatal(err)
	}
	row, _, _ := st.GetTenantGitOAuth(ctx, tn.ID, gitOAuthGitHub)
	if row.AppType != githubapp.TypeOAuthApp {
		t.Fatalf("a token from the previous app rewrote the new app's type: %+v", row)
	}
}

func TestGitHubAvailabilityCarriesTheInstallLinkForAGitHubApp(t *testing.T) {
	ctx := context.Background()
	st, _, api := gitOAuthEnv(t)
	tn := seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")
	member, _ := st.UpsertIdentity(ctx, "user@sub.co.jp", "user-sub-co-jp", "")
	if _, err := st.EnsureMembership(ctx, member.ID, tn.ID, "member"); err != nil {
		t.Fatal(err)
	}
	if w := gitOAuthCall(api, http.MethodPut, "sub", "github", "admin@sub.co.jp",
		`{"client_id":"Iv23app","install_url":"https://github.com/apps/acme"}`); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	r := httptest.NewRequest(http.MethodGet, "/api/git-oauth", nil)
	r.Header.Set("X-Forwarded-Email", "user@sub.co.jp")
	r.Header.Set("X-AF-Tenant", "sub")
	w := httptest.NewRecorder()
	api.withMembership(api.availability)(w, r)
	var out map[string]map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	gh := out[gitOAuthGitHub]
	if gh["configured"] != true || gh["app_type"] != githubapp.TypeGitHubApp ||
		gh["install_url"] != "https://github.com/apps/acme/installations/new" {
		t.Fatalf("availability = %v", out)
	}
}

// The token is stored before these checks run, so a member who closes the tab while GitHub
// is being asked about installations must still leave the audit row behind.
func TestAfterGithubGrantAuditsEvenWhenTheRequestIsGone(t *testing.T) {
	st, mgr, _ := gitOAuthEnv(t)
	tn := seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")
	prev := githubapp.HasInstallation
	githubapp.HasInstallation = func(ctx context.Context, _ string) (bool, bool) { return false, ctx.Err() == nil }
	t.Cleanup(func() { githubapp.HasInstallation = prev })

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the browser went away
	flow := &ghDeviceFlow{tenantID: tn.ID, clientID: "Iv23app",
		app: githubapp.App{Source: githubapp.SourceBuiltinApp, ClientID: "Iv23app", Type: githubapp.TypeGitHubApp}}
	out := config{mgr: mgr}.connections().afterGithubGrant(ctx, flow, "ghu_abc", false)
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
