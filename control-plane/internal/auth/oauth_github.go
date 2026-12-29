package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// GitHub login adapter (docs/log/61 §61.7 + ADR0043). GitHub has no OIDC for user
// sign-in — its OIDC is the Actions token — so this is the one provider that gets
// protocol code of its own instead of riding on oauth_oidc.go.
//
// ★ What this door is, after the P1 revision (§61.5): "for people who have their
// company address on their GitHub account". There is no mechanism to merge two
// different emails into one person, so passing the org membership check with an
// out-of-domain primary email lands the person in a NEW identity — a new
// workspace, with the notice that says so. That is why an email allowlist on this
// provider is recommended: refusing at the door is kinder than letting someone
// work in a workspace they did not mean to create.
//
// Authorization here is two independent gates, both of which must pass:
//
//  1. org membership — GET /user/memberships/orgs/{org} says "active". Required:
//     AF_GITHUB_ALLOWED_ORGS with no orgs disables the provider, because GitHub was
//     only ever adopted *together with* the membership check (§61.3).
//  2. the email allowlist — the provider's own if it declares one, else the
//     deployment-wide one, and no email gate at all when the deployment configures
//     neither (the orgs are then the whole allowlist, which is a real one).
//
// The membership answer costs an API call, but Allowed() runs on every request
// (offboarding must not wait for the cookie to expire). So a positive answer is
// cached per subject for AF_GITHUB_MEMBERSHIP_TTL, and the person's access token
// is kept beside it so the entry can be refreshed when it goes stale. If GitHub is
// unreachable at refresh time, the last positive answer is honored for
// AF_GITHUB_MEMBERSHIP_GRACE and then denied — availability and fail-closed split
// down the middle (§61.7).
//
// ★ Tokens live in memory only, and are therefore lost on restart. A request whose
// subject has no cache entry cannot be judged at all, so it is refused with
// ErrNeedsReauth, which sends the browser back to /login with "sign in again"
// rather than "you are not allowed" — the person is not forbidden, we simply no
// longer hold what it takes to prove they are still in the org. GitHub usually
// completes that round trip without asking them anything.
const (
	GithubProviderID = "github"

	GithubWebBase = "https://github.com"
	GithubAPIBase = "https://api.github.com"

	GithubDefaultTTL   = 10 * time.Minute
	GithubDefaultGrace = time.Hour

	// GitHub rejects API calls without a User-Agent, and read:org is what makes
	// the membership endpoint answer for organizations the person belongs to.
	githubUserAgent = "agent-fleet-control-plane"
	GithubScopes    = "read:org user:email"
)

// ErrNeedsReauth denies a request without accusing the person: we lack the
// material to re-check them (see the file header), so the honest remedy is a fresh
// sign-in. authGate turns it into /login?error=reauth (or a 401 for the SPA)
// instead of the "not allowed" 403.
var ErrNeedsReauth = errors.New("re-authentication required")

// githubMembership is one person's cached authorization state. `token` is their
// OAuth access token, kept solely to refresh this entry.
type githubMembership struct {
	ok     bool
	token  string
	at     time.Time // when GitHub last gave an authoritative answer
	lastOK time.Time // when that answer was last a positive one (grace window)
}

type GitHubProvider struct {
	ProviderID   string
	LabelJA      string
	LabelEN      string
	ClientID     string
	ClientSecret string

	AllowedOrgs []string // required; membership in ANY of them is enough

	// Email gate. A provider-specific list replaces the deployment-wide one
	// entirely; with neither configured the orgs are the only gate. dbAllowed is
	// the roster/auto-join term P3 adds (docs/log/61 §61.9.6) — an extra way to satisfy
	// gate 2, never a way around gate 1.
	AllowEmails   map[string]bool
	AllowDomains  map[string]bool
	DeployAllowed func(ctx context.Context, email string) bool
	DBAllowed     func(ctx context.Context, email string) bool
	DeployHasList bool

	TTL   time.Duration
	Grace time.Duration

	// NoPKCE turns off the S256 code_challenge (AF_GITHUB_PKCE=off), for a GitHub
	// Enterprise Server release whose OAuth App endpoints reject the parameter.
	NoPKCE bool

	WebBase    string // overridden in tests
	APIBase    string
	HTTPClient *http.Client

	mu    sync.Mutex
	cache map[string]*githubMembership
}

func (p *GitHubProvider) ID() string { return p.ProviderID }

func (p *GitHubProvider) Label(lang string) string {
	if lang == "en" {
		return p.LabelEN
	}
	return p.LabelJA
}

// IssuerURL — GitHub is not an OIDC issuer here (the adapter reads the REST API),
// but "where does this identity come from" has the same answer for the admin list,
// and it is one fixed host for every deployment. The org allowlist that actually
// gates login is config, so it stays out of the response.
func (p *GitHubProvider) IssuerURL() string { return GithubWebBase }

// HasOwnAllowlist is true for every configured GitHub provider: the org list is an
// allowlist, so a deployment whose only provider is GitHub must not be warned that
// every login will be denied.
func (p *GitHubProvider) HasOwnAllowlist() bool { return len(p.AllowedOrgs) > 0 }

func (p *GitHubProvider) httpClient() *http.Client {
	if p.HTTPClient != nil {
		return p.HTTPClient
	}
	return oidcHTTPClient
}

func (p *GitHubProvider) Web() string {
	if p.WebBase != "" {
		return strings.TrimRight(p.WebBase, "/")
	}
	return GithubWebBase
}

func (p *GitHubProvider) API() string {
	if p.APIBase != "" {
		return strings.TrimRight(p.APIBase, "/")
	}
	return GithubAPIBase
}

// --- authorize --------------------------------------------------------------

// NewFlow implements FlowProvider. GitHub's OAuth is not OIDC, so there is no nonce.
func (p *GitHubProvider) NewFlow() FlowParams {
	if p.NoPKCE {
		return FlowParams{}
	}
	return FlowParams{CodeVerifier: newVerifier()}
}

func (p *GitHubProvider) AuthorizeURL(ctx context.Context, state, redirectURI string) (string, error) {
	return p.AuthorizeURLFlow(ctx, state, redirectURI, FlowParams{})
}

func (p *GitHubProvider) AuthorizeURLFlow(_ context.Context, state, redirectURI string, f FlowParams) (string, error) {
	q := url.Values{
		"client_id":    {p.ClientID},
		"redirect_uri": {redirectURI},
		"scope":        {GithubScopes},
		"state":        {state},
	}
	if f.CodeVerifier != "" {
		q.Set("code_challenge", PKCEChallenge(f.CodeVerifier))
		q.Set("code_challenge_method", "S256")
	}
	return p.Web() + "/login/oauth/authorize?" + q.Encode(), nil
}

// --- token exchange ---------------------------------------------------------

func (p *GitHubProvider) Exchange(ctx context.Context, code, redirectURI string) (Principal, error) {
	return p.ExchangeFlow(ctx, code, redirectURI, FlowParams{})
}

func (p *GitHubProvider) ExchangeFlow(ctx context.Context, code, redirectURI string, f FlowParams) (Principal, error) {
	token, err := p.ExchangeCodeVerifier(ctx, code, redirectURI, f.CodeVerifier)
	if err != nil {
		return Principal{}, err
	}
	id, err := p.currentUserID(ctx, token)
	if err != nil {
		return Principal{}, err
	}
	email, err := p.primaryVerifiedEmail(ctx, token)
	if err != nil {
		return Principal{}, err
	}
	// Settle the membership question now, while we are certain to have a working
	// token, and seed the cache with it. An API failure here fails the login
	// rather than being cached as a denial: there is no last-known-good answer to
	// fall back on for someone signing in for the first time.
	member, err := p.memberOfAnyOrg(ctx, token)
	if err != nil {
		return Principal{}, fmt.Errorf("github org membership: %w", err)
	}
	p.Remember(id, token, member)
	// trust: "api" (§61.4) — the address came from /user/emails carrying its own
	// verified flag, which is the only GitHub source that has one.
	return Principal{Provider: p.ProviderID, Subject: id, Email: email, Verified: true}, nil
}

// ExchangeCode swaps the authorization code for an access token.
//
// ★ Without Accept: application/json GitHub answers this endpoint in
// application/x-www-form-urlencoded — a JSON decode then succeeds on nothing and
// yields an empty token rather than an error (§61.7).
func (p *GitHubProvider) ExchangeCode(ctx context.Context, code, redirectURI string) (string, error) {
	return p.ExchangeCodeVerifier(ctx, code, redirectURI, "")
}

// ExchangeCodeVerifier is ExchangeCode plus the PKCE code_verifier, when there is one.
func (p *GitHubProvider) ExchangeCodeVerifier(ctx context.Context, code, redirectURI, verifier string) (string, error) {
	form := url.Values{
		"client_id": {p.ClientID}, "client_secret": {p.ClientSecret},
		"code": {code}, "redirect_uri": {redirectURI},
	}
	if verifier != "" {
		form.Set("code_verifier", verifier)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		p.Web()+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", githubUserAgent)
	resp, err := p.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("token endpoint: %w", err)
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		ErrorDesc   string `json:"error_description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
		return "", fmt.Errorf("token endpoint: HTTP %d: %w", resp.StatusCode, err)
	}
	if tok.Error != "" {
		return "", fmt.Errorf("token endpoint: %s (%s)", tok.Error, tok.ErrorDesc)
	}
	if tok.AccessToken == "" {
		return "", fmt.Errorf("token endpoint: HTTP %d, no access_token in response", resp.StatusCode)
	}
	return tok.AccessToken, nil
}

// apiGet performs an authenticated REST call and decodes it into out. It reports
// the status code separately so callers can treat 403/404 as an answer rather than
// as a failure.
func (p *GitHubProvider) apiGet(ctx context.Context, token, path string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.API()+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", githubUserAgent)
	resp, err := p.httpClient().Do(req)
	if err != nil {
		return 0, fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return resp.StatusCode, nil
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
			return resp.StatusCode, fmt.Errorf("GET %s: %w", path, err)
		}
	}
	return resp.StatusCode, nil
}

// currentUserID returns the numeric account id as the IdP subject.
//
// ★ Not `login`: a GitHub username can be changed and then claimed by somebody
// else, so keying an identity on it would hand over a workspace (§61.7).
func (p *GitHubProvider) currentUserID(ctx context.Context, token string) (string, error) {
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	status, err := p.apiGet(ctx, token, "/user", &u)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("GET /user: HTTP %d", status)
	}
	if u.ID == 0 {
		return "", errors.New("GET /user: no account id in response")
	}
	return strconv.FormatInt(u.ID, 10), nil
}

// primaryVerifiedEmail returns the one address GitHub is willing to vouch for.
//
// ★ /user's `email` is not usable: it is null whenever the person keeps their
// address private, and it carries no verified flag — anyone can add someone else's
// company address to their account, so an unverified one must never reach the
// allowlist (§61.4).
func (p *GitHubProvider) primaryVerifiedEmail(ctx context.Context, token string) (string, error) {
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	status, err := p.apiGet(ctx, token, "/user/emails", &emails)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("GET /user/emails: HTTP %d (the user:email scope is required)", status)
	}
	for _, e := range emails {
		if e.Primary && e.Verified && strings.TrimSpace(e.Email) != "" {
			return strings.TrimSpace(e.Email), nil
		}
	}
	return "", fmt.Errorf("%w: the GitHub account has no primary verified email address", ErrNotAllowed)
}

// memberOfAnyOrg reports active membership in at least one allowed org. 404 (not a
// member) and 403 are answers, not failures; only a transport-level problem is an
// error, and only then so that the grace window in Allowed can apply.
func (p *GitHubProvider) memberOfAnyOrg(ctx context.Context, token string) (bool, error) {
	var lastErr error
	for _, org := range p.AllowedOrgs {
		var m struct {
			State string `json:"state"`
		}
		status, err := p.apiGet(ctx, token, "/user/memberships/orgs/"+url.PathEscape(org), &m)
		switch {
		case err != nil:
			lastErr = err
		case status == http.StatusOK:
			if strings.EqualFold(m.State, "active") {
				return true, nil
			}
		case status == http.StatusForbidden:
			// ★ The "correct config, everybody rejected" trap (§61.7): an org that
			// restricts third-party OAuth apps hides its membership until an org
			// owner approves this app. Say so, or the operator has nothing to go on.
			log.Printf("WARNING: github: org %q returned 403 for a membership check — if the org restricts third-party OAuth apps, an org owner must approve this OAuth app before anyone can sign in", org)
		case status == http.StatusNotFound:
			// Not a member, or the org is invisible to this token. Either way: no.
		default:
			lastErr = fmt.Errorf("GET /user/memberships/orgs/%s: HTTP %d", org, status)
		}
	}
	return false, lastErr
}

// --- authorization ----------------------------------------------------------

func (p *GitHubProvider) Remember(subject, token string, ok bool) {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cache == nil {
		p.cache = map[string]*githubMembership{}
	}
	e := p.cache[subject]
	if e == nil {
		e = &githubMembership{}
		p.cache[subject] = e
	}
	e.ok, e.at = ok, now
	if token != "" {
		e.token = token
	}
	if ok {
		e.lastOK = now
	}
}

// emailAllowed applies gate 2 (see the file header). With no list anywhere the
// org membership is the whole allowlist, so this passes.
//
// ★ P3 (docs/log/61 §61.9.6) adds the roster/auto-join term, OR'd into this gate — an
// invited person clears the email gate without also being listed in the env. It is
// deliberately confined to gate 2: gate 1 (org membership) is a different axis and
// stays an AND, so a membership can never let somebody outside the org sign in.
func (p *GitHubProvider) emailAllowed(ctx context.Context, email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndexByte(email, '@')
	if email == "" || at < 0 {
		return false
	}
	switch {
	case len(p.AllowEmails) > 0 || len(p.AllowDomains) > 0:
		if p.AllowEmails[email] || p.AllowDomains[email[at+1:]] {
			return true
		}
	case p.DeployHasList && p.DeployAllowed != nil:
		if p.DeployAllowed(ctx, email) {
			return true
		}
	default:
		return true // no email list anywhere: the orgs are the whole allowlist
	}
	return p.DBAllowed != nil && p.DBAllowed(ctx, email)
}

// Allowed runs both gates. The email one is first because it costs nothing and
// needs no token — a person outside the allowed domains never causes an API call.
func (p *GitHubProvider) Allowed(ctx context.Context, pr Principal) (bool, error) {
	if !p.emailAllowed(ctx, pr.Email) {
		return false, nil
	}
	if pr.Subject == "" {
		return false, ErrNeedsReauth // a pre-P0 session cookie, which has no subject
	}

	p.mu.Lock()
	e := p.cache[pr.Subject]
	var snapshot githubMembership
	if e != nil {
		snapshot = *e
	}
	p.mu.Unlock()

	switch {
	case e == nil:
		// Nothing to judge them by (CP restarted, or this is another replica).
		return false, ErrNeedsReauth
	case time.Since(snapshot.at) < p.TTL:
		return snapshot.ok, nil
	case snapshot.token == "":
		return false, ErrNeedsReauth
	}

	member, err := p.memberOfAnyOrg(ctx, snapshot.token)
	if err != nil {
		// GitHub is unreachable. Honor the last positive answer for the grace
		// window, then deny — an outage must not be an open door forever, nor lock
		// everyone out the moment it starts.
		if !snapshot.lastOK.IsZero() && time.Since(snapshot.lastOK) < p.Grace {
			log.Printf("github: membership re-check failed (%v) — honoring the last positive answer for %s more",
				err, (p.Grace - time.Since(snapshot.lastOK)).Round(time.Second))
			return true, nil
		}
		return false, nil
	}
	p.Remember(pr.Subject, "", member)
	return member, nil
}

// EntryVerdict is Allowed with the outcomes kept apart: only the email gate, or an organization
// answer GitHub itself gave, is a denial. A restart, a stale snapshot, a missing token or an
// unreachable API is EntryUnknown. WithFreshEntryReads asks GitHub again inside the TTL too.
func (p *GitHubProvider) EntryVerdict(ctx context.Context, pr Principal) EntryVerdict {
	if !p.emailAllowed(ctx, pr.Email) {
		return EntryDenied
	}
	if pr.Subject == "" {
		return EntryUnknown
	}
	p.mu.Lock()
	e := p.cache[pr.Subject]
	var snapshot githubMembership
	if e != nil {
		snapshot = *e
	}
	p.mu.Unlock()
	verdict := func(ok bool) EntryVerdict {
		if ok {
			return EntryAllowed
		}
		return EntryDenied
	}
	switch {
	case e == nil:
		return EntryUnknown
	case time.Since(snapshot.at) < p.TTL && !FreshEntryReads(ctx):
		return verdict(snapshot.ok)
	case snapshot.token == "":
		return EntryUnknown
	}
	member, err := p.memberOfAnyOrg(ctx, snapshot.token)
	if err != nil {
		return EntryUnknown
	}
	p.Remember(pr.Subject, "", member)
	return verdict(member)
}

// --- construction from the environment --------------------------------------

// NewGitHubProvider builds the adapter from GITHUB_OAUTH_* / AF_GITHUB_*, or
// returns nil with a warning when the deployment did not (fully) configure it.
// Following decision 11, an incomplete GitHub config disables GitHub only — it never
// stops CP from starting, because that would let one IdP's typo lock out the
// people signing in through the others.
// GITHUB_OAUTH_CLIENT_ID means the SIGN-IN app, and since docs/log/71 it means only
// that. It used to be shared with the git-connect device flow, which CP injected
// into every workspace container; that flow now reads the app the TENANT registered
// (tenant_git_oauth.go), so nothing else consumes this variable. A deployment that
// still wants a separate registration for the login sets AF_GITHUB_LOGIN_CLIENT_ID /
// _SECRET, which keeps winning here.
//
// ★ AF_GITHUB_ALLOWED_ORGS, not the client id, is nonetheless still the signal that a
// GitHub *login* was wanted at all. Two reasons it stays that way: org membership is
// what actually authorizes the sign-in (§61.3), and a deployment upgrading from before
// docs/log/71 has GITHUB_OAUTH_CLIENT_ID set for the git flow and must not be nagged at
// every startup about a feature it never asked for.
func NewGitHubProvider(deployAllowed func(context.Context, string) bool, dbAllowed func(context.Context, string) bool, deployHasList bool) *GitHubProvider {
	clientID := firstNonEmpty(os.Getenv("AF_GITHUB_LOGIN_CLIENT_ID"), os.Getenv("GITHUB_OAUTH_CLIENT_ID"))
	clientSecret := firstNonEmpty(os.Getenv("AF_GITHUB_LOGIN_CLIENT_SECRET"), os.Getenv("GITHUB_OAUTH_CLIENT_SECRET"))
	orgs := envx.SplitCSV(os.Getenv("AF_GITHUB_ALLOWED_ORGS"))
	switch {
	case len(orgs) == 0 && clientSecret == "":
		return nil // nothing here asks for a GitHub login: stay quiet
	case len(orgs) == 0:
		// ★ GitHub was adopted only together with the membership check (§61.3):
		// without it the door stands open to every GitHub account on earth whose
		// primary address happens to match the email allowlist.
		log.Printf("WARNING: github login disabled — AF_GITHUB_ALLOWED_ORGS is required (membership in one of those orgs is what authorizes a GitHub sign-in)")
		return nil
	case clientID == "" || clientSecret == "":
		log.Printf("WARNING: github login disabled — set both GITHUB_OAUTH_CLIENT_ID and GITHUB_OAUTH_CLIENT_SECRET (or AF_GITHUB_LOGIN_CLIENT_ID / AF_GITHUB_LOGIN_CLIENT_SECRET for an OAuth App used only for signing in)")
		return nil
	}
	for i, o := range orgs {
		orgs[i] = strings.ToLower(o)
	}
	p := &GitHubProvider{
		ProviderID:    GithubProviderID,
		LabelJA:       envx.Or("AF_GITHUB_LABEL_JA", "GitHub でサインイン"),
		LabelEN:       envx.Or("AF_GITHUB_LABEL_EN", "Sign in with GitHub"),
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		AllowedOrgs:   orgs,
		AllowEmails:   envx.EmailSet(os.Getenv("AF_GITHUB_ALLOWED_EMAILS")),
		AllowDomains:  envx.DomainSet(os.Getenv("AF_GITHUB_ALLOWED_DOMAINS")),
		DeployAllowed: deployAllowed,
		DBAllowed:     dbAllowed,
		DeployHasList: deployHasList,
		TTL:           envx.DurationOr(os.Getenv("AF_GITHUB_MEMBERSHIP_TTL"), GithubDefaultTTL),
		Grace:         envx.DurationOr(os.Getenv("AF_GITHUB_MEMBERSHIP_GRACE"), GithubDefaultGrace),
		cache:         map[string]*githubMembership{},
	}
	p.NoPKCE = pkceOptOut(os.Getenv("AF_GITHUB_PKCE"))
	if len(p.AllowEmails) == 0 && len(p.AllowDomains) == 0 && !deployHasList {
		log.Printf("WARNING: github login has no email allowlist (AF_GITHUB_ALLOWED_DOMAINS) — anyone in %s can sign in, and a member whose primary GitHub address is outside your company domain lands in a NEW workspace rather than their existing one",
			strings.Join(orgs, ", "))
	}
	return p
}

// --- construction from a tenant's row (docs/log/61 §61.15 + decision 34) ------------

// newTenantGitHubProvider builds the same adapter from a tenant_idp row instead of
// the environment. Everything protocol-level is identical — the same two gates, the
// same cache, the same github.com — and the difference is entirely in where the
// authorization comes from:
//
//	clientID/secret   the TENANT's own OAuth App. Not the deployment's: sharing it
//	                  would make every subsidiary's org owner approve the operator's
//	                  app (the same one the git device flow uses), and an operator's
//	                  key rotation would silently break every subsidiary.
//	allowedOrgs       required. Membership in one of them replaces "the issuer is
//	                  yours" as the reason to believe this login belongs to that
//	                  subsidiary — github.com is one issuer for the whole world, so
//	                  the org IS the tenant boundary here (docs/log/61 §61.15).
//	allowDomains      required, from the row. No fallback to the deployment-wide
//	                  list or the roster term, exactly as BuildTenantProvider does
//	                  for OIDC (decision 32-3).
//
// webBase / apiBase are deliberately NOT settable from the row: they are the
// constants github.com / api.github.com. A row that could redirect them would let a
// tenant point the adapter at a server it controls and mint any subject it liked —
// and the subject is what rule 1.5 joins on.
func newTenantGitHubProvider(row store.TenantIdP, tn store.TenantRef, secret string) (*GitHubProvider, error) {
	if row.ClientID == "" || secret == "" {
		return nil, errors.New("client_id / client_secret are required")
	}
	orgs := envx.SplitCSV(row.AllowedOrgs)
	for i, o := range orgs {
		orgs[i] = strings.ToLower(o)
	}
	if len(orgs) == 0 {
		return nil, errors.New("allowed_orgs is empty, and membership in one of those organizations is what authorizes a GitHub sign-in")
	}
	domains := envx.DomainSet(row.AllowedDomains)
	if len(domains) == 0 {
		return nil, errors.New("allowed_domains is empty, which would admit every address this organization's members carry")
	}
	// ★ The generated label names the tenant (docs/log/61 §61.15.10). Without it this row
	// and the deployment's own GitHub button carry the SAME text on /login/<slug> —
	// the ids differ, but nobody reads ids off a button. The base string stays the
	// env one so "GitHub" keeps its casing and AF_GITHUB_LABEL_* is still honoured;
	// a row that declared its own label wins, as before.
	labelJA, labelEN := row.LabelJA, row.LabelEN
	if labelJA == "" {
		labelJA = TenantLabelSuffix(envx.Or("AF_GITHUB_LABEL_JA", "GitHub でサインイン"), tn, "ja")
	}
	if labelEN == "" {
		labelEN = TenantLabelSuffix(envx.Or("AF_GITHUB_LABEL_EN", "Sign in with GitHub"), tn, "en")
	}
	return &GitHubProvider{
		ProviderID:   TenantProviderID(tn.Slug, row.Name),
		LabelJA:      labelJA,
		LabelEN:      labelEN,
		ClientID:     row.ClientID,
		ClientSecret: secret,
		AllowedOrgs:  orgs,
		AllowDomains: domains,
		// The TTL and grace stay deployment-level: they are about how long CP may
		// trust a cached answer from GitHub, which is an operational property of this
		// installation and not something a tenant should be able to stretch.
		TTL:   envx.DurationOr(os.Getenv("AF_GITHUB_MEMBERSHIP_TTL"), GithubDefaultTTL),
		Grace: envx.DurationOr(os.Getenv("AF_GITHUB_MEMBERSHIP_GRACE"), GithubDefaultGrace),
		cache: map[string]*githubMembership{},
	}, nil
}
