// tenant_git_oauth.go — the OAuth app a tenant registers for a git provider
// (docs/log/71 + ADR0052).
//
// The "connect with OAuth" buttons on the member's git tab used to run on a
// DEPLOYMENT-wide app: GITHUB_OAUTH_CLIENT_ID for GitHub's device flow (read by the
// Agent, from container env the CP injected) and BITBUCKET_OAUTH_KEY/SECRET for
// Bitbucket's code grant (read by the CP). Neither could differ per tenant, and both
// put the operator in the loop for something that belongs to the tenant: the OAuth
// app lives in THEIR GitHub org / Bitbucket workspace.
//
// Since docs/log/71 the row is the only source. env is not consulted at all — not even as
// a fallback for the default tenant (decision 2). A fallback would mean two places to look
// when a button is missing, and the one that wins would depend on which tenant you
// happen to be in.
//
// Why this file holds no cache, unlike tenant_idp.go: the login registry is read on
// every request through sessionAllowed, so a database round trip there is a hot path.
// These rows are read when somebody presses "connect" and at each poll of a device
// flow — a handful of times per member per year. A cache would only add a window in
// which a just-saved client_id still fails.
package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/connectsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/teamsauth"
	"github.com/k-k1/agent-fleet/control-plane/internal/teamssignin"
)

// The provider slugs. They are the same strings the connection routes already use
// (/api/connections/git/{github,bitbucket}/oauth/...), on purpose: a second spelling
// for the same host is how a row gets written that nothing ever reads.
const (
	gitOAuthGitHub    = connectsrv.GitHub
	gitOAuthBitbucket = connectsrv.Bitbucket
	// gitOAuthJira is Jira Cloud (docs/log/80 §80.17). It is not a git host, so it sits
	// oddly under a table called tenant_git_oauth — but what the table actually models
	// is "an OAuth app this tenant registered, whose secret stays in the CP while the
	// member's token lives in their workspace", and Jira needs exactly that. A parallel
	// table would duplicate the row, the admin API, the availability endpoint and the
	// refresh bridge to gain a better name.
	//
	// It also cannot ride on the Bitbucket app even though both are Atlassian: the
	// authorization servers and the app registries are different (bitbucket.org's OAuth
	// consumer vs an Atlassian 3LO app on developer.atlassian.com), so one client_id
	// cannot authorize the other's scopes.
	gitOAuthJira = connectsrv.Jira
	// gitOAuthTeams is the tenant's Entra app for Microsoft Teams (ADR 0154), here for the same
	// reason as Jira's. Its row also names the directory.
	gitOAuthTeams = teamssignin.Provider
)

// gitOAuthProviders is the closed set, in display order.
var gitOAuthProviders = []string{gitOAuthGitHub, gitOAuthBitbucket, gitOAuthJira, gitOAuthTeams}

// gitOAuthNeedsSecret reports whether the provider's flow needs a client_secret.
//
// GitHub's is the Device Authorization Grant (RFC 8628), which authenticates with the
// client_id alone — there is no secret to store, and asking for one would make every
// GitHub row look half-finished. Bitbucket's is the authorization code grant, whose
// token exchange is Basic-authenticated with key:secret.
func gitOAuthNeedsSecret(provider string) bool {
	return provider == gitOAuthBitbucket || provider == gitOAuthJira || provider == gitOAuthTeams
}

// gitOAuthSecretExpires reports whether the provider's client secrets expire by themselves. Entra's
// do, after 24 months at most; a Bitbucket consumer's and an Atlassian app's stay until replaced.
func gitOAuthSecretExpires(provider string) bool { return provider == gitOAuthTeams }

// validGitOAuthProvider keeps the path segment inside the closed set.
func validGitOAuthProvider(p string) bool {
	for _, k := range gitOAuthProviders {
		if k == p {
			return true
		}
	}
	return false
}

// gitOAuthApp resolves a tenant's app for one provider, with the secret unsealed.
//
// ok=false means "this tenant has not registered an app", which is a normal state and
// what the member's UI shows as "OAuth is not configured — ask your tenant admin". An
// ERROR is different and is never flattened into ok=false: a row whose secret cannot
// be unsealed (the master key changed) would otherwise reach Bitbucket as an empty
// client_secret and come back as an opaque invalid_client that nobody can trace to a
// key change — the same reasoning as openTenantSecret's.
func (m *manager) gitOAuthApp(ctx context.Context, tenantID, provider string) (clientID, secret string, ok bool, err error) {
	if tenantID == "" || !validGitOAuthProvider(provider) {
		return "", "", false, nil
	}
	// GitHub's row may name a built-in app instead of a client_id (github_builtin_apps.go).
	if provider == gitOAuthGitHub {
		app, ok, err := m.githubOAuthApp(ctx, tenantID)
		return app.ClientID, "", ok, err
	}
	row, found, err := m.store.GetTenantGitOAuth(ctx, tenantID, provider)
	if err != nil {
		return "", "", false, err
	}
	if !found || strings.TrimSpace(row.ClientID) == "" {
		return "", "", false, nil
	}
	if secret, err = m.openGitOAuthSecret(ctx, row); err != nil {
		return "", "", false, err
	}
	return row.ClientID, secret, true, nil
}

func (m *manager) openGitOAuthSecret(ctx context.Context, row store.TenantGitOAuth) (string, error) {
	secret, err := m.openTenantSecret(ctx, row.SecretEnc, row.KeyRef)
	if err != nil {
		return "", err
	}
	if gitOAuthNeedsSecret(row.Provider) && secret == "" {
		return "", errors.New("the stored client secret is empty")
	}
	return secret, nil
}

// gitOAuthConfigured answers only "is there a usable app", for the member-facing
// availability endpoint. A row that cannot be unsealed counts as NOT configured here:
// the question the screen is asking is whether pressing the button would work.
func (m *manager) gitOAuthConfigured(ctx context.Context, tenantID, provider string) bool {
	_, _, ok, err := m.gitOAuthApp(ctx, tenantID, provider)
	return ok && err == nil
}

// scopeGroupTeamsPost lets sessions post to Teams (ADR 0154 decision 3). Off by default.
const scopeGroupTeamsPost = "teams_post"

// scopeGroupTeamsUnattended lets a member permit a schedule's posts beforehand (ADR 0154
// decision 8). It asks Microsoft for nothing more, and does nothing without scopeGroupTeamsPost.
const scopeGroupTeamsUnattended = store.TeamsGroupUnattended

// scopeGroupTeamsMentions lets sessions search the channels for messages that mention the member. It
// asks for a permission on the member's chats (ADR 0154 decision 2). Off by default.
const scopeGroupTeamsMentions = "teams_mentions"

// scopeGroupTeamsFiles lets a post carry files of the workspace (ADR 0154 decision 9). It does nothing
// without scopeGroupTeamsPost. Off by default.
const scopeGroupTeamsFiles = "teams_files"

// scopeGroupTeamsChats lets sessions read the member's chats and send to them (ADR 0154 decision 10).
// Off by default.
const scopeGroupTeamsChats = store.TeamsGroupChats

// gitOAuthScopeGroupsFor is the closed set of optional scope groups per provider.
//
// A group is opt-in rather than always requested because Atlassian refuses an authorize
// request naming a scope the app was not given in the developer console, and that would
// break connecting for every member of a tenant whose administrator has not added it yet.
var gitOAuthScopeGroupsFor = map[string][]string{
	gitOAuthJira:  {connectsrv.GroupJiraSoftware, connectsrv.GroupConfluence},
	gitOAuthTeams: {scopeGroupTeamsPost, scopeGroupTeamsUnattended, scopeGroupTeamsFiles, scopeGroupTeamsMentions, scopeGroupTeamsChats},
}

// parseScopeGroups splits the stored column, dropping anything outside the provider's set.
func parseScopeGroups(provider, stored string) []string {
	out := []string{}
	for _, g := range strings.Split(stored, ",") {
		if g = strings.TrimSpace(g); g != "" && validScopeGroup(provider, g) {
			out = append(out, g)
		}
	}
	return out
}

func validScopeGroup(provider, group string) bool {
	for _, k := range gitOAuthScopeGroupsFor[provider] {
		if k == group {
			return true
		}
	}
	return false
}

// gitOAuthScopeGroups is the optional scope groups the tenant's app for provider grants.
func (m *manager) gitOAuthScopeGroups(ctx context.Context, tenantID, provider string) ([]string, error) {
	row, found, err := m.store.GetTenantGitOAuth(ctx, tenantID, provider)
	if err != nil || !found {
		return nil, err
	}
	return parseScopeGroups(provider, row.ScopeGroups), nil
}

// cpConnect is the Control Plane as the connections of Bitbucket, Jira and GitHub see it.
type cpConnect struct{ c config }

var _ connectsrv.CP = cpConnect{}

func (c config) connections() connectsrv.API { return connectsrv.New(cpConnect{c}) }

func (d cpConnect) Store() store.Store               { return d.c.mgr.store }
func (d cpConnect) AgentClient() *http.Client        { return agentHTTPClient }
func (d cpConnect) TenantSel(r *http.Request) string { return tenantSel(r) }
func (d cpConnect) Member(r *http.Request) (store.Identity, store.MembershipView, *connectsrv.APIError) {
	id := d.c.mgr.resolveIdentity(r)
	if id.key == "" {
		return store.Identity{}, store.MembershipView{}, &connectsrv.APIError{Status: http.StatusUnauthorized, Code: "unauthenticated", Message: "no gateway identity"}
	}
	ident, mv, aerr := d.c.mgr.resolveMembership(r.Context(), id.key, id.email, tenantSel(r))
	return ident, mv, connectErr(aerr)
}
func (d cpConnect) Caller(r *http.Request) (store.Identity, *connectsrv.APIError) {
	ident, aerr := d.c.mgr.identityFor(r.Context(), r)
	return ident, connectErr(aerr)
}
func (d cpConnect) CallbackCaller(r *http.Request) (store.Identity, bool) {
	return d.c.callbackCaller(r)
}
func (d cpConnect) BrowserWorkspace(ctx context.Context, identityID, membershipID string) (agentsignin.Workspace, *connectsrv.APIError) {
	res, aerr := d.c.mgr.resolveByMembershipBrowser(ctx, identityID, membershipID)
	if aerr != nil {
		return agentsignin.Workspace{}, connectErr(aerr)
	}
	return signInWorkspace(res), nil
}
func (d cpConnect) WorkspaceOf(ctx context.Context, userKey, tenantSel string) (runtime.Runtime, *connectsrv.APIError) {
	rt, aerr := d.c.mgr.resolve(ctx, userKey, "", tenantSel)
	return rt, connectErr(aerr)
}
func (d cpConnect) App(ctx context.Context, tenantID, provider string) (string, string, bool, error) {
	return d.c.mgr.gitOAuthApp(ctx, tenantID, provider)
}
func (d cpConnect) ScopeGroups(ctx context.Context, tenantID, provider string) ([]string, error) {
	return d.c.mgr.gitOAuthScopeGroups(ctx, tenantID, provider)
}
func (d cpConnect) GitHubApp(ctx context.Context, tenantID string) (githubapp.App, bool, error) {
	return d.c.mgr.githubOAuthApp(ctx, tenantID)
}
func (d cpConnect) RedirectURI(provider string) string { return d.c.mgr.gitOAuthRedirectURI(provider) }

// connectErr is e in internal/connectsrv's error type. A nil e has to come out as nil.
func connectErr(e *apiError) *connectsrv.APIError {
	if e == nil {
		return nil
	}
	return &connectsrv.APIError{Status: e.status, Code: e.code, Message: e.message}
}

// teamsApp is the tenant's Entra app.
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

// cpTeams is the Control Plane as the Teams sign-in sees it.
type cpTeams struct{ c config }

var _ teamssignin.CP = cpTeams{}

func (c config) teams() teamssignin.API { return teamssignin.New(cpTeams{c}) }

func (d cpTeams) Store() store.Store        { return d.c.mgr.store }
func (d cpTeams) AgentClient() *http.Client { return agentHTTPClient }
func (d cpTeams) App(ctx context.Context, tenantID string) (teamsauth.App, bool, error) {
	return d.c.mgr.teamsApp(ctx, tenantID)
}
func (d cpTeams) RedirectURI() string                                   { return d.c.mgr.gitOAuthRedirectURI(gitOAuthTeams) }
func (d cpTeams) CallbackCaller(r *http.Request) (store.Identity, bool) { return d.c.callbackCaller(r) }
func (d cpTeams) Workspace(ctx context.Context, identityID, membershipID string) (agentsignin.Workspace, bool) {
	return mcpSignInAdapter{d.c}.Workspace(ctx, identityID, membershipID)
}
func (d cpTeams) Lock(membershipID string) func() { return d.c.mgr.lockTeams(membershipID) }
func (d cpTeams) SignMember(ws agentsignin.Workspace, method, path string, body []byte) (string, string, error) {
	// Only what memberOriginSign reads: the IDs of the workspace, its membership and the identity. A
	// claim taken from another field would be signed empty here.
	res := &resolved{rt: ws.RT, ws: store.Workspace{ID: ws.ID, MembershipID: ws.MV.MembershipID}, ident: ws.Ident, mv: ws.MV}
	mark, aerr := d.c.mgr.memberOriginSign(res, method, path, "", body, time.Now())
	if aerr != nil {
		return "", "", errors.New(aerr.message)
	}
	return memberOriginHeader, mark, nil
}
