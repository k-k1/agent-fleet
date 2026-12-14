package mcpreg

// OAuth sign-in for registered MCP servers (ADR 0119 decisions 3-5, 10). The Control Plane
// owns the public callback and the CSRF state; everything that touches a secret happens here:
//
//	StartOAuth     discover, pick the client identity, keep the PKCE verifier, return the
//	               authorization URL
//	CompleteOAuth  validate iss, exchange the code with the verifier, store the grant
//
// Prohibitions this file keeps: a verifier, code or token is never logged, put in an error
// message or returned to the caller (the Control Plane forwards what it gets, so anything
// returned here can reach the browser); every request to the authorization server goes
// through oauthHTTP, which follows no redirect (a 307 would replay a client secret or an
// authorization code to wherever the AS points).

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// OAuthRegPreregistered is the registration path of a client id the member entered.
const OAuthRegPreregistered = "preregistered"

// Wire codes of OAuthError. The Console and the Control Plane's callback redirect map each to
// its own text; add, never rename.
const (
	OAuthErrNotFound         = "mcp_not_found"
	OAuthErrNotOAuthServer   = "not_oauth_server"
	OAuthErrNotRequired      = "oauth_not_required"
	OAuthErrDiscovery        = "oauth_discovery_failed"
	OAuthErrEndpoints        = "as_endpoints_unusable"
	OAuthErrClientIDNeeded   = "client_id_needed"
	OAuthErrRegistration     = "registration_failed"
	OAuthErrBadRequest       = "bad_request"
	OAuthErrStateUnknown     = "state_unknown"
	OAuthErrStateMismatch    = "state_mismatch"
	OAuthErrDenied           = "authorization_denied"
	OAuthErrNoCode           = "no_code"
	OAuthErrIssMismatch      = "iss_mismatch"
	OAuthErrIssMissing       = "iss_missing"
	OAuthErrTokenExchange    = "token_exchange_failed"
	OAuthErrInternal         = "store_failed"
	OAuthErrGroupChanged     = "grant_group_changed"
	oauthStateTTL            = 10 * time.Minute
	maxPendingAuth           = 128
	oauthHTTPTimeout         = 15 * time.Second
	maxOAuthBody             = 64 << 10
	maxScopeLen              = 1024
	pkceVerifierBytes        = 32
	minStateLen, maxStateLen = 16, 256
)

// OAuthErrSharedUnavailable: the server is still in the group the caller saw, but this sign-in
// cannot be the group's now (discovery chose another issuer, or the set no longer fits).
const OAuthErrSharedUnavailable = "shared_signin_unavailable"

// OAuthError is a refusal with a stable code. Message is safe to show to the member: it never
// carries a value the AS or the caller sent.
type OAuthError struct {
	Status  int
	Code    string
	Message string
	// Issuer and Registration say which authorization server and client path the refusal
	// concerns, when that is known.
	Issuer       string
	Registration string
}

func (e *OAuthError) Error() string { return e.Code + ": " + e.Message }

func oerr(status int, code, msg string) *OAuthError {
	return &OAuthError{Status: status, Code: code, Message: msg}
}

// Seams for tests; production values only.
var (
	oauthNow      = time.Now
	updateSecrets = secrets.Update
	// completeAfterExchange runs between a code exchange and the store phase; tests only.
	completeAfterExchange = func() {}
	// oauthHTTP is the client for every request to an authorization server: the process's
	// default transport (the workspace's own egress, as the probe), no redirects.
	oauthHTTP = func() *http.Client {
		return &http.Client{
			Timeout:       oauthHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
)

// StartRequest is what the Control Plane sends to prepare an authorization URL.
type StartRequest struct {
	State       string `json:"state"`
	RedirectURI string `json:"redirectUri"`
	// CIMDURL is the deployment's client ID metadata document; empty when it has no https
	// PUBLIC_BASE_URL, which takes CIMD off the list.
	CIMDURL    string `json:"cimdUrl,omitempty"`
	ClientName string `json:"clientName,omitempty"`
	// Registration forces one path: "dcr" (the retry after a CIMD failure), "cimd" or
	// "preregistered". Empty follows the specification's order.
	Registration string `json:"registration,omitempty"`
	// Scope replaces the challenge's scope for this request (a step-up).
	Scope string `json:"scope,omitempty"`
	// GrantGroup is the OAuthStatus.GrantGroup the Console acted on. When set, the start is
	// refused with 409 grant_group_changed unless the server is still in that group and this
	// sign-in would still be that group's. Empty: no check.
	GrantGroup string `json:"grantGroup,omitempty"`
	// Alone signs this server in on its own, whatever its group could share: the member's
	// confirmed answer to OAuthErrSharedUnavailable. It needs GrantGroup, so the group the
	// member saw is still checked.
	Alone bool `json:"alone,omitempty"`
}

// StartResult is what the Console needs to open the authorization page and to say how the
// client was identified.
type StartResult struct {
	AuthorizeURL string `json:"authorizeUrl"`
	ServerName   string `json:"serverName"`
	Issuer       string `json:"issuer"`
	Registration string `json:"registration"`
	Scope        string `json:"scope,omitempty"`
}

// pendingAuth is one authorization in flight, bound to its state. It lives in memory only:
// the verifier must not reach disk, and a restart inside the 10 minutes costs a new sign-in.
type pendingAuth struct {
	serverID, serverName string
	issuer               string
	issParam             bool
	registration         string
	clientID, secret     string
	tokenAuth            string
	tokenEndpoint        string
	revocationEndpoint   string
	resource             string
	// group and members are what the grant is for: the signed-in server alone, or every server of
	// its tenant client's group (oauth_grant_set.go). Each member's URL is an RFC 8707 resource.
	group   string
	members []secrets.MCPOAuthGrantMember
	// ends are the disconnect counts of the server and the group when the sign-in started: a
	// disconnect after that ends this sign-in too, even one already past its callback.
	ends        [2]uint64
	scope       string
	redirectURI string
	verifier    string
	expires     time.Time
	// tenantClient is the definition's tenant client when the sign-in started, whatever
	// registration path it took: a tenant fetch that changes it ends every sign-in (endedOAuth).
	tenantClient *secrets.MCPTenantClient
	// guardedShared: the member asked for this group's sign-in by its digest. The callback must not
	// fall back to a sign-in of this server alone (it ends in a conflict instead).
	guardedShared bool
	// catalog: the definition was added from the MCP catalog when the sign-in started, and
	// catalogGen the generation of its gate it was checked at (catalogGateT).
	catalog    bool
	catalogGen uint64
	// pinned: the definition was catalog-pinned (tenantPinned) when the sign-in started, so the
	// Control Plane must confirm its pin before the code is spent. Not pinGen != 0: a cache from a
	// Control Plane that sends no generation is pinned at 0, and is checked all the same.
	pinned bool
	// pinGen is the pin generation the sign-in was started at (pinGenOf); the grant records it.
	pinGen int64
}

var (
	pendingMu    sync.Mutex
	pendingAuths = map[string]*pendingAuth{}
	// exchanging counts, per server, the callbacks that took their pending record and have not
	// returned yet. Between the two the attempt is neither pending nor stored, and the Console must
	// not read that gap as a failure (OAuthStatus.Exchanging).
	exchanging = map[string]int{}
	// attemptMoves counts, per server, every time a callback takes a pending record or returns. A
	// status read compares it across its read of the store (attemptMark), so it never pairs the grant
	// from before an exchange with the "nothing in flight" from after it.
	attemptMoves = map[string]uint64{}
	// dcrMu serializes dynamic registrations so two sign-ins started together register one
	// client, not two.
	dcrMu sync.Mutex
)

func putPending(state string, p *pendingAuth) *OAuthError {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	now := oauthNow()
	for k, v := range pendingAuths {
		if now.After(v.expires) {
			delete(pendingAuths, k)
		}
	}
	if len(pendingAuths) >= maxPendingAuth {
		return oerr(http.StatusTooManyRequests, OAuthErrBadRequest, "too many sign-ins in progress")
	}
	if _, dup := pendingAuths[state]; dup {
		return oerr(http.StatusBadRequest, OAuthErrBadRequest, "state already in use")
	}
	pendingAuths[state] = p
	return nil
}

// takePending removes and returns the pending authorization for state: exactly once, expired
// or not. A live one is counted as exchanging in the same critical section, so a status read
// never sees the attempt as neither pending nor exchanging; the caller must call done when the
// callback has returned (its grant stored or its failure decided).
func takePending(state string) (p *pendingAuth, done func(), ok bool) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	p, ok = pendingAuths[state]
	delete(pendingAuths, state)
	if !ok || oauthNow().After(p.expires) {
		return nil, nil, false
	}
	exchanging[p.serverID]++
	attemptMoves[p.serverID]++
	return p, func() {
		pendingMu.Lock()
		defer pendingMu.Unlock()
		attemptMoves[p.serverID]++
		if exchanging[p.serverID]--; exchanging[p.serverID] <= 0 {
			delete(exchanging, p.serverID)
		}
	}, true
}

// attemptMark is serverID's count of callback moves (attemptMoves).
func attemptMark(serverID string) uint64 {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	return attemptMoves[serverID]
}

func validState(s string) bool {
	if len(s) < minStateLen || len(s) > maxStateLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// validScope reports whether s is a well-formed scope parameter (RFC 6749 §3.3).
func validScope(s string) bool {
	if len(s) > maxScopeLen {
		return false
	}
	for _, tok := range strings.Fields(s) {
		for i := 0; i < len(tok); i++ {
			c := tok[i]
			if c < 0x21 || c == 0x22 || c == 0x5c || c > 0x7e {
				return false
			}
		}
	}
	return true
}

func redirectURIUsable(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && u.Fragment == "" && u.User == nil &&
		(u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHost(u.Hostname())))
}

// selectScope is the scope of the first authorization request (ADR 0119 decision 4): the
// definition's own scopes when it carries them (ADR 0146 decision 2), else the challenge's
// scope when it has one, else the protected resource's scopes_supported; plus offline_access
// when the authorization server lists it.
func selectScope(defScopes []string, challenge string, prmScopes, asScopes []string) string {
	var scopes []string
	switch f := strings.Fields(challenge); {
	case len(defScopes) > 0:
		scopes = append(scopes, defScopes...)
	case len(f) > 0:
		scopes = f
	default:
		scopes = append(scopes, prmScopes...)
	}
	has := func(s string) bool {
		for _, x := range scopes {
			if x == s {
				return true
			}
		}
		return false
	}
	if !has("offline_access") {
		for _, s := range asScopes {
			if s == "offline_access" {
				scopes = append(scopes, s)
				break
			}
		}
	}
	return strings.Join(scopes, " ")
}

// authParamsByIssuer are the authorization-request parameters an authorization server needs
// beyond the specification's, keyed by the issuer its metadata states (ADR 0146 decision 2). A
// table in code, not a field an admin fills in: these parameters change what the member grants.
//
// Google lists no offline_access scope; it issues a refresh token only for access_type=offline,
// and only on an authorization the member consented to, so a member who consented before gets
// none without prompt=consent. That holds on every sign-in, not only the first: a sign-in
// replaces the stored grant, refresh token included, so one made without consent would leave a
// grant that dies with its access token after an hour.
var authParamsByIssuer = map[string]url.Values{
	"https://accounts.google.com": {"access_type": {"offline"}, "prompt": {"consent"}},
}

// issuerAuthParams returns the extra authorization parameters for issuer, nil when it has none.
// The lookup takes the root-path "/" allowance and nothing else.
func issuerAuthParams(issuer string) url.Values {
	for k, v := range authParamsByIssuer {
		if issuerEquivalent(k, issuer) {
			return v
		}
	}
	return nil
}

// splitScopes turns a scope string into its individual scopes. RFC 6749 §3.3 says
// space-delimited, but some authorization servers (GitHub) answer comma-separated; splitting on
// both keeps "a,b" from reading as one scope and from never matching "a" in a comparison. It
// drops empties and repeats and keeps first-seen order. Apply it at read time: grants already
// stored with commas must work too, and the stored string stays as received.
func splitScopes(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// unionScope joins two scope strings space-separated, so a grant stored comma-separated still
// de-duplicates against the step-up scope.
func unionScope(a, b string) string {
	return strings.Join(splitScopes(a+" "+b), " ")
}

func pkcePair() (verifier, challenge string, err error) {
	b := make([]byte, pkceVerifierBytes)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// discoverForSignIn asks the server for its challenge the way the connection test does (the
// stateless server/discover call, with the definition's static headers) and runs the P1
// discovery on the answer.
//
// A server may leave server/discover public and challenge only a later request: the challenge is
// looked for by the connection test's own sequence (signInChallenge). A definition added from the
// catalog is discovered under the catalog's network rules (catalog_net.go).
func discoverForSignIn(ctx context.Context, d ServerDef) (OAuthReport, bool) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if d.CatalogRef != nil {
		ctx = withCatalogNet(ctx)
	}
	return probeOAuth(ctx, d.URL, signInChallenge(ctx, d))
}

// signInChallenge is the header of the first 401 the connection test's own sequence meets
// (probeHTTP under a challenge sink), or an empty header when none answers 401.
func signInChallenge(ctx context.Context, d ServerDef) http.Header {
	var h http.Header
	probeHTTP(withChallengeSink(ctx, &h), d)
	if h == nil {
		return http.Header{}
	}
	return h
}

func endpointUsable(raw string) bool {
	u, err := url.Parse(raw)
	return metadataURLUsable(u, err)
}

// clientIdentity is the client the authorization is made as.
type clientIdentity struct {
	path, id, secret, tokenAuth string
}

func tokenAuthFor(secret string, methods []string) string {
	if secret == "" {
		return "none"
	}
	basic, post := false, false
	for _, m := range methods {
		switch m {
		case "client_secret_basic":
			basic = true
		case "client_secret_post":
			post = true
		}
	}
	if post && !basic {
		return "post"
	}
	return "basic"
}

func hasReg(srv OAuthServer, path string) bool {
	for _, r := range srv.Registration {
		if r == path {
			return true
		}
	}
	return false
}

// storedClientForIssuer prefers an exact issuer among eligible clients, even if an older
// entry under the equivalent root spelling comes first in the store.
func storedClientForIssuer(clients []secrets.MCPOAuthClient, issuer string, eligible func(secrets.MCPOAuthClient) bool) *secrets.MCPOAuthClient {
	var fallback *secrets.MCPOAuthClient
	for i := range clients {
		c := &clients[i]
		if !eligible(*c) {
			continue
		}
		if c.Issuer == issuer {
			return c
		}
		if fallback == nil && issuerEquivalent(c.Issuer, issuer) {
			fallback = c
		}
	}
	return fallback
}

// chooseClient follows the registration order: pre-registered (the tenant's client for this
// issuer first, then one the member entered), CIMD, DCR, then "client id needed". force pins one
// path.
func chooseClient(ctx context.Context, d ServerDef, srv OAuthServer, req StartRequest) (clientIdentity, *OAuthError) {
	force := req.Registration
	switch force {
	case "", OAuthRegPreregistered, OAuthRegCIMD, OAuthRegDCR:
	default:
		return clientIdentity{}, oerr(http.StatusBadRequest, OAuthErrBadRequest, "unknown registration path")
	}
	data, err := secrets.Load()
	if err != nil {
		return clientIdentity{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be read")
	}
	if force == "" || force == OAuthRegPreregistered {
		if cl, ok := tenantClient(d, srv); ok {
			return cl, nil
		}
		c := storedClientForIssuer(data.MCPOAuthClients, srv.Issuer, func(c secrets.MCPOAuthClient) bool {
			return c.Kind == OAuthRegPreregistered && c.ServerID == d.ID
		})
		if c != nil {
			return clientIdentity{OAuthRegPreregistered, c.ClientID, c.ClientSecret, tokenAuthFor(c.ClientSecret, srv.ep.tokenAuthMethods)}, nil
		}
	}
	if (force == "" || force == OAuthRegCIMD) && hasReg(srv, OAuthRegCIMD) && req.CIMDURL != "" {
		return clientIdentity{OAuthRegCIMD, req.CIMDURL, "", "none"}, nil
	}
	if (force == "" || force == OAuthRegDCR) && srv.ep.registration != "" && endpointUsable(srv.ep.registration) {
		return registerDCR(ctx, srv, req)
	}
	e := oerr(http.StatusConflict, OAuthErrClientIDNeeded,
		"the authorization server offers no automatic registration this deployment can use; enter a client id for it")
	e.Issuer = srv.Issuer
	return clientIdentity{}, e
}

// registerDCR reuses the client stored for this issuer and redirect URI, else registers one
// (RFC 7591) and stores it. application_type is "web": the redirect is an https URL on the
// deployment, and the MCP specification requires the field.
func registerDCR(ctx context.Context, srv OAuthServer, req StartRequest) (clientIdentity, *OAuthError) {
	dcrMu.Lock()
	defer dcrMu.Unlock()
	now := oauthNow().Unix()
	if data, err := secrets.Load(); err == nil {
		c := storedClientForIssuer(data.MCPOAuthClients, srv.Issuer, func(c secrets.MCPOAuthClient) bool {
			return c.Kind == OAuthRegDCR && c.RedirectURI == req.RedirectURI &&
				(c.SecretExpiresAt == 0 || c.SecretExpiresAt > now)
		})
		if c != nil {
			return clientIdentity{OAuthRegDCR, c.ClientID, c.ClientSecret, tokenAuthFor(c.ClientSecret, srv.ep.tokenAuthMethods)}, nil
		}
	}
	name := strings.TrimSpace(req.ClientName)
	if name == "" {
		name = "Agent Fleet"
	}
	body, _ := json.Marshal(map[string]any{
		"client_name":                name,
		"redirect_uris":              []string{req.RedirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
		"application_type":           "web",
	})
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.ep.registration, bytes.NewReader(body))
	if err != nil {
		return clientIdentity{}, regFailed(srv, "bad registration endpoint")
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")
	resp, err := oauthClient(ctx).Do(hreq)
	if err != nil {
		return clientIdentity{}, regFailed(srv, "the registration endpoint is unreachable")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuthBody))
	var out struct {
		ClientID        string  `json:"client_id"`
		ClientSecret    string  `json:"client_secret"`
		SecretExpiresAt flexInt `json:"client_secret_expires_at"`
	}
	if (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated) ||
		json.Unmarshal(raw, &out) != nil || out.ClientID == "" {
		return clientIdentity{}, regFailed(srv, fmt.Sprintf("the registration endpoint answered HTTP %d without a client", resp.StatusCode))
	}
	cl := secrets.MCPOAuthClient{
		Issuer: srv.Issuer, Kind: OAuthRegDCR, RedirectURI: req.RedirectURI,
		ClientID: out.ClientID, ClientSecret: out.ClientSecret,
		SecretExpiresAt: int64(out.SecretExpiresAt), CreatedAt: now,
	}
	if err := updateGrantSecrets(func(s *secrets.Data) error {
		kept := s.MCPOAuthClients[:0]
		for _, c := range s.MCPOAuthClients {
			if !(c.Kind == OAuthRegDCR && c.Issuer == cl.Issuer && c.RedirectURI == cl.RedirectURI) {
				kept = append(kept, c)
			}
		}
		s.MCPOAuthClients = append(kept, cl)
		return nil
	}); err != nil {
		return clientIdentity{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be written")
	}
	return clientIdentity{OAuthRegDCR, cl.ClientID, cl.ClientSecret, tokenAuthFor(cl.ClientSecret, srv.ep.tokenAuthMethods)}, nil
}

func regFailed(srv OAuthServer, msg string) *OAuthError {
	e := oerr(http.StatusBadGateway, OAuthErrRegistration, msg)
	e.Issuer, e.Registration = srv.Issuer, OAuthRegDCR
	return e
}

// startDiscovered is a test seam: called after discovery, before the definition is read again.
var startDiscovered func()

// StartOAuth prepares the authorization for the registered server serverID and returns the URL
// the member's browser is sent to.
func StartOAuth(ctx context.Context, serverID string, req StartRequest) (StartResult, error) {
	if !validState(req.State) {
		return StartResult{}, oerr(http.StatusBadRequest, OAuthErrBadRequest, "invalid state")
	}
	if !redirectURIUsable(req.RedirectURI) {
		return StartResult{}, oerr(http.StatusBadRequest, OAuthErrBadRequest, "invalid redirect URI")
	}
	if req.CIMDURL != "" && !strings.HasPrefix(req.CIMDURL, "https://") {
		return StartResult{}, oerr(http.StatusBadRequest, OAuthErrBadRequest, "the client metadata document URL must be https")
	}
	if !validScope(req.Scope) {
		return StartResult{}, oerr(http.StatusBadRequest, OAuthErrBadRequest, "invalid scope")
	}
	d, err := Get(serverID)
	if err != nil {
		if err == ErrNotFound {
			return StartResult{}, oerr(http.StatusNotFound, OAuthErrNotFound, "no such MCP server")
		}
		return StartResult{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be read")
	}
	// A catalog definition the add found no OAuth for is discovered too: a server that has taken up
	// OAuth since stops below with the issuer it found, for the member to confirm.
	if d.Transport != TransportHTTP || d.URL == "" || d.Origin == OriginBuiltin || (d.Auth != AuthOAuth && !catalogOpen(d)) {
		return StartResult{}, oerr(http.StatusBadRequest, OAuthErrNotOAuthServer, "only a remote server whose authentication is OAuth can be signed in to")
	}
	if d.CatalogRef != nil {
		ctx = withCatalogNet(ctx)
	}
	rep, ok := discoverForSignIn(ctx, d)
	if !ok {
		return StartResult{}, oerr(http.StatusUnprocessableEntity, OAuthErrNotRequired, "the server did not ask for OAuth")
	}
	var srv OAuthServer
	for _, s := range rep.Servers { // one entry per issuer (addAuthServer)
		if s.Valid && s.Issuer == rep.Selected {
			srv = s
			break
		}
	}
	if rep.Selected == "" || srv.Issuer == "" {
		codes := make([]string, 0, len(rep.Problems))
		for _, p := range rep.Problems {
			codes = append(codes, p.Code)
		}
		return StartResult{}, oerr(http.StatusUnprocessableEntity, OAuthErrDiscovery,
			"the server's OAuth metadata could not be used: "+strings.Join(codes, ", "))
	}
	if catalogOpen(d) {
		return StartResult{}, catalogIssuerCheck(d, srv.Issuer)
	}
	if !endpointUsable(srv.ep.authorization) || !endpointUsable(srv.ep.token) {
		e := oerr(http.StatusUnprocessableEntity, OAuthErrEndpoints, "the authorization server's authorization or token endpoint is missing or not https")
		e.Issuer = srv.Issuer
		return StartResult{}, e
	}
	revocation := ""
	if endpointUsable(srv.ep.revocation) {
		revocation = srv.ep.revocation
	}
	// A sign-in made with the tenant's client is one for every server of that client (ADR 0146
	// decision 4) when the authorization server it found is the one the group names: it asks for
	// all their URLs and scopes, and the grant serves all of them. Otherwise, and when the set
	// does not fit one request, it is this server's alone, as before.
	// The tenant may have changed what it distributes while discovery was out (the network is the
	// slow part): the definition, and with it the group and the scopes, is read again here, once, and
	// the whole plan below is made from that one registry.
	if startDiscovered != nil {
		startDiscovered()
	}
	reg, lerr := Load()
	if lerr != nil {
		return StartResult{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be read")
	}
	now, found := lookupDef(reg, serverID)
	if !found {
		return StartResult{}, oerr(http.StatusNotFound, OAuthErrNotFound, "no such MCP server")
	}
	if req.GrantGroup != "" {
		data, derr := secrets.Load()
		if derr != nil {
			return StartResult{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be read")
		}
		if e := groupMoved(req.GrantGroup, statusGroup(data, reg, now, findGrantFor(data, now))); e != nil {
			return StartResult{}, e
		}
	}
	// What discovery was given (where the server is, how it authenticates, which client) decides which
	// authorization server was found: if any of it changed meanwhile, that answer is about another
	// server and no authorization URL is made from it. Scopes alone may change; the latest is used.
	// A catalog reference that came or went is stale too: discovery ran under the network rules of
	// the definition it was given, and an issuer it now pins is checked against metadata read
	// without them otherwise.
	if now.Transport != TransportHTTP || now.Auth != AuthOAuth || now.URL != d.URL || !reflect.DeepEqual(now.OAuthClient, d.OAuthClient) ||
		!reflect.DeepEqual(now.CatalogRef, d.CatalogRef) {
		return StartResult{}, oerr(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed while the sign-in was being prepared; try again")
	}
	d = now
	// A definition added from the catalog signs in at the issuer its add recorded, or not at all
	// until the member confirms the new one. Checked before chooseClient, the first request to
	// the authorization server, and before a pending state is stored.
	if e := catalogIssuerCheck(d, srv.Issuer); e != nil {
		// A tenant definition's administrator confirms the new issuer: tell the Control Plane which.
		reportTenantIssuerChanged(d, e)
		return StartResult{}, e
	}
	stepUp := req.Scope
	if g := currentGrant(serverID); g != nil {
		if su := stepUpFor(g, d); su != "" {
			// What this server asked for is added whatever the caller sent: the status publishes only
			// the names that can be shown, so a caller cannot send the rest back. Another member's
			// step-up is not: its tool asked, not this one.
			if stepUp == "" {
				stepUp = g.Scope
			}
			stepUp = unionScope(stepUp, su)
		}
	}
	// What an older consent granted, or a caller sent, may be wider than a tenant's explicit scopes.
	stepUp = clampToDistributed(d, stepUp)
	plan := func(members []secrets.MCPOAuthGrantMember, shared bool) (scope string, resources []string) {
		var defScopes []string
		for _, m := range members {
			defScopes = append(defScopes, m.Scopes...)
		}
		if shared && len(d.Scopes) == 0 {
			// A server without scopes of its own asks for what it would alone (its challenge, else
			// its PRM's list); the others' scopes must not replace that. A peer without scopes gets
			// what the sign-in asks for and steps up on its own 403, as any server does.
			defScopes = append(defScopes, strings.Fields(selectScope(nil, rep.ChallengedScope, rep.prmScopes, srv.ep.asScopes))...)
		}
		defScopes = splitScopes(strings.Join(defScopes, " "))
		switch scope = stepUp; {
		case scope == "":
			scope = selectScope(defScopes, rep.ChallengedScope, rep.prmScopes, srv.ep.asScopes)
		case len(defScopes) > 0:
			// A step-up or a set change still asks for every scope the definitions carry: the new
			// grant replaces the old one, and a member it lacks a scope for would need more again.
			scope = unionScope(scope, strings.Join(defScopes, " "))
		}
		return scope, memberResources(members)
	}
	members := []secrets.MCPOAuthGrantMember{{ServerID: d.ID, Resource: rep.Resource, Scopes: d.Scopes}}
	group := ""
	scope, resources := plan(members, false)
	if _, ok := tenantClient(d, srv); ok && !(req.Alone && req.GrantGroup != "") && grantGroup(d) != "" && d.CatalogRef == nil && groupIssuer(d.OAuthClient.Issuer) == groupIssuer(srv.Issuer) &&
		!sharingRefused(grantGroup(d)) && (req.Registration == "" || req.Registration == OAuthRegPreregistered) {
		if peers, ok := groupPeers(reg, d); ok {
			all := members
			for _, o := range peers {
				res, _ := canonicalResource(o.URL)
				all = append(all, secrets.MCPOAuthGrantMember{ServerID: o.ID, Resource: res, Scopes: o.Scopes})
			}
			if sc, rs := plan(all, true); sharedSetFits(rs, sc) {
				members, group, scope, resources = all, grantGroup(d), sc, rs
			}
		}
	}
	// Discovery or the registration path may have led to another outcome than the group the
	// member saw: another issuer, a forced path that is not the tenant's client, or a set that no
	// longer fits one request, which would sign this server in alone.
	if !req.Alone {
		if e := groupMoved(req.GrantGroup, groupDigest(group)); e != nil {
			// The status group was checked above and still holds when this is the only difference:
			// the group's sign-in is unavailable to this server now, which is not "the group moved".
			if e.Code == OAuthErrGroupChanged {
				e = oerr(http.StatusConflict, OAuthErrSharedUnavailable, "this server cannot take part in its group's sign-in now; it can be signed in on its own")
			}
			return StartResult{}, e
		}
	}
	// A scope the Agent assembled from the server's challenge / PRM / AS metadata is
	// remote input: refuse it as a caller-sent one would be, before any registration
	// side effect. Dropping tokens would silently change what the member consents to.
	if !validScope(scope) {
		return StartResult{}, oerr(http.StatusBadRequest, OAuthErrBadRequest,
			"the scope the server advertises is not valid (too long or outside the RFC 6749 scope charset)")
	}
	var cl clientIdentity
	var oe *OAuthError
	var gen uint64
	// The registration is the first request to the authorization server: checked against the
	// definition as it is now and sent under its gate, so no confirmation, edit or tenant poll lands
	// between. Every definition is checked so: a poll can pin a plain one to a catalog issuer.
	gate := catalogGate(d.ID)
	gate.RLock()
	if oe = defStillAt(d, srv.Issuer); oe == nil {
		gen = gate.gen
		cl, oe = chooseClient(ctx, d, srv, req)
	}
	gate.RUnlock()
	if oe != nil {
		return StartResult{}, oe
	}
	verifier, challenge, err := pkcePair()
	if err != nil {
		return StartResult{}, oerr(http.StatusInternalServerError, OAuthErrInternal, "no randomness")
	}
	au, err := url.Parse(srv.ep.authorization)
	if err != nil {
		return StartResult{}, oerr(http.StatusUnprocessableEntity, OAuthErrEndpoints, "bad authorization endpoint")
	}
	q := au.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cl.id)
	q.Set("redirect_uri", req.RedirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", req.State)
	q["resource"] = resources
	if scope != "" {
		q.Set("scope", scope)
	}
	for k, v := range issuerAuthParams(srv.Issuer) {
		q[k] = append([]string(nil), v...)
	}
	au.RawQuery = q.Encode()
	if e := putPendingCurrent(req.State, &pendingAuth{
		serverID: d.ID, serverName: d.Name, issuer: srv.Issuer, issParam: srv.IssParam,
		registration: cl.path, clientID: cl.id, secret: cl.secret, tokenAuth: cl.tokenAuth,
		tokenEndpoint: srv.ep.token, revocationEndpoint: revocation, resource: rep.Resource,
		group: group, members: members, scope: scope, redirectURI: req.RedirectURI, verifier: verifier,
		expires: oauthNow().Add(oauthStateTTL), tenantClient: copyTenantClient(d.OAuthClient), catalog: d.CatalogRef != nil,
		catalogGen: gen, pinned: tenantPinned(d), pinGen: pinGenOf(d),
		ends: endCounts(d.ID, group), guardedShared: req.GrantGroup != "" && group != "",
	}); e != nil {
		return StartResult{}, e
	}
	return StartResult{
		AuthorizeURL: au.String(), ServerName: d.Name, Issuer: srv.Issuer,
		Registration: cl.path, Scope: scope,
	}, nil
}

// putPendingCurrent stores the sign-in once its catalog definition, if it is one, still records
// the issuer it is for. Under the server's sign-in lock, the one ConfirmCatalogIssuer records
// under, so a confirmation is either seen here or ends the stored sign-in (dropPendingFor).
func putPendingCurrent(state string, p *pendingAuth) *OAuthError {
	mu := lockFor(serverLockKey(p.serverID))
	mu.Lock()
	defer mu.Unlock()
	d, err := Get(p.serverID)
	if err != nil || (d.CatalogRef != nil) != p.catalog {
		return oerr(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed while the sign-in was being prepared; try again")
	}
	if e := catalogIssuerCheck(d, p.issuer); e != nil {
		return e
	}
	if !pendingStillCovers(p) {
		return oerr(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed while the sign-in was being prepared; try again")
	}
	gate := catalogGate(p.serverID)
	gate.RLock()
	defer gate.RUnlock()
	if !pendingGateCurrent(gate, p) {
		return oerr(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed while the sign-in was being prepared; try again")
	}
	return putPending(state, p)
}

// CompleteRequest is what the Control Plane forwards from the callback: only what the browser
// carried. Error is the AS's `error` parameter, forwarded so the pending verifier is dropped.
type CompleteRequest struct {
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
	Iss   string `json:"iss,omitempty"`
	Error string `json:"error,omitempty"`
}

// CompleteResult is the grant's public face. No token appears in it.
type CompleteResult struct {
	ServerID     string `json:"serverId"`
	ServerName   string `json:"serverName"`
	Issuer       string `json:"issuer"`
	Registration string `json:"registration"`
	Scope        string `json:"scope,omitempty"`
	ExpiresAt    int64  `json:"expiresAt,omitempty"`
}

// CompleteOAuth finishes the authorization that StartOAuth began for state. The pending entry
// is consumed first, so a replayed or failed callback never gets a second try with the same
// verifier.
func CompleteOAuth(ctx context.Context, serverID string, req CompleteRequest) (CompleteResult, error) {
	p, done, ok := takePending(req.State)
	if !ok {
		return CompleteResult{}, oerr(http.StatusBadRequest, OAuthErrStateUnknown, "this sign-in is unknown, expired or already used")
	}
	defer done()
	releaseGate := func() {}
	fail := func(status int, code, msg string) (CompleteResult, error) {
		e := oerr(status, code, msg)
		e.Issuer, e.Registration = p.issuer, p.registration
		return CompleteResult{}, e
	}
	if p.serverID != serverID {
		return fail(http.StatusBadRequest, OAuthErrStateMismatch, "this sign-in was started for another server")
	}
	if req.Error != "" {
		if req.Error == "invalid_target" && len(p.members) > 1 {
			// The authorization server does not issue one grant for several servers: the group's
			// next sign-in asks for one server, as before sharing.
			markNoShare(p.group)
		}
		return fail(http.StatusBadRequest, OAuthErrDenied, "the authorization server did not grant access")
	}
	// RFC 9207 / the MCP specification's table: an iss that is present must be the issuer the
	// authorization was started against; an absent one is acceptable only when the server does
	// not promise to send it.
	switch {
	case req.Iss != "" && req.Iss != p.issuer:
		return fail(http.StatusBadRequest, OAuthErrIssMismatch, "the authorization response came from a different issuer")
	case req.Iss == "" && p.issParam:
		return fail(http.StatusBadRequest, OAuthErrIssMissing, "the authorization server promises an issuer in its response and none came")
	}
	if req.Code == "" {
		return fail(http.StatusBadRequest, OAuthErrNoCode, "the authorization response carried no code")
	}
	// Checked before the code is spent, and again under the lock before the grant is stored: a
	// definition re-pointed, deleted or confirmed at another issuer while the browser was away
	// gets no token at all. The check and the exchange run under the definition's gate, released
	// before the sign-in lock is taken below.
	if p.catalog {
		ctx = withCatalogNet(ctx)
	}
	gate := catalogGate(p.serverID)
	gate.RLock()
	gateHeld := true
	defer func() {
		if gateHeld {
			gate.RUnlock()
		}
	}()
	releaseGate = func() {
		if gateHeld {
			gateHeld = false
			gate.RUnlock()
		}
	}
	if !pendingStillCovers(p) || !pendingGateCurrent(gate, p) {
		return fail(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed while this sign-in was open; sign in again")
	}
	// The peers are asked for only while they are still what the sign-in was for: one the tenant
	// moved or took out of the group while the browser was away is left out, so it neither gets
	// the token nor makes the CP refuse the whole exchange.
	//
	// One registry decides both which members are kept and whether the tenant's scopes still allow what
	// was asked; if it cannot be read, the code is not spent. The kept list is a copy: p.members is what
	// the sign-in was started with, and the policy check needs all of it.
	regNow, rerr := Load()
	if rerr != nil {
		return fail(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be read")
	}
	members := []secrets.MCPOAuthGrantMember{p.members[0]}
	for _, m := range p.members[1:] {
		if memberStillValid(regNow, m, p.group) {
			members = append(members, m)
		}
	}
	// The sign-in asked for what the tenant distributed when it started. If the tenant has narrowed a
	// member's scopes since, the consent the member is about to give is wider than the policy now says:
	// it is not completed (before any credential is fetched), and the member starts again.
	if !scopesStillDistributed(regNow, p) {
		return fail(http.StatusConflict, OAuthErrStateMismatch, "the tenant changed which scopes it distributes while this sign-in was open; sign in again")
	}
	resources := memberResources(members)
	exchange := func(resources []string) (tokenResponse, *tokenError) {
		form := url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {req.Code},
			"redirect_uri":  {p.redirectURI},
			"code_verifier": {p.verifier},
			"resource":      resources,
		}
		return postToken(ctx, p.serverID, p.issuer, p.tokenEndpoint, form, p.clientID, p.secret, p.tokenAuth)
	}
	// The code is spent only on the Control Plane's confirmation that the pin is still the one the
	// sign-in started at (pendingStillCovers held the cache to it above), asked as late as it can
	// be: right before the exchange, under the gate (catalog_pin.go says what is left).
	// The retirements this exchange must not undo are those after its check: the count is read
	// before it (catalog_pin.go, stalePin).
	var staleAt uint64
	if p.pinned {
		staleAt = pinStaleCount(p.serverID, p.pinGen)
		d, err := Get(p.serverID)
		if err != nil {
			return fail(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed while this sign-in was open; sign in again")
		}
		ended, cerr := catalogPinCheck(ctx, d, false)
		if e := catalogPinOAuthErr(ended, cerr); e != nil {
			releaseGate() // ended takes the server's lock, which comes before the gate
			if ended != nil {
				ended()
			}
			e.Issuer, e.Registration = p.issuer, p.registration
			return CompleteResult{}, e
		}
		// Another request may have seen the pin not live while this check was out, and the pin
		// come back before the Control Plane read it for this one: the retirement that answer
		// ran must not be undone, so the code is not sent at all.
		if pinStaleCount(p.serverID, p.pinGen) != staleAt {
			return fail(http.StatusConflict, OAuthErrStateMismatch, "the server's sign-in changed while this sign-in was open; sign in again")
		}
	}
	group := p.group
	tok, terr := exchange(resources)
	if cpRefusedSet(terr, p.tokenAuth, resources) && p.guardedShared {
		// The member confirmed the group's sign-in, not this server's alone.
		return fail(http.StatusConflict, OAuthErrGroupChanged, "the group's resources changed while this sign-in was open; sign in again")
	}
	if cpRefusedSet(terr, p.tokenAuth, resources) {
		// The CP refused the set before calling the AS (the tenant changed a row this workspace has
		// not fetched yet), so the code is unspent: exchange it for this server alone. The grant is
		// then this server's own, and the group's grant, if any, stays for the others.
		group, members, resources = "", members[:1], []string{p.resource}
		tok, terr = exchange(resources)
	}
	releaseGate()
	completeAfterExchange()
	if terr != nil {
		if terr.code == "invalid_target" && len(resources) > 1 {
			markNoShare(p.group)
		}
		return fail(http.StatusBadGateway, OAuthErrTokenExchange, "the authorization server refused the code ("+terr.code+")")
	}
	// A pinned sign-in's token that is not stored is dropped here only: the cleanup asks the
	// Control Plane nothing (the live check is for the exchange and the renewal), and the cache
	// alone may be older than a move, so a revocation could send the token to the authorization
	// server the pin left.
	dropUnstored := func(ctx context.Context, g secrets.MCPOAuthGrant) {
		if !p.pinned {
			revokeUnstored(ctx, g)
		}
	}
	now := oauthNow().Unix()
	scope := p.scope
	if tok.Scope != "" {
		scope = tok.Scope
	}
	g := secrets.MCPOAuthGrant{
		ServerID: p.serverID, Issuer: p.issuer, Registration: p.registration,
		ClientID: p.clientID, ClientSecret: p.secret, TokenAuth: p.tokenAuth,
		TokenEndpoint: p.tokenEndpoint, RevocationEndpoint: p.revocationEndpoint,
		Resource: p.resource, Scope: scope, AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken,
		ConnectedAt: now, SignInID: newSignInID(), Group: group, TokenResources: resources,
		CatalogPinGen: p.pinGen,
	}
	if tok.ExpiresIn > 0 {
		g.ExpiresAt = now + int64(tok.ExpiresIn)
	}
	// The definition may have changed while the browser was away (a tenant fetch moved the URL
	// or swapped the client, and disconnected what it found). Checked and stored under the
	// server's lock (its group's, for a shared grant), which DisconnectOAuth holds too, so a grant
	// can never be stored after a disconnect that should have ended it.
	mu := lockFor(signInLockKey(p.serverID, p.group))
	mu.Lock()
	if !pendingStillCovers(p) {
		// Nothing shared is touched from here on, so a disconnect of this server need not wait
		// for the revocation's round trip.
		mu.Unlock()
		dropUnstored(ctx, g)
		return fail(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed while this sign-in was open; sign in again")
	}
	if endCounts(p.serverID, p.group) != p.ends {
		// Disconnected (here, or on another server of the group) after this sign-in began: the
		// member ended what it would store.
		mu.Unlock()
		dropUnstored(ctx, g)
		return fail(http.StatusConflict, OAuthErrStateMismatch, "the sign-in was disconnected while it was open; sign in again")
	}
	// The other members are kept only while they are still what the sign-in asked for; one that
	// left the group or moved meanwhile reads as needing more permission.
	data, lerr := secrets.Load()
	if lerr != nil {
		mu.Unlock()
		return fail(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be read")
	}
	reg := compose(data, loadTenantCache(), loadOptOut())
	if !scopesStillDistributed(reg, p) {
		// Changed after the check above, while the token was being fetched.
		mu.Unlock()
		dropUnstored(ctx, g)
		return fail(http.StatusConflict, OAuthErrStateMismatch, "the tenant changed which scopes it distributes while this sign-in was open; sign in again")
	}
	var ids []string
	for _, m := range members {
		if m.ServerID != p.serverID && !memberStillValid(reg, m, p.group) {
			continue
		}
		g.Members = append(g.Members, m)
		ids = append(ids, m.ServerID)
	}
	// The grants this one replaces are held still while it is stored: no renewal of theirs can
	// rotate a refresh token between the successor check below and the write.
	var keys []string
	for i := range data.MCPOAuth {
		if replacedBy(&data.MCPOAuth[i], g, ids) {
			keys = append(keys, grantKey(&data.MCPOAuth[i]))
		}
	}
	unlock := lockAll(keys)
	defer unlock()
	// The grant is stored under the gate, at the generation the sign-in was checked at: no
	// confirmation, edit or tenant poll since, and none until it is written.
	gate.RLock()
	if !pendingGateCurrent(gate, p) || !pendingStillCovers(p) || (p.pinned && pinStaleCount(p.serverID, p.pinGen) != staleAt) {
		gate.RUnlock()
		mu.Unlock()
		dropUnstored(ctx, g)
		return fail(http.StatusConflict, OAuthErrStateMismatch, "the server's definition changed while this sign-in was open; sign in again")
	}
	releaseStoreGate := gate.RUnlock
	if next := successorOf(&g); next != "" {
		// The AS answered with a refresh token a renewal had already rotated while this exchange
		// was out: that one is spent, the newest successor is the live one.
		g.RefreshToken = next
	}
	var replaced []string // the sign-ins this write takes out of the store
	err := updateGrantSecrets(func(s *secrets.Data) error {
		kept := s.MCPOAuth[:0]
		replaced = replaced[:0]
		for _, o := range s.MCPOAuth {
			if replacedBy(&o, g, ids) {
				replaced = append(replaced, o.SignInID)
			} else {
				kept = append(kept, o)
			}
		}
		s.MCPOAuth = append(kept, g)
		return nil
	})
	if err == nil {
		if afterGrantStored != nil {
			afterGrantStored()
		}
		forgetPinStores(replaced)
		if p.pinned {
			// Still under the server's lock, which a retirement takes too: it sees this record or
			// runs first. Still under the gate too: a poll that sweeps this grant takes the gate's
			// write side, so it forgets the record after it is made, never before (a record made
			// after the sweep would name a grant no later write removes, and stay).
			recordPinStore(g.SignInID, staleAt)
		}
	}
	releaseStoreGate()
	if err == nil {
		// An abandoned attempt on another registration path (a CIMD sign-in that never came back,
		// then a DCR retry) would otherwise outlive the grant and show as a stale pending marker
		// next to "connected". Per server (per group for a shared grant): another server's
		// attempt is untouched.
		dropPendingFor(p.serverID, p.group)
	}
	mu.Unlock()
	if err != nil {
		return fail(http.StatusInternalServerError, OAuthErrInternal, "the secret store could not be written")
	}
	clearCoveredScopeRefusals(&g) // what the saved grant covers and holds
	return CompleteResult{
		ServerID: g.ServerID, ServerName: p.serverName, Issuer: g.Issuer,
		Registration: g.Registration, Scope: g.Scope, ExpiresAt: g.ExpiresAt,
	}, nil
}

// replacedBy reports whether the stored grant o goes when g, made for the servers ids, is stored:
// one grant per server. A shared grant replaces its group's grant and every grant of its own a
// member had; a grant of one server replaces only that server's own grants, so a member signing in
// on its own (a DCR retry) leaves its group's grant to the others.
func replacedBy(o *secrets.MCPOAuthGrant, g secrets.MCPOAuthGrant, ids []string) bool {
	if g.Group != "" && o.Group == g.Group {
		return true
	}
	if o.Group != "" {
		return false
	}
	for _, id := range ids {
		if _, member := grantMember(o, id); member {
			return true
		}
	}
	return false
}

// flexInt reads a JSON number that some authorization servers send as a string.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	var n json.Number = json.Number(s)
	v, err := n.Int64()
	if err != nil {
		fv, ferr := n.Float64()
		if ferr != nil {
			return err
		}
		v = int64(fv)
	}
	*f = flexInt(v)
	return nil
}

type tokenResponse struct {
	AccessToken  string  `json:"access_token"`
	TokenType    string  `json:"token_type"`
	RefreshToken string  `json:"refresh_token"`
	ExpiresIn    flexInt `json:"expires_in"`
	Scope        string  `json:"scope"`
	Error        string  `json:"error"`
}

// tokenError is a refused or failed token request. code is the RFC 6749 error code when the
// AS sent a well-formed one, else a short transport label; never a body fragment.
type tokenError struct {
	code   string
	status int
}

func (e *tokenError) Error() string { return "token request failed: " + e.code }

func safeErrCode(s string) string {
	if s == "" || len(s) > 40 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return ""
		}
	}
	return s
}

// postToken sends one token-endpoint request with the client's authentication. A tenant's
// confidential client (tokenAuth "cp") sends it through the CP, which adds the secret.
func postToken(ctx context.Context, serverID, issuer, endpoint string, form url.Values, clientID, secret, tokenAuth string) (tokenResponse, *tokenError) {
	if tokenAuth == tokenAuthCP {
		return postTokenCP(ctx, serverID, issuer, clientID, form)
	}
	if !endpointUsable(endpoint) {
		return tokenResponse{}, &tokenError{code: "bad_endpoint"}
	}
	f := url.Values{}
	for k, v := range form {
		f[k] = v
	}
	var basic bool
	switch tokenAuth {
	case "basic":
		basic = true
	case "post":
		f.Set("client_id", clientID)
		f.Set("client_secret", secret)
	default:
		f.Set("client_id", clientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(f.Encode()))
	if err != nil {
		return tokenResponse{}, &tokenError{code: "bad_endpoint"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		// Both parts are form-encoded first (RFC 6749 §2.3.1), so a secret holding ":" or "%"
		// survives an AS that decodes them.
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(secret))
	}
	resp, err := oauthClient(ctx).Do(req)
	if err != nil {
		return tokenResponse{}, &tokenError{code: "unreachable"}
	}
	return readTokenResponse(resp)
}

// readTokenResponse reads a token-endpoint answer, from the AS or relayed by the CP.
func readTokenResponse(resp *http.Response) (tokenResponse, *tokenError) {
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuthBody))
	var out tokenResponse
	jerr := json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK {
		code := "http_" + fmt.Sprint(resp.StatusCode)
		if c := safeErrCode(out.Error); jerr == nil && c != "" {
			code = c
		}
		return tokenResponse{}, &tokenError{code: code, status: resp.StatusCode}
	}
	if jerr != nil || out.AccessToken == "" {
		return tokenResponse{}, &tokenError{code: "invalid_response", status: resp.StatusCode}
	}
	if out.TokenType != "" && !strings.EqualFold(out.TokenType, "bearer") {
		return tokenResponse{}, &tokenError{code: "unsupported_token_type", status: resp.StatusCode}
	}
	return out, nil
}
