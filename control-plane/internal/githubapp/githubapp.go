// Package githubapp is what the Control Plane knows about a GitHub app from outside: which kind a
// client_id or a token belongs to, where the app is installed, and the bounded calls to GitHub that
// find out. It knows no tenant; which app a tenant uses is package main's githubOAuthApp.
package githubapp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/redirectpolicy"
)

// The GitHub endpoints are variables so tests can point them at a stub.
var (
	DeviceCodeURL  = "https://github.com/login/device/code"
	AccessTokenURL = "https://github.com/login/oauth/access_token"
)

// HTTPClient bounds the calls OUT to github.com. ★ Not for the CP→Agent leg:
// that one goes through agentHTTPClient, whose Transport carries the Cloud Map
// fallback (agent_dial.go) — using the default client there is what made the Bitbucket
// save fail with "no such host" for every workspace created after the CP task started.
var HTTPClient = redirectpolicy.Client(20 * time.Second)

// GitHub row sources (tenant_git_oauth.source).
const (
	SourceNone         = "none"
	SourceBuiltinOAuth = "builtin_oauth"
	SourceBuiltinApp   = "builtin_app"
	SourceCustom       = "custom"
)

// What kind of app a client_id belongs to, and how that was learnt.
const (
	TypeOAuthApp  = "oauth_app"
	TypeGitHubApp = "github_app"

	TypeByProbe  = "probe"  // GitHub answered at save time
	TypeByToken  = "token"  // a token minted through the app carried its prefix
	TypeByPrefix = "prefix" // guessed from the client_id; shown as an estimate
)

// probeScope is a scope GitHub does not have. Asking for it is how the probe tells the
// two kinds apart: an OAuth App validates scopes and refuses, a GitHub App ignores them.
const probeScope = "af_app_type_probe"

// apiBase is GitHub's REST API root (a variable so tests can point it at a stub).
var apiBase = "https://api.github.com"

// BuiltinOff reads AF_GITHUB_BUILTIN_APPS. Only an explicit "off" disables
// the built-in apps; an unrecognised value leaves them on rather than silently taking
// members' buttons away.
func BuiltinOff(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off", "false", "0", "no", "disabled":
		return true
	}
	return false
}

// App is the app a tenant's GitHub button resolves to.
type App struct {
	Source string
	// Default is true when the tenant has no row and Source is the deployment default.
	Default    bool
	ClientID   string
	Type       string // TypeOAuthApp / TypeGitHubApp / "" when unknown
	TypeBy     string
	InstallURL string // GitHub App only: where a member installs it
}

// githubAppPageRe is a GitHub App's public page, with or without the install suffix.
var githubAppPageRe = regexp.MustCompile(`^https://github\.com/apps/([A-Za-z0-9][A-Za-z0-9-]*)(/installations/new)?/?$`)

// NormalizeURL accepts what an administrator copies from GitHub — the app's
// public page or its install page — and returns the app page, or ok=false for anything
// else. Only github.com/apps/<slug> is accepted because the Console renders it as a link
// members click.
func NormalizeURL(raw string) (string, bool) {
	m := githubAppPageRe.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", false
	}
	return "https://github.com/apps/" + m[1], true
}

// InstallURL turns a stored app page into the page that installs it.
func InstallURL(appPage string) string {
	page, ok := NormalizeURL(appPage)
	if !ok {
		return ""
	}
	return page + "/installations/new"
}

// TypeFromToken reads the documented token prefixes: gho_ is an OAuth App's access
// token, ghu_ a GitHub App's user-to-server token.
func TypeFromToken(token string) string {
	switch {
	case strings.HasPrefix(token, "gho_"):
		return TypeOAuthApp
	case strings.HasPrefix(token, "ghu_"):
		return TypeGitHubApp
	}
	return ""
}

var legacyOAuthClientIDRe = regexp.MustCompile(`^[0-9a-f]{20}$`)

// TypeFromClientID guesses from the client_id's shape. GitHub does not document
// these prefixes, so this is used only when the probe could not reach GitHub, and the
// result is marked as an estimate.
func TypeFromClientID(id string) string {
	switch {
	case strings.HasPrefix(id, "Iv1.") || strings.HasPrefix(id, "Iv2"):
		return TypeGitHubApp
	case strings.HasPrefix(id, "Ov2") || legacyOAuthClientIDRe.MatchString(id):
		return TypeOAuthApp
	}
	return ""
}

// ProbeError is a probe answer the save has to refuse: the client_id is wrong, or the
// app cannot run the device flow at all.
type ProbeError struct{ Code, Msg string }

// ProbeType asks GitHub what kind of app clientID is, by starting a device flow
// with a scope that does not exist. An OAuth App answers invalid_scope without creating a
// device code; a GitHub App ignores scopes and hands one out, which then expires unused.
// A variable so tests do not reach github.com.
var ProbeType = func(clientID string) (appType, by string, perr *ProbeError) {
	var resp struct {
		DeviceCode string `json:"device_code"`
		Error      string `json:"error"`
	}
	err := PostForm(DeviceCodeURL, url.Values{"client_id": {clientID}, "scope": {probeScope}}, &resp)
	switch {
	case err != nil:
		// GitHub unreachable or an answer that is not JSON: an outbound-restricted CP must
		// still be able to save, so fall back to the guess.
		if t := TypeFromClientID(clientID); t != "" {
			return t, TypeByPrefix, nil
		}
		return "", "", nil
	case resp.Error == "invalid_scope":
		return TypeOAuthApp, TypeByProbe, nil
	case resp.DeviceCode != "":
		return TypeGitHubApp, TypeByProbe, nil
	case resp.Error == "Not Found" || resp.Error == "incorrect_client_credentials":
		return "", "", &ProbeError{"github_client_not_found", "GitHub does not know this client_id"}
	case resp.Error == "device_flow_disabled":
		return "", "", &ProbeError{"device_flow_disabled",
			"this app has Device flow disabled — enable it in the app's settings on GitHub"}
	}
	if t := TypeFromClientID(clientID); t != "" {
		return t, TypeByPrefix, nil
	}
	return "", "", nil
}

// HasInstallation reports whether a GitHub App user token can see at least one
// installation of its app. A GitHub App token reaches only repositories the app is
// installed on, so with none the connection looks fine and every clone fails.
// known=false means GitHub could not be asked; the caller then says nothing.
var HasInstallation = func(ctx context.Context, token string) (installed, known bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/user/installations?per_page=1", nil)
	if err != nil {
		return false, false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := HTTPClient.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, false
	}
	var out struct {
		TotalCount int `json:"total_count"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return false, false
	}
	return out.TotalCount > 0, true
}

// PostForm POSTs a urlencoded form and decodes a JSON response (GitHub returns
// form-encoded by default; Accept: application/json switches it to JSON).
func PostForm(endpoint string, form url.Values, out any) error {
	req, err := http.NewRequest("POST", endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
