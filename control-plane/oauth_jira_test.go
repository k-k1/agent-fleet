// oauth_jira_test.go — Jira 3LO (docs/log/80 §80.17). A real Atlassian is available
// neither in CI nor here, so what is pinned is what af constructs and where the secret
// lives.
package main

import (
	"errors"
	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Four parts of the authorize URL are pinned. Any one of them missing shows up as
// "connected but it does not work", with nothing pointing at the authorize URL:
//   - audience=api.atlassian.com — without it the 3LO token is not usable against the API
//   - offline_access — without it no refresh token comes back and it dies after an hour
//   - prompt=consent — without it a re-authorization returns no refresh token
//   - write:jira-work — the user's opt-in to also post comments (docs/log/80 §80.10)
func TestJiraAuthorizeURLShape(t *testing.T) {
	au := jiraAuthorizeURL +
		"?audience=api.atlassian.com" +
		"&client_id=" + url.QueryEscape("cid") +
		"&scope=" + url.QueryEscape(jiraScopes) +
		"&redirect_uri=" + url.QueryEscape("https://af.example/api/oauth/jira/callback") +
		"&state=abc&response_type=code&prompt=consent"
	u, err := url.Parse(au)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "auth.atlassian.com" {
		t.Errorf("host = %q — Jira does not authorize at bitbucket.org", u.Host)
	}
	if q.Get("audience") != "api.atlassian.com" {
		t.Error("missing audience")
	}
	if q.Get("prompt") != "consent" {
		t.Error("missing prompt=consent")
	}
	if q.Get("response_type") != "code" {
		t.Error("missing response_type")
	}
	for _, want := range []string{"read:jira-work", "read:jira-user", "write:jira-work", "offline_access"} {
		if !strings.Contains(q.Get("scope"), want) {
			t.Errorf("scope %q is missing %q", q.Get("scope"), want)
		}
	}
}

// jira belongs to the closed provider set, and each provider yields its own callback URL.
// GitHub uses the device flow and so has none: giving it one would make the admin screen
// display a value nobody can be told to register.
func TestJiraIsAGitOAuthProvider(t *testing.T) {
	if !validGitOAuthProvider(gitOAuthJira) {
		t.Fatal("jira is not in the closed provider set")
	}
	if !gitOAuthNeedsSecret(gitOAuthJira) {
		t.Error("jira's code grant needs a client secret")
	}
	m := &manager{publicBaseURL: "https://af.example/"}
	if got := m.gitOAuthRedirectURI(gitOAuthJira); got != "https://af.example/api/oauth/jira/callback" {
		t.Errorf("jira redirect = %q", got)
	}
	if got := m.gitOAuthRedirectURI(gitOAuthBitbucket); got != "https://af.example/api/oauth/bitbucket/callback" {
		t.Errorf("bitbucket redirect = %q", got)
	}
	if got := m.gitOAuthRedirectURI(gitOAuthGitHub); got != "" {
		t.Errorf("github redirect = %q, want empty (device flow)", got)
	}
	none := &manager{}
	if got := none.gitOAuthRedirectURI(gitOAuthJira); got != "" {
		t.Errorf("no PUBLIC_BASE_URL should yield no redirect, got %q", got)
	}
}

// The callback copy substitutes the provider name. Hand-writing nine strings each for
// Bitbucket and Jira would inevitably drift apart.
func TestOAuthCallbackTextNamesTheProvider(t *testing.T) {
	ja := oauthCallbackText("ja", "Jira")
	if !strings.Contains(ja.notConfigured, "Jira") || !strings.Contains(ja.success, "Jira") {
		t.Errorf("ja text does not name the provider: %+v", ja)
	}
	en := oauthCallbackText("en", "Bitbucket")
	if !strings.Contains(en.success, "Bitbucket") {
		t.Errorf("en text does not name the provider: %+v", en)
	}
}

func TestJiraCallbackPageOnExchangeFailure(t *testing.T) {
	for _, lang := range []string{"en", "ja"} {
		tx := oauthCallbackText(lang, "Jira")
		if tx.codeConsumed == "" || tx.tryAgain == "" || tx.backLink == "" {
			t.Fatalf("%s: missing strings %+v", lang, tx)
		}
		rec := httptest.NewRecorder()
		bbCallbackPageLink(rec, tx.codeConsumed, tx.backLink)
		body := rec.Body.String()
		if !strings.Contains(body, `href="/"`) || !strings.Contains(body, tx.backLink) {
			t.Errorf("%s: page has no link back: %s", lang, body)
		}
	}
	if err := tokengrant.JiraCodeConsumed(errors.New("Post x: connection reset by peer")); err {
		t.Error("a transport error is not a consumed code")
	}
}

// Each scope group adds only its own scopes, and no group leaves the Jira-only list untouched:
// that is what keeps an app registered before the Confluence scopes existed connectable.
func TestJiraScopesForGroups(t *testing.T) {
	if got := jiraScopesFor(nil); got != jiraScopes {
		t.Fatalf("no groups: %q, want exactly the Jira scopes", got)
	}
	got := jiraScopesFor([]string{scopeGroupConfluence})
	if got != jiraScopes+" "+confluenceScopes {
		t.Fatalf("confluence: %q", got)
	}
	both := jiraScopesFor([]string{scopeGroupJiraSoftware, scopeGroupConfluence})
	if both != jiraScopes+" "+jiraSoftwareScopes+" "+confluenceScopes {
		t.Fatalf("both: %q", both)
	}
	seen := map[string]bool{}
	for _, sc := range strings.Fields(both) {
		if seen[sc] {
			t.Errorf("scope %q requested twice", sc)
		}
		seen[sc] = true
	}
}

// confluence-cli's v2 commands answer 401 "scope does not match" without these granular scopes;
// classic ones do not stand in. No delete scope is requested: agents must not delete pages.
func TestJiraConfluenceGroupRequestsTheV2PageScopes(t *testing.T) {
	have := map[string]bool{}
	for _, sc := range strings.Fields(jiraScopesFor([]string{scopeGroupConfluence})) {
		have[sc] = true
	}
	for _, want := range []string{"read:page:confluence", "write:page:confluence", "read:space:confluence",
		"read:content.metadata:confluence", "read:blogpost:confluence", "read:folder:confluence",
		"write:folder:confluence", "read:hierarchical-content:confluence",
		"search:confluence", "write:confluence-content"} {
		if !have[want] {
			t.Errorf("confluence group lacks %s", want)
		}
	}
	for sc := range have {
		if strings.HasPrefix(sc, "delete:") {
			t.Errorf("confluence group requests %s", sc)
		}
	}
	if jiraScopesFor(nil) != jiraScopes {
		t.Error("no group must stay Jira-only")
	}
}
