// deps.go — declares what this package needs from the CP, on this side of the seam.
//
// internal/tenantsrv is the HTTP/admin layer for tenants and memberships (tenant selection
// under `/api/tenants`; tenant CRUD, roster, quotas, network rules and slot classes under
// `/api/admin/**`) and does not depend on the CP's `manager` / `memberAuth`. manager is the
// CP's god object and its methods are spread over resolver.go, workspace_lifecycle.go,
// reaper.go and others — it cannot be moved here, and should not be.
//
// So the outward dependency is collected into the single interface CP. Not a struct of
// exported function fields, per the proviso in ADR 0067 decision 5: one field left unset
// stays nil and silently becomes a no-op, which nothing notices without a separate
// reflect-based completeness check. With an interface, a missing member is a compile
// error, so the check itself is unnecessary. (internal/mcpsrv collapsed 26 dependencies
// the same way.)
//
// The other direction — main calling into tenantsrv — is absorbed by
// control-plane/tenant_wiring.go alone. The handlers are registered as unexported methods
// on `adminAPI` / `tenantAPI` (routes.go), and an unexported method cannot cross the
// boundary, so that side is thin wrappers rather than plain aliases.
//
// The auth family (tenant_idp_api.go, tenant_login.go, tenant_git_oauth*.go,
// tenant_idp_secret.go) does not come here: it goes back and forth with internal/auth, and
// ADR 0067 decision 1 excludes a family that reaches back into its original package. Its
// CSV/domain helpers (splitCSVLower / splitDomainCSV / joinCSV / domainMatches) follow the
// same rules as the entry gate, so they are borrowed through CP rather than copied — a
// copy would be a second source of truth.
package tenantsrv

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/netip"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// CP is everything tenantsrv needs from the control plane. The implementation is
// control-plane/tenant_wiring.go's adapter over *manager.
type CP interface {
	MCPOAuthServed() bool
	// SSHServed reports whether this deployment offers Workspace SSH (AF_SSH and an https public URL).
	SSHServed() bool
	// CloseSSHTenantStreams ends this replica's open SSH streams of a tenant. The caller has
	// already committed the opt-out; other replicas' streams end at their next re-check.
	CloseSSHTenantStreams(tenantID string) int
	// --- Data ------------------------------------------------------------------
	// Store is the CP metadata store. The tenant/admin handlers span most sub-stores
	// (tenant / identity / membership / workspace / quota / git / audit), so there is
	// no narrow view here — that is the same call tenants.go documented for adminAPI.
	Store() store.Store
	// KnownProviderIDs is the set of ENV-defined login provider ids this deployment
	// has (main.go). nil means "not built yet" and is checked as such: setTenantLogin
	// only refuses a provider when the set exists.
	KnownProviderIDs() map[string]bool
	// DeploymentWarnings lists deployment-level problems only a super_admin can fix, as codes
	// the Console localises (plaintext_secrets: no master key outside dev). Never nil.
	DeploymentWarnings() []string

	// --- Resolution / lifecycle (manager's methods) -----------------------------
	MembershipsFor(ctx context.Context, ident store.Identity) ([]store.MembershipView, *APIError)
	CountRunningInTenant(ctx context.Context, tenantID string) (int, error)
	WorkspaceStateByMembership(ctx context.Context, membershipID string) (container, state string)
	StopWorkspaceByMembership(ctx context.Context, membershipID string) error
	// StopRemovedMemberWorkspace is StopWorkspaceByMembership for a removal: it re-reads
	// the membership once it holds the workspace's locks and leaves the workspace alone
	// (stopped=false, err=nil) when the person has been re-invited in the meantime.
	StopRemovedMemberWorkspace(ctx context.Context, membershipID string) (stopped bool, err error)
	// CloseMembershipConnections ends this CP's in-flight requests of a membership — the
	// WebSockets and streams opened before it was removed — and reports how many.
	CloseMembershipConnections(membershipID string) int
	// ResumeSchedulesHeldByRemoval re-enables the schedules the scheduler paused because
	// their owner had been removed, and only those; it returns how many it resumed.
	ResumeSchedulesHeldByRemoval(ctx context.Context, membershipID string) (int, error)
	// CleanHomeByMembership returns runtime.ErrHomeWipeUnsupported, having stopped
	// nothing, on a runtime that cannot reach the workspace home.
	CleanHomeByMembership(ctx context.Context, membershipID string) error
	// HomeBackupsByMembership / DeleteHomeBackupsByMembership reach the copies of a
	// member's home that the runtime keeps outside it. supported=false on a runtime that
	// keeps none, which is every runtime but the EC2 slot pool.
	HomeBackupsByMembership(ctx context.Context, membershipID string) (b runtime.HomeBackups, supported bool, err error)
	DeleteHomeBackupsByMembership(ctx context.Context, membershipID string) (deleted int, supported bool, err error)
	// ResizeHomeByMembership pushes a member's just-saved disk request at the home
	// they already have. Called after PutUserLimit, never instead of it: the row is
	// the intent and is kept whatever the volume can do today (runtime.HomeResize
	// reports rather than fails). The zero value means the runtime has no home to
	// grow, which is every runtime but the EC2 slot pool.
	ResizeHomeByMembership(ctx context.Context, membershipID string) (runtime.HomeResize, error)
	DestroyWorkspaceByMembership(ctx context.Context, membershipID string) ([]string, error)
	// HomeOpsInBackground is true where Clean home runs a task on the home that takes
	// minutes (ecs: runtime.HomeWipeInBackground), DestroyInBackground where Destroy does
	// (ecs and ecs-ec2: runtime.DestroyInBackground). The handlers then call the Start*
	// variants, answer once the refusals are past, and hand over the outcome entry the
	// action owes (store.HomeOpAudit): the CP writes it once the task has finished, after a
	// CP restart as well (#1544).
	HomeOpsInBackground() bool
	DestroyInBackground() bool
	StartCleanHomeByMembership(ctx context.Context, membershipID string, audit store.HomeOpAudit) error
	StartDestroyWorkspaceByMembership(ctx context.Context, membershipID string, audit store.HomeOpAudit) error
	ResolveWorkspaceSize(ctx context.Context, ws store.Workspace) (memBytes int64, cpuUnits, diskGB int)
	// WorkspaceCeilings are the deployment's hard ceilings for a per-workspace CPU request
	// (Fargate units) and working disk (GiB); 0 = none. SetUserLimit rejects above them.
	WorkspaceCeilings() (cpuUnits, diskGB int)
	ResolveSlotClass(ctx context.Context, ws store.Workspace) (id, note string)
	// ResolveNextStart is the box ws's next start runs on once overrides (a boost) are laid
	// over the stored choice. ok=false where the runtime has no rungs.
	ResolveNextStart(ctx context.Context, ws store.Workspace) (NextStart, bool)
	EvictMembershipCache(membershipID string)
	// RotateGitToken bumps the membership's internal git token epoch, which kills the
	// old token at once, and pushes the new one to its running workspace (issue #1199).
	// push is the outcome of that push (updated | not_running | disabled | pending |
	// failed). found=false when there is no such membership.
	RotateGitToken(ctx context.Context, membershipID string) (epoch int64, push string, found bool, err error)
	// RotateBridgeTokens advances the membership's bridge token epoch (and its git epoch),
	// which kills the memo, schedule, MCP, docs, engine, OAuth, profile and branch-rule
	// tokens at once (issue #3452). The running workspace holds dead tokens until it is
	// restarted. found=false when there is no such membership.
	RotateBridgeTokens(ctx context.Context, membershipID string) (epoch int64, found bool, err error)
	EvictTenantCache(tenantID string)
	// PushEngineCatalogChanged tells the tenant's running workspaces at once that its
	// engine catalogue view moved (ADR 0084 decision 9) — the tenant-scoped counterpart
	// of the deployment-wide push engine_usage.go already does for an operator-side
	// engine change. Fire-and-forget, like that one: the caller does not wait on it.
	// reason only labels the log line on the Agent side.
	PushEngineCatalogChanged(ctx context.Context, tenantID, reason string)
	// InvalidateTenantLogin drops the cached per-tenant login rules. Those rules ARE
	// the entry gate, so every write that changes who may sign in calls it.
	InvalidateTenantLogin()
	// IdleForecastFor is the reaper's last recorded "when does this stop / who is
	// holding it" reading, returned verbatim for the admin roster. It is `any` on
	// purpose: the CP's idleForecast is only ever JSON-encoded from here, and copying
	// its shape would put a second declaration of a wire contract in this package.
	IdleForecastFor(wsID string) (any, bool)
	PoolBudget(ctx context.Context, overrideTenantID string, overrideMax int) (runtime.PoolBudget, bool, error)
	PoolStatus(ctx context.Context) (runtime.EC2PoolStatus, bool, error)
	// HasSlotPool reports whether this runtime has a slot pool at all. It needs no database,
	// so a poolless runtime can answer 404 before the audit intent is written.
	HasSlotPool() bool
	// TerminateQuarantinedSlot ends one quarantined slot and returns why it was
	// quarantined, so the audit entry outlives the instance and its tags. ok=false
	// where there is no pool, exactly as PoolStatus reports it.
	TerminateQuarantinedSlot(ctx context.Context, instanceID string) (reason string, ok bool, err error)
	// ReturnQuarantinedSlot lifts the rung-L2 hold named by token (the value the pool view
	// showed). ok=false where there is no pool. The result comes back with an error too, for
	// the audit line.
	ReturnQuarantinedSlot(ctx context.Context, instanceID, token string) (res runtime.SlotReturn, ok bool, err error)
	// ReserveSlotReplacement sets or clears a slot's replacement reservation (#1473);
	// onlyOutdated refuses a slot that is not below the launch template's $Latest. ok=false
	// where there is no pool.
	ReserveSlotReplacement(ctx context.Context, instanceID string, reserve, onlyOutdated bool) (res runtime.SlotReservation, ok bool, err error)
	// ForceStopSlot stops one wedged slot on an operator's word (#2449); the slot stays in
	// service. overrideHealthy lets it stop a slot whose agents still answer. ok=false
	// where there is no pool. The result is returned alongside an error too, because a
	// partial run (occupant's Start ended, cancel done, stop refused) is what the audit
	// entry has to say.
	ForceStopSlot(ctx context.Context, instanceID string, overrideHealthy bool) (res runtime.SlotForceStop, ok bool, err error)
	WorkspaceSizing() runtime.WorkspaceSizing

	// --- HTTP authorization (memberAuth and admin_stats.go) ---------------------
	// TenantAdminFor gates the per-tenant admin face. It writes the 401/403 itself
	// and returns ok=false, exactly as memberAuth does for every other feature API.
	TenantAdminFor(w http.ResponseWriter, r *http.Request, slug string) (store.Identity, store.Tenant, bool)
	// TenantAdminAccessOK reports whether the request would be let into the tenant by its
	// sign-in-method and network rules (super_admin exempt): TenantAdminFor's second half, for
	// handlers that list tenants instead of resolving one.
	TenantAdminAccessOK(ctx context.Context, ident store.Identity, tenantID, slug string) bool
	// ResolveMember is admin_stats.go's member lookup (membership + workspace row).
	ResolveMember(r *http.Request, slug, key string) (mem store.Membership, ws store.Workspace, hasWS bool, aerr *APIError)

	// --- Policy and primary facts (copying these creates a second source) -------
	// IsSystemTenantSlug is system_tenant.go's reserved-tenant rule.
	IsSystemTenantSlug(slug string) bool
	// SanitizeUser is resolver.go's key/slug normalization — the same function that
	// decides what a user key looks like everywhere else in the CP.
	SanitizeUser(s string) string
	// SplitCSVLower / SplitDomainCSV / JoinCSV / DomainMatches are tenant_login.go's
	// login-rule text conventions. Borrowed rather than copied: they are read back by
	// the entry gate, and a divergence would let a rule be saved that the gate then
	// reads differently.
	SplitCSVLower(s string) []string
	SplitDomainCSV(s string) []string
	JoinCSV(v []string) string
	DomainMatches(domains []string, email string) bool
	// WorkspaceLifecycleLeaseError renders the "somebody else holds the lifecycle
	// lease" refusal (workspace_handlers.go).
	WorkspaceLifecycleLeaseError(err error) *APIError

	// --- The tenant.limits blob (main's tenantLimits is the only encoder) -------
	// ParseLimits parses a stored limits blob; LimitsFor reads and parses a tenant's.
	// StoreTenantLimits marshals a Limits back through the CP's own tenantLimits and
	// writes it. Encoding deliberately does NOT happen here: limits.go owns the json
	// tags, and a second encoder would silently drop a field it had not heard of.
	// Limits below is an input/read projection of that struct, and
	// control-plane/tenants_test.go's reflect check fails the build if the two drift.
	ParseLimits(raw string) Limits
	LimitsFor(ctx context.Context, tenantID string) Limits
	StoreTenantLimits(ctx context.Context, tenantID string, l Limits, memoRunLimit *int) error

	// --- The caller's address (clientip.go, ADR 0047) ---------------------------
	// TrustedProxyHops is AF_TRUSTED_PROXY_HOPS, read once at boot. It is a func on
	// the seam rather than a value passed in, because the network handlers read it
	// per request and the tests in package main set it per case.
	TrustedProxyHops() int
	ClientIPFrom(ctx context.Context) ClientIP
	ParseCIDRList(s string) (prefixes []netip.Prefix, normalized []string, aerr *APIError)
	IPInAny(ip netip.Addr, prefixes []netip.Prefix) bool
}

// ClientIP is what the edge middleware could work out about the caller, as this
// package consumes it — the three fields of the CP's clientIPInfo. Forwarded is here
// for the same reason it is there: "hops=0 AND an XFF arrived" is the
// misconfiguration that would otherwise let an administrator allowlist the load
// balancer and believe they had restricted something (ADR 0047 decision 4).
type ClientIP struct {
	IP        netip.Addr
	OK        bool
	Forwarded bool
}

// MaxPATDays is the largest pat_max_days a tenant may set. pat.go's hardPATMaxDays is this value,
// so the deployment cap and a tenant's can never be given different ceilings.
const MaxPATDays = 3650

// Limits is the read/input projection of the CP's tenantLimits (limits.go). It has
// no json tags on purpose: this package never encodes it — StoreTenantLimits hands it
// back to the CP, which marshals the real struct. The field set must stay identical,
// which control-plane/tenants_test.go checks with reflect.
type Limits struct {
	MaxWorkspaces                int
	MaxSessions                  int
	MaxGitRepos                  int
	MaxLFSBytes                  int64
	MaxWorkspaceMem              int64
	MaxWorkspaceCPU              int
	MaxWorkspaceDiskGB           int
	SlotClass                    string
	AllowedSlotClasses           []string
	BoostEnabled                 bool
	BoostMaxMemMiB               int64
	BoostMonthlyHours            int
	SessionIdleTimeout           string
	WSIdleTimeout                string
	InteractionIdleTimeout       string
	BackgroundHoldMax            string
	HomeHibernateAfter           string
	HomeBackupEvery              string
	ImageRefreshQuiet            string
	AutostartOnSignin            bool
	AllowAgentSelfUpdate         bool
	AllowEngineIngest            bool
	TerminalHistoryRetentionDays int
	PATMaxDays                   int
	// AllowEngineLLM / AllowEngineImage: see limits.go's tenantLimits, the field's only
	// encoder. *bool, not bool — nil means "nobody has said anything" and resolves to
	// allowed (ADR 0084 decision 7).
	AllowEngineLLM   *bool
	AllowEngineImage *bool
}

// NextStart is the roster's view of the resolver's answer (ADR 0139): the class and the rung's
// MiB the next start lands on, and where that came from. The Console draws the box from it
// instead of recomputing it from the stored size.
type NextStart struct {
	SlotClass string `json:"slot_class"`
	MemMiB    int64  `json:"mem_mib"`
	// Source is "stored", "boost" or (later) "auto".
	Source string `json:"source"`
	Until  string `json:"until,omitempty"`
}

// APIError carries an HTTP status + machine code, mirroring the CP's apiError
// (manager.go). It is a copy rather than an import because apiError's fields are
// unexported and the CP is package main; the adapter converts at the seam, and the
// field ORDER matches so the positional literals in this package read the same.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func internalErr(err error) *APIError {
	return &APIError{Status: http.StatusInternalServerError, Code: "internal", Message: errref.Message(errref.Log(err))}
}

// writeJSON / writeAPIErr mirror httpapi.go, exactly as internal/mcpsrv does. They
// are five-line, side-effect-free encoders and duplicating them is cheaper — and far
// less coupling — than putting an HTTP writer on the CP seam. The response SHAPE is
// the contract, and it is identical.
func writeJSON(w http.ResponseWriter, status int, v any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIErr(w http.ResponseWriter, e *APIError) {
	// A 5xx body may carry only a fixed message; the log keeps the status and code so the
	// operator sees what was answered (internalErr logs the cause under the same ref).
	if e.Status >= 500 {
		log.Printf("api error %d %s: %q", e.Status, e.Code, e.Message)
	}
	writeJSON(w, e.Status, map[string]any{
		"error": map[string]string{"code": e.Code, "message": e.Message},
	})
}
