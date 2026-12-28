package auth

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/k-k1/agent-fleet/control-plane/internal/egressallow"
	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/redirectpolicy"
)

// Generic OIDC login client (docs/log/61 §61.6 + ADR0043 decision 1). One implementation
// carries Entra ID / Okta / Keycloak / Auth0 / Cognito / GitLab — and Google, which
// is just the instance whose env names stayed GOOGLE_OAUTH_* so existing
// deployments need no config change. The flow is discovery -> authorize -> token
// -> userinfo, all with the standard library: no JWT dependency is added
// (acceptance criterion 7).
//
// We deliberately do NOT verify the id_token signature (ADR0043 decision 9). The
// token arrives as the response to a back-channel POST that CP itself made to the
// IdP's token endpoint, authenticated with client_secret over TLS — the same
// argument OIDC Core §3.1.3.7 makes for skipping signature validation on the code
// flow. Claims that userinfo does not return (Entra's `tid`) are therefore read
// out of the id_token payload without signature verification, and that is sound
// ONLY because the payload came back inside that same TLS response.
//
// If a front-channel path is ever added (implicit / form_post, where the browser
// hands us an id_token), JWKS signature verification becomes mandatory — an
// attacker controls that channel. Do not reuse decodeIDTokenClaims there.

const (
	// email trust rules (docs/log/61 §61.4). "api" (a second API call carrying the
	// verified flag) belongs to the GitHub adapter (P2) and is not valid here.
	TrustEmailVerified = "email_verified"
	TrustIssuer        = "issuer"
	TrustAPI           = "api"

	// Google's well-known endpoints, seeded statically so the historical
	// deployment path performs no discovery request at all (acceptance criterion 6).
	googleIssuer       = "https://accounts.google.com"
	GoogleAuthorizeURL = "https://accounts.google.com/o/oauth2/v2/auth"
	GoogleTokenURL     = "https://oauth2.googleapis.com/token"
	googleUserinfoURL  = "https://openidconnect.googleapis.com/v1/userinfo"

	oidcDiscoveryTTL = 24 * time.Hour
)

// ErrNotAllowed marks an authorization failure inside Exchange (e.g. a `tid`
// outside AF_OIDC_<ID>_ALLOWED_TIDS) so the callback shows "forbidden" rather
// than the generic transport error.
var ErrNotAllowed = errors.New("principal not allowed")

// oidcHTTPClient bounds every IdP call: an unresponsive IdP must not pin a CP
// request goroutine (http.DefaultClient has no timeout).
const oidcClientTimeout = 20 * time.Second

// NewTenantHTTPClient builds the client a tenant-defined provider (and the save-time
// issuer probe) reaches its issuer with: public addresses only, no redirects (see
// egressallow.NewPublicOnlyClient). It is a variable only so tests can aim a provider at a
// local stub; nothing else assigns it.
var NewTenantHTTPClient = func(timeout time.Duration) *http.Client {
	return egressallow.NewPublicOnlyClient(timeout)
}

// oidcHTTPClient carries client_secret in the code exchange and the access token to userinfo,
// so a redirect off the IdP's origin (or any redirected POST) is refused; the tenant client
// (egressallow) refuses every redirect already.
var oidcHTTPClient = redirectpolicy.Client(oidcClientTimeout)

type Endpoints struct {
	Issuer    string `json:"issuer"`
	Authorize string `json:"authorization_endpoint"`
	Token     string `json:"token_endpoint"`
	Userinfo  string `json:"userinfo_endpoint"`
	// SubjectTypes is `subject_types_supported`. Nothing in the login flow reads it —
	// it is here for the admin API, which asks one question before a tenant registers
	// a SECOND app registration of a directory it already has: does this issuer hand
	// the same person a different `sub` per client (docs/log/61 §61.17.4 (b))?
	// Measured 2026-08-20: Google ["public"], Entra /common ["pairwise"].
	SubjectTypes []string `json:"subject_types_supported"`
}

// pairwiseSubjects reports an issuer that mints a per-client `sub`, i.e. one where
// two app registrations make the same person look like two people.
//
// Read from discovery, never guessed from the issuer's hostname: "microsoftonline"
// is not a rule, it is a coincidence that holds until the next IdP.
func (ep Endpoints) pairwiseSubjects() bool {
	for _, t := range ep.SubjectTypes {
		if strings.EqualFold(strings.TrimSpace(t), "pairwise") {
			return true
		}
	}
	return false
}

type OIDCProvider struct {
	ProviderID   string
	LabelJA      string
	LabelEN      string
	Issuer       string
	ClientID     string
	ClientSecret string
	Trust        string
	Scope        string
	Prompt       string     // "" omits the prompt parameter
	ExtraAuth    url.Values // provider-specific authorize params (Google: access_type)
	// linkClaim names a STABLE claim to carry alongside `sub`, for rule 1.5's second
	// key (docs/log/61 §61.15.10 + decision 38). Entra's `sub` is pairwise — different per app
	// registration — so two buttons onto one Entra tenant are two subjects; `oid` is
	// the same value in both. "" (the default) takes no part in the rule.
	LinkClaim string

	// Authorization. A provider-specific allowlist replaces the DEPLOYMENT-WIDE
	// list entirely (docs/log/61 §61.8: when unset, the shared allowlist applies) — that is a
	// per-provider narrowing operators rely on and P3 did not change it.
	// dbAllowed is the separate, database-derived term P3 adds on top of whichever
	// of the two applies: see Allowed.
	AllowedTIDs   map[string]bool
	AllowEmails   map[string]bool
	AllowDomains  map[string]bool
	DeployAllowed func(ctx context.Context, email string) bool
	DBAllowed     func(ctx context.Context, email string) bool

	HTTPClient *http.Client
	// PinEndpointHosts makes discovery refuse an authorization / token / userinfo endpoint
	// that is not https or whose host is outside the issuer's site (endpointHostAllowed).
	// Set for tenant-defined providers only: their issuer is a tenant-side party, and the
	// CP posts that tenant's client secret to whatever the discovery document names.
	// Env-configured providers are the operator's own and keep their endpoints as given.
	PinEndpointHosts bool
	// NoPKCE turns off the S256 code_challenge for an IdP that rejects the parameter
	// (AF_OIDC_<ID>_PKCE=off). PKCE is on by default: it is what stops an authorization
	// code that leaks to another browser from being redeemed there.
	NoPKCE bool
	// Row names the tenant_idp row and the stored secret this provider was built from; zero for an
	// env-configured one.
	Row TenantSecretRef

	mu    sync.Mutex
	ep    Endpoints
	epExp time.Time // discovery cache expiry; zero+filled ep = seeded statically
}

// TenantSecretRef names one stored client secret of a tenant-defined sign-in method.
type TenantSecretRef struct{ TenantID, RowID, SecretRev string }

func (p *OIDCProvider) ID() string { return p.ProviderID }

// Label falls back per language: a provider that declared only AF_OIDC_<ID>_LABEL_JA
// still gets a readable English button (generated from the id) rather than Japanese
// text on an English page.
func (p *OIDCProvider) Label(lang string) string {
	if lang == "en" && p.LabelEN != "" {
		return p.LabelEN
	}
	if lang != "en" && p.LabelJA != "" {
		return p.LabelJA
	}
	return DefaultProviderLabel(p.ProviderID, lang)
}

// IssuerURL names the identity source for the admin list (login_provider_api.go).
// Not a credential: the same URL is in the deployment's own discovery traffic.
func (p *OIDCProvider) IssuerURL() string { return p.Issuer }

// HasOwnAllowlist reports whether this provider carries its own allowlist (used
// by the startup warning about a deployment where every login would be denied).
func (p *OIDCProvider) HasOwnAllowlist() bool {
	return len(p.AllowEmails) > 0 || len(p.AllowDomains) > 0
}

// --- discovery -------------------------------------------------------------

func (p *OIDCProvider) httpClient() *http.Client {
	if p.HTTPClient != nil {
		return p.HTTPClient
	}
	return oidcHTTPClient
}

// seedEndpoints installs endpoints statically (no discovery). Used for Google,
// whose endpoints this code has always had hardcoded.
func (p *OIDCProvider) seedEndpoints(ep Endpoints) {
	p.ep, p.epExp = ep, time.Now().Add(100*365*24*time.Hour)
}

// endpoints returns the provider's endpoints, running (and caching) OIDC
// discovery when they are not already known. Discovery is lazy on purpose: doing
// it at startup would make CP boot depend on the IdP being reachable.
func (p *OIDCProvider) endpoints(ctx context.Context) (Endpoints, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ep.Authorize != "" && p.ep.Token != "" && time.Now().Before(p.epExp) {
		return p.ep, nil
	}
	du := strings.TrimRight(p.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, du, nil)
	if err != nil {
		return Endpoints{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.httpClient().Do(req)
	if err != nil {
		return Endpoints{}, fmt.Errorf("discovery %s: %w", du, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Endpoints{}, fmt.Errorf("discovery %s: HTTP %d", du, resp.StatusCode)
	}
	var ep Endpoints
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ep); err != nil {
		return Endpoints{}, fmt.Errorf("discovery %s: %w", du, err)
	}
	if ep.Authorize == "" || ep.Token == "" {
		return Endpoints{}, fmt.Errorf("discovery %s: no authorization/token endpoint", du)
	}
	// The discovered issuer must be the configured one. The one exception is
	// Entra's multi-tenant document, which returns the literal template
	// "https://login.microsoftonline.com/{tenantid}/v2.0" — that configuration is
	// only reachable at all when ALLOWED_TIDS is set (decision 7), which is the real
	// check there.
	if ep.Issuer != "" && strings.TrimRight(ep.Issuer, "/") != strings.TrimRight(p.Issuer, "/") &&
		!strings.Contains(ep.Issuer, "{tenantid}") {
		return Endpoints{}, fmt.Errorf("discovery %s: issuer mismatch (got %q)", du, ep.Issuer)
	}
	if p.PinEndpointHosts {
		if err := checkEndpointHosts(p.Issuer, ep); err != nil {
			return Endpoints{}, fmt.Errorf("discovery %s: %w", du, err)
		}
	}
	p.ep, p.epExp = ep, time.Now().Add(oidcDiscoveryTTL)
	return ep, nil
}

// endpointHostFamilies lists the IdP families whose endpoints legitimately live on a
// different site than their issuer: Google's token and userinfo endpoints are on
// googleapis.com, a Cognito user pool's issuer is on amazonaws.com while its default hosted
// endpoints are on amazoncognito.com, and Microsoft's v2 discovery names Graph for userinfo
// (graph.microsoft.com/oidc/userinfo) with the sovereign clouds alike. Each pair is
// (issuer host suffix, endpoint host suffix).
var endpointHostFamilies = [][2]string{
	{"google.com", "googleapis.com"},
	{"amazonaws.com", "amazoncognito.com"},
	{"login.microsoftonline.com", "graph.microsoft.com"},
	{"login.microsoftonline.us", "graph.microsoft.us"},
	{"login.partner.microsoftonline.cn", "microsoftgraph.chinacloudapi.cn"},
}

// TenantEndpointDomainsEnv lists domains (CSV) the operator has approved as endpoint hosts for
// every tenant-defined issuer, on top of the built-in families. It is how a Cognito user pool
// behind its own domain, or any other IdP whose endpoints live on a different site from its
// issuer, is admitted without a schema change: the decision is the operator's, in deployment
// configuration, not the tenant's in a form.
const TenantEndpointDomainsEnv = "AF_TENANT_IDP_ENDPOINT_DOMAINS"

// hostInDomain reports host == domain or a subdomain of it.
func hostInDomain(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// endpointHostAllowed reports whether an endpoint host belongs with the issuer's host: the
// same registrable domain (public-suffix aware, so two tenants of a shared hosting domain
// are different sites), or a pair in endpointHostFamilies.
func endpointHostAllowed(issuerHost, endpointHost string) bool {
	issuerHost, endpointHost = strings.ToLower(issuerHost), strings.ToLower(endpointHost)
	if issuerHost == "" || endpointHost == "" {
		return false
	}
	if _, err := netip.ParseAddr(issuerHost); err == nil {
		return issuerHost == endpointHost // an IP literal has no registrable domain
	}
	if _, err := netip.ParseAddr(endpointHost); err == nil {
		return false
	}
	if a, err := publicsuffix.EffectiveTLDPlusOne(issuerHost); err == nil {
		if b, err := publicsuffix.EffectiveTLDPlusOne(endpointHost); err == nil && a == b {
			return true
		}
	} else if issuerHost == endpointHost {
		return true // a bare suffix has no registrable domain: exact match only
	}
	for _, f := range endpointHostFamilies {
		if hostInDomain(issuerHost, f[0]) && hostInDomain(endpointHost, f[1]) {
			return true
		}
	}
	for _, d := range envx.SplitCSV(os.Getenv(TenantEndpointDomainsEnv)) {
		if hostInDomain(endpointHost, strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "."))) {
			return true
		}
	}
	return false
}

// checkEndpointHosts applies endpointHostAllowed, and https, to the three endpoints a login
// uses. An empty userinfo endpoint is fine (the id_token carries the claims).
func checkEndpointHosts(issuer string, ep Endpoints) error {
	iu, err := url.Parse(issuer)
	if err != nil {
		return fmt.Errorf("issuer %q is not a URL", issuer)
	}
	for _, e := range []struct{ name, raw string }{
		{"authorization_endpoint", ep.Authorize}, {"token_endpoint", ep.Token}, {"userinfo_endpoint", ep.Userinfo},
	} {
		if e.raw == "" {
			continue
		}
		u, err := url.Parse(e.raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" {
			return fmt.Errorf("%s is not an https URL", e.name)
		}
		if !endpointHostAllowed(iu.Hostname(), u.Hostname()) {
			return fmt.Errorf("%s host %q is outside the issuer's domain", e.name, u.Hostname())
		}
	}
	return nil
}

// --- authorize -------------------------------------------------------------

// NewFlow implements FlowProvider: a PKCE verifier unless the provider opted out, and a
// nonce when the scope asks for an ID token.
func (p *OIDCProvider) NewFlow() FlowParams {
	var f FlowParams
	if !p.NoPKCE {
		f.CodeVerifier = newVerifier()
	}
	for _, sc := range strings.Fields(p.Scope) {
		if sc == "openid" {
			f.Nonce = newNonce()
			break
		}
	}
	return f
}

// AuthorizeURL is the plain authorize request, without PKCE or nonce; the login handler
// uses AuthorizeURLFlow.
func (p *OIDCProvider) AuthorizeURL(ctx context.Context, state, redirectURI string) (string, error) {
	return p.AuthorizeURLFlow(ctx, state, redirectURI, FlowParams{})
}

// AuthorizeURLFlow adds code_challenge (S256) and nonce for the parts of f that are set.
func (p *OIDCProvider) AuthorizeURLFlow(ctx context.Context, state, redirectURI string, f FlowParams) (string, error) {
	ep, err := p.endpoints(ctx)
	if err != nil {
		return "", err
	}
	q := url.Values{
		"client_id":     {p.ClientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {p.Scope},
		"state":         {state},
	}
	if p.Prompt != "" {
		q.Set("prompt", p.Prompt)
	}
	for k, vs := range p.ExtraAuth {
		q[k] = vs
	}
	if f.CodeVerifier != "" {
		q.Set("code_challenge", PKCEChallenge(f.CodeVerifier))
		q.Set("code_challenge_method", "S256")
	}
	if f.Nonce != "" {
		q.Set("nonce", f.Nonce)
	}
	sep := "?"
	if strings.Contains(ep.Authorize, "?") {
		sep = "&"
	}
	return ep.Authorize + sep + q.Encode(), nil
}

// --- token exchange --------------------------------------------------------

// flexBool decodes a JSON boolean that some IdPs send as the string "true".
type flexBool bool

func (b *flexBool) UnmarshalJSON(data []byte) error {
	s := strings.Trim(strings.TrimSpace(string(data)), `"`)
	switch s {
	case "true":
		*b = true
	case "false", "null", "":
		*b = false
	default:
		return fmt.Errorf("not a boolean: %s", string(data))
	}
	return nil
}

// oidcClaims is the subset of standard claims we read, from either the id_token
// payload or the userinfo response.
type oidcClaims struct {
	Sub               string   `json:"sub"`
	Email             string   `json:"email"`
	EmailVerified     flexBool `json:"email_verified"`
	PreferredUsername string   `json:"preferred_username"`
	UPN               string   `json:"upn"` // Entra's user Principal name
	TID               string   `json:"tid"` // Entra tenant id (never in userinfo)
	Nonce             string   `json:"nonce"`
	// raw is the same payload as a plain object. AF_OIDC_<ID>_LINK_CLAIM and
	// tenant_idp.link_claim name a claim at RUNTIME, so it cannot be a struct field
	// — see claimString.
	raw map[string]any
}

// claimString reads a named claim, and only when it is a string. A number or an
// object is not a stable identifier we can compare as text, and quietly formatting
// one would make the key depend on Go's float formatting — a silent way for two
// logins of the same person to disagree.
func claimString(raw map[string]any, name string) string {
	if raw == nil || name == "" {
		return ""
	}
	s, _ := raw[name].(string)
	return strings.TrimSpace(s)
}

// decodeIDTokenClaims reads an id_token payload WITHOUT verifying its signature.
// See the file header: this is only sound for a token received as the body of our
// own back-channel token request. Never call it on a front-channel token.
func decodeIDTokenClaims(idToken string) (oidcClaims, error) {
	var c oidcClaims
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return c, errors.New("id_token: not a JWS compact serialization")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return c, fmt.Errorf("id_token payload: %w", err)
	}
	if err := json.Unmarshal(payload, &c); err != nil {
		return c, fmt.Errorf("id_token payload: %w", err)
	}
	// A second pass for the claims nobody named at compile time (linkClaim). It is
	// best-effort: the struct above is what the login itself runs on.
	_ = json.Unmarshal(payload, &c.raw)
	return c, nil
}

// ErrClientSecretExpired: the IdP refused the client secret as expired, so nobody can sign in with
// the method until it is replaced.
var ErrClientSecretExpired = errors.New("the client secret has expired")

// aadstsSecretExpired is Entra's number for a client secret past its expiry. Its OAuth error is the
// same invalid_client that a wrong secret gets.
const aadstsSecretExpired = 7000222

// Exchange is the plain code exchange, without a verifier or nonce.
func (p *OIDCProvider) Exchange(ctx context.Context, code, redirectURI string) (Principal, error) {
	return p.ExchangeFlow(ctx, code, redirectURI, FlowParams{})
}

// ExchangeFlow sends code_verifier when f carries one, and compares the ID token's nonce
// with f.Nonce when the token carries a nonce at all (an IdP that does not echo one is
// not refused: the nonce is defence in depth behind the signed state, not a requirement).
func (p *OIDCProvider) ExchangeFlow(ctx context.Context, code, redirectURI string, f FlowParams) (Principal, error) {
	ep, err := p.endpoints(ctx)
	if err != nil {
		return Principal{}, err
	}
	form := url.Values{
		"code": {code}, "client_id": {p.ClientID}, "client_secret": {p.ClientSecret},
		"redirect_uri": {redirectURI}, "grant_type": {"authorization_code"},
	}
	if f.CodeVerifier != "" {
		form.Set("code_verifier", f.CodeVerifier)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return Principal{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := p.httpClient().Do(req)
	if err != nil {
		return Principal{}, fmt.Errorf("token endpoint: %w", err)
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
		IDToken     string `json:"id_token"`
		Error       string `json:"error"`
		ErrorDesc   string `json:"error_description"`
		ErrorCodes  []int  `json:"error_codes"` // Entra only
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok)
	if tok.Error != "" {
		if slices.Contains(tok.ErrorCodes, aadstsSecretExpired) {
			return Principal{}, fmt.Errorf("token endpoint: %s (%s): %w", tok.Error, tok.ErrorDesc, ErrClientSecretExpired)
		}
		return Principal{}, fmt.Errorf("token endpoint: %s (%s)", tok.Error, tok.ErrorDesc)
	}
	if tok.AccessToken == "" && tok.IDToken == "" {
		return Principal{}, fmt.Errorf("token endpoint: HTTP %d, no token in response", resp.StatusCode)
	}

	// id_token first: it carries claims userinfo omits (Entra's tid), and it lets
	// a userinfo hiccup not fail an otherwise complete login.
	var idc oidcClaims
	if tok.IDToken != "" {
		if idc, err = decodeIDTokenClaims(tok.IDToken); err != nil {
			log.Printf("oauth: provider %s: %v (continuing with userinfo)", p.ProviderID, err)
		}
	}
	if f.Nonce != "" && idc.Nonce != "" && subtle.ConstantTimeCompare([]byte(idc.Nonce), []byte(f.Nonce)) != 1 {
		return Principal{}, ErrNonceMismatch
	}
	// Tenant pinning (decision 7): with ALLOWED_TIDS set, the token must name one of
	// those tenants. A missing tid is a denial, not a pass — a personal Microsoft
	// account can rewrite its own email, so this is what keeps the email allowlist
	// meaningful on the common/organizations endpoints.
	if len(p.AllowedTIDs) > 0 {
		if idc.TID == "" || !p.AllowedTIDs[strings.ToLower(idc.TID)] {
			return Principal{}, fmt.Errorf("%w: tid %q not in AF_OIDC_%s_ALLOWED_TIDS", ErrNotAllowed, idc.TID, strings.ToUpper(p.ProviderID))
		}
	}

	uic, uiOK := p.userinfo(ctx, ep, tok.AccessToken)

	pr := Principal{Provider: p.ProviderID}
	pr.Subject = firstNonEmpty(uic.Sub, idc.Sub)
	pr.Email = firstNonEmpty(uic.Email, idc.Email, emailLike(idc.PreferredUsername), emailLike(idc.UPN))
	// Rule 1.5's second key, read straight out of the token this exchange returned
	// (docs/log/61 §61.15.10). The provider names the CLAIM; the VALUE is never taken from
	// anywhere else — a tenant that could supply it could name another person. A claim
	// the IdP did not send leaves BOTH fields empty, so the row takes no part in the
	// rule rather than matching every other row that is also missing it.
	if p.LinkClaim != "" {
		if v := firstNonEmpty(claimString(uic.raw, p.LinkClaim), claimString(idc.raw, p.LinkClaim)); v != "" {
			pr.RealmClaim, pr.RealmSubject = p.LinkClaim, v
		} else {
			log.Printf("oauth: provider %s: no %q claim in the token (rule 1.5 will fall back to sub)", p.ProviderID, p.LinkClaim)
		}
	}
	switch p.Trust {
	case TrustIssuer:
		// The issuer is pinned (single-tenant issuer URL, or tid checked above),
		// so the email this IdP hands out is the tenant's own directory value.
		// Entra never emits email_verified, which is exactly why this rule exists.
		pr.Verified = pr.Email != ""
	default: // TrustEmailVerified
		if uiOK && uic.Email != "" {
			pr.Verified = bool(uic.EmailVerified)
		} else {
			pr.Verified = bool(idc.EmailVerified)
		}
	}
	if pr.Email == "" {
		return Principal{}, errors.New("no email claim from id_token or userinfo")
	}
	return pr, nil
}

// userinfo fetches the userinfo endpoint. Failures are not fatal: the id_token
// from the same token response is an equally trustworthy source for the claims we
// need, so a userinfo blip must not deny a valid sign-in.
func (p *OIDCProvider) userinfo(ctx context.Context, ep Endpoints, accessToken string) (oidcClaims, bool) {
	var c oidcClaims
	if ep.Userinfo == "" || accessToken == "" {
		return c, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.Userinfo, nil)
	if err != nil {
		return c, false
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := p.httpClient().Do(req)
	if err != nil {
		log.Printf("oauth: provider %s userinfo: %v", p.ProviderID, err)
		return c, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("oauth: provider %s userinfo: HTTP %d", p.ProviderID, resp.StatusCode)
		return c, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		log.Printf("oauth: provider %s userinfo: %v", p.ProviderID, err)
		return c, false
	}
	if err := json.Unmarshal(body, &c); err != nil {
		log.Printf("oauth: provider %s userinfo: %v", p.ProviderID, err)
		return c, false
	}
	_ = json.Unmarshal(body, &c.raw) // the runtime-named claims — see decodeIDTokenClaims
	return c, true
}

// Allowed is the entry gate for this provider: a union taken strictly WITHIN the
// email axis (docs/log/61 §61.9.6, revised in P3).
//
//	(this provider's own email list, or — when it declares none — the
//	 deployment-wide list)
//	OR (an auto-join domain matches, or the person holds a membership)
//
// Two things this shape is careful about.
//
// First, the provider-specific list still REPLACES the deployment-wide list rather
// than adding to it. Union-ing those two would silently widen a provider an
// operator had deliberately narrowed ("Google is company-wide, Entra only for the
// subsidiary domain") — a regression against P0's documented behaviour.
//
// Second, only the email axis is union-ed. Terms of a different kind stay AND-ed:
// the GitHub adapter checks org membership separately, so holding an Agent Fleet
// membership can never be a way past its org gate (decision 2).
func (p *OIDCProvider) Allowed(ctx context.Context, pr Principal) (bool, error) {
	email := strings.ToLower(strings.TrimSpace(pr.Email))
	at := strings.LastIndexByte(email, '@')
	if email == "" || at < 0 {
		return false, nil
	}
	if p.HasOwnAllowlist() {
		if p.AllowEmails[email] || p.AllowDomains[email[at+1:]] {
			return true, nil
		}
	} else if p.DeployAllowed != nil && p.DeployAllowed(ctx, email) {
		return true, nil
	}
	return p.DBAllowed != nil && p.DBAllowed(ctx, email), nil
}

// EntryVerdict: the OIDC gate is the email axis alone, so its answer is definitive.
func (p *OIDCProvider) EntryVerdict(ctx context.Context, pr Principal) EntryVerdict {
	if ok, _ := p.Allowed(ctx, pr); ok {
		return EntryAllowed
	}
	return EntryDenied
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// emailLike passes a claim through only when it looks like an address — Entra's
// preferred_username is usually the UPN (an email) but may be a bare name.
func emailLike(s string) string {
	if i := strings.LastIndexByte(s, '@'); i > 0 && i < len(s)-1 {
		return s
	}
	return ""
}

// --- construction from the environment -------------------------------------

// newGoogleProvider builds the historical Google login as one instance of the
// generic client. Its env names, scope, prompt and endpoints are unchanged, so an
// existing deployment behaves exactly as before (acceptance criterion 6).
func newGoogleProvider(clientID, clientSecret string, deployAllowed func(context.Context, string) bool, dbAllowed func(context.Context, string) bool) *OIDCProvider {
	p := &OIDCProvider{
		ProviderID:    GoogleProviderID,
		LabelJA:       LoginText["ja"].Signin,
		LabelEN:       LoginText["en"].Signin,
		Issuer:        googleIssuer,
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		Trust:         TrustEmailVerified,
		Scope:         "openid email",
		Prompt:        "select_account",
		ExtraAuth:     url.Values{"access_type": {"online"}},
		DeployAllowed: deployAllowed,
		DBAllowed:     dbAllowed,
	}
	p.seedEndpoints(Endpoints{
		Issuer: googleIssuer, Authorize: GoogleAuthorizeURL,
		Token: GoogleTokenURL, Userinfo: googleUserinfoURL,
	})
	return p
}

// oidcEnv reads AF_OIDC_<ID>_<KEY>. A provider id may contain "-" (env names
// cannot), so it is folded to "_" for the lookup: id "entra-id" -> AF_OIDC_ENTRA_ID_*.
func oidcEnv(id, key string) string {
	return strings.TrimSpace(os.Getenv("AF_OIDC_" + strings.ToUpper(strings.ReplaceAll(id, "-", "_")) + "_" + key))
}

// pkceOptOut reads an AF_*_PKCE value: only an explicit off / false / 0 / no disables PKCE.
func pkceOptOut(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off", "false", "0", "no", "disabled":
		return true
	}
	return false
}

// ValidProviderID keeps ids to what can round-trip through an env var name and a
// URL query parameter.
func ValidProviderID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for i, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case (r == '-' || r == '_') && i > 0:
		default:
			return false
		}
	}
	return true
}

// ValidTenantIssuerURL is ValidIssuerURL without the loopback carve-out: a tenant-defined
// issuer must be https. The carve-out exists for a developer's local IdP, which is the
// operator's own (env) configuration; a tenant row that names loopback names the CP host.
func ValidTenantIssuerURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != ""
}

// ValidIssuerURL requires an https issuer, with the customary loopback carve-out
// so a developer can point at a local Keycloak/Dex over http.
func ValidIssuerURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		return h == "localhost" || h == "127.0.0.1" || h == "::1"
	}
	return false
}

// MultiTenantIssuer reports an Entra-style issuer that accepts *any* Microsoft
// tenant (or personal accounts). Such a deployment is only safe with an explicit
// tenant allowlist — see BuildLoginProviders (decision 7).
func MultiTenantIssuer(issuer string) bool {
	u, err := url.Parse(issuer)
	if err != nil {
		return false
	}
	for _, seg := range strings.Split(u.Path, "/") {
		switch strings.ToLower(seg) {
		case "common", "organizations", "consumers":
			return true
		}
	}
	return false
}

// Deployment is what BuildLoginProviders needs from the deployment's configuration.
// It is taken by value rather than reading the root package's config, which the
// adapters cannot see from here — the fields are exactly the five terms the
// assembly used before, and nothing else about it changed.
type Deployment struct {
	GoogleClientID     string // GOOGLE_OAUTH_CLIENT_ID
	GoogleClientSecret string // GOOGLE_OAUTH_CLIENT_SECRET
	// DeployAllowed / DBAllowed are the two terms of the deployment-wide entry
	// gate (config.emailAllowed / config.tenantEmailAllowed): the env allowlists,
	// and the database-derived one that lets an invite-run deployment stop
	// maintaining them (docs/log/61 §61.9.6).
	DeployAllowed func(context.Context, string) bool
	DBAllowed     func(context.Context, string) bool
	// HasAllowlist mirrors config.hasDeploymentAllowlist() — the GitHub adapter is
	// the conditional door and needs to know whether anything else guards it.
	HasAllowlist bool
}

// BuildLoginProviders assembles the enabled login providers in display order: Google
// first (when its historical env is set), then AF_OIDC_PROVIDERS in the order listed.
//
// Failure policy (ADR0043 decision 11): a provider whose own config is incomplete is
// dropped with a warning — one broken IdP must never lock everybody out. The one
// exception is the multi-tenant Entra hazard, which returns an error and is fatal
// at startup, because ignoring it would silently put "anyone with a Microsoft
// account" in front of an email allowlist that can be spoofed (decision 7).
func BuildLoginProviders(c Deployment) ([]LoginProvider, error) {
	var out []LoginProvider
	seen := map[string]bool{}

	switch {
	case c.GoogleClientID != "" && c.GoogleClientSecret != "":
		out = append(out, newGoogleProvider(c.GoogleClientID, c.GoogleClientSecret, c.DeployAllowed, c.DBAllowed))
		seen[GoogleProviderID] = true
	case c.GoogleClientID != "" || c.GoogleClientSecret != "":
		log.Printf("WARNING: google login disabled — set both GOOGLE_OAUTH_CLIENT_ID and GOOGLE_OAUTH_CLIENT_SECRET")
	}

	for _, raw := range envx.SplitCSV(os.Getenv("AF_OIDC_PROVIDERS")) {
		id := strings.ToLower(raw)
		if !ValidProviderID(id) {
			log.Printf("WARNING: AF_OIDC_PROVIDERS: ignoring invalid provider id %q (allowed: a-z 0-9 - _)", raw)
			continue
		}
		if seen[id] {
			log.Printf("WARNING: AF_OIDC_PROVIDERS: provider %q listed twice (or already configured) — ignoring the duplicate", id)
			continue
		}
		seen[id] = true

		issuer := oidcEnv(id, "ISSUER")
		tids := envx.EmailSet(oidcEnv(id, "ALLOWED_TIDS")) // plain lowercased CSV set (tenant GUIDs)
		// Checked before the "disable on missing config" rules below so a
		// dangerous issuer can never be waved through by an unrelated typo.
		if issuer != "" && MultiTenantIssuer(issuer) && len(tids) == 0 {
			return nil, fmt.Errorf("AF_OIDC_%s_ISSUER is a multi-tenant endpoint (%s): set AF_OIDC_%s_ALLOWED_TIDS, or pin the issuer to one tenant — otherwise every Microsoft account in the world reaches the login, and personal accounts can rewrite their own email",
				strings.ToUpper(id), issuer, strings.ToUpper(id))
		}
		if !ValidIssuerURL(issuer) {
			log.Printf("WARNING: login provider %q disabled — AF_OIDC_%s_ISSUER must be the IdP's https issuer URL (http is accepted only for loopback, e.g. a local Keycloak)", id, strings.ToUpper(id))
			continue
		}
		if strings.HasPrefix(issuer, "http://") {
			log.Printf("WARNING: login provider %q uses a plaintext http issuer (%s) — acceptable for local development only; the client_secret and tokens are not protected", id, issuer)
		}
		clientID, clientSecret := oidcEnv(id, "CLIENT_ID"), oidcEnv(id, "CLIENT_SECRET")
		if clientID == "" || clientSecret == "" {
			log.Printf("WARNING: login provider %q disabled — AF_OIDC_%s_CLIENT_ID / AF_OIDC_%s_CLIENT_SECRET are required", id, strings.ToUpper(id), strings.ToUpper(id))
			continue
		}
		// fail-closed: a provider that does not declare how it justifies the
		// email it hands us is refused, never defaulted (docs/log/61 §61.4).
		trust := strings.ToLower(oidcEnv(id, "TRUST"))
		switch trust {
		case TrustEmailVerified, TrustIssuer:
		case TrustAPI:
			log.Printf("WARNING: login provider %q disabled — AF_OIDC_%s_TRUST=api is the GitHub adapter's rule (P2) and is not valid for OIDC", id, strings.ToUpper(id))
			continue
		default:
			log.Printf("WARNING: login provider %q disabled — AF_OIDC_%s_TRUST must be %q (the IdP asserts email_verified) or %q (the issuer is pinned to one tenant, e.g. Entra ID)", id, strings.ToUpper(id), TrustEmailVerified, TrustIssuer)
			continue
		}

		p := &OIDCProvider{
			ProviderID:    id,
			LabelJA:       oidcEnv(id, "LABEL_JA"),
			LabelEN:       oidcEnv(id, "LABEL_EN"),
			Issuer:        issuer,
			ClientID:      clientID,
			ClientSecret:  clientSecret,
			Trust:         trust,
			Scope:         envx.Or("AF_OIDC_"+strings.ToUpper(strings.ReplaceAll(id, "-", "_"))+"_SCOPES", "openid email profile"),
			Prompt:        "select_account",
			AllowedTIDs:   tids,
			AllowEmails:   envx.EmailSet(oidcEnv(id, "ALLOWED_EMAILS")),
			AllowDomains:  envx.DomainSet(oidcEnv(id, "ALLOWED_DOMAINS")),
			DeployAllowed: c.DeployAllowed,
			DBAllowed:     c.DBAllowed,
		}
		// AF_OIDC_<ID>_LINK_CLAIM accepts ANY claim name, unlike the tenant column,
		// which is whitelisted (docs/log/61 §61.15.10). The difference is who is speaking:
		// this is the operator's own deployment file, and an operator who wanted to
		// join accounts by email could simply set the allowlist to do it. The hazard is
		// still real — naming `email` here makes rule 1.5 an email join for every
		// provider sharing that realm — so the guide says so in as many words.
		p.LinkClaim = strings.ToLower(oidcEnv(id, "LINK_CLAIM"))
		// AF_OIDC_<ID>_PKCE=off is the per-provider opt-out for an IdP that rejects
		// code_challenge; anything else (or unset) keeps PKCE on.
		p.NoPKCE = pkceOptOut(oidcEnv(id, "PKCE"))
		if v := oidcEnv(id, "PROMPT"); v != "" {
			p.Prompt = strings.TrimSpace(strings.ToLower(v))
			if p.Prompt == "none" || p.Prompt == "-" {
				p.Prompt = "" // omit the parameter entirely
			}
		}
		out = append(out, p)
	}

	// GitHub last: it is the conditional door (§61.7), and putting the OIDC
	// providers — where the company's own directory lives — above it keeps the
	// button people should normally press at the top.
	if seen[GithubProviderID] {
		log.Printf("WARNING: %q is the GitHub adapter's reserved id and cannot be used for an OIDC provider — the GitHub login is disabled", GithubProviderID)
	} else if gh := NewGitHubProvider(c.DeployAllowed, c.DBAllowed, c.HasAllowlist); gh != nil {
		out = append(out, gh)
	}
	return out, nil
}

// IssuerUsesPairwiseSubjects runs OIDC discovery against issuer and reports whether
// it declares `subject_types_supported: ["pairwise"]` — an issuer that gives each
// app registration a different `sub` for the same person (docs/log/61 §61.17.4 (b)).
// Read from discovery, never guessed from the hostname.
func IssuerUsesPairwiseSubjects(ctx context.Context, issuer string) (bool, error) {
	// The issuer is what a tenant administrator typed, so the probe is held to the same
	// public-only, no-redirect client as a tenant provider's own discovery. It reads one field
	// and calls no endpoint, so the endpoint-host pin is not applied to it.
	probe := &OIDCProvider{ProviderID: "probe", Issuer: issuer, HTTPClient: NewTenantHTTPClient(5 * time.Second)}
	ep, err := probe.endpoints(ctx)
	if err != nil {
		return false, err
	}
	return ep.pairwiseSubjects(), nil
}

// CachedEndpoints returns the endpoints this provider already knows, WITHOUT
// running discovery: what was seeded statically (Google) or fetched by an earlier
// call. Empty when nothing has been resolved yet.
func (p *OIDCProvider) CachedEndpoints() Endpoints {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ep
}
