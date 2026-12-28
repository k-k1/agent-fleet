// Package teamssignin signs a member in to Microsoft Teams (ADR 0154 decision 4).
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
package teamssignin

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/adminnotice"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/teamsauth"
	"github.com/k-k1/agent-fleet/control-plane/internal/tokengrant"
)

const (
	// Provider is the slug of the tenant's app row.
	Provider = "teams"
	// CallbackPath is under /oauth2/, which is auth-exempt.
	CallbackPath = "/oauth2/teams/callback"
	auditAction  = "teams.oauth"
)

// CP is all the sign-in may ask of the Control Plane. A new need is a new method here, so that what
// ties it to package main stays in one list.
type CP interface {
	Store() store.Store
	// AgentClient reaches an Agent. Never use another client: only this one finds a Workspace made
	// after this process started.
	AgentClient() *http.Client
	// App is the tenant's Entra app; ok is false when it has none.
	App(ctx context.Context, tenantID string) (app teamsauth.App, ok bool, err error)
	// RedirectURI is where the directory sends the browser back; empty without a public base URL.
	RedirectURI() string
	// CallbackCaller names the browser that reached the callback, whose path no gate runs for. ok is
	// false without a session that is allowed now.
	CallbackCaller(r *http.Request) (ident store.Identity, ok bool)
	// Workspace is the workspace of an active membership; ok is false when there is none.
	Workspace(ctx context.Context, identityID, membershipID string) (ws agentsignin.Workspace, ok bool)
	// Lock orders what changes a member's account and what stores a permission for it. The result
	// unlocks.
	Lock(membershipID string) (unlock func())
	// SignMember marks a request to ws's Agent as the member's own (ADR 0113): the header and its
	// value, which is "" when signing is off. The list of signed routes finds the function that signs
	// by this method's name.
	SignMember(ws agentsignin.Workspace, method, path string, body []byte) (header, mark string, err error)
}

// API holds nothing of its own, so it is made anew wherever it is needed.
type API struct{ cp CP }

// New is the sign-in over cp.
func New(cp CP) API { return API{cp} }

// callAgent sends one request to the member's Agent and returns the status and the (bounded) body.
func (c API) callAgent(ctx context.Context, ws agentsignin.Workspace, method, path string, body any) (int, []byte, error) {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	return agentsignin.Call(ctx, c.cp.AgentClient(), ws.RT, method, path, raw, nil)
}

func (c API) audit(ctx context.Context, st store.MCPClientOAuthState, event, reason string) {
	detail := "event=" + event + " directory=" + st.Issuer + " client_id=" + agentsignin.ClipAudit(st.Registration)
	if reason != "" {
		detail += " reason=" + reason
	}
	if err := c.cp.Store().InsertAudit(ctx, store.AuditLog{
		ID: store.NewID(), TenantID: st.TenantID, ActorKind: "user", ActorID: st.IdentityID,
		Action: auditAction, Target: "teams", Detail: detail, HTTPStatus: http.StatusOK, At: store.NowTS(),
	}); err != nil {
		log.Printf("teams oauth: audit %s: %v", event, err)
	}
}

// stateKey keeps the two sign-ins that share the state table apart: an MCP sign-in's state is
// not found, and so not spent, at the Teams callback, nor the reverse.
func stateKey(state string) string { return agentsignin.TeamsServerID + "/" + state }

// abandon tells the Agent, best effort, to drop the verifier of a sign-in whose callback
// it never saw.
func (c API) abandon(ctx context.Context, st store.MCPClientOAuthState, state string) {
	ws, ok := c.cp.Workspace(ctx, st.IdentityID, st.MembershipID)
	if !ok || ws.ID != st.WorkspaceID {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, agentsignin.AbandonTimeout)
	defer cancel()
	_, _, _ = c.callAgent(ctx, ws, http.MethodPost, "/connections/teams/oauth/callback", agentCallback{State: state, Error: "abandoned"})
}

// Disconnect ends the sign-ins still open in a browser tab, then relays the disconnect.
func (c API) Disconnect(w http.ResponseWriter, r *http.Request, ws agentsignin.Workspace, relay http.HandlerFunc) {
	defer c.cp.Lock(ws.MV.MembershipID)()
	// Before the relay, which a stopped workspace does not answer: the posts end either way.
	if err := c.cp.Store().DropTeamsPermissions(r.Context(), ws.MV.MembershipID, "", store.TeamsRunDisconnected); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if err := c.cp.Store().DeleteMCPClientOAuthStates(r.Context(), ws.MV.MembershipID, agentsignin.TeamsServerID); err != nil {
		log.Printf("teams oauth: drop open sign-ins: %v", err)
	}
	relay(w, r)
	// Again after it: a permission given while the relay ran still saw the account.
	if err := c.cp.Store().DropTeamsPermissions(context.WithoutCancel(r.Context()), ws.MV.MembershipID, "", store.TeamsRunDisconnected); err != nil {
		log.Printf("teams: end the permissions after a disconnect: %v", err)
	}
}

// Confirm relays the confirmation of a sign-in and then ends the permissions to post that were given
// for another account. relay answers with the status it wrote.
func (c API) Confirm(w http.ResponseWriter, r *http.Request, ws agentsignin.Workspace, relay func(http.ResponseWriter, *http.Request) int) {
	defer c.cp.Lock(ws.MV.MembershipID)()
	if relay(w, r) != http.StatusOK {
		return
	}
	if _, err := c.KeepAccount(r.Context(), ws); err != nil {
		// A post under one is refused at its claim, which compares the account too.
		log.Printf("teams: end the permissions of another account: %v", err)
	}
}

// KeepAccount ends the member's permissions that are not for the account connected now, and
// returns that account. Whoever changes the account and whoever stores a permission both call it
// afterwards, so that with a second Control Plane, which lockTeams does not reach, the one that comes
// last still sees the other.
func (c API) KeepAccount(ctx context.Context, ws agentsignin.Workspace) (string, error) {
	// The member may be gone by now; the account changed all the same.
	ctx = context.WithoutCancel(ctx)
	var now struct {
		AccountID string `json:"accountId"`
	}
	status, raw, err := c.callAgent(ctx, ws, http.MethodGet, "/connections/teams/account", nil)
	if err != nil || status != http.StatusOK || json.Unmarshal(raw, &now) != nil {
		// Not knowing the account ends them all: the member can give them again.
		log.Printf("teams: the connected account could not be read (%d %v); ending the permissions to post", status, err)
		now.AccountID = ""
	}
	return now.AccountID, c.cp.Store().DropTeamsPermissions(ctx, ws.MV.MembershipID, now.AccountID, store.TeamsRunDisconnected)
}

type startWire struct {
	AuthorizeURL string `json:"authorize_url"`
}

// Start (POST /api/connections/teams/oauth/start) returns the URL to open.
func (c API) Start(w http.ResponseWriter, r *http.Request, ws agentsignin.Workspace) {
	app, ok, err := c.cp.App(r.Context(), ws.MV.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "not_configured",
			"this tenant has no Microsoft Teams app (a tenant administrator registers it in tenant settings)"})
		return
	}
	redirect := c.cp.RedirectURI()
	if redirect == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "no_public_base_url",
			"signing in to Microsoft needs a callback URL, but this deployment has no PUBLIC_BASE_URL set — ask the operator"})
		return
	}
	state := randHex(32)
	w.Header().Set("Cache-Control", "no-store")
	status, raw, err := c.callAgent(r.Context(), ws, http.MethodPost, "/connections/teams/oauth/start", agentStart{State: state})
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
		IdentityID: ws.Ident.ID, MembershipID: ws.MV.MembershipID, TenantID: ws.MV.TenantID, WorkspaceID: ws.ID,
		ServerID: agentsignin.TeamsServerID, ServerName: "Microsoft Teams", Issuer: app.DirectoryID, Registration: app.ClientID,
		ExpiresAt: now.Add(agentsignin.StateTTL).Unix(),
	}
	if err := c.cp.Store().PutMCPClientOAuthState(r.Context(), stateKey(state), st, now.Unix()); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	c.audit(r.Context(), st, "started", "")
	q := url.Values{
		"client_id": {app.ClientID}, "response_type": {"code"}, "response_mode": {"query"},
		"redirect_uri": {redirect}, "scope": {app.Scopes()}, "state": {state}, "nonce": {teamsauth.Nonce(state)},
		"code_challenge": {out.CodeChallenge}, "code_challenge_method": {"S256"}, "prompt": {"select_account"},
	}
	writeJSON(w, http.StatusOK, startWire{AuthorizeURL: app.Endpoint("/oauth2/v2.0/authorize") + "?" + q.Encode()})
}

type agentStart struct {
	State string `json:"state"`
}

// agentCallback carries the code, or Error when the sign-in ended without one.
type agentCallback struct {
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

// reasons is the closed set the callback may put in the address bar.
var reasons = map[string]bool{
	"state_unknown": true, "state_expired": true, "session": true, "workspace_unreachable": true, "internal": true,
	"app_changed": true, "authorization_denied": true, "admin_consent_required": true, "app_credentials": true,
	"token_exchange_failed": true, "id_token_invalid": true, "failed": true,
}

// AskAccount is the outcome of a sign-in whose account the member still has to confirm.
const AskAccount = "confirm"

func consoleRedirect(w http.ResponseWriter, r *http.Request, reason string) {
	q := url.Values{"teams_oauth": {"ok"}}
	if reason == AskAccount {
		q = url.Values{"teams_oauth": {AskAccount}}
	} else if reason != "" {
		if !reasons[reason] {
			reason = "failed"
		}
		q = url.Values{"teams_oauth": {"failed"}, "reason": {reason}}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, "/?"+q.Encode(), http.StatusFound)
}

// Callback (GET /oauth2/teams/callback) finishes a sign-in. /oauth2/ is
// auth-exempt, so it checks the browser itself. "ok" means the account is connected, "confirm" that
// the Agent holds the grant and waits for the member to confirm the account.
func (c API) Callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")
	if state == "" || len(state) > agentsignin.MaxCallbackParam {
		consoleRedirect(w, r, "state_unknown")
		return
	}
	st, ok, expired, err := c.cp.Store().TakeMCPClientOAuthState(r.Context(), stateKey(state), time.Now().Unix())
	if err != nil {
		log.Printf("teams oauth: take state: %v", err)
		consoleRedirect(w, r, "internal")
		return
	}
	if st.ServerID != agentsignin.TeamsServerID {
		consoleRedirect(w, r, "state_unknown")
		return
	}
	// forwarded is true once the Agent has answered the callback and so spent its verifier.
	forwarded := false
	fail := func(reason string) {
		c.audit(r.Context(), st, "failed", reason)
		if !forwarded {
			c.abandon(r.Context(), st, state)
		}
		consoleRedirect(w, r, reason)
	}
	if !ok {
		if expired {
			fail("state_expired")
			return
		}
		consoleRedirect(w, r, "state_unknown")
		return
	}
	ident, ok := c.cp.CallbackCaller(r)
	if !ok || ident.ID != st.IdentityID {
		fail("session")
		return
	}
	ws, ok := c.cp.Workspace(r.Context(), st.IdentityID, st.MembershipID)
	if !ok || ws.ID != st.WorkspaceID {
		fail("workspace_unreachable")
		return
	}
	app, ok, err := c.cp.App(r.Context(), st.TenantID)
	if err != nil || !ok || app.ClientID != st.Registration || app.DirectoryID != st.Issuer {
		fail("app_changed")
		return
	}
	body := agentCallback{State: state, Code: code}
	reason := ""
	if e := q.Get("error"); e != "" || code == "" || len(code) > agentsignin.MaxCallbackParam {
		reason = "authorization_denied"
		// AADSTS90094 / AADSTS65001: an administrator has not consented for the directory. The
		// member cannot fix it, so it gets its own message.
		if d := q.Get("error_description"); strings.Contains(d, "AADSTS90094") || strings.Contains(d, "AADSTS65001") {
			reason = "admin_consent_required"
		}
		body = agentCallback{State: state, Error: "abandoned"}
	}
	status, raw, err := c.callAgent(r.Context(), ws, http.MethodPost, "/connections/teams/oauth/callback", body)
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
		if !reasons[e.Error.Code] {
			e.Error.Code = "failed"
		}
		fail(e.Error.Code)
		return
	}
	c.audit(r.Context(), st, "completed", "")
	if !c.useSignIn(r.Context(), ws, raw) {
		consoleRedirect(w, r, AskAccount)
		return
	}
	c.audit(r.Context(), st, "connected", "")
	consoleRedirect(w, r, "")
}

// useSignIn puts the sign-in the Agent just stored to use, and reports whether it did. The
// caller has checked that the browser is the member's. A sign-in that would replace another account
// is left for the member to confirm: posts then go out under another name, and the permissions given
// for the old account end. So is one whose Agent does not say, or refuses: the Console's card asks.
func (c API) useSignIn(ctx context.Context, ws agentsignin.Workspace, answer []byte) bool {
	var out struct {
		Pending struct {
			SignInID string `json:"signInId"`
			Ready    bool   `json:"ready"`
		} `json:"pending"`
	}
	if json.Unmarshal(answer, &out) != nil || !out.Pending.Ready || out.Pending.SignInID == "" {
		return false
	}
	defer c.cp.Lock(ws.MV.MembershipID)()
	const path = "/connections/teams/confirm"
	body, _ := json.Marshal(agentConfirm{SignInID: out.Pending.SignInID})
	header, mark, err := c.cp.SignMember(ws, http.MethodPost, path, body)
	if err != nil {
		log.Printf("teams oauth: sign the confirmation: %v", err)
		return false
	}
	var hdr map[string]string
	if mark != "" {
		hdr = map[string]string{header: mark}
	}
	status, _, err := agentsignin.Call(ctx, c.cp.AgentClient(), ws.RT, http.MethodPost, path, body, hdr)
	if err != nil || status != http.StatusOK {
		log.Printf("teams oauth: the sign-in waits for the member's confirmation (%d %v)", status, err)
		return false
	}
	if _, err := c.KeepAccount(ctx, ws); err != nil {
		log.Printf("teams: end the permissions of another account: %v", err)
	}
	return true
}

type agentConfirm struct {
	SignInID string `json:"signInId"`
}

// TokenIn is the Agent's request. The directory, the endpoints and the scopes are the
// tenant's app's and cannot be named. ClientID and DirectoryID on a renewal say which app the
// grant came from.
type TokenIn struct {
	GrantType    string `json:"grantType"`
	State        string `json:"state"`
	Code         string `json:"code"`
	CodeVerifier string `json:"codeVerifier"`
	RefreshToken string `json:"refreshToken"`
	ClientID     string `json:"clientId"`
	DirectoryID  string `json:"directoryId"`
}

// TokenOut is what the Agent stores. Account is present after a code exchange only.
type TokenOut struct {
	AccessToken  string             `json:"accessToken"`
	RefreshToken string             `json:"refreshToken,omitempty"`
	ExpiresIn    int64              `json:"expiresIn"`
	Scope        string             `json:"scope"`
	ClientID     string             `json:"clientId"`
	DirectoryID  string             `json:"directoryId"`
	Account      *teamsauth.Account `json:"account,omitempty"`
}

type AppOut struct {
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

// AppState (GET /internal/teams/app) is what the Agent checks before it posts or searches.
func (c API) AppState(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	w.Header().Set("Cache-Control", "no-store")
	app, ok, err := c.cp.App(r.Context(), mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "not_configured", "this tenant no longer has a Microsoft Teams app"})
		return
	}
	writeJSON(w, http.StatusOK, AppOut{ClientID: app.ClientID, DirectoryID: app.DirectoryID, Post: app.Post, Mentions: app.Mentions,
		Files: app.Post && app.Files, Chats: app.Chats, Unattended: app.Unattended})
}

// Token (POST /internal/teams/oauth/token) runs the code exchange or a renewal with the app
// of the caller's own tenant. Nothing in the request chooses where the secret goes.
func (c API) Token(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	w.Header().Set("Cache-Control", "no-store")
	var in TokenIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid json"})
		return
	}
	app, ok, err := c.cp.App(r.Context(), mv.TenantID)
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
		form.Set("redirect_uri", c.cp.RedirectURI())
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
			adminnotice.OAuthSecretRefused(r.Context(), c.cp.Store(), mv.TenantID, Provider, app.SecretRev)
		}
		if terr.Refused {
			writeJSON(w, http.StatusBadRequest, refusal{refusalError{terr.Code, terr.Error(), terr.AADSTS}})
			return
		}
		writeAPIErr(w, tokenAPIErr(terr))
		return
	}
	out := TokenOut{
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

// refusal is an error answer that also carries Entra's number (AADSTS), so that the member can
// be told why a sign-in ended.
type refusal struct {
	Error refusalError `json:"error"`
}

type refusalError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	AADSTS  int    `json:"aadsts,omitempty"`
}

// tokenAPIErr maps a token request that failed without a refusal. A refusal is a 400
// (refusal), which the Agent does not retry.
func tokenAPIErr(e *teamsauth.Error) *apiError {
	switch {
	case e.Code == teamsauth.CodeInternal:
		return internalErr(e.Err)
	case e.Code == teamsauth.CodeUnreachable:
		u := tokengrant.UpstreamErr(e.Code, "microsoft", e.Err)
		return &apiError{u.Status, u.Code, u.Message}
	}
	return &apiError{http.StatusBadGateway, e.Code, e.Error()}
}
