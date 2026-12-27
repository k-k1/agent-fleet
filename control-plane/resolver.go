// resolver.go — resolution of identity, tenant and membership for a request.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// identity is what the AuthGateway resolves a request to.
type identity struct{ key, email string }

func (m *manager) resolveIdentity(r *http.Request) identity {
	// proxy: trust the upstream oauth2-proxy header. oauth: authGate has verified
	// the Google session and set the same header (stripping any inbound value).
	if m.authMode == "proxy" || m.authMode == "oauth" {
		e := r.Header.Get(m.emailHeader)
		return identity{key: sanitizeUser(e), email: e}
	}
	return identity{key: m.devUser}
}

func (m *manager) resolveUser(r *http.Request) string { return m.resolveIdentity(r).key }

// upsertIdentity resolves a request to the person behind it. Under AUTH=oauth the
// request context carries the (provider, subject) the session was minted with
// (authGate), and that pair — not the email — decides who this is: an email
// change must not move user_key, which is the workspace home directory name
// (docs/log/61 §61.5). AUTH=proxy and AUTH=dev have no IdP subject to offer, so they
// keep resolving by email exactly as before; failing closed here would break
// every existing proxy deployment and dev itself.
//
// key/email are the caller's own, taken from resolveIdentity on the same request,
// so the context pair always describes the same person. Do not call this with
// another person's key while a session context is in scope — the pair wins.
// It is also the choke point for the two things a TENANT-DEFINED provider must
// not be able to do (docs/log/61 §61.11 + decisions 31/32), and they are enforced
// here rather than at each caller on purpose — identityFor, resolveFull and
// resolveMembership all pass roleHintFor(email), and a rule that has to be
// repeated three times is a rule that will be missed the fourth time:
//
//   - no deployment role. roleHintFor matches SUPER_ADMIN_EMAILS on the address
//     alone, so without this a subsidiary's administrator could mint a token
//     carrying the operator's address and be upgraded to super_admin — and
//     UpsertIdentity never downgrades, so removing the provider afterwards would
//     not take it back (decision 30, takeover path 4).
//   - no join by email. The (provider, subject) pair is the only key, because that
//     issuer belongs to the subsidiary and its assertion about an address is not
//     proof of being that person (LinkIdentity's rule 2').
func (m *manager) upsertIdentity(ctx context.Context, email, key, roleHint string) (store.Identity, error) {
	if ref, ok := loginRefFrom(ctx); ok {
		tenantDefined := auth.IsTenantProviderID(ref.provider)
		if tenantDefined {
			roleHint = ""
		}
		// No realm on this path: the request carries a provider ID from the session
		// cookie, not the provider object, and rule 1.5 must never guess one. The
		// callback stamped it at login, and LinkIdentity keeps a recorded realm when
		// it is handed an empty one (docs/log/61 §61.15).
		ident, _, err := m.store.LinkIdentity(ctx, store.IdentityLink{
			Provider: ref.provider, Subject: ref.subject, Email: email,
			FallbackKey: key, RoleHint: roleHint, EmailJoin: !tenantDefined,
			TenantSlug: tenantSlugOf(ref.provider),
		})
		return ident, err
	}
	return m.store.UpsertIdentity(ctx, email, key, roleHint)
}

// identityErr maps an identity-resolution failure to the response. Only one of them
// is the caller's business: errIdentityClaimed means a tenant-defined provider
// asserted an address that already belongs to somebody (LinkIdentity rule 2'), and
// answering 500 would send an operator looking for a fault that does not exist.
// The normal path refuses it at the callback, before a session exists.
func identityErr(err error) *apiError {
	if errors.Is(err, store.ErrClaimedByOtherTenant) {
		return &apiError{http.StatusForbidden, "claimed_by_other_tenant", store.ErrClaimedByOtherTenant.Error()}
	}
	if errors.Is(err, store.ErrIdentityClaimed) {
		return &apiError{http.StatusForbidden, "email_taken", store.ErrIdentityClaimed.Error()}
	}
	return internalErr(err)
}

// roleHintFor names the DEPLOYMENT role a resolution should upgrade this person to.
//
// AUTH=dev is super_admin, and that is a decision rather than a shortcut (docs/log/71
// §71.6). In dev mode every request is the same fixed user (DEV_USER) with no
// authentication and no email at all, so SUPER_ADMIN_EMAILS — which matches on the
// address — can never name anybody: a native / WSL deployment (deploy/native/af pins
// AUTH=dev) had NO administrator, and therefore no way into the tenant settings screen.
// That was tolerable only while every deployment-wide setting lived in env. Now that
// the git providers' OAuth apps are per-tenant rows (docs/log/71), a deployment with no
// administrator would be one where they cannot be configured at all.
//
// Nothing is given away by it: in dev mode the single user already owns the host and
// answers to no credential, so "everyone is the operator" is a description of the mode,
// not a privilege it grants. Note also that this identity's email is empty, so
// DemoteSuperAdmins — which only considers rows WITH an address — leaves it alone
// across restarts.
func (m *manager) roleHintFor(email string) string {
	if m.authMode == "dev" {
		return "super_admin"
	}
	if email != "" && m.superAdmins[strings.ToLower(email)] {
		return "super_admin"
	}
	return ""
}

// tenantAdminFor reports whether ident may administer tenant tID: a deployment
// super_admin (any tenant) or a tenant_admin member of that specific tenant.
// This is the per-tenant admin gate; deployment-wide actions (create tenant,
// tenant quotas, host stats, role grants) stay super_admin-only.
//
// The membership must be ACTIVE. GetMembership deliberately returns
// deactivated rows too — the offboarding sequence needs them, since stopping the
// workspace and wiping the home happen after the person is off the roster — so
// the status check has to be here. Without it, a tenant_admin who was removed
// would still administer the tenant from a session cookie that stays valid for
// up to AF_SESSION_TTL, and could put themselves straight back on the roster
// (docs/log/61 §61.10.7, gap 2).
func (m *manager) tenantAdminFor(ctx context.Context, ident store.Identity, tID string) bool {
	if ident.Role == "super_admin" {
		return true
	}
	mem, ok, err := m.store.GetMembership(ctx, ident.ID, tID)
	return err == nil && ok && mem.Status == "active" && mem.Role == "tenant_admin"
}

// identityFor upserts and returns the caller's identity (used by /api/tenants and
// admin RBAC). 401 if the gateway gave no identity.
func (m *manager) identityFor(ctx context.Context, r *http.Request) (store.Identity, *apiError) {
	id := m.resolveIdentity(r)
	if id.key == "" {
		return store.Identity{}, &apiError{http.StatusUnauthorized, "unauthenticated", "no gateway identity"}
	}
	ident, err := m.upsertIdentity(ctx, id.email, id.key, m.roleHintFor(id.email))
	if err != nil {
		return store.Identity{}, identityErr(err)
	}
	return ident, nil
}

// membershipActive reports whether the membership is still active. A store error is the
// caller's to refuse on as an internal error, not a removal.
func (m *manager) membershipActive(ctx context.Context, membershipID string) (bool, *apiError) {
	_, ok, err := m.store.GetMembershipByID(ctx, membershipID)
	if err != nil {
		return false, internalErr(err)
	}
	return ok, nil
}

// membershipsFor returns the caller's memberships, provisioning one when the
// person has none. The order is docs/log/61 §61.9.8, and it matters:
//
//  1. an existing membership always wins — that is the roster, and somebody put
//     this person on it deliberately (§61.9.5)
//  2. otherwise a tenant whose auto_join_domains matches the address
//  3. otherwise AF_PROVISION=invite → not_provisioned (unchanged)
//  4. otherwise AF_PROVISION=auto → the default tenant (unchanged)
//
// An invite-run deployment lives entirely in 1; a small single-tenant one lives
// entirely in 2 and never opens the invite screen. Steps 3 and 4 are exactly what
// they were, so a deployment that sets no auto_join_domains sees no change.
func (m *manager) membershipsFor(ctx context.Context, ident store.Identity) ([]store.MembershipView, *apiError) {
	ms, err := m.store.ListMemberships(ctx, ident.ID)
	if err != nil {
		return nil, internalErr(err)
	}
	if len(ms) > 0 {
		return ms, nil
	}
	if t, contested, ok := m.tenantLogin.autoJoinTenant(ctx, ident.Email); ok && !m.hasAnyMembershipRow(ctx, ident.ID, t.ID) {
		if _, err := m.store.EnsureMembership(ctx, ident.ID, t.ID, "member"); err != nil {
			return nil, membershipErr(err)
		}
		// The person now holds a membership, which is also an entry-gate term — the
		// cached "no" for this address has to go (docs/log/61 §61.9.7).
		m.tenantLogin.invalidate()
		if contested {
			// Never join silently when the configuration is ambiguous: more than one
			// tenant claimed this domain and the lowest slug won by rule, which is a
			// decision an administrator has to be able to find afterwards (§61.9.8).
			log.Printf("WARNING: auto-join: %s matched more than one tenant; joined %q (lowest slug)", ident.Email, t.Slug)
			_ = m.store.InsertAudit(ctx, store.AuditLog{
				ID: store.NewID(), TenantID: t.ID, ActorKind: "system", ActorID: ident.ID,
				Action: "tenant.auto_join_conflict", Target: t.Slug,
				Detail: "domain claimed by multiple tenants; lowest slug won", At: store.NowTS(),
			})
		}
		ms, err = m.store.ListMemberships(ctx, ident.ID)
		if err != nil {
			return nil, internalErr(err)
		}
		return ms, nil
	}
	if m.provisionMode == "invite" {
		return nil, &apiError{http.StatusForbidden, "not_provisioned", "no tenant membership; ask an administrator"}
	}
	t, err := m.store.EnsureDefaultTenant(ctx)
	if err != nil {
		return nil, internalErr(err)
	}
	if _, err := m.store.EnsureMembership(ctx, ident.ID, t.ID, "member"); err != nil {
		return nil, membershipErr(err)
	}
	m.tenantLogin.invalidate()
	ms, err = m.store.ListMemberships(ctx, ident.ID)
	if err != nil {
		return nil, internalErr(err)
	}
	if len(ms) == 0 {
		// The only way to land here is a membership row that exists but is
		// inactive — somebody was taken off this roster. Say so, rather than
		// falling through to selectMembership's "specify X-AF-Tenant" 409, which is
		// what a removed person used to see.
		return nil, &apiError{http.StatusForbidden, "not_provisioned", "no tenant membership; ask an administrator"}
	}
	return ms, nil
}

// hasAnyMembershipRow reports whether a membership row exists at all, ACTIVE OR
// NOT. An inactive row is a decision somebody made — auto-join must respect it
// rather than quietly putting the person back (docs/log/61 §61.9.8 rule 1: an existing
// membership is authoritative, and "removed" is an answer too).
func (m *manager) hasAnyMembershipRow(ctx context.Context, identityID, tenantID string) bool {
	_, ok, err := m.store.GetMembership(ctx, identityID, tenantID)
	return err == nil && ok
}

// checkTenantProvider enforces tenant.allowed_providers (docs/log/61 §61.9.4 +
// decision 14). This is the ENFORCEMENT point; filtering the login page's buttons is only
// presentation, and without this check a person could sign in on the generic
// /login with any enabled provider and then simply send X-AF-Tenant for a tenant
// that was configured to accept one specific IdP.
//
// It answers with provider_required, not a bare forbidden. A session carries
// exactly one provider (decision 18), so moving between departments with different
// IdPs legitimately requires signing in again — and being told "not allowed" when
// the remedy is one click away is how support tickets are made. The Console builds
// that link from the tenant's allowed_providers, which /api/tenants reports per
// membership (tenants.go), so this error itself needs no extra payload.
// It also pins a TENANT-DEFINED session to its own tenant (docs/log/61 §61.11 +
// decision 32-3). That check cannot be left to allowed_providers: a tenant that names no
// providers accepts every one of them, so without this a subsidiary's own IdP would
// be a way into every such tenant in the deployment. The subsidiary's administrator
// controls that issuer, so the only tenant its assertions may open is theirs.
func (m *manager) checkTenantProvider(ctx context.Context, mv store.MembershipView) *apiError {
	prov := sessionProviderFrom(ctx)
	if slug, _, ok := auth.ParseTenantProviderID(prov); ok && slug != mv.TenantSlug {
		return &apiError{http.StatusForbidden, "provider_required",
			"tenant " + mv.TenantSlug + " cannot be used with a sign-in method defined by tenant " + slug}
	}
	ok, allowed := m.tenantLogin.providerAllowed(ctx, mv.TenantID, prov)
	if ok {
		return nil
	}
	return &apiError{http.StatusForbidden, "provider_required",
		"tenant " + mv.TenantSlug + " requires signing in with: " + strings.Join(allowed, ", ")}
}

// checkTenantIP enforces tenant.allowed_cidrs (docs/log/66 + ADR 0047 decision 3). It sits
// next to checkTenantProvider because it answers the same shape of question — "may
// this request use THIS tenant" — at the same choke point, which is the first place
// where the tenant is known at all (the login page and the OAuth round trip happen
// before anyone knows which tenant is being entered).
//
// super_admin is exempt (decision 4). This is a tenant's own control, and the operator
// must always be able to undo a tenant that locked itself out; without the exemption
// the only remedy would be editing the database.
//
// It is NOT called from resolveByMembership. That is the PAT path — MCP and the
// internal git provider — and its source address is the caller's OWN Workspace
// container, not a place a person is sitting. Enforcing here would mean a tenant that
// allowlists its office silently blocks every agent inside its own workspaces
// (ADR 0047 decision 3). Revoking that access is the membership's job, as it always was.
func (m *manager) checkTenantIP(ctx context.Context, ident store.Identity, mv store.MembershipView) *apiError {
	if ident.Role == "super_admin" {
		return nil
	}
	if m.tenantLogin.networkAllowed(ctx, mv.TenantID, clientIPFrom(ctx)) {
		return nil
	}
	// The message names the tenant but not the allowed ranges: whoever is refused is
	// by definition somewhere the tenant did not authorize, and the list is the
	// administrator's to know rather than the refused caller's to enumerate.
	return &apiError{http.StatusForbidden, "ip_not_allowed",
		"tenant " + mv.TenantSlug + " restricts which networks may be used; this one is not allowed"}
}

// checkTenantAdminAccess applies the tenant's sign-in method and network rules to an
// ADMIN request for tenant t, the same two checks the normal request path runs.
//
// super_admin is exempt from both: the operator administers every tenant deployment-wide,
// and must always be able to undo a tenant that locked itself out (a super_admin session is
// never tenant-defined, see upsertIdentity). Everyone else gets exactly resolveFull's answer,
// so a tenant-defined IdP session administers only its own tenant and an office-only tenant
// is not administrable from elsewhere.
func (m *manager) checkTenantAdminAccess(ctx context.Context, ident store.Identity, tenantID, slug string) *apiError {
	if ident.Role == "super_admin" {
		return nil
	}
	mv := store.MembershipView{TenantID: tenantID, TenantSlug: slug}
	if aerr := m.checkTenantProvider(ctx, mv); aerr != nil {
		return aerr
	}
	return m.checkTenantIP(ctx, ident, mv)
}

// resolveFull maps a request's identity + selected tenant to its runtime and
// records, creating the workspace on first use. tenantSel is the X-AF-Tenant
// value (slug or tenant id); empty means "default selection".
func (m *manager) resolveFull(ctx context.Context, key, email, tenantSel string) (*resolved, *apiError) {
	return m.resolveWith(ctx, key, email, tenantSel, m.buildResolved)
}

// resolveExisting is resolveFull without creating a workspace: a member who has none gets an error.
func (m *manager) resolveExisting(ctx context.Context, key, email, tenantSel string) (*resolved, *apiError) {
	res, aerr := m.resolveWith(ctx, key, email, tenantSel, m.buildExisting)
	if aerr == nil && res == nil {
		return nil, &apiError{http.StatusNotFound, "workspace_not_found", "no workspace"}
	}
	return res, aerr
}

type resolveBuild func(context.Context, store.Identity, store.MembershipView) (*resolved, *apiError)

func (m *manager) resolveWith(ctx context.Context, key, email, tenantSel string, build resolveBuild) (*resolved, *apiError) {
	ident, err := m.upsertIdentity(ctx, email, key, m.roleHintFor(email))
	if err != nil {
		return nil, identityErr(err)
	}
	ms, aerr := m.membershipsFor(ctx, ident)
	if aerr != nil {
		return nil, aerr
	}
	mv, aerr := selectMembership(ms, tenantSel)
	if aerr != nil {
		return nil, aerr
	}
	if aerr := m.checkTenantProvider(ctx, mv); aerr != nil {
		return nil, aerr
	}
	if aerr := m.checkTenantIP(ctx, ident, mv); aerr != nil {
		return nil, aerr
	}
	return build(ctx, ident, mv)
}

// resolveMembership maps a request's identity + selected tenant to its identity and
// membership WITHOUT building/creating a workspace — for lightweight per-member
// resources (e.g. SSM host bookmarks) that don't need a running container.
func (m *manager) resolveMembership(ctx context.Context, key, email, tenantSel string) (store.Identity, store.MembershipView, *apiError) {
	ident, err := m.upsertIdentity(ctx, email, key, m.roleHintFor(email))
	if err != nil {
		return store.Identity{}, store.MembershipView{}, identityErr(err)
	}
	ms, aerr := m.membershipsFor(ctx, ident)
	if aerr != nil {
		return store.Identity{}, store.MembershipView{}, aerr
	}
	mv, aerr := selectMembership(ms, tenantSel)
	if aerr != nil {
		return store.Identity{}, store.MembershipView{}, aerr
	}
	if aerr := m.checkTenantProvider(ctx, mv); aerr != nil {
		return store.Identity{}, store.MembershipView{}, aerr
	}
	if aerr := m.checkTenantIP(ctx, ident, mv); aerr != nil {
		return store.Identity{}, store.MembershipView{}, aerr
	}
	return ident, mv, nil
}

// selectMembership picks the active membership for a request. tenantSel (slug or
// id) is required when the person belongs to more than one tenant; a single
// membership is auto-selected.
func selectMembership(ms []store.MembershipView, tenantSel string) (store.MembershipView, *apiError) {
	switch {
	case tenantSel != "":
		for _, x := range ms {
			if x.TenantSlug == tenantSel || x.TenantID == tenantSel {
				return x, nil
			}
		}
		return store.MembershipView{}, &apiError{http.StatusForbidden, "forbidden_tenant", "not a member of tenant " + tenantSel}
	case len(ms) == 1:
		return ms[0], nil
	default:
		return store.MembershipView{}, &apiError{http.StatusConflict, "tenant_selection_required", "specify X-AF-Tenant; you belong to multiple tenants"}
	}
}

// buildResolved maps an (identity, membership) to its runtime + workspace, creating the
// workspace on first use.
//
// m.mu guards the cache maps only; the store/custodian I/O runs under a per-membership
// build lock instead. Never hold m.mu across that I/O: it would serialize the resolution
// of every membership behind one lock. The build lock is what keeps two concurrent first
// requests for the SAME membership from creating the workspace twice, while different
// memberships still resolve in parallel.
//
// Racing with evict*Cache is best effort: an eviction during a build can leave the store
// that follows it holding the old env. That is within the existing semantics — a policy
// change applies at the next container start.
func (m *manager) buildResolved(ctx context.Context, ident store.Identity, mv store.MembershipView) (*resolved, *apiError) {
	return m.buildResolvedWait(ctx, ident, mv, true)
}

// buildResolvedWait is buildResolved; with wait false it answers 503 at once when another caller
// holds the membership's build lock, instead of queueing behind a build that ignores ctx.
func (m *manager) buildResolvedWait(ctx context.Context, ident store.Identity, mv store.MembershipView, wait bool) (*resolved, *apiError) {
	return m.buildResolvedAs(ctx, ident, mv, wait, true)
}

// buildResolvedAs is buildResolvedWait; with create false a membership without a workspace is a nil
// result instead of a new workspace.
func (m *manager) buildResolvedAs(ctx context.Context, ident store.Identity, mv store.MembershipView, wait, create bool) (*resolved, *apiError) {
	if c, ok := m.cachedRTFor(mv.MembershipID); ok {
		return &resolved{rt: c.rt, ws: c.ws, ident: ident, mv: mv, gitEpoch: c.gitEpoch}, nil
	}
	bl := m.buildLockFor(mv.MembershipID)
	if wait {
		bl.Lock()
	} else if !bl.TryLock() {
		return nil, &apiError{http.StatusServiceUnavailable, "build_in_progress", "workspace is being built"}
	}
	defer bl.Unlock()
	if c, ok := m.cachedRTFor(mv.MembershipID); ok { // built while we waited
		return &resolved{rt: c.rt, ws: c.ws, ident: ident, mv: mv, gitEpoch: c.gitEpoch}, nil
	}
	ws, ok, err := m.store.GetWorkspaceByMembership(ctx, mv.MembershipID)
	if err != nil {
		return nil, internalErr(err)
	}
	if !ok && !create {
		return nil, nil
	}
	if !ok {
		ws, err = m.createWorkspace(ctx, mv, ident.UserKey)
		if err != nil {
			return nil, internalErr(err)
		}
	}
	keys, err := m.resolveDEK(ctx, ws, ident.UserKey)
	if err != nil {
		return nil, internalErr(err)
	}
	// Resolve the per-workspace size axes (0 = deployment default) so the factory can
	// size the next container start; the built runtime captures them by value.
	ws = m.withResolvedSize(ctx, ws)
	env := m.workspaceExtraEnv(ctx, ws)
	gitEpoch := m.gitEpochOfEnv(ws.MembershipID, env)
	rt := m.runtimeFor(ws, keys, env...)
	m.mu.Lock()
	m.rts[mv.MembershipID] = cachedRT{rt: rt, ws: ws, gitEpoch: gitEpoch, sizeUntil: m.sizeUntil(ctx, ws)}
	m.mu.Unlock()
	return &resolved{rt: rt, ws: ws, ident: ident, mv: mv, gitEpoch: gitEpoch}, nil
}

// buildExisting is buildResolved for a caller that only looks: nil when the membership has no
// workspace. The row is read first because the cache can outlive it, and again under the build lock
// because it can be deleted in between.
func (m *manager) buildExisting(ctx context.Context, ident store.Identity, mv store.MembershipView) (*resolved, *apiError) {
	if _, ok, err := m.store.GetWorkspaceByMembership(ctx, mv.MembershipID); err != nil {
		return nil, internalErr(err)
	} else if !ok {
		return nil, nil
	}
	return m.buildResolvedAs(ctx, ident, mv, true, false)
}

// existingRuntime is the runtime of the membership's workspace, or nil when it has none.
func (m *manager) existingRuntime(ctx context.Context, ident store.Identity, mv store.MembershipView) (runtime.Runtime, error) {
	res, aerr := m.buildExisting(ctx, ident, mv)
	if aerr != nil {
		return nil, fmt.Errorf("%s: %s", aerr.code, aerr.message)
	}
	if res == nil {
		return nil, nil
	}
	return res.rt, nil
}

// cachedRTFor reads the runtime cache under the (now cache-only) manager lock.
func (m *manager) cachedRTFor(membershipID string) (cachedRT, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.rts[membershipID]
	if ok && !c.sizeUntil.IsZero() && !boostNow().Before(c.sizeUntil) {
		delete(m.rts, membershipID)
		return cachedRT{}, false
	}
	return c, ok
}

// buildLockFor returns the per-membership build mutex (lazily allocated).
func (m *manager) buildLockFor(membershipID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.buildLocks == nil {
		m.buildLocks = map[string]*sync.Mutex{}
	}
	l, ok := m.buildLocks[membershipID]
	if !ok {
		l = &sync.Mutex{}
		m.buildLocks[membershipID] = l
	}
	return l
}

// startLockFor returns the per-workspace start mutex (lazily allocated). It
// serializes concurrent container starts of the SAME workspace (explicit start,
// the ×4 auto-start paths, scheduler wake, recreate/clean-home): unserialized,
// a later docker `rm -f` can destroy the container an earlier start just
// brought up, and on native a pidfile overwrite orphans the running agent.
func (m *manager) startLockFor(wsID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.startLocks == nil {
		m.startLocks = map[string]*sync.Mutex{}
	}
	l, ok := m.startLocks[wsID]
	if !ok {
		l = &sync.Mutex{}
		m.startLocks[wsID] = l
	}
	return l
}

// shareLockFor serializes the brief ACL/catalog claim and the one authorized
// Agent operation with owner-side share changes. Unlike the previous database
// transaction, this does not hold a DB connection or write lock during HTTP I/O.
func (m *manager) shareLockFor(ownerMembershipID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shareLocks == nil {
		m.shareLocks = map[string]*sync.Mutex{}
	}
	l, ok := m.shareLocks[ownerMembershipID]
	if !ok {
		l = &sync.Mutex{}
		m.shareLocks[ownerMembershipID] = l
	}
	return l
}

// resolveByMembership resolves a runtime from a PAT's stored identity+membership
// (the MCP path, which has no gateway headers). The membership must still be an
// active membership of the identity — so a revoked membership 403s here.
//
// No allowed_providers check: this path has no browser session and therefore no
// provider to match. A PAT is authorized by the membership it was issued against,
// and deactivating that membership (docs/log/61 §61.10.6) is what revokes it — which
// ListMemberships already enforces by only returning active rows.
func (m *manager) resolveByMembership(ctx context.Context, identityID, membershipID string) (*resolved, *apiError) {
	ident, mv, aerr := m.activeMembership(ctx, identityID, membershipID)
	if aerr != nil {
		return nil, aerr
	}
	return m.buildResolved(ctx, ident, mv)
}

// resolveByMembershipNoWait is resolveByMembership for a caller that must not queue behind a
// workspace build: it answers an error when one is in progress.
func (m *manager) resolveByMembershipNoWait(ctx context.Context, identityID, membershipID string) (*resolved, *apiError) {
	ident, mv, aerr := m.activeMembership(ctx, identityID, membershipID)
	if aerr != nil {
		return nil, aerr
	}
	return m.buildResolvedWait(ctx, ident, mv, false)
}

// resolveByMembershipBrowser is resolveByMembership for a browser request that carries its own
// session (the Jira / Bitbucket connection callbacks): the tenant's sign-in method and network
// rules are applied the way resolveFull applies them, before a workspace is built.
func (m *manager) resolveByMembershipBrowser(ctx context.Context, identityID, membershipID string) (*resolved, *apiError) {
	ident, mv, aerr := m.activeMembership(ctx, identityID, membershipID)
	if aerr != nil {
		return nil, aerr
	}
	if aerr := m.checkTenantProvider(ctx, mv); aerr != nil {
		return nil, aerr
	}
	if aerr := m.checkTenantIP(ctx, ident, mv); aerr != nil {
		return nil, aerr
	}
	return m.buildResolved(ctx, ident, mv)
}

// activeMembership returns the identity and its membership when the membership is still active.
func (m *manager) activeMembership(ctx context.Context, identityID, membershipID string) (store.Identity, store.MembershipView, *apiError) {
	ident, ok, err := m.store.GetIdentityByID(ctx, identityID)
	if err != nil {
		return store.Identity{}, store.MembershipView{}, internalErr(err)
	}
	if !ok {
		return store.Identity{}, store.MembershipView{}, &apiError{http.StatusUnauthorized, "unauthenticated", "identity not found"}
	}
	ms, err := m.store.ListMemberships(ctx, identityID)
	if err != nil {
		return store.Identity{}, store.MembershipView{}, internalErr(err)
	}
	for _, mv := range ms {
		if mv.MembershipID == membershipID {
			return ident, mv, nil
		}
	}
	return store.Identity{}, store.MembershipView{}, &apiError{http.StatusForbidden, "forbidden_tenant", "membership not active"}
}

// resolve returns just the runtime (proxy/terminal handlers).
func (m *manager) resolve(ctx context.Context, key, email, tenantSel string) (runtime.Runtime, *apiError) {
	res, aerr := m.resolveFull(ctx, key, email, tenantSel)
	if aerr != nil {
		return nil, aerr
	}
	return res.rt, nil
}

var userInvalid = regexp.MustCompile(`[^a-z0-9]+`)

// sanitizeUser turns an email (or any id) into a container-name-safe key.
func sanitizeUser(s string) string {
	s = userInvalid.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s
}

// tenantSlugOf is the owning tenant's slug for a tenant-defined provider id, "" otherwise.
func tenantSlugOf(providerID string) string {
	slug, _, _ := auth.ParseTenantProviderID(providerID)
	return slug
}
