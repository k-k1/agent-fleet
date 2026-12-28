package main

// Sign-in for registered MCP servers that require OAuth (ADR 0119 decisions 3, 4 and 10).
// Agent Fleet is the OAuth client here; this is the opposite direction from internal/mcpoauth,
// where the Control Plane is the authorization server of its own /mcp.
//
//	Console ──POST /api/mcp-servers/{id}/oauth/start──► CP: mint state, ask the Agent for the
//	                                                    authorization URL, record the state
//	member's browser ──► the MCP server's authorization server ──► GET /oauth2/mcp/callback
//	CP: consume the state once, require the browser's session to be the member who started it,
//	    forward code / iss / state to that workspace's Agent, redirect to the Console
//
// The split is the connections one (oauth_jira.go) without the token exchange: the verifier,
// the code exchange and the tokens stay in the Agent, so nothing in this file ever holds a
// token, a code's meaning or a verifier. The code is forwarded and forgotten.
//
// /oauth2/ is auth-exempt (routes.go), so the callback owns its own session gate: authGate does
// not run the "is there a session" check for it, and a missing check here would let any
// browser holding a leaked state complete somebody else's sign-in.
//
// Wire shapes the Console consumes (console/src/features/settings/mcp/):
//
//	POST   /api/mcp-servers/{id}/oauth/start   body {registration?: "dcr"|"cimd"|"preregistered", scope?, grantGroup?, alone?}
//	       200 {authorize_url, issuer, registration, scope?}
//	       409 client_id_needed {error:{code,message,issuer}}: enter a client id for that issuer
//	       409 grant_group_changed: the server is no longer in the grant group (status grantGroup) the
//	           body names
//	       409 shared_signin_unavailable: still that group, but this sign-in cannot be the group's now;
//	           the same body with alone:true signs this server in on its own
//	       other refusals: {error:{code,message,issuer?,registration?}} (codes: mcpreg.OAuthErr*)
//	GET    /api/mcp-servers/{id}/oauth         Agent status (mcpreg.OAuthStatus), proxied
//	       grantGeneration?: opaque identifier that changes with a new grant
//	DELETE /api/mcp-servers/{id}/oauth[?grantGroup=]  {serverId, issuer, hadGrant, revoked}; 409 grant_group_changed
//	       as for the start; without grantGroup there is no check
//	PUT    /api/mcp-servers/{id}/oauth/client  body {issuer, clientId, clientSecret?}, proxied
//	GET    /oauth2/mcp/callback                → 302 /?mcp_oauth=ok|failed&server=<id>[&reason=<code>][&registration=<path>]

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	mcpClientOAuthCallbackPath = "/oauth2/mcp/callback"
	mcpClientOAuthCIMDPath     = "/oauth/mcp-client.json"
	mcpClientOAuthAudit        = "mcp.client_oauth"
	// mcpClientGrantGroupMax bounds the digest the Console echoes (the Agent's is 32 hex characters).
	mcpClientGrantGroupMax = 128
	mcpClientStartBodyMax  = 4 << 10
)

var mcpServerIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// mcpClientOAuthReasons is the closed set of failure reasons the callback redirect may carry.
// The Agent's code is mapped through it, so nothing the Agent or the authorization server said
// reaches the address bar except one of these words.
var mcpClientOAuthReasons = map[string]bool{
	"state_unknown": true, "state_expired": true, "state_mismatch": true, "session": true,
	"authorization_denied": true, "iss_mismatch": true, "iss_missing": true, "no_code": true,
	"token_exchange_failed": true, "workspace_unreachable": true, "internal": true, "failed": true,
	"grant_group_changed": true,
}

var mcpClientOAuthRegistrations = map[string]bool{"preregistered": true, "cimd": true, "dcr": true}

// mcpSignInCP is all the sign-in may ask of the Control Plane. It never holds a *manager: a new need
// is a new method here, so that what ties it to package main stays in one list.
type mcpSignInCP interface {
	Store() store.Store
	PublicBaseURL() string
	// ClientName is what this deployment calls itself to an authorization server.
	ClientName(ctx context.Context) string
	// AgentClient reaches an Agent. Never use another client: only this one finds a Workspace made
	// after this process started.
	AgentClient() *http.Client
	// CallbackCaller names the browser that reached a callback, whose path no gate runs for. ok is
	// false without a session that is allowed now.
	CallbackCaller(r *http.Request) (ident store.Identity, ok bool)
	// Workspace is the workspace of an active membership; ok is false when there is none.
	Workspace(ctx context.Context, identityID, membershipID string) (ws agentsignin.Workspace, ok bool)
}

// mcpSignIn holds nothing of its own, so it is made anew wherever it is needed.
type mcpSignIn struct{ cp mcpSignInCP }

func (c mcpSignIn) base() string { return strings.TrimRight(c.cp.PublicBaseURL(), "/") }

// callAgent sends one request to the member's Agent and returns the status and the (bounded) body.
func (c mcpSignIn) callAgent(ctx context.Context, ws agentsignin.Workspace, method, path string, body any) (int, []byte, error) {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	return agentsignin.Call(ctx, c.cp.AgentClient(), ws.RT, method, path, raw, nil)
}

// handleMCPClientOAuthCIMD serves the deployment's client ID metadata document: one per
// deployment, whose client_id is its own URL. CIMD needs an https URL the authorization server
// can fetch, so anything else answers 404 and the Agent never offers it.
func (c mcpSignIn) handleMCPClientOAuthCIMD(w http.ResponseWriter, r *http.Request) {
	base := c.base()
	if !strings.HasPrefix(base, "https://") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(mcpClientCIMDWire{
		ClientID:                base + mcpClientOAuthCIMDPath,
		ClientName:              c.cp.ClientName(r.Context()),
		RedirectURIs:            []string{base + mcpClientOAuthCallbackPath},
		TokenEndpointAuthMethod: "none",
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
	})
}

// mcpClientCIMDWire is the client ID metadata document (draft-ietf-oauth-client-id-metadata-document).
type mcpClientCIMDWire struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
}

func (c mcpSignIn) auditMCPClientOAuth(ctx context.Context, st store.MCPClientOAuthState, event, reason string) {
	target := st.ServerName
	if target == "" {
		target = st.ServerID
	}
	// Detail names the server and the authorization server; a code, token or verifier is never
	// among what this function is given.
	detail := "event=" + event + " server=" + st.ServerID + " issuer=" + agentsignin.ClipAudit(st.Issuer)
	if st.Registration != "" {
		detail += " registration=" + st.Registration
	}
	if reason != "" {
		detail += " reason=" + reason
	}
	if err := c.cp.Store().InsertAudit(ctx, store.AuditLog{
		ID: store.NewID(), TenantID: st.TenantID, ActorKind: "user", ActorID: st.IdentityID,
		Action: mcpClientOAuthAudit, Target: target, Detail: detail,
		HTTPStatus: http.StatusOK, At: store.NowTS(),
	}); err != nil {
		log.Printf("mcp client oauth: audit %s: %v", event, err)
	}
}

// handleMCPClientOAuthStart (POST /api/mcp-servers/{id}/oauth/start) prepares the sign-in and
// returns the URL to open.
func (c mcpSignIn) handleMCPClientOAuthStart(w http.ResponseWriter, r *http.Request, ws agentsignin.Workspace) {
	serverID := r.PathValue("id")
	if !mcpServerIDRe.MatchString(serverID) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid server id"})
		return
	}
	base := c.base()
	if base == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "no_public_base_url",
			"signing in to an MCP server needs a callback URL, but this deployment has no PUBLIC_BASE_URL set — ask the operator"})
		return
	}
	var in struct {
		Registration string `json:"registration"`
		Scope        string `json:"scope"`
		// GrantGroup is the status digest the Console acted on; the Agent refuses a start for
		// another group. Absent from an older Console: no check.
		GrantGroup string `json:"grantGroup"`
		// Alone is the member's confirmed answer to shared_signin_unavailable; it needs GrantGroup.
		Alone bool `json:"alone"`
	}
	b, rerr := io.ReadAll(io.LimitReader(r.Body, mcpClientStartBodyMax+1))
	if rerr != nil || len(b) > mcpClientStartBodyMax {
		// Cut off or unreadable: a valid prefix of it must not be taken for the whole request.
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "unreadable or oversized body"})
		return
	}
	if len(bytes.TrimSpace(b)) > 0 {
		if json.Unmarshal(b, &in) != nil {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
			return
		}
	}
	if len(in.GrantGroup) > mcpClientGrantGroupMax || (in.Alone && in.GrantGroup == "") {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid grant group"})
		return
	}
	if in.Registration != "" && !mcpClientOAuthRegistrations[in.Registration] {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "unknown registration path"})
		return
	}
	cimd := ""
	if strings.HasPrefix(base, "https://") {
		cimd = base + mcpClientOAuthCIMDPath
	}
	state := randHex(32)
	startBody := map[string]any{
		"state": state, "redirectUri": base + mcpClientOAuthCallbackPath, "cimdUrl": cimd,
		"clientName":   c.cp.ClientName(r.Context()),
		"registration": in.Registration, "scope": in.Scope, "grantGroup": in.GrantGroup,
	}
	if in.Alone {
		startBody["alone"] = true
	}
	status, raw, err := c.callAgent(r.Context(), ws, http.MethodPost,
		"/mcp-servers/"+url.PathEscape(serverID)+"/oauth/start", startBody)
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "workspace_unreachable", "workspace agent unreachable (is the workspace running?)"})
		return
	}
	if status != http.StatusOK {
		agentsignin.WriteError(w, status, raw)
		return
	}
	var out struct {
		AuthorizeURL string `json:"authorizeUrl"`
		ServerName   string `json:"serverName"`
		Issuer       string `json:"issuer"`
		Registration string `json:"registration"`
		Scope        string `json:"scope"`
	}
	if json.Unmarshal(raw, &out) != nil || out.AuthorizeURL == "" {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_error", "the workspace agent returned no authorization URL"})
		return
	}
	now := time.Now()
	st := store.MCPClientOAuthState{
		IdentityID: ws.Ident.ID, MembershipID: ws.MV.MembershipID, TenantID: ws.MV.TenantID,
		WorkspaceID: ws.ID, ServerID: serverID, ServerName: out.ServerName,
		Issuer: out.Issuer, Registration: out.Registration, ExpiresAt: now.Add(agentsignin.StateTTL).Unix(),
	}
	if err := c.cp.Store().PutMCPClientOAuthState(r.Context(), state, st, now.Unix()); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	c.auditMCPClientOAuth(r.Context(), st, "started", "")
	writeJSON(w, http.StatusOK, mcpClientStartWire{
		AuthorizeURL: out.AuthorizeURL, Issuer: out.Issuer, Registration: out.Registration, Scope: out.Scope,
	})
}

// mcpClientStartWire is the answer to the Console's sign-in start.
type mcpClientStartWire struct {
	AuthorizeURL string `json:"authorize_url"`
	Issuer       string `json:"issuer"`
	Registration string `json:"registration"`
	Scope        string `json:"scope,omitempty"`
}

// consoleRedirect sends the browser back to the Console with the outcome and nothing else. The
// target is a fixed origin-relative path: no request parameter chooses where the browser goes,
// and every value placed in the query is from a closed set or a server id this handler
// validated, so there is no open redirect and no code, token or provider text in the URL.
func consoleRedirect(w http.ResponseWriter, r *http.Request, ok bool, serverID, reason, registration string) {
	q := url.Values{}
	if ok {
		q.Set("mcp_oauth", "ok")
	} else {
		q.Set("mcp_oauth", "failed")
		if !mcpClientOAuthReasons[reason] {
			reason = "failed"
		}
		q.Set("reason", reason)
	}
	if mcpServerIDRe.MatchString(serverID) {
		q.Set("server", serverID)
	}
	if mcpClientOAuthRegistrations[registration] {
		q.Set("registration", registration)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, "/?"+q.Encode(), http.StatusFound)
}

// handleMCPClientOAuthCallback (GET /oauth2/mcp/callback) finishes a sign-in.
func (c mcpSignIn) handleMCPClientOAuthCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	if state == "" || len(state) > agentsignin.MaxCallbackParam {
		consoleRedirect(w, r, false, "", "state_unknown", "")
		return
	}
	// The state is spent before anything else is checked, so every outcome below, a refusal
	// included, leaves it unusable.
	st, ok, expired, err := c.cp.Store().TakeMCPClientOAuthState(r.Context(), state, time.Now().Unix())
	if err != nil {
		log.Printf("mcp client oauth: take state: %v", err)
		consoleRedirect(w, r, false, "", "internal", "")
		return
	}
	if st.ServerID == agentsignin.TeamsServerID {
		consoleRedirect(w, r, false, "", "state_unknown", "") // not an MCP sign-in (oauth_teams.go)
		return
	}
	if !ok {
		if expired {
			c.auditMCPClientOAuth(r.Context(), st, "failed", "state_expired")
			c.abandonMCPClientOAuth(r.Context(), st, state)
			consoleRedirect(w, r, false, st.ServerID, "state_expired", st.Registration)
			return
		}
		consoleRedirect(w, r, false, "", "state_unknown", "")
		return
	}
	// forwarded is true once the Agent has seen the callback: it spends its own pending entry
	// then, so there is nothing to abandon.
	forwarded := false
	fail := func(reason string) {
		c.auditMCPClientOAuth(r.Context(), st, "failed", reason)
		if !forwarded {
			c.abandonMCPClientOAuth(r.Context(), st, state)
		}
		consoleRedirect(w, r, false, st.ServerID, reason, st.Registration)
	}
	// The browser must be the member who started the sign-in: without this, whoever obtains
	// the redirect URL (a shared link, a proxy log) could finish the flow in their own browser,
	// or push the code into another member's workspace.
	ident, ok := c.cp.CallbackCaller(r)
	if !ok || ident.ID != st.IdentityID {
		fail("session")
		return
	}
	code, iss, aserr := q.Get("code"), q.Get("iss"), q.Get("error")
	if len(code) > agentsignin.MaxCallbackParam || len(iss) > agentsignin.MaxCallbackParam {
		fail("failed")
		return
	}
	// The membership must still be active, and the workspace is the one that began the flow.
	ws, ok := c.cp.Workspace(r.Context(), st.IdentityID, st.MembershipID)
	if !ok || ws.ID != st.WorkspaceID {
		fail("workspace_unreachable")
		return
	}
	body := map[string]string{"state": state, "code": code, "iss": iss}
	if aserr != "" {
		// The AS's own text is not forwarded, only a closed set: invalid_target tells the Agent
		// the AS refuses one sign-in for several servers, so the group's next one asks for one.
		body["error"] = "authorization_error"
		if aserr == "invalid_target" {
			body["error"] = aserr
		}
		body["code"] = ""
	}
	status, raw, err := c.callAgent(r.Context(), ws, http.MethodPost,
		"/mcp-servers/"+url.PathEscape(st.ServerID)+"/oauth/callback", body)
	if err != nil {
		fail("workspace_unreachable") // the Agent saw nothing, so it is still told to drop the verifier
		return
	}
	forwarded = true
	if status != http.StatusOK {
		var e agentsignin.Error
		reason := "failed"
		if json.Unmarshal(raw, &e) == nil && mcpClientOAuthReasons[e.Error.Code] {
			reason = e.Error.Code
		}
		if e.Error.Issuer != "" {
			st.Issuer = e.Error.Issuer
		}
		if mcpClientOAuthRegistrations[e.Error.Registration] {
			st.Registration = e.Error.Registration
		}
		fail(reason)
		return
	}
	var done struct {
		Issuer       string `json:"issuer"`
		Registration string `json:"registration"`
	}
	_ = json.Unmarshal(raw, &done)
	if done.Issuer != "" {
		st.Issuer = done.Issuer
	}
	if mcpClientOAuthRegistrations[done.Registration] {
		st.Registration = done.Registration
	}
	c.auditMCPClientOAuth(r.Context(), st, "completed", "")
	consoleRedirect(w, r, true, st.ServerID, "", st.Registration)
}

// abandonMCPClientOAuth tells the Agent to drop the verifier it holds for a state that failed
// here. The Agent expires it on its own; this only shortens the window. Best effort.
func (c mcpSignIn) abandonMCPClientOAuth(ctx context.Context, st store.MCPClientOAuthState, state string) {
	ws, ok := c.cp.Workspace(ctx, st.IdentityID, st.MembershipID)
	if !ok || ws.ID != st.WorkspaceID {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, agentsignin.AbandonTimeout)
	defer cancel()
	_, _, _ = c.callAgent(ctx, ws, http.MethodPost,
		"/mcp-servers/"+url.PathEscape(st.ServerID)+"/oauth/callback",
		map[string]string{"state": state, "error": "abandoned"})
}

// handleMCPClientOAuthDisconnect (DELETE /api/mcp-servers/{id}/oauth) revokes at the
// authorization server when it offers revocation and deletes the grant either way. It is a CP
// handler rather than a plain proxy so the disconnect is audited.
func (c mcpSignIn) handleMCPClientOAuthDisconnect(w http.ResponseWriter, r *http.Request, ws agentsignin.Workspace) {
	serverID := r.PathValue("id")
	if !mcpServerIDRe.MatchString(serverID) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid server id"})
		return
	}
	path := "/mcp-servers/" + url.PathEscape(serverID) + "/oauth"
	// An unparsable, repeated or empty guard is refused, never read as "no guard": that would turn
	// a damaged one into the unconditional disconnect.
	q, qerr := url.ParseQuery(r.URL.RawQuery)
	if vals, present := q["grantGroup"]; qerr != nil || (present && (len(vals) != 1 || vals[0] == "" || len(vals[0]) > mcpClientGrantGroupMax)) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid grant group"})
		return
	} else if present {
		path += "?grantGroup=" + url.QueryEscape(vals[0])
	}
	status, raw, err := c.callAgent(r.Context(), ws, http.MethodDelete, path, nil)
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "workspace_unreachable", "workspace agent unreachable (is the workspace running?)"})
		return
	}
	if status != http.StatusOK {
		agentsignin.WriteError(w, status, raw)
		return
	}
	var out struct {
		ServerID string `json:"serverId"`
		Issuer   string `json:"issuer"`
		HadGrant bool   `json:"hadGrant"`
		Revoked  bool   `json:"revoked"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_error", "unreadable answer from the workspace agent"})
		return
	}
	// A sign-in still open in a browser tab must not complete after the disconnect. A guarded one
	// ends the group's sign-ins only, and the Agent has dropped those: the callbacks of the rows left
	// here are refused by it, so the server's other open sign-ins (its own, confirmed in another tab)
	// are not removed.
	if guarded := r.URL.Query().Has("grantGroup"); !guarded {
		if err := c.cp.Store().DeleteMCPClientOAuthStates(r.Context(), ws.MV.MembershipID, serverID); err != nil {
			log.Printf("mcp client oauth: drop open sign-ins: %v", err)
		}
	}
	if out.HadGrant {
		reason := ""
		if !out.Revoked {
			reason = "not_revoked_at_as"
		}
		c.auditMCPClientOAuth(r.Context(), store.MCPClientOAuthState{
			IdentityID: ws.Ident.ID, TenantID: ws.MV.TenantID, ServerID: serverID, Issuer: out.Issuer,
		}, "disconnected", reason)
	}
	writeJSON(w, http.StatusOK, out)
}
