package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/pushsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// manager owns the set of per-membership Workspace runtimes. As of P3-2 (docs/14)
// identity↔tenant is many-to-many: the gateway email identifies the person
// (identity), the active tenant is chosen explicitly per request (X-AF-Tenant)
// and validated against the person's memberships, and a Workspace (container) is
// resolved per membership (= identity × tenant, fully isolated). The DB
// (MetadataStore) is the source of truth; `rts` is an in-memory cache of built
// runtimes keyed by membership id. The Agent contract is unchanged.
type manager struct {
	// push is the Web Push sender (push.go); nil unless AF_WEB_PUSH=true and configured.
	push *pushsrv.Service
	// gitDataRefusal is the 503 message of the internal git feature while the data root is
	// not durable but the deployment requires it (data_durable.go); "" = feature on.
	gitDataRefusal string
	// sessionsShare coalesces the per-tick Agent sessions read of /api/events subscribers.
	sessionsShare sessionsShare
	// eventsHub runs one /api/events ticker per workspace with subscribers (events_hub.go).
	eventsHub eventsHub
	// memberConns has its own lock: in-flight requests per membership, closed on removal.
	memberConns memberConnRegistry
	// removalStops: workspace ids with a removed-member sweep stop in flight.
	removalStops sync.Map
	// publicDevAuthWarning is shared by the main and workspace listeners.
	publicDevAuthWarning sync.Once
	// mcpOAuthServed: the /mcp authorization server is on (set once at route registration),
	// which authGate reads to answer 404 instead of a login redirect while it is off.
	mcpOAuthServed atomic.Bool
	// sshSigninServed is the same for the Workspace SSH sign-in (ssh_signin.go).
	sshSigninServed atomic.Bool
	// sshKeyLoops holds the Workspace/incarnation pairs a first-pin loop is running for.
	sshKeyLoops sync.Map
	// sshRecovery is what the recovery of owed host-key checks remembers between passes.
	sshRecovery sshRecoveryState
	// sshHelper is the version policy for the helper, which the auth gate reads ahead of the session.
	sshHelper atomic.Pointer[sshHelperPolicy]
	// sshStreams is this replica's open SSH streams (ssh_relay.go).
	sshStreams sshStreamRegistry
	// mcpOAuthCapHitAt is when (unix seconds, 0 = never) a registration last met the client cap,
	// by evicting an unused one or being refused. This replica only; deploymentWarnings reads it.
	mcpOAuthCapHitAt atomic.Int64
	// mcpCalls: recent /mcp calls per PAT / grant, this replica only (mcpsrv/mcp_calls.go).
	mcpCalls mcpsrv.CallLog

	// mu guards ONLY the in-memory maps below (runtime/lock/activity caches) — it is
	// never held across store/docker I/O (docs/log/23 P2-W2). The I/O of a first resolve
	// is serialized per membership by buildLocks instead (buildResolved, resolver.go).
	mu                     sync.Mutex
	rts                    map[string]cachedRT    // cache keyed by membership id; DB is source of truth
	buildLocks             map[string]*sync.Mutex // per-membership first-resolve serialization
	startLocks             map[string]*sync.Mutex // per-workspace start/recreate serialization
	shareLocks             map[string]*sync.Mutex // per-owner share ACL/catalog/approval serialization
	teamsLocks             sync.Map               // membership id → *sync.Mutex (lockTeams)
	catalogSync            *catalogSyncer         // per-owner coalesced catalog syncs (session_catalog_sync.go)
	activityLocks          map[string]*sync.Mutex
	activityProtectedUntil map[string]time.Time
	store                  store.Store
	conns                  *connRegistry // P3-9: live activity/attachment tracking for idle-stop
	// idleForecasts is what the reaper leaves behind on every sweep: when each workspace
	// stops, or why it does not (docs/log/75 P4). The admin screen only reads it.
	//
	// Not re-deriving it is the requirement. A screen that computed its own answer would
	// drift from what the reaper actually looked at (presence, a pending question, a pin,
	// the share watermark), and the screen built to explain "why has it not stopped" would
	// give a different answer than the thing that decided. So the reaper's decision is
	// published verbatim; it is as fresh as the sweep interval (60s by default).
	idleForecasts map[string]idleForecast

	// rtFactory is the profile-selected Runtime adapter builder (Docker locally,
	// ECS on AWS; P3-7). Every runtime is constructed through it — see runtimeFor.
	rtFactory runtime.RuntimeFactory

	// costPoller is the Cost Explorer poller when this deployment has an AWS bill and
	// the credentials to read it (docs/log/67, ADR 0048), else nil. Held only so the API can
	// surface the poller's last failure — an AccessDenied there is indistinguishable
	// from "nothing was spent" if it is not shown.
	costPoller *cloudCostPoller

	// usageInterval is AF_USAGE_SAMPLE_INTERVAL, recorded at boot because the uptime
	// heatmap needs it as a DENOMINATOR: an hour's cell is running_secs ÷ (samples ×
	// interval), and a deployment that samples every minute stores twelve times the
	// samples for the same occupancy (docs/log/83). 0 when the sampler is switched off,
	// which is also the honest answer to "why is the heatmap empty".
	usageInterval time.Duration

	// sessionMirror orders the writers of the DB session mirror (session_mirror.go).
	sessionMirror sessionMirrorGate

	// autoBakeGolden is AF_ECS_EC2_GOLDEN_AUTOBAKE, recorded at boot for the pool
	// screen. It is the one thing about the golden that is NOT visible in AWS, and
	// without it "no golden, nothing under way" cannot be told apart from "no golden,
	// and nothing ever will be" (docs/log/64 §64.30).
	autoBakeGolden bool

	// nativeRuntime is true when AF_RUNTIME is native/wsl (containerless, single-user;
	// docs/log/34). Native is a personal dev host with no shared-host contention, so the
	// concurrent-session quota is not enforced there — see sessionQuotaExceeded.
	nativeRuntime bool

	// efsBackupMissing is set at boot from AF_RUNTIME and AF_EFS_BACKUP (efsBackupMissing in
	// master_key_guard.go) and only ever true on an ECS runtime.
	efsBackupMissing bool

	// plaintextSealed counts sealed values stored unsealed (empty key_ref) while a master key
	// is configured; see plaintext_sealed.go.
	plaintextSealed plaintextSealedState

	// template fields shared by every runtime
	image    string
	dataRoot string
	// defaultTenantID is cached at boot so rootedDataDir can tell a flat
	// (<dataRoot>/<key>) default-tenant path from a nested (<dataRoot>/<slug>/<key>)
	// one without a per-call store lookup.
	defaultTenantID string
	// githubBuiltinOff is the operator's AF_GITHUB_BUILTIN_APPS=off: no tenant may send
	// its members to the GitHub apps compiled into this binary (github_builtin_apps.go).
	githubBuiltinOff bool
	agentHost        string
	memory           string
	// memMaxBytes is the deployment-wide HARD ceiling for a per-workspace RAM cap
	// (AF_MAX_WORKSPACE_MEM, bytes; 0 = no extra ceiling). It bounds a tenant_admin's
	// per-user mem_limit on top of the per-tenant cap so no single workspace can be
	// sized past what the shared host can bear. See resolveWorkspaceMemBytes.
	memMaxBytes int64
	// boostHours counts a member's boosted RUNNING hours for the monthly budget (ADR 0139
	// decision 5). main wires boostHoursFor, nil when the usage sampler is off. nil makes
	// boostBudgetOf report "not counted", and the budget is not enforced.
	boostHours boostHoursCounter
	// cpuMaxUnits and diskMaxGB are the deployment-wide ceilings for a per-workspace CPU
	// request (Fargate units, 1024 = 1 vCPU) and working disk (GiB), the same shape as
	// memMaxBytes: 0 = no ceiling, which is what a manager built without them has. main.go
	// fills them from AF_MAX_WORKSPACE_CPU / AF_MAX_WORKSPACE_DISK_GB.
	cpuMaxUnits int
	diskMaxGB   int
	sessionCmd  string
	extraEnv    []string
	// egressProxyEnv is the part of extraEnv that AF_EGRESS_PROXY_ADDR generated.
	egressProxyEnv []string

	portBase int

	// user resolution (AuthGateway port). authMode: "dev" | "proxy".
	authMode    string
	devUser     string
	emailHeader string

	// provisioning policy (docs/14): "auto" (gateway-trusted auto-provision into
	// the default tenant) | "invite" (deny unknown identities). superAdmins are
	// emails granted identity.role=super_admin (deployment-wide).
	//
	// docs/log/61 §61.9.8 puts a third case FIRST: a tenant whose auto_join_domains
	// matches the address wins over both of these, so a deployment can split into
	// departments by domain without touching AF_PROVISION.
	provisionMode string
	superAdmins   map[string]bool

	// tenantLogin caches the per-tenant login rules (docs/log/61 §61.9.7). Read by the
	// entry gate on every request and by the tenant gate on every resolution;
	// dropped by every admin write that can change who may enter.
	tenantLogin *tenantLoginCache
	// tenantIdP is the RUNTIME set of tenant-defined login providers (docs/log/61
	// §61.11). It lives here rather than in config for the reason tenant_idp.go
	// gives: config is copied by value into every handler, so a set stored there
	// could never change without a restart — and approving or suspending a
	// subsidiary's IdP has to take effect at once.
	tenantIdP *auth.TenantIdPRegistry
	// knownProviderIDs is the set of ENV-defined login provider ids this deployment
	// enabled, so the admin API can refuse a tenant rule naming one that does not
	// exist. nil in AUTH=proxy/dev, where the check is skipped.
	//
	// Tenant-defined ids are deliberately absent: they come and go at runtime, and
	// tenant.allowed_providers is validated against this set at SAVE time, when a
	// still-pending provider legitimately has no entry yet. tenantProviderIDsFor
	// answers that half of the question instead.
	knownProviderIDs map[string]bool
	// patMaxDays is the longest a PAT may live (AF_PAT_MAX_DAYS); 0 selects defaultPATMaxDays.
	patMaxDays int
	// bearerEntryAllowed re-asks the login providers whether an identity may still enter
	// (the allowlist half of offboarding). nil means there is nothing to re-ask: AUTH=proxy
	// and AUTH=dev have no allowlist of their own.
	bearerEntryAllowed func(ctx context.Context, ident store.Identity) bool

	// at-rest encryption (P3-3). master32 = SHA-256 of AF_MASTER_KEY (nil in dev).
	// custodian wraps/unwraps per-workspace DEKs; nil in dev (no encryption).
	master32  []byte
	custodian KeyCustodian
	// homeDEKRandom mints a random credential-store key for each home that has none
	// (AF_WORKSPACE_DEK=random, dek.go). Off: homes without one keep the derived key alone.
	homeDEKRandom bool
	// homeDEKConfirmBudget / homeDEKConfirmPoll bound the wait for the Agent's key report
	// after a start (home_dek_confirm.go); zero = the defaults.
	homeDEKConfirmBudget, homeDEKConfirmPoll time.Duration

	// git token signing without AF_MASTER_KEY (dev): a per-deployment random
	// master persisted under dataRoot, lazily created (git_http.go gitSignKey).
	gitDevMasterOnce sync.Once
	gitDevMaster     []byte

	// internalGitHost is the host of PUBLIC_BASE_URL, port included
	// (internalGitCredentialHost; docs/reference/internal-git-provider). When set,
	// each workspace gets a deterministic per-membership git token injected for this
	// host so clone/push against the CP's self-hosted repos authenticate
	// transparently via the cred helper. Empty (no PUBLIC_BASE_URL) = internal git
	// disabled.
	internalGitHost string

	// publicBaseURL is PUBLIC_BASE_URL verbatim (scheme + host). Injected into each
	// workspace as AF_CP_BASE_URL so the in-container fleet operator can reach
	// the CP's /internal/memos bridge over the public hairpin (internal/memosrv/bridge.go). Empty
	// (no PUBLIC_BASE_URL) = the memo bridge is not reachable, so it is not injected.
	publicBaseURL string

	// brand is the same resolver as config.brand (main.go sets both); /mcp's serverInfo
	// reads the deployment's label through it. nil = no label.
	brand *brandResolver

	// internalBaseURL is AF_CP_INTERNAL_URL without a trailing slash: the base a workspace
	// uses for its own requests to the CP where it cannot use the public one (ADR 0106
	// decision 8). Injected next to AF_CP_BASE_URL, which stays the public base because
	// links built for a person are opened by a browser. Empty = workspaces use
	// AF_CP_BASE_URL for everything.
	internalBaseURL string

	// homeOpWG counts the reconciler's resumes (home_operation.go), for tests to wait on.
	homeOpWG sync.WaitGroup

	// previewDomain is AF_PREVIEW_DOMAIN — the parent of the per-start preview
	// subdomains (docs/log/81). Empty = host-mode preview is off for this deployment
	// (no wildcard DNS / certificate), and only the path-mode /preview/{port}
	// exists. Held here as well as on config because the container env injection
	// (workspaceExtraEnv) has to name the URLs the app will be reachable at.
	previewDomain string
	// devIdPEnvOff is AF_DEV_IDP=0|false: the operator locks the development OIDC IdP off
	// (ADR 0116) whatever the admin modal says. Unset or 1 leaves it to the stored switch,
	// which is on when unset; a workspace still has to opt in.
	devIdPEnvOff bool
	devIdPSw     devIdPSwitch
	// memoRepoSettings is AF_MEMO_QUEUE_REPO_SETTINGS: the routes that compare a repository's
	// queue settings file with the member's settings and apply what the member approves
	// (internal/memosrv/queue_repo.go). On by default.
	memoRepoSettings bool
}

// apiError carries an HTTP status + machine code for handlers to return.
type apiError struct {
	status  int
	code    string
	message string
}

func internalErr(err error) *apiError {
	return &apiError{status: http.StatusInternalServerError, code: "internal", message: errref.Message(errref.Log(err))}
}

// membershipErr is internalErr for an EnsureMembership failure, except the store's
// data-root name refusals, which are a state an administrator has to resolve and say so.
func membershipErr(err error) *apiError {
	switch {
	case errors.Is(err, store.ErrDataRootNameReserved):
		return &apiError{status: http.StatusConflict, code: errCodeUserKeyReserved, message: err.Error()}
	case errors.Is(err, store.ErrDataRootNameTaken):
		return &apiError{status: http.StatusConflict, code: errCodeUserKeyConflict, message: err.Error()}
	}
	return internalErr(err)
}

// cachedRT memoizes a built runtime + its workspace record per membership.
type cachedRT struct {
	rt runtime.Runtime
	ws store.Workspace
	// gitEpoch is the internal git token epoch read before rt's env was built (-1 when
	// it could not be read). refreshGitTokenForStart compares it with the live one.
	gitEpoch int64
	// sizeUntil is when the boost rt was built under ends (zero = no end). A boost ends by the
	// clock and nothing evicts the memo then, so cachedRTFor treats an entry past this as a miss.
	sizeUntil time.Time
}

// resolved is the full per-request resolution: runtime + workspace record +
// identity + selected membership. Handlers needing tenant/quota context use this.
type resolved struct {
	rt    runtime.Runtime
	ws    store.Workspace
	ident store.Identity
	mv    store.MembershipView
	// gitEpoch: see cachedRT.gitEpoch.
	gitEpoch int64
}

// workspaceNames derives the container/network/home for a (tenant, user). The
// default tenant keeps the flat af-ws-<key> scheme so the existing live
// deployment is reused unchanged; other tenants are scoped by slug.
func (m *manager) workspaceNames(slug, key string) (name, network, dataDir string) {
	if slug == auth.DefaultTenantSlug {
		return "af-ws-" + key, "af-net-" + key, filepath.Join(m.dataRoot, key)
	}
	return "af-ws-" + slug + "-" + key, "af-net-" + slug + "-" + key, filepath.Join(m.dataRoot, slug, key)
}

// rootedDataDir re-bases a workspace's on-disk root onto the CURRENT dataRoot.
// data_dir is persisted at creation with the then-current dataRoot, so a restore
// or move to a different DATA_DIR (or a changed WS_DATA) leaves the stored value
// stale — mounting it would silently give the workspace an empty home. The stable
// part is the suffix (<key> for the default tenant, <slug>/<key> otherwise, per
// workspaceNames); we keep the trailing segment(s) and swap the root. Idempotent
// when the path is already current. See docs/log/p3-10-packaging.md §20.3(B).
func (m *manager) rootedDataDir(ws store.Workspace) string {
	return runtime.RootedDataDir(m.dataRoot, m.defaultTenantID, runtime.Workspace(ws))
}

// runtimeFor builds the Runtime for a workspace through the profile-selected
// factory (Docker locally, ECS on AWS). It is the one construction call the rest
// of the CP uses; the state/stop-only sites below also route through it (secretKey
// "") so no concrete adapter leaks into manager.
// noSecretKeys is runtimeFor's key set for the calls that never start a workspace.
var noSecretKeys = runtime.SecretKeys{}

func (m *manager) runtimeFor(ws store.Workspace, keys runtime.SecretKeys, extraEnv ...string) runtime.Runtime {
	// The conversion is the seam: the adapters declare their own copy of this record
	// (internal/runtime/deps.go) so they need not import the store while it is being
	// moved in parallel. Field-for-field identical, so a divergence stops compiling here.
	return m.rtFactory.New(runtime.Workspace(ws), keys, extraEnv)
}

// evictTenantCache drops the memoized runtimes for a tenant so they are rebuilt
// with fresh per-tenant env (e.g. the AF_AGENT_SELF_UPDATE_ALLOWED gate) on the
// next request — called after an admin edits the tenant's limits, so the policy
// takes effect at the following container start without a CP restart.
func (m *manager) evictTenantCache(tenantID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, c := range m.rts {
		if c.ws.TenantID == tenantID {
			delete(m.rts, k)
		}
	}
}

// evictMembershipCache drops one membership's memoized runtime so the next resolve
// rebuilds it — used when a per-workspace setting changes so the new env reaches the
// next container start.
func (m *manager) evictMembershipCache(membershipID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rts, membershipID)
}

// evictAllMembershipCaches drops every memoized runtime, for the same reason as
// evictMembershipCache: their env carries tokens minted under an epoch that just moved.
func (m *manager) evictAllMembershipCaches() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rts = map[string]cachedRT{}
}

// Defaults for the CPU and disk ceilings, the counterparts of AF_MAX_WORKSPACE_MEM. Without
// them a tenant administrator could save any number, and on ecs-ec2 a disk increase grows the
// member's home volume at once and cannot be undone.
//
// They sit above everything the standard configurations can use, so no value valid before is
// rejected or clamped:
//   - CPU 16384 units (16 vCPU) is the largest Fargate tier, twice the largest standard
//     ecs-ec2 slot (2xlarge, 8 vCPU = 8192 units) and above the 2XL console preset.
//   - Disk 1024 GiB is over Fargate's 200 GiB ephemeral limit (where managed EBS starts) and
//     six times the largest console preset (160 GiB).
//
// An operator whose declared slots or disks are larger raises the ceiling; 0 switches it off.
const (
	defaultMaxWorkspaceCPUUnits = 16384
	defaultMaxWorkspaceDiskGB   = 1024
)
