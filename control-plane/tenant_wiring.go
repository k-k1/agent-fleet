package main

// tenant_wiring.go — the seam onto the tenant family (`internal/tenantsrv`). It carries
// three things, and no bare aliases.
//
//  1. The `tenantAPI` / `adminAPI` types themselves, which cannot be aliases: cloudcost.go,
//     usage.go, audit.go, admin_stats.go, admin_sessions.go, metrics.go, usage_hourly.go,
//     cost_profile.go and workspace_boost.go all use `adminAPI` as a method receiver, and
//     Go cannot define a method on another package's type, so the type has to stay in
//     package main.
//  2. A thin wrapper per moved handler. routes.go registers unexported methods such as
//     `adm.listTenants`, and an unexported method cannot cross the package boundary, so an
//     alias cannot stand in for one. A wrapper is not a bare alias and is counted
//     separately (ADR 0067 decision 8).
//  3. The implementation of `tenantsrv.CP` (`cpTenant`). tenantsrv cannot import package
//     main, so this is the only path to manager / memberAuth / package-level functions.
//
// There is no product logic here. The one thing that can only be written on the main side
// is the encoding of tenant.limits (limits.go's tenantLimits owns the json tags); a field
// missed in that copy is caught by the reflect check in tenants_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"

	"github.com/k-k1/agent-fleet/control-plane/internal/cidrlist"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/sizing"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/tenantsrv"
)

// --- The types that stay in package main (reason 1 above) ----------------------------

// tenantAPI serves the caller-facing tenant picker: memberAuth embedded plus a narrow view
// of TenantStore. The registration side wraps it in withIdentity.
type tenantAPI struct {
	memberAuth
	store store.TenantStore
}

func newTenantAPI(m *manager) tenantAPI { return tenantAPI{memberAuth{m}, m.store} }

func (a tenantAPI) srv() tenantsrv.Tenants { return tenantsrv.NewTenants(cpTenant{a.mgr}, a.store) }

// adminAPI is the tenant/membership admin handler set (docs/log/23): tenant
// CRUD, memberships, quotas plus the deployment-wide admin views (usage.go,
// audit.go, admin_sessions.go, admin_stats.go, metrics.go hostStats). The
// handlers span most sub-stores (tenant / identity / membership / workspace /
// quota / usage / audit / session index), so no narrow view — they reach the
// full store via a.mgr.store. Handlers gated up-front register through
// withSuperAdmin; per-tenant ones gate mid-handler via memberAuth.tenantAdminFor
// (slug comes from the path on some routes and the body on others).
//
// The tenant family's handler bodies live in internal/tenantsrv and the wrappers below
// connect to them. The cross-cutting views (usage / audit / sessions / stats / cloud cost /
// host) are still methods on package main.
type adminAPI struct{ memberAuth }

func newAdminAPI(m *manager) adminAPI { return adminAPI{memberAuth{m}} }

func (a adminAPI) srv() tenantsrv.Admin { return tenantsrv.NewAdmin(cpTenant{a.mgr}) }

// --- The thin wrappers (routes.go and the existing tests call these unchanged) --------

func (a tenantAPI) list(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().List(w, r, ident)
}

func (a adminAPI) listTenants(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().ListTenants(w, r, ident)
}

func (a adminAPI) setTenantLogin(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().SetTenantLogin(w, r, ident)
}

func (a adminAPI) listMembers(w http.ResponseWriter, r *http.Request) { a.srv().ListMembers(w, r) }

func (a adminAPI) stopWorkspace(w http.ResponseWriter, r *http.Request) { a.srv().StopWorkspace(w, r) }

func (a adminAPI) cleanHome(w http.ResponseWriter, r *http.Request) { a.srv().CleanHome(w, r) }

func (a adminAPI) rotateGitToken(w http.ResponseWriter, r *http.Request) {
	a.srv().RotateGitToken(w, r)
}

func (a adminAPI) rotateBridgeTokens(w http.ResponseWriter, r *http.Request) {
	a.srv().RotateBridgeTokens(w, r)
}

func (a adminAPI) homeBackups(w http.ResponseWriter, r *http.Request) { a.srv().HomeBackups(w, r) }

func (a adminAPI) deleteHomeBackups(w http.ResponseWriter, r *http.Request) {
	a.srv().DeleteHomeBackups(w, r)
}

func (a adminAPI) destroyWorkspace(w http.ResponseWriter, r *http.Request) {
	a.srv().DestroyWorkspace(w, r)
}

func (a adminAPI) createTenant(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().CreateTenant(w, r, ident)
}

func (a adminAPI) addMembership(w http.ResponseWriter, r *http.Request) { a.srv().AddMembership(w, r) }

func (a adminAPI) removeMembership(w http.ResponseWriter, r *http.Request) {
	a.srv().RemoveMembership(w, r)
}

func (a adminAPI) deleteMembership(w http.ResponseWriter, r *http.Request) {
	a.srv().DeleteMembership(w, r)
}

func (a adminAPI) deleteTenant(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().DeleteTenant(w, r, ident)
}

func (a adminAPI) setTenantLimits(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().SetTenantLimits(w, r, ident)
}

func (a adminAPI) setUserLimit(w http.ResponseWriter, r *http.Request) { a.srv().SetUserLimit(w, r) }

func (a adminAPI) setMembershipRole(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().SetMembershipRole(w, r, ident)
}

func (a adminAPI) poolStatus(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().PoolStatus(w, r, ident)
}

func (a adminAPI) terminatePoolSlot(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().TerminatePoolSlot(w, r, ident)
}

func (a adminAPI) returnPoolSlot(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().ReturnPoolSlot(w, r, ident)
}

func (a adminAPI) forceStopPoolSlot(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().ForceStopPoolSlot(w, r, ident)
}

func (a adminAPI) reservePoolSlot(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().ReservePoolSlot(w, r, ident)
}

func (a adminAPI) reserveOutdatedPoolSlots(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	a.srv().ReserveOutdatedPoolSlots(w, r, ident)
}

func (a adminAPI) tenantNetwork(w http.ResponseWriter, r *http.Request) { a.srv().TenantNetwork(w, r) }

func (a adminAPI) setTenantNetwork(w http.ResponseWriter, r *http.Request) {
	a.srv().SetTenantNetwork(w, r)
}

func (a adminAPI) tenantExternalMemory(w http.ResponseWriter, r *http.Request) {
	a.srv().TenantExternalMemory(w, r)
}

func (a adminAPI) setTenantExternalMemory(w http.ResponseWriter, r *http.Request) {
	a.srv().SetTenantExternalMemory(w, r)
}

func (a adminAPI) tenantWatchSources(w http.ResponseWriter, r *http.Request) {
	a.srv().TenantWatchSources(w, r)
}

func (a adminAPI) setTenantWatchSources(w http.ResponseWriter, r *http.Request) {
	a.srv().SetTenantWatchSources(w, r)
}

func (a adminAPI) tenantAssistantSources(w http.ResponseWriter, r *http.Request) {
	a.srv().TenantAssistantSources(w, r)
}

func (a adminAPI) setTenantAssistantSources(w http.ResponseWriter, r *http.Request) {
	a.srv().SetTenantAssistantSources(w, r)
}

func (a adminAPI) tenantMemoQueues(w http.ResponseWriter, r *http.Request) {
	a.srv().TenantMemoQueues(w, r)
}

func (a adminAPI) setTenantMemoQueues(w http.ResponseWriter, r *http.Request) {
	a.srv().SetTenantMemoQueues(w, r)
}

func (a adminAPI) tenantSlotClass(w http.ResponseWriter, r *http.Request) {
	a.srv().TenantSlotClass(w, r)
}

func (a adminAPI) setTenantSlotClass(w http.ResponseWriter, r *http.Request) {
	a.srv().SetTenantSlotClass(w, r)
}

func (a adminAPI) tenantEngineAccess(w http.ResponseWriter, r *http.Request) {
	a.srv().TenantEngineAccess(w, r)
}

func (a adminAPI) setTenantEngineAccess(w http.ResponseWriter, r *http.Request) {
	a.srv().SetTenantEngineAccess(w, r)
}

func (a adminAPI) setMemberEngineAccess(w http.ResponseWriter, r *http.Request) {
	a.srv().SetMemberEngineAccess(w, r)
}

// --- The seam adapter -----------------------------------------------------------------

// cpTenant implements tenantsrv.CP over the CP manager. Every method is a one-liner
// onto something that already existed; nothing here is new behaviour.
type cpTenant struct{ m *manager }

var _ tenantsrv.CP = cpTenant{}

func (d cpTenant) Store() store.Store                { return d.m.store }
func (d cpTenant) KnownProviderIDs() map[string]bool { return d.m.knownProviderIDs }
func (d cpTenant) DeploymentWarnings() []string      { return d.m.deploymentWarnings() }
func (d cpTenant) EvictMembershipCache(mid string)   { d.m.evictMembershipCache(mid) }
func (d cpTenant) EvictTenantCache(tid string)       { d.m.evictTenantCache(tid) }
func (d cpTenant) PushEngineCatalogChanged(ctx context.Context, tenantID, reason string) {
	// Gate 4's cache (engine_member.go) would otherwise hold the OLD grant for up to
	// tenantEngineLimitsTTL after this save — drop it here so the events stream's very next
	// tick sees the change, the same immediacy decision 9 asks for on the Agent side below.
	invalidateTenantEngineLimits(tenantID)
	go notifyEngineCatalogChangedForTenant(context.WithoutCancel(ctx), d.m, tenantID, reason)
}
func (d cpTenant) InvalidateTenantLogin() { d.m.tenantLogin.invalidate() }
func (d cpTenant) IdleForecastFor(wsID string) (any, bool) {
	f, ok := d.m.idleForecastFor(wsID)
	if !ok {
		// ⚠️ A typed nil-ish value must not cross as a non-nil `any`: the caller only
		// stores the forecast when ok is true, so return the untyped zero here.
		return nil, false
	}
	return f, true
}
func (d cpTenant) WorkspaceSizing() runtime.WorkspaceSizing { return d.m.workspaceSizing() }
func (d cpTenant) IsSystemTenantSlug(slug string) bool      { return isSystemTenantSlug(slug) }
func (d cpTenant) SanitizeUser(s string) string             { return sanitizeUser(s) }
func (d cpTenant) SplitCSVLower(s string) []string          { return splitCSVLower(s) }
func (d cpTenant) SplitDomainCSV(s string) []string         { return splitDomainCSV(s) }
func (d cpTenant) JoinCSV(v []string) string                { return joinCSV(v) }
func (d cpTenant) TrustedProxyHops() int                    { return trustedProxyHops }
func (d cpTenant) IPInAny(ip netip.Addr, prefixes []netip.Prefix) bool {
	return cidrlist.Contains(ip, prefixes)
}

func (d cpTenant) DomainMatches(domains []string, email string) bool {
	return domainMatches(domains, email)
}

func (d cpTenant) WorkspaceLifecycleLeaseError(err error) *tenantsrv.APIError {
	return tenantAPIError(workspaceLifecycleLeaseError(err))
}

func (d cpTenant) MembershipsFor(ctx context.Context, ident store.Identity) ([]store.MembershipView, *tenantsrv.APIError) {
	ms, aerr := d.m.membershipsFor(ctx, ident)
	return ms, tenantAPIError(aerr)
}

func (d cpTenant) CountRunningInTenant(ctx context.Context, tenantID string) (int, error) {
	return d.m.countRunningInTenant(ctx, tenantID)
}

func (d cpTenant) WorkspaceStateByMembership(ctx context.Context, mid string) (string, string) {
	return d.m.workspaceStateByMembership(ctx, mid)
}

func (d cpTenant) StopWorkspaceByMembership(ctx context.Context, mid string) error {
	return d.m.stopWorkspaceByMembership(ctx, mid)
}

func (d cpTenant) StopRemovedMemberWorkspace(ctx context.Context, mid string) (bool, error) {
	err := d.m.stopWorkspaceOfRemovedMember(ctx, mid)
	if errors.Is(err, errMembershipActive) {
		return false, nil
	}
	return err == nil, err
}

func (d cpTenant) CloseMembershipConnections(mid string) int { return d.m.memberConns.cancel(mid) }

func (d cpTenant) ResumeSchedulesHeldByRemoval(ctx context.Context, mid string) (int, error) {
	return schedsrv.ResumeHeldByRemoval(ctx, d.m.store, mid)
}

func (d cpTenant) RotateGitToken(ctx context.Context, mid string) (int64, string, bool, error) {
	return d.m.rotateGitToken(ctx, mid)
}

func (d cpTenant) RotateBridgeTokens(ctx context.Context, mid string) (int64, bool, error) {
	return d.m.rotateBridgeTokens(ctx, mid)
}

func (d cpTenant) CleanHomeByMembership(ctx context.Context, mid string) error {
	return d.m.cleanHomeByMembership(ctx, mid)
}

func (d cpTenant) HomeOpsInBackground() bool { return d.m.homeOperations().Background }

func (d cpTenant) DestroyInBackground() bool { return d.m.homeOperations().DestroyBackground }

func (d cpTenant) StartCleanHomeByMembership(ctx context.Context, mid string, audit store.HomeOpAudit) error {
	return d.m.startCleanHomeByMembership(ctx, mid, audit)
}

func (d cpTenant) StartDestroyWorkspaceByMembership(ctx context.Context, mid string, audit store.HomeOpAudit) error {
	return d.m.startDestroyWorkspaceByMembership(ctx, mid, audit)
}

func (d cpTenant) HomeBackupsByMembership(ctx context.Context, mid string) (runtime.HomeBackups, bool, error) {
	return d.m.homeBackupsByMembership(ctx, mid)
}

func (d cpTenant) DeleteHomeBackupsByMembership(ctx context.Context, mid string) (int, bool, error) {
	return d.m.deleteHomeBackupsByMembership(ctx, mid)
}

func (d cpTenant) ResizeHomeByMembership(ctx context.Context, mid string) (runtime.HomeResize, error) {
	return d.m.resizeHomeByMembership(ctx, mid)
}

func (d cpTenant) DestroyWorkspaceByMembership(ctx context.Context, mid string) ([]string, error) {
	return d.m.destroyWorkspaceByMembership(ctx, mid)
}

func (d cpTenant) ResolveWorkspaceSize(ctx context.Context, ws store.Workspace) (int64, int, int) {
	return d.m.resolveWorkspaceSize(ctx, ws)
}

func (d cpTenant) WorkspaceCeilings() (int, int) {
	return d.m.cpuMaxUnits, d.m.diskMaxGB
}

func (d cpTenant) ResolveSlotClass(ctx context.Context, ws store.Workspace) (string, string) {
	return d.m.resolveSlotClass(ctx, ws)
}

func (d cpTenant) ResolveNextStart(ctx context.Context, ws store.Workspace) (tenantsrv.NextStart, bool) {
	ns := d.m.resolveNextStart(ctx, ws)
	if len(ns.BaseLadder) == 0 {
		return tenantsrv.NextStart{}, false
	}
	return tenantsrv.NextStart{
		SlotClass: ns.SlotClass, MemMiB: ns.BaseLadder[sizing.RungIndex(ns.BaseLadder, ns.MemBytes)].MemMiB,
		Source: ns.Source, Until: ns.Until,
	}, true
}

func (d cpTenant) PoolBudget(ctx context.Context, overrideTenantID string, overrideMax int) (runtime.PoolBudget, bool, error) {
	return d.m.poolBudget(ctx, overrideTenantID, overrideMax)
}

func (d cpTenant) PoolStatus(ctx context.Context) (runtime.EC2PoolStatus, bool, error) {
	return d.m.poolStatus(ctx)
}

func (d cpTenant) HasSlotPool() bool {
	return d.m.hasSlotPool()
}

func (d cpTenant) TerminateQuarantinedSlot(ctx context.Context, instanceID string) (string, bool, error) {
	return d.m.terminateQuarantinedSlot(ctx, instanceID)
}

func (d cpTenant) ReturnQuarantinedSlot(ctx context.Context, instanceID, token string) (runtime.SlotReturn, bool, error) {
	return d.m.returnQuarantinedSlot(ctx, instanceID, token)
}

func (d cpTenant) ForceStopSlot(ctx context.Context, instanceID string, overrideHealthy bool) (runtime.SlotForceStop, bool, error) {
	return d.m.forceStopSlot(ctx, instanceID, overrideHealthy)
}

func (d cpTenant) ReserveSlotReplacement(ctx context.Context, instanceID string, reserve, onlyOutdated bool) (runtime.SlotReservation, bool, error) {
	return d.m.reserveSlotReplacement(ctx, instanceID, reserve, onlyOutdated)
}

func (d cpTenant) TenantAdminFor(w http.ResponseWriter, r *http.Request, slug string) (store.Identity, store.Tenant, bool) {
	return memberAuth{d.m}.tenantAdminFor(w, r, slug)
}

func (d cpTenant) TenantAdminAccessOK(ctx context.Context, ident store.Identity, tenantID, slug string) bool {
	return d.m.checkTenantAdminAccess(ctx, ident, tenantID, slug) == nil
}

func (d cpTenant) ResolveMember(r *http.Request, slug, key string) (store.Membership, store.Workspace, bool, *tenantsrv.APIError) {
	mem, ws, hasWS, aerr := adminAPI{memberAuth{d.m}}.resolveMember(r, slug, key)
	return mem, ws, hasWS, tenantAPIError(aerr)
}

func (d cpTenant) ClientIPFrom(ctx context.Context) tenantsrv.ClientIP {
	info := clientIPFrom(ctx)
	return tenantsrv.ClientIP{IP: info.IP, OK: info.OK, Forwarded: info.Forwarded}
}

func (d cpTenant) ParseCIDRList(s string) ([]netip.Prefix, []string, *tenantsrv.APIError) {
	prefixes, normalized, aerr := parseCIDRList(s)
	return prefixes, normalized, tenantAPIError(aerr)
}

// --- The tenant.limits blob (limits.go is its only encoder) ---------------------------

func (d cpTenant) ParseLimits(raw string) tenantsrv.Limits { return tenantLimitsOut(parseLimits(raw)) }

// LimitsFor reads and parses a tenant's limits, or the zero value. Losing the rest of
// the blob on a read error would silently reset quotas the operator set, so callers
// that WRITE must treat a failure here as "no change is safe" — which the zero value
// is not. Every caller reads it immediately before writing it back, and a store that
// cannot be read cannot be written either, so the write fails too.
func (d cpTenant) LimitsFor(ctx context.Context, tenantID string) tenantsrv.Limits {
	t, err := d.m.store.GetTenant(ctx, tenantID)
	if err != nil {
		return tenantsrv.Limits{}
	}
	return tenantLimitsOut(parseLimits(t.Limits))
}

func (d cpTenant) StoreTenantLimits(ctx context.Context, tenantID string, l tenantsrv.Limits, memoRunLimit *int) error {
	lj, err := json.Marshal(tenantLimitsIn(l))
	if err != nil {
		return err
	}
	if memoRunLimit != nil {
		return d.m.store.SetTenantLimitsWithMemoRunLimit(ctx, tenantID, string(lj), *memoRunLimit)
	}
	return d.m.store.SetTenantLimits(ctx, tenantID, string(lj))
}

// tenantLimitsOut / tenantLimitsIn convert between limits.go's tenantLimits (which
// owns the json tags — the stored blob's ONLY encoder) and the seam's projection.
// 🔴 They are field-for-field on purpose, and tenants_test.go's reflect check fails
// the build if either struct grows a field the other does not have: a silently
// dropped field here would erase a stored quota on the next save.
func tenantLimitsOut(l tenantLimits) tenantsrv.Limits {
	return tenantsrv.Limits{
		MaxWorkspaces:                l.MaxWorkspaces,
		MaxSessions:                  l.MaxSessions,
		MaxGitRepos:                  l.MaxGitRepos,
		MaxLFSBytes:                  l.MaxLFSBytes,
		MaxWorkspaceMem:              l.MaxWorkspaceMem,
		MaxWorkspaceCPU:              l.MaxWorkspaceCPU,
		MaxWorkspaceDiskGB:           l.MaxWorkspaceDiskGB,
		SlotClass:                    l.SlotClass,
		AllowedSlotClasses:           l.AllowedSlotClasses,
		BoostEnabled:                 l.BoostEnabled,
		BoostMaxMemMiB:               l.BoostMaxMemMiB,
		BoostMonthlyHours:            l.BoostMonthlyHours,
		SessionIdleTimeout:           l.SessionIdleTimeout,
		WSIdleTimeout:                l.WSIdleTimeout,
		InteractionIdleTimeout:       l.InteractionIdleTimeout,
		BackgroundHoldMax:            l.BackgroundHoldMax,
		HomeHibernateAfter:           l.HomeHibernateAfter,
		HomeBackupEvery:              l.HomeBackupEvery,
		ImageRefreshQuiet:            l.ImageRefreshQuiet,
		AutostartOnSignin:            l.AutostartOnSignin,
		AllowAgentSelfUpdate:         l.AllowAgentSelfUpdate,
		AllowEngineIngest:            l.AllowEngineIngest,
		TerminalHistoryRetentionDays: l.TerminalHistoryRetentionDays,
		PATMaxDays:                   l.PATMaxDays,
		AllowEngineLLM:               l.AllowEngineLLM,
		AllowEngineImage:             l.AllowEngineImage,
	}
}

func tenantLimitsIn(l tenantsrv.Limits) tenantLimits {
	return tenantLimits{
		MaxWorkspaces:                l.MaxWorkspaces,
		MaxSessions:                  l.MaxSessions,
		MaxGitRepos:                  l.MaxGitRepos,
		MaxLFSBytes:                  l.MaxLFSBytes,
		MaxWorkspaceMem:              l.MaxWorkspaceMem,
		MaxWorkspaceCPU:              l.MaxWorkspaceCPU,
		MaxWorkspaceDiskGB:           l.MaxWorkspaceDiskGB,
		SlotClass:                    l.SlotClass,
		AllowedSlotClasses:           l.AllowedSlotClasses,
		BoostEnabled:                 l.BoostEnabled,
		BoostMaxMemMiB:               l.BoostMaxMemMiB,
		BoostMonthlyHours:            l.BoostMonthlyHours,
		SessionIdleTimeout:           l.SessionIdleTimeout,
		WSIdleTimeout:                l.WSIdleTimeout,
		InteractionIdleTimeout:       l.InteractionIdleTimeout,
		BackgroundHoldMax:            l.BackgroundHoldMax,
		HomeHibernateAfter:           l.HomeHibernateAfter,
		HomeBackupEvery:              l.HomeBackupEvery,
		ImageRefreshQuiet:            l.ImageRefreshQuiet,
		AutostartOnSignin:            l.AutostartOnSignin,
		AllowAgentSelfUpdate:         l.AllowAgentSelfUpdate,
		AllowEngineIngest:            l.AllowEngineIngest,
		TerminalHistoryRetentionDays: l.TerminalHistoryRetentionDays,
		PATMaxDays:                   l.PATMaxDays,
		AllowEngineLLM:               l.AllowEngineLLM,
		AllowEngineImage:             l.AllowEngineImage,
	}
}

// tenantAPIError converts the CP's apiError (unexported fields) to the seam's copy.
func tenantAPIError(e *apiError) *tenantsrv.APIError {
	if e == nil {
		return nil
	}
	return &tenantsrv.APIError{Status: e.status, Code: e.code, Message: e.message}
}

func (a adminAPI) tenantMCPOAuth(w http.ResponseWriter, r *http.Request) {
	a.srv().TenantMCPOAuth(w, r)
}
func (a adminAPI) setTenantMCPOAuth(w http.ResponseWriter, r *http.Request) {
	a.srv().SetTenantMCPOAuth(w, r)
}
func (d cpTenant) MCPOAuthServed() bool { return d.m.mcpOAuth.Served() }

func (a adminAPI) tenantSSH(w http.ResponseWriter, r *http.Request)    { a.srv().TenantSSH(w, r) }
func (a adminAPI) setTenantSSH(w http.ResponseWriter, r *http.Request) { a.srv().SetTenantSSH(w, r) }
func (d cpTenant) SSHServed() bool                                     { return d.m.ssh().Served() }
func (d cpTenant) CloseSSHTenantStreams(tenantID string) int {
	return d.m.ssh().CloseTenantStreams(tenantID)
}

// cpRoutePolicy is internal/routepolicysrv's view of the CP: the store and the role gates.
type cpRoutePolicy struct{ memberAuth }

func (c cpRoutePolicy) Store() store.Store { return c.mgr.store }

func (c cpRoutePolicy) SuperAdminFor(w http.ResponseWriter, r *http.Request) (store.Identity, bool) {
	return c.superAdminFor(w, r)
}

func (c cpRoutePolicy) TenantAdminFor(w http.ResponseWriter, r *http.Request, slug string) (store.Identity, store.Tenant, bool) {
	return c.tenantAdminFor(w, r, slug)
}

func (c cpRoutePolicy) VerifyBridge(ctx context.Context, signKey []byte, token string, verify func([]byte, string) (string, bool)) (string, bool) {
	return c.mgr.verifyBridge(ctx, signKey, token, verify)
}

func (c cpRoutePolicy) IsSystemTenantSlug(slug string) bool { return isSystemTenantSlug(slug) }

func (c cpRoutePolicy) SigningRoot() []byte { return c.mgr.tokenSigningRoot() }

// cpSessionLimit is internal/sessionlimitsrv's seam.
type cpSessionLimit struct{ cpRoutePolicy }

// SessionLimit is the limit the Console's own check applies (sessionQuotaExceeded): none for the
// native runtime.
func (c cpSessionLimit) SessionLimit(ctx context.Context, membershipID, tenantID string) (int, error) {
	if c.mgr.nativeRuntime {
		return 0, nil
	}
	return c.mgr.memberSessionLimit(ctx, membershipID, tenantID)
}
