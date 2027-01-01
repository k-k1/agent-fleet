// workspace_lifecycle.go — the lifecycle of a workspace record, and the derivation of the
// per-workspace container environment.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/assistfacts"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/memosrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/routepolicysrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/sessionlimitsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/watchingress"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslease"
)

// createWorkspaceMu serializes the check-then-act of port allocation (MaxAgentPort+1) and
// CreateWorkspace; without it two concurrent creates hand the same port to both (TOCTOU).
// In-process serialization suffices because the CP is a single process — a DB unique
// constraint is the durable fix and is still outstanding.
var createWorkspaceMu sync.Mutex

// createWorkspace allocates a new workspace record for a membership. An existing
// container of the conventional name has its port/AGENT_TOKEN adopted; otherwise
// a fresh port (DB max+1, floored at portBase) and token are minted.
func (m *manager) createWorkspace(ctx context.Context, mv store.MembershipView, userKey string) (store.Workspace, error) {
	createWorkspaceMu.Lock()
	defer createWorkspaceMu.Unlock()
	name, network, dataDir := m.workspaceNames(mv.TenantSlug, userKey)
	port := runtime.DockerPublishedPort(name)
	if port == "" {
		mx, err := m.store.MaxAgentPort(ctx)
		if err != nil {
			return store.Workspace{}, err
		}
		next := m.portBase
		if mx+1 > next {
			next = mx + 1
		}
		port = strconv.Itoa(next)
	}
	token := runtime.DockerEnvValue(name, "AGENT_TOKEN")
	if token == "" {
		token = randHex(24)
	}
	ws := store.Workspace{
		ID:            store.NewID(),
		TenantID:      mv.TenantID,
		TenantSlug:    mv.TenantSlug, // not persisted; every later read joins it back
		MembershipID:  mv.MembershipID,
		ContainerName: name,
		Network:       network,
		DataDir:       dataDir,
		AgentPort:     port,
		AgentToken:    token,
		State:         "stopped",
		CreatedAt:     store.NowTS(),
	}
	if err := m.store.CreateWorkspace(ctx, ws); err != nil {
		return store.Workspace{}, err
	}
	return ws, nil
}

// backfill records existing on-disk default-tenant users into the store on boot
// (docs/13 S3). Each top-level <dataRoot>/<key>/home is one default-tenant user;
// non-default tenants nest under <dataRoot>/<slug>/<key> and are created on demand.
func (m *manager) backfill(ctx context.Context) error {
	entries, err := os.ReadDir(m.dataRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	t, err := m.store.EnsureDefaultTenant(ctx)
	if err != nil {
		return err
	}
	m.defaultTenantID = t.ID
	// Names stored before the store refused collisions are reported, never rejected: the
	// deployment has been running with them, and only an administrator can move them.
	if cs, err := m.store.DataRootCollisions(ctx); err != nil {
		log.Printf("WARNING: data root name check: %v", err)
	} else {
		for _, c := range cs {
			log.Printf("WARNING: data root name collision under %s: %s (https://agent-fleet.org/docs/operate/install/#names-a-tenant-slug-cannot-take)", m.dataRoot, c)
		}
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		key := e.Name()
		if _, err := os.Stat(filepath.Join(m.dataRoot, key, "home")); err != nil {
			continue // tenant dir or non-user layout; skip
		}
		ident, err := m.store.UpsertIdentity(ctx, "", key, "")
		if err != nil {
			return err
		}
		mem, err := m.store.EnsureMembership(ctx, ident.ID, t.ID, "member")
		if errors.Is(err, store.ErrDataRootNameReserved) || errors.Is(err, store.ErrDataRootNameTaken) {
			// A directory with a home that is someone else's name (a tenant's, or one the
			// CP reserves) is not adopted as a member; failing here would stop the boot.
			log.Printf("WARNING: backfill: %s/home not adopted as a default-tenant member: %v", key, err)
			continue
		}
		if err != nil {
			return err
		}
		if _, ok, err := m.store.GetWorkspaceByMembership(ctx, mem.ID); err != nil {
			return err
		} else if !ok {
			mv := store.MembershipView{MembershipID: mem.ID, TenantID: t.ID, TenantSlug: t.Slug, TenantName: t.Name, Role: mem.Role}
			if _, err := m.createWorkspace(ctx, mv, key); err != nil {
				return err
			}
		}
	}
	return nil
}

// countRunningInTenant counts running Workspace containers in a tenant via the
// runtime (authoritative — independent of the DB state column). "starting" counts
// too: an ECS task mid-pull already occupies a workspace slot, and excluding it
// would let a tenant burst past max_workspaces during cold starts.
func (m *manager) countRunningInTenant(ctx context.Context, tenantID string) (int, error) {
	wss, err := m.store.ListWorkspaces(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, ws := range wss {
		switch m.runtimeFor(ws, noSecretKeys).State(ctx) {
		case "running", "starting":
			n++
		}
	}
	return n, nil
}

// workspaceStateByMembership returns a membership's container name + live docker
// state ("none" if no workspace record) for the admin UI.
func (m *manager) workspaceStateByMembership(ctx context.Context, membershipID string) (string, string) {
	ws, ok, err := m.store.GetWorkspaceByMembership(ctx, membershipID)
	if err != nil || !ok {
		return "", "none"
	}
	return ws.ContainerName, m.runtimeFor(ws, noSecretKeys).State(ctx)
}

// stopWorkspaceByMembership force-stops a member's workspace (admin action).
func (m *manager) stopWorkspaceByMembership(ctx context.Context, membershipID string) error {
	return m.stopWorkspaceByMembershipIf(ctx, membershipID, nil)
}

// stopWorkspaceByMembershipIf is stopWorkspaceByMembership with a precondition evaluated
// once the start lock, lifecycle lease and runtime fence are held; a non-nil error from it
// is returned with nothing stopped.
func (m *manager) stopWorkspaceByMembershipIf(ctx context.Context, membershipID string, precond func(context.Context) error) error {
	ws, ok, err := m.store.GetWorkspaceByMembership(ctx, membershipID)
	if err != nil || !ok {
		return err
	}
	lock := m.startLockFor(ws.ID)
	lock.Lock()
	defer lock.Unlock()
	lease, err := wslease.Acquire(ctx, m.store, membershipID)
	if err != nil {
		return err
	}
	defer lease.Close()
	rt := m.runtimeFor(ws, noSecretKeys)
	releaseFence, err := m.acquireWorkspaceOperationFence(lease.Context(), ws.ID, rt)
	if err != nil {
		return err
	}
	defer releaseFence()
	if err := lease.Checkpoint(ctx); err != nil {
		return err
	}
	if precond != nil {
		if err := precond(lease.Context()); err != nil {
			return err
		}
	}
	if err := m.stopExplicitlyRecorded(lease.Context(), ws, rt); err != nil {
		return err
	}
	if err := lease.Checkpoint(ctx); err != nil {
		return err
	}
	return m.store.SetWorkspaceState(ctx, ws.ID, "stopped")
}

// stopExplicitlyRecorded drops due wakes before stopping the runtime. Even if the
// Control Plane exits mid-Stop, a retry cannot start the runtime after Stop took effect.
// The lifecycle lease and fence must be held across both operations.
func (m *manager) stopExplicitlyRecorded(ctx context.Context, ws store.Workspace, rt runtime.Runtime) error {
	if err := m.store.CancelDueWakeSchedules(ctx, ws.MembershipID, store.NowTS()); err != nil {
		return fmt.Errorf("cancel due wake bookings: %w", err)
	}
	return m.stopRecorded(ctx, ws, rt, true)
}

// homeEraseBudget bounds an administrator's Clean home once it no longer follows the
// request (below). On ecs-ec2 the erase waits for the task to drain, unmounts over SSM and
// detaches before it deletes, which is well under this; the bound is for a wait that never
// ends, not for the ordinary case.
const homeEraseBudget = 5 * time.Minute

// homeTaskBudget bounds an operation that runs a Fargate task on the home (ecs,
// runtime.HomeWipeInBackground): the workspace's own task draining, a cold pull of the
// task's image and a removal over NFS, which for a large home is minutes on its own.
const homeTaskBudget = 30 * time.Minute

// cleanHomeByMembership wipes a member's workspace home except auth/connection state
// (admin action, the offboarding step). Stops the container first and leaves it stopped;
// the home is recreated on the next start. The runtime erases the home where it actually
// is (runtime.EraseHome); one that cannot is refused before anything is stopped, with
// runtime.ErrHomeWipeUnsupported.
//
// The erase does not follow the administrator's request context. On ecs-ec2 it can outlast
// the ingress idle timeout, and an erase cancelled halfway — slot released, volume not yet
// deleted — would be reported as a failure while half of it had happened.
func (m *manager) cleanHomeByMembership(ctx context.Context, membershipID string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), homeEraseBudget)
	defer cancel()
	finish, err := m.beginCleanHome(ctx, membershipID, nil)
	if err != nil {
		return err
	}
	return finish()
}

// startCleanHomeByMembership is cleanHomeByMembership where the erase takes minutes
// (runtime.HomeWipeInBackground): everything up to the stop happens now, so a refusal is
// still the request's answer, and the erase runs after it. Its outcome is written to the
// audit log as audit describes, by this process or, after a restart, by the reconciler
// (home_operation.go); the lifecycle lease is held until then, so no start or second
// operation can come in between.
func (m *manager) startCleanHomeByMembership(ctx context.Context, membershipID string, audit store.HomeOpAudit) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), homeTaskBudget)
	finish, err := m.beginCleanHome(ctx, membershipID, &audit)
	if err != nil {
		cancel()
		return err
	}
	go func() {
		defer cancel()
		_ = finish()
	}()
	return nil
}

// beginCleanHome is the part of an administrator's Clean home that answers the request:
// every refusal, then the stop. finish erases and releases what begin took. audit set means
// in the background: the local start lock is released when begin returns, the lease alone
// keeps other operations out, and they are refused rather than left waiting on the lock.
// The outcome then goes to the audit log through the operation's record.
func (m *manager) beginCleanHome(ctx context.Context, membershipID string, audit *store.HomeOpAudit) (finish func() error, err error) {
	background := audit != nil
	ws, ok, err := m.store.GetWorkspaceByMembership(ctx, membershipID)
	if err != nil || !ok {
		if err == nil && background {
			return func() error { m.writeHomeOpAudit(*audit, nil, nil); return nil }, nil
		}
		return func() error { return nil }, err
	}
	rt := m.runtimeFor(ws, noSecretKeys)
	if !runtime.CanEraseHome(rt) {
		return nil, runtime.ErrHomeWipeUnsupported
	}
	lock := m.startLockFor(ws.ID)
	lock.Lock()
	lease, err := wslease.Acquire(ctx, m.store, membershipID)
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	releaseFence, err := m.acquireWorkspaceOperationFence(lease.Context(), ws.ID, rt)
	if err != nil {
		lease.Close()
		lock.Unlock()
		return nil, err
	}
	locked := true
	release := func() {
		releaseFence()
		lease.Close()
		if locked {
			lock.Unlock()
		}
	}
	var record *store.HomeOperation
	if background {
		if record, err = m.openHomeOperation(lease.Context(), ws, rt, store.HomeOpAdminErase, runtime.HomeWipeClean, audit); err != nil {
			release()
			return nil, err
		}
	}
	if err := m.cleanHomePreamble(ctx, ws, rt, lease, background); err != nil {
		m.dropHomeOperation(record)
		release()
		return nil, err
	}
	if background {
		lock.Unlock()
		locked = false
	}
	return func() error {
		defer release()
		err := m.eraseHome(lease.Context(), ws, rt)
		if record != nil {
			m.finishHomeOperation(*record, err, nil)
			return err
		}
		if err == nil {
			if err = lease.Checkpoint(ctx); err == nil {
				err = m.store.SetWorkspaceState(ctx, ws.ID, "stopped")
			}
		}
		if background {
			m.writeHomeOpAudit(*audit, err, nil)
		}
		return err
	}, nil
}

func (m *manager) cleanHomePreamble(ctx context.Context, ws store.Workspace, rt runtime.Runtime, lease *wslease.Guard, background bool) error {
	if err := lease.Checkpoint(ctx); err != nil {
		return err
	}
	// A home task still running on this home (ecs) — refused now, while the answer can
	// still reach the administrator, rather than in the background.
	if background {
		if err := runtime.HomeWipeBlocked(lease.Context(), rt); err != nil {
			return err
		}
	}
	// As in the member's clean-home: a failed Stop is tolerated only when nothing is left
	// running, because erasing under a live workspace leaves its home inconsistent.
	if err := m.stopRecorded(lease.Context(), ws, rt, true); err != nil && runtime.WorkspaceAlive(rt.State(ctx)) {
		return fmt.Errorf("stop %s: %w (still running; clean home aborted)", ws.ContainerName, err)
	}
	return lease.Checkpoint(ctx)
}

// homeBackupsByMembership lists the copies the runtime keeps of a member's home outside
// it, for the administrator deciding whether to delete them. ok=false on a runtime that
// keeps none. A member with no workspace row has no copies: the runtime tags them by
// membership, and Destroy — the only thing that removes the row — deletes them first.
func (m *manager) homeBackupsByMembership(ctx context.Context, membershipID string) (runtime.HomeBackups, bool, error) {
	ws, found, err := m.store.GetWorkspaceByMembership(ctx, membershipID)
	if err != nil {
		return runtime.HomeBackups{}, false, err
	}
	if !found {
		return runtime.HomeBackups{}, m.homeOperations().Backups, nil
	}
	return runtime.HomeBackupsOf(ctx, m.runtimeFor(ws, noSecretKeys))
}

// deleteHomeBackupsByMembership deletes those copies and returns how many went. It takes
// no lifecycle lease: the copies are outside the home, so a start, a stop or a clean home
// running at the same moment neither reads nor writes them. Like the erase, it does not
// follow the administrator's request, so a deletion is never abandoned halfway.
func (m *manager) deleteHomeBackupsByMembership(ctx context.Context, membershipID string) (int, bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), homeEraseBudget)
	defer cancel()
	ws, found, err := m.store.GetWorkspaceByMembership(ctx, membershipID)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return 0, m.homeOperations().Backups, nil
	}
	return runtime.DeleteHomeBackups(ctx, m.runtimeFor(ws, noSecretKeys))
}

// homeOperations says which home operations this deployment's runtime performs; the
// Console reads it (whoami) before it offers the buttons. A manager built without a
// factory — tests that never start a workspace — performs none.
func (m *manager) homeOperations() runtime.HomeOperations {
	if m.rtFactory == nil {
		return runtime.HomeOperations{}
	}
	return runtime.HomeOperationsOf(m.rtFactory)
}

// workspaceExtraEnv derives per-workspace container env from the workspace's tenant
// policy — currently just the agent self-update gate (allow_agent_self_update):
// when the tenant allows it, inject AF_AGENT_SELF_UPDATE_ALLOWED=1 so the entrypoint
// honors a member's opt-in. Resolved when the runtime is built (cached per
// membership); an admin limits edit evicts the tenant's cache (evictTenantCache) so
// a policy change reaches the next container start. Best-effort: on a lookup error
// we inject nothing (safe default = pinned).
// unattendedStartEnv marks a container start that nobody is watching (currently only
// the scheduler's wake). The entrypoint skips its agent CLI self-update for that boot
// and runs the already-installed versions. Deliberately NOT "AF_AGENT_SELF_UPDATE=0":
// that is the member's opt-in being OFF, whose entrypoint branch also TEARS DOWN the
// ~/.local shadow to fall back to the baked pin — on a baked image an unattended start
// would then uninstall ~1.3GB of CLIs that the next interactive start reinstalls. This
// is a per-boot skip, not a policy change.
// The literal itself lives in the docker adapter (internal/runtime/deps.go). It is read back
// out of the container env to decide the health grace period, so the string is a contract
// with the workspace image's entrypoint and rots silently if it exists in two spellings.

// runtimeForUnattended rebuilds a workspace's Runtime so its NEXT container start
// carries unattendedStartEnv. Mirrors the construction in resolveByMembership (the
// per-workspace env is fixed at `docker run` time, so an override has to be in place
// before Start). The result is intentionally NOT written to the runtime cache: only
// this one start differs, and every later call (state/exec/endpoint) is unaffected by
// container env.
func (m *manager) runtimeForUnattended(ctx context.Context, res *resolved) (runtime.Runtime, error) {
	keys, err := m.resolveDEK(ctx, res.ws, res.ident.UserKey)
	if err != nil {
		return nil, err
	}
	ws := m.withResolvedSize(ctx, res.ws)
	env := append(m.workspaceExtraEnv(ctx, ws), runtime.UnattendedStartEnv)
	return m.runtimeFor(ws, keys, env...), nil
}

// armPreviewForStart mints the preview slug for the container start that is about to
// happen and returns a runtime whose env names the URLs it will answer on
// (docs/log/81 §4 + §8). nil = nothing to do (previews off for this deployment) or the
// slug could not be minted — the caller then starts with the runtime it already had.
// res.ws must already be resolved for this start (withResolvedSizeSource).
//
// The runtime has to be rebuilt because container env is fixed at the instant of the start
// and the runtime buildResolved assembled does not yet know this start's slug. "The URL was
// issued but the app inside the container does not know it" is exactly a half-broken state
// for anything that reads its own public URL out of env, Next.js being the usual case.
func (m *manager) armPreviewForStart(ctx context.Context, res *resolved, keys runtime.SecretKeys, extraEnv []string) runtime.Runtime {
	if m.previewDomain == "" {
		return nil
	}
	slug, err := m.rotatePreviewSlug(ctx, res.ws)
	if err != nil {
		log.Printf("preview slug for ws %s: %v (starting without preview URLs)", res.ws.ID, err)
		return nil
	}
	ws := res.ws
	ws.PreviewSlug = slug
	return m.runtimeFor(ws, keys, append(m.workspaceExtraEnv(ctx, ws), extraEnv...)...)
}

// refreshGitTokenForStart returns a runtime rebuilt with the current internal git token
// when the one about to start was built under an older epoch, else nil (start as is).
//
// The memoized runtime's env is fixed when it is built, and a rotation evicts only its
// own CP's memo: another replica's, or one written by a build that raced the eviction,
// would otherwise inject the dead token at every start. Called under the start lock and
// the lifecycle lease, right before Start. A rotation on another replica in the moment
// between this check and Start still goes unseen (docs/build/91 §91.5). extraEnv is
// carried over, and res.ws must already be resolved, as for armPreviewForStart.
func (m *manager) refreshGitTokenForStart(ctx context.Context, res *resolved, keys runtime.SecretKeys, extraEnv []string) runtime.Runtime {
	if m.internalGitHost == "" || res.ws.MembershipID == "" {
		return nil
	}
	epoch, ok, err := m.store.GitTokenEpoch(ctx, res.ws.MembershipID)
	if err != nil || !ok || epoch == res.gitEpoch {
		return nil
	}
	ws := res.ws
	// Next resolve rebuilds the memo too, so the stale env is not kept for later starts.
	m.evictMembershipCache(res.ws.MembershipID)
	return m.runtimeFor(ws, keys, append(m.workspaceExtraEnv(ctx, ws), extraEnv...)...)
}

// rotatePreviewSlug decides which slug THIS start runs under and persists it.
//
//   - By default a fresh slug is drawn every time, which is the requirement itself: the
//     previous URL dies at this moment.
//   - Only a workspace with PreviewFixedSlug ON reuses the slug reserved in its settings
//     (docs/log/81 §4.1). An external IdP's registered redirect URI accepts neither a
//     prefix match nor a wildcard, so without this a NextAuth / Auth.js setup cannot work.
//   - Public mode is forced back OFF on every start (fail-closed, decision 12). Nearly the
//     only accident this feature has is forgetting that it was left public.
func (m *manager) rotatePreviewSlug(ctx context.Context, ws store.Workspace) (string, error) {
	raw, _ := m.store.GetWorkspaceSettings(ctx, ws.ID)
	st := parseWSSettings(raw)
	dirty := false
	if st.PreviewPublic {
		st.PreviewPublic = false
		dirty = true
	}
	slug := st.PreviewReservedSlug
	if !st.PreviewFixedSlug || slug == "" {
		fresh, err := newPreviewSlug()
		if err != nil {
			return "", err
		}
		slug = fresh
		if st.PreviewFixedSlug {
			st.PreviewReservedSlug = slug // the same URL from the next start on
			dirty = true
		} else if st.PreviewReservedSlug != "" {
			st.PreviewReservedSlug = "" // unpinning drops the reservation too
			dirty = true
		}
	}
	if dirty {
		if out, err := json.Marshal(st); err == nil {
			if err := m.store.SetWorkspaceSettings(ctx, ws.ID, string(out)); err != nil {
				return "", err
			}
		}
	}
	if err := m.store.SetWorkspacePreviewSlug(ctx, ws.ID, slug); err != nil {
		return "", err
	}
	// Temporary grants (preview_grant.go) are dropped by SetWorkspacePreviewSlug itself, in the
	// same transaction, so a grant made under the previous slug cannot land after this point.
	return slug, nil
}

func (m *manager) workspaceExtraEnv(ctx context.Context, ws store.Workspace) []string {
	t, err := m.store.GetTenant(ctx, ws.TenantID)
	if err != nil {
		return nil
	}
	allowUpd := parseLimits(t.Limits).AllowAgentSelfUpdate
	var env []string
	if allowUpd {
		env = append(env, "AF_AGENT_SELF_UPDATE_ALLOWED=1")
	}
	// Per-workspace member settings (CP DB) → container env. Add new mappings here as
	// settings grow; each is a DB-backed value editable while the container is stopped.
	raw, _ := m.store.GetWorkspaceSettings(ctx, ws.ID)
	st := parseWSSettings(raw)
	if allowUpd && st.AgentUpdate {
		env = append(env, "AF_AGENT_SELF_UPDATE=1")
	}
	if days := parseLimits(t.Limits).TerminalHistoryRetentionDays; days > 0 {
		env = append(env, "AF_TERMINAL_HISTORY_RETENTION_DAYS="+strconv.Itoa(days))
	}
	// Preview subdomain (docs/log/81 §8). The URL changes on every start, so this is the
	// only place that can hand the right value to an app that learns its own public URL
	// from env (Next.js NEXTAUTH_URL / AUTH_URL / metadataBase, Spring app.base-url);
	// without it the URL is published but the app is wrong about where it lives.
	// ws.PreviewSlug is only filled in on the call that goes through armPreviewForStart
	// just before a start; ordinary resolution (buildResolved) leaves it empty and this
	// injects nothing.
	if m.previewDomain != "" && ws.PreviewSlug != "" {
		ports := previewPortsOf(st)
		strs := make([]string, 0, len(ports))
		for _, p := range ports {
			strs = append(strs, strconv.Itoa(p))
			env = append(env, "AF_PREVIEW_URL_"+strconv.Itoa(p)+"="+previewURLFor(ws.PreviewSlug, p, m.previewDomain))
		}
		env = append(env,
			"AF_PREVIEW_DOMAIN="+m.previewDomain,
			"AF_PREVIEW_SLUG="+ws.PreviewSlug,
			"AF_PREVIEW_PORTS="+strings.Join(strs, ","))
	}
	// The shell prompt, terminal title and login banner name the tenant and the deployment
	// (workspace/shell-identity.sh). Read here, at every start, because an administrator can
	// change the brand label while the Control Plane runs.
	env = append(env, m.shellIdentityEnv(ctx, t.Slug)...)
	// Development OIDC IdP (ADR 0116): issuer + this workspace's client id and secret, whenever
	// the deployment offers it; the workspace opt-in is checked per request, not here.
	env = append(env, m.devIdPEnv(ctx, ws)...)
	// The Agent withholds the workspace task's AWS identity from sessions unless told
	// otherwise (awsx.IsolateWorkloadChain). The ECS runtimes do not pass WS_ENV on, so
	// the deployment's opt-in has to travel from here to reach them.
	if os.Getenv("AF_WS_WORKLOAD_AWS") == "1" {
		env = append(env, "AF_WS_WORKLOAD_AWS=1")
	}
	// Deployment opt-out of unsetting claude's telemetry gate variables (they gate feature-flag
	// evaluation, so MCP skills and Remote Control). The Agent reads the AF_CLAUDE_ name; like
	// AF_WS_WORKLOAD_AWS it has to travel from here to reach the ECS runtimes. Exactly "1".
	if os.Getenv("AF_WS_CLAUDE_KEEP_TELEMETRY_GATES") == "1" {
		env = append(env, "AF_CLAUDE_KEEP_TELEMETRY_GATES=1")
	}
	// Internal git provider: inject the host + this membership's deterministic git
	// token so the Agent seeds its cred store (secrets.go seedInternalGit) and
	// clone/push authenticate transparently. Deterministic per epoch, so re-injection
	// on every start is idempotent. Skipped when PUBLIC_BASE_URL is unset. When the
	// epoch cannot be read nothing is injected: a token minted under a guessed epoch
	// would overwrite a working one in the Agent's store with one that fails.
	if m.internalGitHost != "" && ws.MembershipID != "" {
		if token, epoch, err := m.currentGitToken(ctx, ws.MembershipID); err != nil {
			log.Printf("internal git: token for ws %s not injected: %v", ws.ID, err)
		} else {
			// The epoch lets the Agent refuse a rotated token's push that arrives after a
			// later one (handlePutInternalGitToken).
			env = append(env,
				"AF_INTERNAL_GIT_HOST="+m.internalGitHost,
				"AF_INTERNAL_GIT_TOKEN="+token,
				"AF_INTERNAL_GIT_EPOCH="+strconv.FormatInt(epoch, 10))
		}
	}
	// Member-origin mark (ADR 0113): the public keys the Agent verifies a relayed member write
	// with, and the workspace and membership it must be signed for. Not tied to the public base:
	// the relay reaches the Agent without it.
	env = append(env, memberOriginEnv(m.tokenSignMaster(), memberOriginKeyVersion(), ws.ID, ws.MembershipID)...)
	// Workspace SSH (ADR 0152): the Agent serves the endpoint only when told to, and the ECS
	// runtimes pass nothing on, so the deployment's switch travels from here.
	if m.ssh().Served() {
		env = append(env, "AF_WS_SSH=1")
	}
	// Memo bridge: inject the CP public base + this membership's memo token so the
	// in-container fleet operator can read/write the memo queue over the public
	// hairpin (internal/memosrv/bridge.go). Deterministic token → idempotent re-injection. Requires
	// PUBLIC_BASE_URL (else the bridge is unreachable, so we inject nothing).
	// The tokens below are minted under the membership's current bridge epoch (issue #3452).
	// When the epoch cannot be read nothing is injected, as for the git token: a token minted
	// under a guessed epoch would replace a working one in the Agent with one that fails.
	root := m.tokenSigningRoot()
	bridgeEpoch, epochOK := int64(0), false
	if m.publicBaseURL != "" && ws.MembershipID != "" {
		if bridgeEpoch, epochOK = m.bridgeEpoch(ctx, ws.MembershipID); !epochOK {
			log.Printf("bridge tokens for ws %s not injected: epoch unreadable or membership inactive", ws.ID)
		}
	}
	at := func(k []byte) []byte { return bridgeKeyAt(k, bridgeEpoch) }
	if m.publicBaseURL != "" && ws.MembershipID != "" && epochOK {
		env = append(env,
			"AF_CP_BASE_URL="+m.publicBaseURL,
			"AF_MEMO_TOKEN="+memosrv.MintToken(at(memosrv.SignKey(root)), ws.MembershipID),
			// Schedule bridge (docs/log/38 P3): separate per-membership token so the
			// operator MCP can drive /internal/schedules over the same hairpin. A
			// distinct credential from the memo token — a leak is scoped to schedules.
			"AF_SCHEDULE_TOKEN="+schedsrv.MintToken(at(schedsrv.SignKey(root)), ws.MembershipID),
			// MCP registry bridge (docs/log/48 P4): the agent polls /internal/mcp-servers for
			// this tenant's distributed MCP definitions. Its own credential, because the
			// response can carry tenant secrets (a user_secret=0 server's headers) — a leak
			// must not also grant memo/schedule access, and vice versa.
			"AF_MCP_TOKEN="+mcpsrv.MintMCPToken(at(mcpsrv.MCPSignKey(root)), ws.MembershipID),
			// Docs bridge (docs/build/04 §4.9): the agent pulls its role-scoped docs subset
			// when nothing was bind-mounted — i.e. on ECS, where no host path exists to
			// mount. Its own credential for the same reason as the others; a leak reads
			// this member's docs subset and nothing else.
			"AF_DOCS_TOKEN="+mintDocsToken(at(docsSignKey(root)), ws.MembershipID),
			// Self-hosted inference engines (ADR 0071 decision 4): the ISSUING credential
			// only. All it can do is buy a session-scoped token from /internal/engine/token,
			// and that second token is the one a session's model can read out of its own
			// environment — so the value with the longer life never goes anywhere a
			// transcript can reach. Injected whether or not this deployment runs an engine:
			// the routes are simply absent when it does not, which the agent reads as "no
			// engines" without needing a second signal.
			"AF_ENGINE_ISSUE_TOKEN="+mintEngineIssueToken(at(engineSignKey(root)), ws.MembershipID),
			// Git OAuth refresh bridge (docs/log/71 §71.8): the agent posts its Bitbucket
			// refresh token here so the CP can add the TENANT's client secret, which
			// therefore never reaches the container. Its own credential for the same
			// reason as the others; a leak refreshes this member's git token and
			// nothing else.
			"AF_GIT_OAUTH_TOKEN="+mintGitOAuthToken(at(gitOAuthSignKey(root)), ws.MembershipID),
			// AWS profiles bridge (issue #998): the agent pulls the member's SSO profiles
			// into ~/.aws/config. Its own credential; a leak reads that non-secret list
			// and nothing else.
			"AF_AWS_PROFILES_TOKEN="+mintAWSProfilesToken(at(awsProfilesSignKey(root)), ws.MembershipID),
			// Google Cloud profiles bridge (ADR 0107 decision 1): the same pull for Settings →
			// Google Cloud, under a token of its own so neither bridge opens the other's list.
			"AF_GCP_PROFILES_TOKEN="+mintGCPProfilesToken(at(gcpProfilesSignKey(root)), ws.MembershipID),
			// Branch rules bridge (ADR 0103 decision 10): the agent polls its tenant's branch
			// naming rules. Its own credential; a leak reads those rules and nothing else.
			"AF_BRANCH_RULES_TOKEN="+mintBranchRulesToken(at(branchRulesSignKey(root)), ws.MembershipID),
			// Assistant facts bridge (ADR 0159 decision 5): the agent asks for what waits for its
			// member when it writes the summary of the morning. Its own credential; a leak reads
			// those facts and nothing else.
			assistfacts.EnvToken+"="+assistfacts.MintToken(at(assistfacts.SignKey(root)), ws.MembershipID),
			// Watch ingress bridge (ADR 0133 step 4): the agent registers the subjects it
			// wants poked about and creates tenant hooks. Its own credential; a leak does
			// that for this member and nothing else.
			"AF_WATCH_TOKEN="+watchingress.MintToken(at(watchingress.SignKey(root)), ws.MembershipID),
			// Credential policy bridge (ADR 0138 D12): the agent pulls its effective policy at
			// least every 30 s. Its own credential; a leak reads that policy and nothing else.
			routepolicysrv.EnvToken+"="+routepolicysrv.MintToken(at(routepolicysrv.SignKey(root)), ws.MembershipID),
			// Session limit bridge: the agent pulls the member's concurrent-session limit, to
			// judge the starts sessions make. Its own credential; a leak reads that number.
			sessionlimitsrv.EnvToken+"="+sessionlimitsrv.MintToken(at(sessionlimitsrv.SignKey(root)), ws.MembershipID))
		// The effective policy at start, so the Agent judges by it before its first pull.
		if m.store != nil {
			env = append(env, routepolicysrv.PolicyEnv(ctx, m.store, ws.TenantID)...)
		}
		// Provided model routes (ADR 0129 G3), only with AF_PROVIDED_ROUTES=1.
		env = append(env, providedRouteIssueEnv(root, at, ws.MembershipID)...)
		// Where the workspace reaches the CP by an internal address (ADR 0106 decision 8),
		// the Agent sends its requests there and keeps AF_CP_BASE_URL for links a person
		// opens. Only alongside the public base: the bridge tokens above are what make it
		// usable.
		if m.internalBaseURL != "" {
			env = append(env, "AF_CP_INTERNAL_URL="+m.internalBaseURL)
		}
	}
	return env
}

// shellIdentityEnv is the tenant and deployment a Workspace shell shows. The text is set by
// people and reaches a prompt, so it is cut down here as well as where it is printed; a value
// with nothing left is not sent.
func (m *manager) shellIdentityEnv(ctx context.Context, tenantSlug string) []string {
	deployment, consoleURL := shellIdentity(m.brand.get(ctx).label, m.publicBaseURL)
	var env []string
	for _, kv := range [][2]string{
		{runtime.EnvShellTenant, shellName(tenantSlug)},
		{runtime.EnvShellDeployment, deployment},
		{runtime.EnvShellConsoleURL, consoleURL},
	} {
		if kv[1] != "" {
			env = append(env, kv[0]+"="+kv[1])
		}
	}
	return env
}

// memFloorBytes is the smallest RAM a workspace may be sized to. An explicit per-user
// value below this is raised to it so a fat-finger can't starve a container into an
// unusable state; an unset value (0) is untouched and falls back to the default.
const memFloorBytes = 256 * mib

// resolveWorkspaceSize returns the three RESOLVED size axes for ws's NEXT container
// start — RAM (bytes), CPU (Fargate units, 1024 = 1 vCPU) and working disk (GiB).
// 0 on an axis means "use the runtime's deployment default", so an operator who never
// set a per-user value keeps exactly the behaviour they configured.
//
// A tenant_admin's per-user values are honored but clamped to the per-tenant caps
// (tenantLimits.MaxWorkspace*) and to the deployment hard ceilings (memMaxBytes,
// cpuMaxUnits, diskMaxGB; memory also to its floor) — so the shared host and the
// operator's bill stay protected regardless of what was entered. Best-effort: a store error falls back to the defaults rather than guessing.
//
// The axes are resolved together because they are read from the same two rows; the
// runtime factory then maps them per backend (docker --memory/--cpus, ECS task size +
// ephemeral storage). Fargate's valid (cpu, memory) pairs are enforced later by
// fargateSize, not here — this function is runtime-neutral (ADR 0044 decision 1).
func (m *manager) resolveWorkspaceSize(ctx context.Context, ws store.Workspace) (memBytes int64, cpuUnits, diskGB int) {
	ul, ok, err := m.store.GetUserLimit(ctx, ws.MembershipID)
	if err != nil || !ok {
		return 0, 0, 0
	}
	var lim tenantLimits
	if t, err := m.store.GetTenant(ctx, ws.TenantID); err == nil {
		lim = parseLimits(t.Limits)
	}
	if ul.MemLimit > 0 {
		memBytes = ul.MemLimit
		if lim.MaxWorkspaceMem > 0 && memBytes > lim.MaxWorkspaceMem {
			memBytes = lim.MaxWorkspaceMem
		}
		if m.memMaxBytes > 0 && memBytes > m.memMaxBytes {
			memBytes = m.memMaxBytes
		}
		if memBytes < memFloorBytes {
			memBytes = memFloorBytes
		}
	}
	if ul.CPULimit > 0 {
		cpuUnits = ul.CPULimit
		if lim.MaxWorkspaceCPU > 0 && cpuUnits > lim.MaxWorkspaceCPU {
			cpuUnits = lim.MaxWorkspaceCPU
		}
		if m.cpuMaxUnits > 0 && cpuUnits > m.cpuMaxUnits {
			cpuUnits = m.cpuMaxUnits
		}
	}
	if ul.DiskGB > 0 {
		diskGB = ul.DiskGB
		if lim.MaxWorkspaceDiskGB > 0 && diskGB > lim.MaxWorkspaceDiskGB {
			diskGB = lim.MaxWorkspaceDiskGB
		}
		if m.diskMaxGB > 0 && diskGB > m.diskMaxGB {
			diskGB = m.diskMaxGB
		}
	}
	return memBytes, cpuUnits, diskGB
}

// withResolvedSize returns ws with every axis the next container start depends on
// resolved onto it: memory, CPU, disk and machine class. Every path that builds a
// runtime for a start (or a resize) goes through it; resolving only the size axes
// leaves SlotClass empty, and ecs-ec2 then places the member on the deployment default
// class instead of the tenant's.
func (m *manager) withResolvedSize(ctx context.Context, ws store.Workspace) store.Workspace {
	ws, _ = m.withResolvedSizeSource(ctx, ws)
	return ws
}

// withResolvedSizeSource is withResolvedSize plus what chose the box: "boost" (later "auto"),
// or "" for the member's own setting. A Start resolves once with it and builds its runtime and
// its launch record from that one answer: resolved twice, a boost ending between the two would
// put an unboosted box under a "boost" record and charge its hours to the boost budget.
func (m *manager) withResolvedSizeSource(ctx context.Context, ws store.Workspace) (store.Workspace, string) {
	ws.MemBytes, ws.CPUUnits, ws.DiskGB = m.resolveWorkspaceSize(ctx, ws)
	ws.SlotClass, _ = m.resolveSlotClass(ctx, ws)
	// A live boost (and later the auto override) is laid over the stored choice here, so every
	// start and resize path sees it and the stored choice is never rewritten (ADR 0139).
	ns := m.overlaySizeOverrides(ctx, ws, ws.MemBytes, ws.SlotClass)
	ws.MemBytes, ws.SlotClass = ns.MemBytes, ns.SlotClass
	if ns.Source == "stored" {
		return ws, ""
	}
	return ws, ns.Source
}

// resolveSlotClass returns the machine class ws's NEXT container start lands on, and
// a note when the stored answer could not be honoured (docs/log/70 §70.4.3).
//
// The chain is user → tenant default → deployment default, and each candidate must be
// both DECLARED by the deployment and ALLOWED by the tenant. "" is returned on every
// runtime that has no classes, which is every runtime but ecs-ec2 and every ecs-ec2
// deployment that declared a single unnamed ladder — i.e. this is inert until an
// operator opts in, and nothing about an existing deployment changes.
//
// ⚠️ The note exists because there is nothing to clamp TO. An out-of-range memory
// value has a smaller version; a class that is not available has no "nearer" class,
// so the person silently runs somewhere they did not ask for. That is invisible until
// the bill arrives, which is why the substitution is reported rather than just done.
func (m *manager) resolveSlotClass(ctx context.Context, ws store.Workspace) (id, note string) {
	p := m.workspaceSizing()
	if len(p.SlotClasses) == 0 {
		return "", ""
	}
	declared := map[string]bool{}
	for _, c := range p.SlotClasses {
		declared[c.ID] = true
	}
	var lim tenantLimits
	if t, err := m.store.GetTenant(ctx, ws.TenantID); err == nil {
		lim = parseLimits(t.Limits)
	}
	ok := func(id string) bool {
		if id == "" || !declared[id] {
			return false
		}
		if len(lim.AllowedSlotClasses) == 0 {
			return true
		}
		return slices.Contains(lim.AllowedSlotClasses, id)
	}
	// The fallback the tenant lands on when the per-user value cannot be used: the
	// tenant's own default, else the deployment's, else the first class the tenant is
	// allowed at all. The last step matters — a super_admin can restrict a tenant to a
	// set that excludes the deployment default, and "no usable class" must not become
	// a failed Start.
	fallback := p.DefaultSlotClass
	if ok(lim.SlotClass) {
		fallback = lim.SlotClass
	} else if !ok(fallback) {
		fallback = ""
		for _, c := range p.SlotClasses {
			if ok(c.ID) {
				fallback = c.ID
				break
			}
		}
		if fallback == "" {
			fallback = p.DefaultSlotClass // the operator's list wins over a tenant restriction that leaves nothing
		}
	}
	ul, found, err := m.store.GetUserLimit(ctx, ws.MembershipID)
	if err != nil || !found || ul.SlotClass == "" {
		return fallback, ""
	}
	if ok(ul.SlotClass) {
		return ul.SlotClass, ""
	}
	return fallback, fmt.Sprintf("slot class %q is not available here; using %q", ul.SlotClass, fallback)
}

// resolveWorkspaceMemBytes is the memory axis alone, kept because the admin API and
// MCP echo the post-clamp memory value back to the caller.
func (m *manager) resolveWorkspaceMemBytes(ctx context.Context, ws store.Workspace) int64 {
	b, _, _ := m.resolveWorkspaceSize(ctx, ws)
	return b
}

// destroyWorkspaceByMembership is the irreversible half of ADR 0045 decision 13: it tears
// down the runtime's resources (home, and on the cloud adapters the ECS service, EFS
// access points, SSM secrets, EBS volume and any hibernation snapshot) and then removes
// the DB row. It returns the resources the adapter could NOT remove, for the audit log.
//
// Only reachable from an explicit administrator action. In particular it does NOT run on
// offboarding: removeMembership is a logical delete that keeps the home on purpose
// (docs/log/61 §61.10.6), and the automatic sweep hibernates rather than destroys.
//
// ⚠️ This cannot honour the deletion locks of ADR 0028. They live inside the home
// (~/.config/agent-fleet/), which is unreadable while the workspace is stopped — a
// structural consequence of where the locks are kept, not an omission. Callers must
// surface "this overrides deletion locks" in the UI.
//
// Order: runtime first, DB row last. The reverse would turn any runtime failure into an
// orphaned cloud resource with nothing in the database pointing at it — exactly the leak
// this operation exists to close. Every adapter's Destroy is idempotent, so the retry
// after a partial failure is safe.
func (m *manager) destroyWorkspaceByMembership(ctx context.Context, membershipID string) ([]string, error) {
	finish, err := m.beginDestroyWorkspace(ctx, membershipID, nil)
	if err != nil {
		return nil, err
	}
	return finish()
}

// startDestroyWorkspaceByMembership is destroyWorkspaceByMembership where the runtime's
// Destroy runs a task on the home and takes minutes (runtime.DestroyInBackground). The
// refusals answer the request; the teardown runs after it under the lease, and its outcome
// goes to the audit log as audit describes, by this process or, after a restart, by the
// reconciler (home_operation.go).
func (m *manager) startDestroyWorkspaceByMembership(ctx context.Context, membershipID string, audit store.HomeOpAudit) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), homeTaskBudget)
	finish, err := m.beginDestroyWorkspace(ctx, membershipID, &audit)
	if err != nil {
		cancel()
		return err
	}
	go func() {
		defer cancel()
		_, _ = finish()
	}()
	return nil
}

// beginDestroyWorkspace takes the lease and answers every refusal; finish tears down. audit
// set means in the background, as in beginCleanHome: the row's deletion and the outcome
// entry are then written together through the operation's record.
func (m *manager) beginDestroyWorkspace(ctx context.Context, membershipID string, audit *store.HomeOpAudit) (finish func() ([]string, error), err error) {
	background := audit != nil
	ws, ok, err := m.store.GetWorkspaceByMembership(ctx, membershipID)
	if err != nil || !ok {
		if err == nil && background {
			return func() ([]string, error) { m.writeHomeOpAudit(*audit, nil, nil); return nil, nil }, nil
		}
		return func() ([]string, error) { return nil, nil }, err
	}
	lock := m.startLockFor(ws.ID)
	lock.Lock()
	lease, err := wslease.Acquire(ctx, m.store, membershipID)
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	rt := m.runtimeFor(ws, noSecretKeys)
	releaseFence, err := m.acquireWorkspaceOperationFence(lease.Context(), ws.ID, rt)
	if err != nil {
		lease.Close()
		lock.Unlock()
		return nil, err
	}
	locked := true
	release := func() {
		releaseFence()
		lease.Close()
		if locked {
			lock.Unlock()
		}
	}
	if err := lease.Checkpoint(ctx); err != nil {
		release()
		return nil, err
	}
	var record *store.HomeOperation
	// A Destroy in the request (the golden pipeline's seed and probe) opens the record as
	// well wherever the home task runs: without one, a CP replaced between RunTask and its
	// answer leaves a pending marker no reconciler resolves and the workspace refused.
	if background || runtime.RunsHomeTask(rt) {
		if record, err = m.openHomeOperation(lease.Context(), ws, rt, store.HomeOpDestroy, "destroy", audit); err != nil {
			release()
			return nil, err
		}
		if err := runtime.HomeWipeBlocked(lease.Context(), rt); err != nil {
			m.dropHomeOperation(record)
			release()
			return nil, err
		}
	}
	if background {
		lock.Unlock()
		locked = false
	}
	return func() ([]string, error) {
		defer release()
		m.ssh().CloseAdmission(lease.Context(), ws) // before the runtime goes
		leftovers, err := runtime.DestroyRuntime(lease.Context(), rt)
		if record != nil {
			if m.finishHomeOperation(*record, err, leftovers) && err == nil {
				m.releaseHomeDEKAfterDestroy(membershipID, rt, lease)
			}
			return leftovers, err
		}
		if err == nil {
			if err = lease.Checkpoint(ctx); err == nil {
				if err = m.store.DeleteWorkspace(ctx, ws.ID); err == nil {
					m.evictMembershipCache(membershipID)
					m.releaseHomeDEKAfterDestroy(membershipID, rt, lease)
				}
			}
		}
		if background {
			m.writeHomeOpAudit(*audit, err, leftovers)
		}
		return leftovers, err
	}, nil
}

// writeHomeOpAudit writes the outcome of an administrator's background operation that has
// no record (a runtime that runs no home task, or no workspace to operate on).
func (m *manager) writeHomeOpAudit(audit store.HomeOpAudit, err error, leftovers []string) {
	ctx, cancel := context.WithTimeout(context.Background(), homeOpFinishTimeout)
	defer cancel()
	e := audit.Entry(err, leftovers)
	if err != nil {
		log.Printf("%s of %q failed in the background: %v", e.Action, e.Target, err)
	}
	if werr := m.store.InsertAudit(ctx, e); werr != nil {
		log.Printf("audit: %s on %q answered %d, but its outcome was not written: %s: %v",
			e.Action, e.Target, e.HTTPStatus, e.Detail, werr)
	}
}

// runtimePoolStatuser is implemented by the one adapter that has a POOL to report on.
// Everything else in the product is per-workspace, so there is nothing to show — and the
// admin UI hides the screen rather than showing an empty one.
type runtimePoolStatuser interface {
	PoolStatus(context.Context) (runtime.EC2PoolStatus, error)
}

// runtimeSlotTerminator is the write half of that screen: the pool reports a quarantined
// box, and this is what removes it. A separate interface from runtimePoolStatuser because
// reporting a pool and being able to delete a machine in it are different claims, and only
// one of them may be assumed from the other's presence.
type runtimeSlotTerminator interface {
	TerminateQuarantinedSlot(ctx context.Context, instanceID string) (reason string, err error)
}

// runtimeSlotForceStopper is the pool's "stop a wedged slot" action (#2449), a claim of its
// own for the reason runtimeSlotTerminator is.
type runtimeSlotForceStopper interface {
	ForceStopSlot(ctx context.Context, instanceID string, overrideHealthy bool) (runtime.SlotForceStop, error)
}

// forceStopSlot stops one wedged slot (it stays in service); ok=false on every runtime with no pool.
func (m *manager) forceStopSlot(ctx context.Context, instanceID string, overrideHealthy bool) (runtime.SlotForceStop, bool, error) {
	p, ok := m.rtFactory.(runtimeSlotForceStopper)
	if !ok {
		return runtime.SlotForceStop{}, false, nil
	}
	res, err := p.ForceStopSlot(ctx, instanceID, overrideHealthy)
	return res, true, err
}

// runtimeSlotReturner is the pool's "return a rung-L2 slot" action (#4019), a claim of its own
// for the reason runtimeSlotTerminator is.
type runtimeSlotReturner interface {
	ReturnQuarantinedSlot(ctx context.Context, instanceID, token string) (runtime.SlotReturn, error)
}

// returnQuarantinedSlot lifts one rung-L2 hold; ok=false on every runtime with no pool.
func (m *manager) returnQuarantinedSlot(ctx context.Context, instanceID, token string) (runtime.SlotReturn, bool, error) {
	p, ok := m.rtFactory.(runtimeSlotReturner)
	if !ok {
		return runtime.SlotReturn{}, false, nil
	}
	res, err := p.ReturnQuarantinedSlot(ctx, instanceID, token)
	return res, true, err
}

// runtimeSlotReserver marks a slot for replacement at its workspace's next Start (#1473).
type runtimeSlotReserver interface {
	ReserveSlotReplacement(ctx context.Context, instanceID string, reserve, onlyOutdated bool) (runtime.SlotReservation, error)
}

// reserveSlotReplacement sets or clears a slot's replacement reservation; ok=false on every
// runtime that has no pool.
func (m *manager) reserveSlotReplacement(ctx context.Context, instanceID string, reserve, onlyOutdated bool) (runtime.SlotReservation, bool, error) {
	p, ok := m.rtFactory.(runtimeSlotReserver)
	if !ok {
		return runtime.SlotReservation{}, false, nil
	}
	res, err := p.ReserveSlotReplacement(ctx, instanceID, reserve, onlyOutdated)
	return res, true, err
}

// hasSlotPool reports whether terminateQuarantinedSlot has anything to drive.
func (m *manager) hasSlotPool() bool {
	_, ok := m.rtFactory.(runtimeSlotTerminator)
	return ok
}

// terminateQuarantinedSlot removes one quarantined box on an operator's word, returning the
// quarantine reason so the caller can keep it in the audit log — the box is about to stop
// existing, and its tags with it. ok=false on every runtime that has no pool.
func (m *manager) terminateQuarantinedSlot(ctx context.Context, instanceID string) (string, bool, error) {
	p, ok := m.rtFactory.(runtimeSlotTerminator)
	if !ok {
		return "", false, nil
	}
	reason, err := p.TerminateQuarantinedSlot(ctx, instanceID)
	return reason, true, err
}

// poolStatus reports the EC2 slot pool, or ok=false on every other runtime profile.
func (m *manager) poolStatus(ctx context.Context) (runtime.EC2PoolStatus, bool, error) {
	p, ok := m.rtFactory.(runtimePoolStatuser)
	if !ok {
		return runtime.EC2PoolStatus{}, false, nil
	}
	st, err := p.PoolStatus(ctx)
	st.AutoBake = m.autoBakeGolden
	// Σ(tenant max_workspaces) against the cap. It belongs HERE rather than in the
	// adapter for the same reason AutoBake does: the adapter has no database (ADR 0012),
	// and this comparison is half quota rows and half deployment env. Only attached when
	// it says something — a budget that fits is not news, and the screen already shows
	// both numbers it is made of.
	if b, ok, e := m.poolBudget(ctx, "", 0); ok && e == nil && !b.OK() {
		st.Budget = &b
	}
	// With the baker switched off, "nothing is being baked" is not a phase of a bake —
	// it is the whole answer, and the pool being full is not what is stopping it. A
	// bake already in flight (an operator who switched it off mid-round) keeps its real
	// phase: those resources exist and somebody has to be told about them.
	if !st.AutoBake {
		for i := range st.Goldens {
			switch st.Goldens[i].Phase {
			case runtime.EC2BakePhaseIdle, runtime.EC2BakePhaseBlocked:
				st.Goldens[i].Phase, st.Goldens[i].SlotsInUse = runtime.EC2BakePhaseOff, 0
			}
		}
	}
	return st, true, err
}
