package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Jira OAuth 2.0 (3LO) — docs/log/80 §80.17.
//
// Structurally this is the Bitbucket code grant again (oauth_bitbucket.go): the CP owns
// the public callback, mints the CSRF state, exchanges the code, and hands the tokens to
// the Agent; the tenant's client secret stays here and the member's tokens live in their
// workspace. Read that file first — only the differences are commented here.
//
// ⚠️ It is NOT the same OAuth app as Bitbucket, even though both are Atlassian. Bitbucket
// consumers live in a Bitbucket workspace and authorize at bitbucket.org; a Jira 3LO app
// lives on developer.atlassian.com and authorizes at auth.atlassian.com against a
// different scope namespace. A tenant registers two apps or neither.
//
// ⚠️ Three things differ from Bitbucket in ways that touch code:
//   - the token endpoint takes JSON with client_id/client_secret in the BODY (Bitbucket
//     uses form + Basic),
//   - `offline_access` must be requested or no refresh token comes back at all, and the
//     access token lives ~1h, so the refresh bridge is load-bearing rather than a nicety,
//   - the API is not reached at the site's own host: 3LO calls go to
//     api.atlassian.com/ex/jira/{cloudId}, and the cloudId comes from a second call the
//     AGENT makes (accessible-resources). That is also why the site picker exists — one
//     authorization can cover several Jira sites.
const (
	jiraAuthorizeURL = "https://auth.atlassian.com/authorize"
	// jiraScopes: read for the rail, write for the "comment the work back" action
	// (docs/log/80 §80.10 — the user asked for it to be included), offline_access for the
	// refresh token. ⚠️ Consent shows every scope, so a deployment that never wants af
	// to write would need a second app; that trade was accepted deliberately rather than
	// splitting the connection in two.
	jiraScopes = "read:jira-work read:jira-user write:jira-work offline_access"
	// jiraSoftwareScopes are added when the tenant's app grants scope group
	// jira_software: boards, sprints and epics for the jira CLI. Jira Software accepts no
	// classic scope, and its issue-listing endpoints also demand the granular platform
	// scopes, so read:jira-work does not stand in for read:issue-details / read:jql /
	// read:project. Taken from the OAuth2 security of every /rest/agile/1.0 operation the
	// CLI calls in Atlassian's swagger.v3.json.
	jiraSoftwareScopes = "read:board-scope:jira-software read:project:jira " +
		"read:sprint:jira-software write:sprint:jira-software " +
		"read:epic:jira-software write:epic:jira-software " +
		"read:issue-details:jira read:jql:jira"
	// confluenceScopes are added when the tenant's app grants scope group confluence: the
	// Confluence CLI in members' sessions rides this same authorization (one 3LO grant covers
	// both products). Two families, both needed:
	//   - classic scopes for what confluence-cli still reaches on v1: search, comments,
	//     attachments (read and search pages, list spaces, write pages, upload/download files);
	//   - granular scopes for the v2 API, which confluence-cli switches to once a removed v1
	//     /content or /space endpoint answers 410. Per command in its README's v2 scope table:
	//     pages, spaces and ancestors (info, create-child, copy-tree, export, children
	//     --recursive) plus blog posts and folders, including folder children listings.
	// Not requested, on purpose: any delete:* scope (agents do not delete pages), the v2
	// comment scopes, and space administration. The workspace agent reads the granular names
	// back (jirax.confluenceRequiredScopes) to tell an outdated grant; keep the two in step.
	confluenceClassicScopes = "read:confluence-content.all read:confluence-content.summary " +
		"read:confluence-space.summary search:confluence write:confluence-content " +
		"readonly:content.attachment:confluence write:confluence-file"
	confluenceGranularScopes = "read:page:confluence write:page:confluence read:space:confluence " +
		"read:content.metadata:confluence read:blogpost:confluence read:folder:confluence " +
		"write:folder:confluence read:hierarchical-content:confluence"
	confluenceScopes = confluenceClassicScopes + " " + confluenceGranularScopes
)

// jiraScopesFor is the scope parameter of the authorize URL for an app granting groups.
func jiraScopesFor(groups []string) string {
	sc := jiraScopes
	for _, g := range groups {
		switch g {
		case scopeGroupJiraSoftware:
			sc += " " + jiraSoftwareScopes
		case scopeGroupConfluence:
			sc += " " + confluenceScopes
		}
	}
	return sc
}

// jiraTokenURL is a var for the same reason bbTokenURL is: the refresh grant is a real
// HTTP conversation and the only honest way to pin its behaviour is a stub server.
var jiraTokenURL = "https://auth.atlassian.com/oauth/token"

var jiraFlows = &bbFlowRegistry{states: map[string]bbState{}}

func (c config) jiraRedirectURI() string { return c.mgr.gitOAuthRedirectURI(gitOAuthJira) }

// handleJiraOAuthStart (POST /api/connections/jira/oauth/start) returns the authorize URL.
func (c config) handleJiraOAuthStart(w http.ResponseWriter, r *http.Request) {
	id := c.mgr.resolveIdentity(r)
	if id.key == "" {
		writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"})
		return
	}
	ident, mv, aerr := c.mgr.resolveMembership(r.Context(), id.key, id.email, tenantSel(r))
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	key, _, ok, err := c.mgr.gitOAuthApp(r.Context(), mv.TenantID, gitOAuthJira)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "not_configured",
			"this tenant has no Jira OAuth app (a tenant administrator registers it in tenant settings)"})
		return
	}
	groups, err := c.mgr.gitOAuthScopeGroups(r.Context(), mv.TenantID, gitOAuthJira)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	redirect := c.jiraRedirectURI()
	if redirect == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "no_public_base_url",
			"the Jira code grant needs a callback URL, but this deployment has no PUBLIC_BASE_URL set — ask the operator"})
		return
	}
	state := randHex(16)
	jiraFlows.put(state, bbState{
		user: ident.UserKey, tenant: tenantSel(r), tenantID: mv.TenantID,
		identityID: ident.ID, membershipID: mv.MembershipID, created: time.Now(),
	})
	au := jiraAuthorizeURL +
		"?audience=api.atlassian.com" +
		"&client_id=" + url.QueryEscape(key) +
		"&scope=" + url.QueryEscape(jiraScopesFor(groups)) +
		"&redirect_uri=" + url.QueryEscape(redirect) +
		"&state=" + url.QueryEscape(state) +
		"&response_type=code" +
		// ⚠️ prompt=consent is required for offline_access to actually return a refresh
		// token on a RE-authorization; without it a second connect silently yields an
		// access token that dies in an hour with nothing to renew it.
		"&prompt=consent"
	writeJSON(w, http.StatusOK, map[string]any{"authorize_url": au})
}

func (c config) handleJiraOAuthCallback(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	t := oauthCallbackText(auth.PreferredUILang(r), "Jira")

	st, ok := jiraFlows.take(state)
	if !ok {
		bbCallbackPage(w, t.stateMismatch)
		return
	}
	// Same binding as the Bitbucket callback (bbCallbackBind), before the code is exchanged.
	res, msg := c.bbCallbackBind(r, st, t)
	if msg != "" {
		bbCallbackPageLink(w, msg, t.backLink)
		return
	}
	if code == "" {
		bbCallbackPage(w, t.noCode)
		return
	}
	key, secret, ok, err := c.mgr.gitOAuthApp(r.Context(), st.tenantID, gitOAuthJira)
	if err != nil || !ok {
		bbCallbackPage(w, t.notConfigured)
		return
	}
	tok, err := jiraExchangeCode(r.Context(), key, secret, code, c.jiraRedirectURI())
	if err != nil {
		var xe *tokenExchangeError
		switch {
		case !errors.As(err, &xe):
			logTokenExchangeFailure("jira", st.tenantID, 0, nil, err, code, secret)
		case xe.status == 0:
			logTokenExchangeFailure("jira", st.tenantID, 0, nil, xe.err, code, secret)
		default:
			logTokenExchangeFailure("jira", st.tenantID, xe.status, xe.body, nil, code, secret)
		}
		if jiraCodeConsumed(err) {
			bbCallbackPageLink(w, t.codeConsumed, t.backLink)
			return
		}
		bbCallbackPageLink(w, t.tokenExchangeFailed+err.Error()+" "+t.tryAgain, t.backLink)
		return
	}
	// The CP forwards and forgets. It does not resolve the cloud id, does not call the
	// Jira API, and stores none of this — the Agent does all of that, because that is
	// where the member's token is allowed to live (ADR 0061 decision 2).
	payload, _ := json.Marshal(map[string]any{
		"access_token": tok.AccessToken, "refresh_token": tok.RefreshToken, "expires_in": tok.ExpiresIn,
	})
	rt := res.rt
	// The tokens are in hand, so a slow Agent costs a retry from Settings, not data. Bound
	// the wait: agentHTTPClient alone would hold this tab for 2 minutes.
	actx, acancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer acancel()
	areq, _ := http.NewRequestWithContext(actx, "PUT", rt.Endpoint()+"/connections/jira/oauth", strings.NewReader(string(payload)))
	areq.Header.Set("Content-Type", "application/json")
	if rt.Token() != "" {
		areq.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	aresp, err := agentHTTPClient.Do(areq)
	if err != nil {
		bbCallbackPage(w, t.saveUnreachable+err.Error())
		return
	}
	defer aresp.Body.Close()
	if aresp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(aresp.Body, 1<<16))
		if aresp.StatusCode == http.StatusNotFound {
			// An Agent from before the fleet rebuild has no such route. Word it so the
			// member can tell this is not a misconfiguration, as Bitbucket's staleAgent
			// does.
			bbCallbackPage(w, t.staleAgent)
			return
		}
		bbCallbackPage(w, t.saveFailed+string(b))
		return
	}
	bbCallbackPage(w, t.success)
}

type jiraTokenResp struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

// jiraExchangeCode runs the authorization-code grant. JSON body, not form+Basic.
//
// Transport errors and transient statuses (transientStatus) are retried (jiraExchangeRetry). The code is single-use:
// when Atlassian consumed it and only the response was lost, the retry gets invalid_grant,
// which the callback shows as "start the connection again" (jiraCodeConsumed).
func jiraExchangeCode(ctx context.Context, key, secret, code, redirect string) (jiraTokenResp, error) {
	body, _ := json.Marshal(map[string]string{
		"grant_type": "authorization_code", "client_id": key, "client_secret": secret,
		"code": code, "redirect_uri": redirect,
	})
	status, raw, err := jiraExchangeRetry.post(ctx, body)
	if err != nil {
		return jiraTokenResp{}, &tokenExchangeError{err: err}
	}
	var out jiraTokenResp
	_ = json.Unmarshal(raw, &out)
	if out.AccessToken == "" {
		return jiraTokenResp{}, &tokenExchangeError{err: &httpStatusError{status, clipBody(raw)}, status: status, body: raw}
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 3600
	}
	return out, nil
}

// httpStatusError is a refusal by the token endpoint.
type httpStatusError struct {
	code int
	msg  string
}

func (e *httpStatusError) Error() string { return e.msg }

// jiraCodeConsumed reports a permanent refusal of the code itself. The only remedy is a
// fresh authorization, so the page says that instead of echoing the raw body.
func jiraCodeConsumed(err error) bool {
	var se *httpStatusError
	return errors.As(err, &se) && se.code >= 400 && se.code < 500 && strings.Contains(se.msg, "invalid_grant")
}
