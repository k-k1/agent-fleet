package main

// Microsoft Teams sign-in (ADR 0154 decision 4).
//
//	Console ──POST /api/connections/teams/oauth/start──► CP: mint state, ask the Agent for a PKCE
//	                                                     challenge, return the directory's URL
//	member's browser ──► the tenant's Entra directory ──► GET /oauth2/teams/callback
//	CP: consume the state once, require the browser to be the member who started it, forward the
//	    code to that workspace's Agent
//	Agent ──POST /internal/teams/oauth/token──► CP: add the app's secret, exchange, check the ID
//	                                            token, answer with the tokens and the account
//
// It is the MCP sign-in's split (internal/mcpsignin) with a bridge of its own: Entra needs scopes
// instead of a resource URL, and the account has to come from a checked ID token. The verifier and
// the grant stay in the workspace; the code and the tokens pass through here and are neither
// stored nor logged.

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/adminnotice"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/teamsauth"
	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant"
)

const (
	teamsOAuthCallbackPath = "/oauth2/teams/callback"
	teamsOAuthAudit        = "teams.oauth"
)

// callAgentOAuth sends one request to the member's Agent and returns the status and the
// (bounded) body.
func (c config) callAgentOAuth(ctx context.Context, res *resolved, method, path string, body any) (int, []byte, error) {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	return c.callAgentMarked(ctx, res, method, path, raw, "")
}

// callAgentMarked is callAgentOAuth for a JSON body already encoded, with the member's mark
// (memberOriginSign) over it; "" sends none.
func (c config) callAgentMarked(ctx context.Context, res *resolved, method, path string, body []byte, mark string) (int, []byte, error) {
	var hdr map[string]string
	if mark != "" {
		hdr = map[string]string{memberOriginHeader: mark}
	}
	return agentsignin.Call(ctx, agentHTTPClient, res.rt, method, path, body, hdr)
}

func (m *manager) teamsApp(ctx context.Context, tenantID string) (teamsauth.App, bool, error) {
	// One read, so a save meanwhile cannot pair a secret with another app's directory or scopes.
	row, found, err := m.store.GetTenantGitOAuth(ctx, tenantID, gitOAuthTeams)
	if err != nil || !found || row.ClientID == "" || !teamsauth.ValidDirectoryID(row.DirectoryID) {
		return teamsauth.App{}, false, err
	}
	secret, err := m.openGitOAuthSecret(ctx, row)
	if err != nil {
		return teamsauth.App{}, false, err
	}
	groups := parseScopeGroups(gitOAuthTeams, row.ScopeGroups)
	return teamsauth.App{ClientID: row.ClientID, Secret: secret, SecretRev: row.SecretRev, DirectoryID: row.DirectoryID,
		Post: slices.Contains(groups, scopeGroupTeamsPost), Mentions: slices.Contains(groups, scopeGroupTeamsMentions),
		Files: slices.Contains(groups, scopeGroupTeamsFiles), Chats: slices.Contains(groups, scopeGroupTeamsChats),
		Unattended: store.TeamsUnattendedAllowed(row)}, true, nil
}

func (c config) auditTeamsOAuth(ctx context.Context, st store.MCPClientOAuthState, event, reason string) {
	detail := "event=" + event + " directory=" + st.Issuer + " client_id=" + agentsignin.ClipAudit(st.Registration)
	if reason != "" {
		detail += " reason=" + reason
	}
	if err := c.mgr.store.InsertAudit(ctx, store.AuditLog{
		ID: store.NewID(), TenantID: st.TenantID, ActorKind: "user", ActorID: st.IdentityID,
		Action: teamsOAuthAudit, Target: "teams", Detail: detail, HTTPStatus: http.StatusOK, At: store.NowTS(),
	}); err != nil {
		log.Printf("teams oauth: audit %s: %v", event, err)
	}
}

// teamsStateKey keeps the two sign-ins that share the state table apart: an MCP sign-in's state is
// not found, and so not spent, at the Teams callback, nor the reverse.
func teamsStateKey(state string) string { return agentsignin.TeamsServerID + "/" + state }

// abandonTeamsOAuth tells the Agent, best effort, to drop the verifier of a sign-in whose callback
// it never saw.
func (c config) abandonTeamsOAuth(ctx context.Context, st store.MCPClientOAuthState, state string) {
	rs, aerr := c.mgr.resolveByMembership(ctx, st.IdentityID, st.MembershipID)
	if aerr != nil || rs.ws.ID != st.WorkspaceID {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, agentsignin.AbandonTimeout)
	defer cancel()
	_, _, _ = c.callAgentOAuth(ctx, rs, http.MethodPost, "/connections/teams/oauth/callback", teamsAgentCallback{State: state, Error: "abandoned"})
}

// lockTeams orders what changes a member's Teams account and what stores a permission for it. It is
// held over the calls to the workspace, which end with their request at the latest, and holds up
// nobody but that member. The result unlocks.
func (m *manager) lockTeams(membershipID string) func() {
	mu, _ := m.teamsLocks.LoadOrStore(membershipID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// teamsDisconnect ends the sign-ins still open in a browser tab, then relays the disconnect.
func (c config) teamsDisconnect(relay http.HandlerFunc) func(http.ResponseWriter, *http.Request, *resolved) {
	return func(w http.ResponseWriter, r *http.Request, res *resolved) {
		defer c.mgr.lockTeams(res.mv.MembershipID)()
		// Before the relay, which a stopped workspace does not answer: the posts end either way.
		if err := c.mgr.store.DropTeamsPermissions(r.Context(), res.mv.MembershipID, "", store.TeamsRunDisconnected); err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		if err := c.mgr.store.DeleteMCPClientOAuthStates(r.Context(), res.mv.MembershipID, agentsignin.TeamsServerID); err != nil {
			log.Printf("teams oauth: drop open sign-ins: %v", err)
		}
		relay(w, r)
		// Again after it: a permission given while the relay ran still saw the account.
		if err := c.mgr.store.DropTeamsPermissions(context.WithoutCancel(r.Context()), res.mv.MembershipID, "", store.TeamsRunDisconnected); err != nil {
			log.Printf("teams: end the permissions after a disconnect: %v", err)
		}
	}
}

// teamsConfirm relays the confirmation of a sign-in and then ends the permissions to post that were
// given for another account.
func (c config) teamsConfirm(relay http.HandlerFunc) func(http.ResponseWriter, *http.Request, *resolved) {
	return func(w http.ResponseWriter, r *http.Request, res *resolved) {
		defer c.mgr.lockTeams(res.mv.MembershipID)()
		sw := &statusWriter{ResponseWriter: w}
		relay(sw, r)
		if sw.code() != http.StatusOK {
			return
		}
		if _, err := c.keepTeamsAccount(r.Context(), res); err != nil {
			// A post under one is refused at its claim, which compares the account too.
			log.Printf("teams: end the permissions of another account: %v", err)
		}
	}
}

// keepTeamsAccount ends the member's permissions that are not for the account connected now, and
// returns that account. Whoever changes the account and whoever stores a permission both call it
// afterwards, so that with a second Control Plane, which lockTeams does not reach, the one that comes
// last still sees the other.
func (c config) keepTeamsAccount(ctx context.Context, res *resolved) (string, error) {
	// The member may be gone by now; the account changed all the same.
	ctx = context.WithoutCancel(ctx)
	var now struct {
		AccountID string `json:"accountId"`
	}
	status, raw, err := c.callAgentOAuth(ctx, res, http.MethodGet, "/connections/teams/account", nil)
	if err != nil || status != http.StatusOK || json.Unmarshal(raw, &now) != nil {
		// Not knowing the account ends them all: the member can give them again.
		log.Printf("teams: the connected account could not be read (%d %v); ending the permissions to post", status, err)
		now.AccountID = ""
	}
	return now.AccountID, c.mgr.store.DropTeamsPermissions(ctx, res.mv.MembershipID, now.AccountID, store.TeamsRunDisconnected)
}

type teamsStartWire struct {
	AuthorizeURL string `json:"authorize_url"`
}

// handleTeamsOAuthStart (POST /api/connections/teams/oauth/start) returns the URL to open.
func (c config) handleTeamsOAuthStart(w http.ResponseWriter, r *http.Request, res *resolved) {
	app, ok, err := c.mgr.teamsApp(r.Context(), res.mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "not_configured",
			"this tenant has no Microsoft Teams app (a tenant administrator registers it in tenant settings)"})
		return
	}
	redirect := c.mgr.gitOAuthRedirectURI(gitOAuthTeams)
	if redirect == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "no_public_base_url",
			"signing in to Microsoft needs a callback URL, but this deployment has no PUBLIC_BASE_URL set — ask the operator"})
		return
	}
	state := randHex(32)
	w.Header().Set("Cache-Control", "no-store")
	status, raw, err := c.callAgentOAuth(r.Context(), res, http.MethodPost, "/connections/teams/oauth/start", teamsAgentStart{State: state})
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "workspace_unreachable", "workspace agent unreachable (is the workspace running?)"})
		return
	}
	if status == http.StatusNotFound {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_outdated", "this workspace started before the update; restart it, then connect again"})
		return
	}
	var out struct {
		CodeChallenge string `json:"codeChallenge"`
	}
	if status != http.StatusOK || json.Unmarshal(raw, &out) != nil || out.CodeChallenge == "" {
		agentsignin.WriteError(w, status, raw)
		return
	}
	now := time.Now()
	st := store.MCPClientOAuthState{
		IdentityID: res.ident.ID, MembershipID: res.mv.MembershipID, TenantID: res.mv.TenantID, WorkspaceID: res.ws.ID,
		ServerID: agentsignin.TeamsServerID, ServerName: "Microsoft Teams", Issuer: app.DirectoryID, Registration: app.ClientID,
		ExpiresAt: now.Add(agentsignin.StateTTL).Unix(),
	}
	if err := c.mgr.store.PutMCPClientOAuthState(r.Context(), teamsStateKey(state), st, now.Unix()); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	c.auditTeamsOAuth(r.Context(), st, "started", "")
	q := url.Values{
		"client_id": {app.ClientID}, "response_type": {"code"}, "response_mode": {"query"},
		"redirect_uri": {redirect}, "scope": {app.Scopes()}, "state": {state}, "nonce": {teamsauth.Nonce(state)},
		"code_challenge": {out.CodeChallenge}, "code_challenge_method": {"S256"}, "prompt": {"select_account"},
	}
	writeJSON(w, http.StatusOK, teamsStartWire{AuthorizeURL: app.Endpoint("/oauth2/v2.0/authorize") + "?" + q.Encode()})
}

type teamsAgentStart struct {
	State string `json:"state"`
}

// teamsAgentCallback carries the code, or Error when the sign-in ended without one.
type teamsAgentCallback struct {
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

// teamsOAuthReasons is the closed set the callback may put in the address bar.
var teamsOAuthReasons = map[string]bool{
	"state_unknown": true, "state_expired": true, "session": true, "workspace_unreachable": true, "internal": true,
	"app_changed": true, "authorization_denied": true, "admin_consent_required": true, "app_credentials": true,
	"token_exchange_failed": true, "id_token_invalid": true, "failed": true,
}

// teamsAskAccount is the outcome of a sign-in whose account the member still has to confirm.
const teamsAskAccount = "confirm"

func teamsConsoleRedirect(w http.ResponseWriter, r *http.Request, reason string) {
	q := url.Values{"teams_oauth": {"ok"}}
	if reason == teamsAskAccount {
		q = url.Values{"teams_oauth": {teamsAskAccount}}
	} else if reason != "" {
		if !teamsOAuthReasons[reason] {
			reason = "failed"
		}
		q = url.Values{"teams_oauth": {"failed"}, "reason": {reason}}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, "/?"+q.Encode(), http.StatusFound)
}

// handleTeamsOAuthCallback (GET /oauth2/teams/callback) finishes a sign-in. /oauth2/ is
// auth-exempt, so it checks the browser itself. "ok" means the account is connected, "confirm" that
// the Agent holds the grant and waits for the member to confirm the account.
func (c config) handleTeamsOAuthCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")
	if state == "" || len(state) > agentsignin.MaxCallbackParam {
		teamsConsoleRedirect(w, r, "state_unknown")
		return
	}
	st, ok, expired, err := c.mgr.store.TakeMCPClientOAuthState(r.Context(), teamsStateKey(state), time.Now().Unix())
	if err != nil {
		log.Printf("teams oauth: take state: %v", err)
		teamsConsoleRedirect(w, r, "internal")
		return
	}
	if st.ServerID != agentsignin.TeamsServerID {
		teamsConsoleRedirect(w, r, "state_unknown")
		return
	}
	// forwarded is true once the Agent has answered the callback and so spent its verifier.
	forwarded := false
	fail := func(reason string) {
		c.auditTeamsOAuth(r.Context(), st, "failed", reason)
		if !forwarded {
			c.abandonTeamsOAuth(r.Context(), st, state)
		}
		teamsConsoleRedirect(w, r, reason)
	}
	if !ok {
		if expired {
			fail("state_expired")
			return
		}
		teamsConsoleRedirect(w, r, "state_unknown")
		return
	}
	ident, ok := c.callbackCaller(r)
	if !ok || ident.ID != st.IdentityID {
		fail("session")
		return
	}
	rs, aerr := c.mgr.resolveByMembership(r.Context(), st.IdentityID, st.MembershipID)
	if aerr != nil || rs.ws.ID != st.WorkspaceID {
		fail("workspace_unreachable")
		return
	}
	app, ok, err := c.mgr.teamsApp(r.Context(), st.TenantID)
	if err != nil || !ok || app.ClientID != st.Registration || app.DirectoryID != st.Issuer {
		fail("app_changed")
		return
	}
	body := teamsAgentCallback{State: state, Code: code}
	reason := ""
	if e := q.Get("error"); e != "" || code == "" || len(code) > agentsignin.MaxCallbackParam {
		reason = "authorization_denied"
		// AADSTS90094 / AADSTS65001: an administrator has not consented for the directory. The
		// member cannot fix it, so it gets its own message.
		if d := q.Get("error_description"); strings.Contains(d, "AADSTS90094") || strings.Contains(d, "AADSTS65001") {
			reason = "admin_consent_required"
		}
		body = teamsAgentCallback{State: state, Error: "abandoned"}
	}
	status, raw, err := c.callAgentOAuth(r.Context(), rs, http.MethodPost, "/connections/teams/oauth/callback", body)
	forwarded = err == nil
	if reason != "" {
		fail(reason)
		return
	}
	if err != nil {
		fail("workspace_unreachable")
		return
	}
	if status != http.StatusOK {
		var e agentsignin.Error
		_ = json.Unmarshal(raw, &e)
		if !teamsOAuthReasons[e.Error.Code] {
			e.Error.Code = "failed"
		}
		fail(e.Error.Code)
		return
	}
	c.auditTeamsOAuth(r.Context(), st, "completed", "")
	if !c.useTeamsSignIn(r.Context(), rs, raw) {
		teamsConsoleRedirect(w, r, teamsAskAccount)
		return
	}
	c.auditTeamsOAuth(r.Context(), st, "connected", "")
	teamsConsoleRedirect(w, r, "")
}

// useTeamsSignIn puts the sign-in the Agent just stored to use, and reports whether it did. The
// caller has checked that the browser is the member's. A sign-in that would replace another account
// is left for the member to confirm: posts then go out under another name, and the permissions given
// for the old account end. So is one whose Agent does not say, or refuses: the Console's card asks.
func (c config) useTeamsSignIn(ctx context.Context, rs *resolved, answer []byte) bool {
	var out struct {
		Pending struct {
			SignInID string `json:"signInId"`
			Ready    bool   `json:"ready"`
		} `json:"pending"`
	}
	if json.Unmarshal(answer, &out) != nil || !out.Pending.Ready || out.Pending.SignInID == "" {
		return false
	}
	defer c.mgr.lockTeams(rs.mv.MembershipID)()
	const path = "/connections/teams/confirm"
	body, _ := json.Marshal(teamsAgentConfirm{SignInID: out.Pending.SignInID})
	mark, aerr := c.mgr.memberOriginSign(rs, http.MethodPost, path, "", body, time.Now())
	if aerr != nil {
		log.Printf("teams oauth: sign the confirmation: %s", aerr.message)
		return false
	}
	status, _, err := c.callAgentMarked(ctx, rs, http.MethodPost, path, body, mark)
	if err != nil || status != http.StatusOK {
		log.Printf("teams oauth: the sign-in waits for the member's confirmation (%d %v)", status, err)
		return false
	}
	if _, err := c.keepTeamsAccount(ctx, rs); err != nil {
		log.Printf("teams: end the permissions of another account: %v", err)
	}
	return true
}

type teamsAgentConfirm struct {
	SignInID string `json:"signInId"`
}

// teamsTokenIn is the Agent's request. The directory, the endpoints and the scopes are the
// tenant's app's and cannot be named. ClientID and DirectoryID on a renewal say which app the
// grant came from.
type teamsTokenIn struct {
	GrantType    string `json:"grantType"`
	State        string `json:"state"`
	Code         string `json:"code"`
	CodeVerifier string `json:"codeVerifier"`
	RefreshToken string `json:"refreshToken"`
	ClientID     string `json:"clientId"`
	DirectoryID  string `json:"directoryId"`
}

// teamsTokenOut is what the Agent stores. Account is present after a code exchange only.
type teamsTokenOut struct {
	AccessToken  string             `json:"accessToken"`
	RefreshToken string             `json:"refreshToken,omitempty"`
	ExpiresIn    int64              `json:"expiresIn"`
	Scope        string             `json:"scope"`
	ClientID     string             `json:"clientId"`
	DirectoryID  string             `json:"directoryId"`
	Account      *teamsauth.Account `json:"account,omitempty"`
}

type teamsAppOut struct {
	ClientID    string `json:"clientId"`
	DirectoryID string `json:"directoryId"`
	// Post says the tenant allows posting now, whatever an older grant includes.
	Post bool `json:"post"`
	// Mentions says the same of the search for mentions.
	Mentions bool `json:"mentions,omitempty"`
	// Files says the same of files attached to a post.
	Files bool `json:"files,omitempty"`
	// Chats says the same of the member's chats.
	Chats bool `json:"chats,omitempty"`
	// Unattended says that members can permit posts without a confirmation each.
	Unattended bool `json:"unattended,omitempty"`
}

// teamsAppState (GET /internal/teams/app) is what the Agent checks before it posts or searches.
func (a gitOAuthBridgeAPI) teamsAppState(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	w.Header().Set("Cache-Control", "no-store")
	app, ok, err := a.mgr.teamsApp(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "not_configured", "this tenant no longer has a Microsoft Teams app"})
		return
	}
	writeJSON(w, http.StatusOK, teamsAppOut{ClientID: app.ClientID, DirectoryID: app.DirectoryID, Post: app.Post, Mentions: app.Mentions,
		Files: app.Post && app.Files, Chats: app.Chats, Unattended: app.Unattended})
}

// teamsToken (POST /internal/teams/oauth/token) runs the code exchange or a renewal with the app
// of the caller's own tenant. Nothing in the request chooses where the secret goes.
func (a gitOAuthBridgeAPI) teamsToken(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	w.Header().Set("Cache-Control", "no-store")
	var in teamsTokenIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid json"})
		return
	}
	app, ok, err := a.mgr.teamsApp(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "not_configured", "this tenant no longer has a Microsoft Teams app"})
		return
	}
	form := url.Values{"client_id": {app.ClientID}, "client_secret": {app.Secret}, "scope": {app.Scopes()}, "grant_type": {in.GrantType}}
	switch in.GrantType {
	case "authorization_code":
		if in.Code == "" || in.CodeVerifier == "" || in.State == "" {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "code, codeVerifier and state are required"})
			return
		}
		form.Set("code", in.Code)
		form.Set("code_verifier", in.CodeVerifier)
		form.Set("redirect_uri", a.mgr.gitOAuthRedirectURI(gitOAuthTeams))
	case "refresh_token":
		if in.RefreshToken == "" {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "refreshToken is required"})
			return
		}
		if in.ClientID != app.ClientID || in.DirectoryID != app.DirectoryID {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "app_changed", "the tenant's Microsoft Teams app was replaced; connect again"})
			return
		}
		form.Set("refresh_token", in.RefreshToken)
	default:
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "unknown grantType"})
		return
	}
	tok, terr := teamsauth.RequestToken(r.Context(), app, form)
	if terr != nil {
		if terr.SecretExpired {
			adminnotice.OAuthSecretRefused(r.Context(), a.mgr.store, mv.TenantID, gitOAuthTeams, app.SecretRev)
		}
		if terr.Refused {
			writeJSON(w, http.StatusBadRequest, teamsRefusal{teamsRefusalError{terr.Code, terr.Error(), terr.AADSTS}})
			return
		}
		writeAPIErr(w, teamsTokenAPIErr(terr))
		return
	}
	out := teamsTokenOut{
		AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, ExpiresIn: tok.ExpiresIn, Scope: tok.Scope,
		ClientID: app.ClientID, DirectoryID: app.DirectoryID,
	}
	if in.GrantType == "authorization_code" {
		acct, err := teamsauth.VerifyIDToken(r.Context(), app, tok.IDToken, teamsauth.Nonce(in.State), time.Now())
		if err != nil {
			log.Printf("teams oauth: tenant %s: id token refused: %v", mv.TenantID, err)
			writeAPIErr(w, &apiError{http.StatusBadGateway, "id_token_invalid", "Microsoft's answer did not prove who signed in"})
			return
		}
		out.Account = &acct
	}
	writeJSON(w, http.StatusOK, out)
}

// teamsRefusal is an error answer that also carries Entra's number (AADSTS), so that the member can
// be told why a sign-in ended.
type teamsRefusal struct {
	Error teamsRefusalError `json:"error"`
}

type teamsRefusalError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	AADSTS  int    `json:"aadsts,omitempty"`
}

// teamsTokenAPIErr maps a token request that failed without a refusal. A refusal is a 400
// (teamsRefusal), which the Agent does not retry.
func teamsTokenAPIErr(e *teamsauth.Error) *apiError {
	switch {
	case e.Code == teamsauth.CodeInternal:
		return internalErr(e.Err)
	case e.Code == teamsauth.CodeUnreachable:
		return grantErr(tokengrant.UpstreamErr(e.Code, "microsoft", e.Err))
	}
	return &apiError{http.StatusBadGateway, e.Code, e.Error()}
}
