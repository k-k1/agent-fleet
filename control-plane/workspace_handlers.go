// workspace_handlers.go — backend-independent HTTP handlers for Workspace/Session.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/usagehistory"
)

// workspaceAPI is the handler set for the Workspace lifecycle and Session management. The
// resolution preamble comes from the embedded memberAuth (registration wraps it in
// withResolved). Session handlers end by passing the request through to the Agent, so it
// holds an agentProxyAPI, and it copies only autostart (the P3-9 on-demand start flag) from
// config — every other dependency is reachable through a.mgr.
type workspaceAPI struct {
	memberAuth
	proxy     agentProxyAPI
	autostart bool
}

const (
	workspaceLifecycleLease     = 30 * time.Second
	workspaceLifecycleHeartbeat = 10 * time.Second
)

type workspaceLifecycleLeaseGuard struct {
	store     store.Store
	owner     string
	token     string
	ttl       time.Duration
	ctx       context.Context
	cancel    context.CancelFunc
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	lost      atomic.Bool
}

func leaseTS(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00") }

func acquireWorkspaceLifecycleLease(ctx context.Context, st store.Store, owner string) (*workspaceLifecycleLeaseGuard, error) {
	return acquireWorkspaceLifecycleLeaseWithTiming(ctx, st, owner, workspaceLifecycleLease, workspaceLifecycleHeartbeat)
}

func acquireWorkspaceLifecycleLeaseWithTiming(ctx context.Context, st store.Store, owner string, ttl, heartbeat time.Duration) (*workspaceLifecycleLeaseGuard, error) {
	now := time.Now().UTC()
	token := store.NewID()
	ok, err := st.AcquireSessionShareOwnerLease(ctx, owner, token, leaseTS(now), leaseTS(now.Add(ttl)))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, store.ErrSessionShareOwnerBusy
	}
	opCtx, cancel := context.WithCancel(ctx)
	guard := &workspaceLifecycleLeaseGuard{store: st, owner: owner, token: token, ttl: ttl,
		ctx: opCtx, cancel: cancel, stop: make(chan struct{}), done: make(chan struct{})}
	go guard.heartbeat(heartbeat)
	return guard, nil
}

func (l *workspaceLifecycleLeaseGuard) heartbeat(interval time.Duration) {
	defer close(l.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			err := l.checkpoint(ctx)
			cancel()
			if err != nil {
				l.markLost()
				return
			}
		case <-l.stop:
			return
		case <-l.ctx.Done():
			return
		}
	}
}

func (l *workspaceLifecycleLeaseGuard) markLost() {
	l.lost.Store(true)
	l.cancel()
}

func (l *workspaceLifecycleLeaseGuard) checkpoint(ctx context.Context) error {
	if l.lost.Load() {
		return store.ErrSessionShareOwnerBusy
	}
	now := time.Now().UTC()
	ok, err := l.store.RenewSessionShareOwnerLease(ctx, l.owner, l.token, leaseTS(now), leaseTS(now.Add(l.ttl)))
	if err != nil || !ok {
		l.markLost()
		if err != nil {
			return err
		}
		return store.ErrSessionShareOwnerBusy
	}
	return nil
}

func (l *workspaceLifecycleLeaseGuard) Context() context.Context { return l.ctx }

func (l *workspaceLifecycleLeaseGuard) Close() {
	l.closeOnce.Do(func() {
		close(l.stop)
		<-l.done
		l.cancel()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = l.store.ReleaseSessionShareOwnerLease(ctx, l.owner, l.token)
	})
}

func workspaceLifecycleLeaseError(err error) *apiError {
	if errors.Is(err, store.ErrSessionShareOwnerBusy) {
		return &apiError{http.StatusConflict, "workspace_operation_in_progress", "an approved Agent or workspace operation is in progress"}
	}
	return internalErr(err)
}

// homeWipeUnsupportedErr refuses a member's Recreate or Clean home on a runtime that
// cannot reach the workspace home (home_wipe.go). Nothing has been stopped when it is
// sent, so the workspace is exactly as it was.
func homeWipeUnsupportedErr(op string) *apiError {
	return &apiError{http.StatusNotImplemented, errCodeHomeWipeUnsupported,
		op + " is not available on this deployment: its runtime cannot reach the workspace home"}
}

// homeWipeBlockedErr asks the runtime whether a member's wipe may run now, before anything
// is stopped (runtime.HomeWipeBlocked). Under the lifecycle lease no Start can begin, so
// the answer holds until the wipe is recorded.
func homeWipeBlockedErr(ctx context.Context, rt runtime.Runtime) *apiError {
	return homeWipeRefusal(runtime.HomeWipeBlocked(ctx, rt))
}

// homeWipeRefusal maps what refused a member's wipe to its answer.
func homeWipeRefusal(err error) *apiError {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, runtime.ErrHomeWipeWhileStarting):
		return &apiError{http.StatusConflict, errCodeHomeWipeWhileStarting, err.Error()}
	case errors.Is(err, runtime.ErrHomeTaskInFlight):
		return &apiError{http.StatusConflict, errCodeHomeOperationInProgress, err.Error()}
	default:
		return internalErr(err)
	}
}

func newWorkspaceAPI(m *manager, autostart bool) workspaceAPI {
	return workspaceAPI{memberAuth{m}, newAgentProxyAPI(m), autostart}
}

// --- HTTP handlers ---

// whoami reports how the AuthGateway resolved this request, plus the raw
// gateway headers — used to verify the funnel -> oauth2-proxy -> Caddy -> CP
// chain actually delivers the authenticated email. In dev mode resolved_user is
// the fixed id, but the email/sanitized fields still show what proxy mode would
// pick, so the chain can be verified without flipping AUTH globally.
// No resolution preamble (pure header echo), so it registers unwrapped.
func (a workspaceAPI) whoami(w http.ResponseWriter, r *http.Request) {
	email := r.Header.Get(a.mgr.emailHeader)
	ops := a.mgr.homeOperations()
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_mode":          a.mgr.authMode,
		"resolved_user":      a.mgr.resolveUser(r),
		"email_header":       a.mgr.emailHeader,
		"email":              email,
		"sanitized_user":     sanitizeUser(email),
		"x_forwarded_user":   r.Header.Get("X-Forwarded-User"),
		"preferred_username": r.Header.Get("X-Forwarded-Preferred-Username"),
		// Deployment capability flag: whether the CP scheduler goroutine is running
		// (AF_SCHEDULER_INTERVAL > 0). The Console hides the schedules rail section when
		// it is off, since no schedule can ever fire on this deployment (docs/log/38).
		"scheduler_enabled": schedulerRunning,
		// Deployment capability flags for the operations that remove part of a home
		// (internal/runtime/home_wipe.go). The Console offers a member's Recreate and
		// Clean home, an administrator's Clean home, and the backup deletion only where
		// they are true: on the other runtimes the CP refuses them, and a button whose
		// every press is refused is worse than no button.
		"home_wipe":    ops.Wipe,
		"home_erase":   ops.Erase,
		"home_backups": ops.Backups,
	})
}

// workspacePayload composes the GET /api/workspace body. Shared by the REST
// handler and the /api/events push channel so both emit the identical shape.
//
// state is looked up by the caller and passed in: an events tick needs the same state on
// the stats side as well, and ecs-ec2's State() is a real AWS call, so it is taken once per
// tick (docs/log/63 §63.9).
func (a workspaceAPI) workspacePayload(ctx context.Context, res *resolved, state string) map[string]any {
	rt := res.rt
	m := map[string]any{"name": rt.Name(), "state": state}
	// Live boot-install phase for the "starting" dialog (native rootfs only —
	// docs/log/35 §35.9-9). State() now says "starting" for that window too, but only
	// bootPhase can say WHAT is taking minutes (which CLI is being downloaded), which is
	// the difference between a progress dialog and a silent spinner. Only the native
	// runtime implements it; a non-empty value means a boot is in progress.
	if bp, ok := rt.(interface{ BootPhase() string }); ok {
		if phase := bp.BootPhase(); phase != "" {
			m["bootPhase"] = phase
		}
	}
	// Backend drift: the container is running older code than a fresh start would
	// use (workspace_stale.go). The Console turns this into the WS-bar "restart required"
	// badge and into the extra line of the update toast. Bridge tokens rotated since the
	// container started (bridge_epoch.go) count as drift too: the running container holds dead
	// tokens until it is restarted. Only meaningful while running —
	// a stopped workspace picks up the new image on its next start anyway — and only
	// emitted when true, so the payload keeps its usual shape.
	if m["state"] == "running" && (workspaceStale(ctx, rt) || a.mgr.bridgeTokensStale(ctx, res.ws.MembershipID)) {
		m["stale"] = true
	}
	// The runtime says running but the Agent has not answered for minutes and a probe
	// confirms it (agent_liveness.go). Emitted only when true. The Console tells the member
	// the workspace is not responding and to stop and start it.
	// Called for every state: a non-running one is what resets the check's clock.
	if a.mgr != nil && a.mgr.store != nil && a.mgr.checkAgentSilent(ctx, res.ws, rt, state) {
		m["agentSilent"] = true
	}
	// The runtime offers no browser features at all (runtime/browser_support.go). Sent in
	// every state, so the Console can hide its browser entry points before a start rather
	// than offer a pane that fails. Absent on every runtime that has them.
	if why := runtime.BrowserUnavailable(rt); why != "" {
		m["browserUnavailable"] = why
	}
	// Where this runtime serves the user guide from when that is not the image's fixed path
	// (native without a rootfs stages it under the data dir, and the agent refuses any other
	// path). Emitted only then, so every other runtime keeps the Console's fixed path. It is
	// the owner's own data dir: native is single-user (AUTH=dev) and the payload is theirs.
	if dr, ok := rt.(interface{ DocsRoot() string }); ok {
		if root := dr.DocsRoot(); root != "" {
			m["docsRoot"] = root
		}
	}
	// An administrator has reserved the slot this workspace's home is on for replacement
	// (ecs-ec2, #1473): the next start moves it to a new slot and takes longer. Emitted only
	// when true. Not while starting: that start is already the one doing the move.
	if m["state"] != "starting" && slotReplacePending(ctx, rt) {
		m["slotReplace"] = true
	}
	// Why a background Recreate or Clean home left this workspace stopped (memberHomeWipe):
	// the member's request was answered `starting` minutes ago, so this is the only place
	// the failure can still reach them. Read from the row, not from memory: the task takes
	// minutes, and a CP restarted in between (a deploy) would otherwise show a stopped
	// workspace with no reason. Asked only where a wipe can fail in the background, so the
	// other runtimes' event ticks gain no query; CurrentAutoStop reads nothing while running
	// or starting.
	if a.mgr == nil || a.mgr.store == nil || !runtime.HomeWipeInBackground(rt) {
		return m
	}
	if as := store.CurrentAutoStop(ctx, a.mgr.store, res.ws.MembershipID, state); as != nil && as.Kind == autoStopHomeWipe {
		m["homeWipeFailed"] = as.Phase
	}
	return m
}

// autoStopHomeWipe is the workspace_auto_stop kind of a background Recreate or Clean home
// that left the workspace stopped. That row already means "the CP stopped this workspace
// and here is why", is shown to the tenant admins, and is deleted by the next start
// (ClearWorkspaceAutoStop before it, SetWorkspaceState("running") after it).
const autoStopHomeWipe = "home-wipe-failed"

// recordHomeWipeFailure keeps why a background wipe left ws stopped. Its own context: the
// lease's may already be cancelled, which is often why the wipe failed.
func (a workspaceAPI) recordHomeWipeFailure(wsID, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rec := store.WorkspaceAutoStop{Kind: autoStopHomeWipe, Phase: why, StoppedAt: store.NowTS()}
	if err := a.mgr.store.SetWorkspaceAutoStop(ctx, wsID, rec); err != nil {
		log.Printf("record the home wipe failure of ws %s: %v", wsID, err)
	}
}

// slotReplaceRuntime is the optional half of Runtime that knows whether the next Start moves
// the workspace to a new slot (ecs-ec2's replacement reservation, #1473).
type slotReplaceRuntime interface {
	SlotReplacePending(ctx context.Context) bool
}

func slotReplacePending(ctx context.Context, rt runtime.Runtime) bool {
	sr, ok := rt.(slotReplaceRuntime)
	return ok && sr.SlotReplacePending(ctx)
}

func (a workspaceAPI) get(w http.ResponseWriter, r *http.Request, res *resolved) {
	ctx := r.Context()
	writeJSON(w, http.StatusOK, a.workspacePayload(ctx, res, res.rt.State(ctx)))
}

func (a workspaceAPI) start(w http.ResponseWriter, r *http.Request, res *resolved) {
	a.startResolved(w, r, res)
}

// recreate tears the container down and starts a fresh one from
// the current image — a clean rebuild (pick up a new build / clear a wedged
// container). Login (a separate CLAUDE_CONFIG_DIR mount) and connections (the
// encrypted store under ~/.config) persist; the cloned working copies under
// ~/repos are wiped (the user accepts losing them, incl. uncommitted work) and
// running sessions are lost — so the Console guards this behind a warning dialog.
//
// The adapter removes ~/repos where the home actually is (home_wipe.go). A runtime that
// cannot reach it is refused before anything is stopped, rather than restarted and told
// its working copies are gone.
func (a workspaceAPI) recreate(w http.ResponseWriter, r *http.Request, res *resolved) {
	a.memberHomeWipe(w, r, res, "recreate", runtime.HomeWipeRepos)
}

// cleanHome tears the container down, wipes the whole home EXCEPT auth/connection
// state (the homeKeep keep-list: logins, git/agent connections), and starts a fresh
// one from the current image. A deeper reset than recreate, which deletes only
// ~/repos: use this when something under home *outside* ~/repos is wedged — a broken
// ~/.local claude install, corrupt caches, a bad dotfile. Login and connections
// survive; everything else in home (repos, ~/.local, ~/.cache, ~/.gradle, dotfiles)
// is wiped and re-seeded by the entrypoint on start. Same self-serve member action
// as recreate — the Console guards it behind its own warning dialog. (The admin
// "clean home" action removes the same set but leaves the container stopped — see
// manager.cleanHomeByMembership; here we start back up so the member lands in a working,
// freshly-seeded environment.) As with recreate, a runtime that cannot reach the home is
// refused before anything is stopped.
func (a workspaceAPI) cleanHome(w http.ResponseWriter, r *http.Request, res *resolved) {
	a.memberHomeWipe(w, r, res, "clean-home", runtime.HomeWipeClean)
}

// memberHomeWipe is the body of both: stop, remove what, start. Everything runs under the
// local start lock, the lifecycle lease and the operation fence, so neither another
// process nor another CP replica can enter mid-teardown.
//
// Where the wipe is a Fargate task (ecs, runtime.HomeWipeInBackground) it takes minutes:
// the refusals and the stop answer the request, which then reports `starting`, and the
// wipe and the start follow in the background under the same lease. The Console keeps
// polling and sees `starting` with the "home: clearing" phase until the workspace is up.
// A failure there leaves the workspace stopped, with the reason in the next workspace
// payload (homeWipeFailed) because no request is left to carry it.
func (a workspaceAPI) memberHomeWipe(w http.ResponseWriter, r *http.Request, res *resolved, op string, what runtime.HomeWipe) {
	if !runtime.CanWipeHome(res.rt) {
		writeAPIErr(w, homeWipeUnsupportedErr(op))
		return
	}
	background := runtime.HomeWipeInBackground(res.rt)
	leaseCtx, cancel := r.Context(), context.CancelFunc(func() {})
	if background {
		// The lease has to outlive this request: it is what keeps a start or another
		// operation out until the background half has finished.
		leaseCtx, cancel = context.WithTimeout(context.WithoutCancel(r.Context()), homeTaskBudget)
	}
	lock := a.mgr.startLockFor(res.ws.ID)
	lock.Lock()
	lease, err := acquireWorkspaceLifecycleLease(leaseCtx, a.mgr.store, res.mv.MembershipID)
	if err != nil {
		lock.Unlock()
		cancel()
		writeAPIErr(w, workspaceLifecycleLeaseError(err))
		return
	}
	releaseFence, err := a.mgr.acquireWorkspaceOperationFence(lease.Context(), res.ws.ID, res.rt)
	if err != nil {
		lease.Close()
		lock.Unlock()
		cancel()
		writeAPIErr(w, workspaceLifecycleLeaseError(err))
		return
	}
	unqueue := func() {}
	release := func() {
		unqueue()
		releaseFence()
		lease.Close()
		cancel()
	}
	// The record goes first, before anything is stopped: from here on a CP restart leaves
	// an operation the reconciler finishes rather than one nobody remembers.
	var record *store.HomeOperation
	if background {
		if record, err = a.mgr.openHomeOperation(lease.Context(), res.ws, res.rt, store.HomeOpMemberWipe, what, nil); err != nil {
			release()
			lock.Unlock()
			writeAPIErr(w, homeWipeRefusal(err))
			return
		}
	}
	if aerr := a.memberHomeWipeStop(r, res, lease, op, background, &unqueue); aerr != nil {
		a.mgr.dropHomeOperation(record)
		release()
		lock.Unlock()
		writeAPIErr(w, aerr)
		return
	}
	if !background {
		defer lock.Unlock()
		defer release()
		if aerr := a.memberHomeWipeFinish(r.Context(), res, lease, what, unqueue, nil); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"name": res.rt.Name(), "state": res.rt.State(r.Context())})
		return
	}
	// The local lock is not held across minutes: a start or a stop that comes in meanwhile
	// takes it, finds the lease held and is refused, instead of hanging until the end.
	lock.Unlock()
	go func() {
		defer release()
		aerr := a.memberHomeWipeFinish(lease.Context(), res, lease, what, unqueue, record, lock)
		if aerr != nil {
			log.Printf("%s: background wipe of ws %s failed: %s", op, res.ws.ID, aerr.message)
			a.recordHomeWipeFailure(res.ws.ID, aerr.message)
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"name": res.rt.Name(), "state": "starting"})
}

// memberHomeWipeStop is everything that can still refuse: the lease, the runtime's gate,
// and the stop. In the background the workspace is marked as clearing BEFORE the stop, so
// the Console never reads `stopped` in between and offers Start.
func (a workspaceAPI) memberHomeWipeStop(r *http.Request, res *resolved, lease *workspaceLifecycleLeaseGuard, op string, background bool, unqueue *func()) *apiError {
	if err := lease.checkpoint(r.Context()); err != nil {
		return workspaceLifecycleLeaseError(err)
	}
	if aerr := homeWipeBlockedErr(lease.Context(), res.rt); aerr != nil {
		return aerr
	}
	if background {
		*unqueue = runtime.QueueHomeWipe(res.rt)
	}
	// Stop tolerates "does not exist yet" and the like (best-effort), but abort when the
	// workspace is still alive — deleting under a live bind-mount leaves it inconsistent.
	// "starting" (container up, Agent not answering yet) counts as alive: it is running
	// and can write to home. The clearing mark is dropped first, or it would read as
	// "starting" itself.
	if err := a.mgr.stopRecorded(lease.Context(), res.ws, res.rt, true); err != nil {
		(*unqueue)()
		if runtime.WorkspaceAlive(res.rt.State(r.Context())) {
			log.Printf("%s: stop failed for ws %s (still running, aborting wipe): %v", op, res.ws.ID, err)
			return &apiError{http.StatusInternalServerError, "stop_failed", "could not stop the workspace; " + op + " aborted"}
		}
		if background {
			*unqueue = runtime.QueueHomeWipe(res.rt)
		}
	}
	if err := lease.checkpoint(r.Context()); err != nil {
		return workspaceLifecycleLeaseError(err)
	}
	return nil
}

// memberHomeWipeFinish removes what from the stopped workspace's home and starts it again.
// lock, when given, is taken for the start: the background half no longer holds it.
//
// With a record (home_operation.go) what follows the wipe is the record's, exactly as the
// reconciler would apply it (finishMemberWipe): the failure, or the start, is written
// through it, and an outcome still unknown is left to the reconciler. Nothing is returned
// for the caller to record.
func (a workspaceAPI) memberHomeWipeFinish(ctx context.Context, res *resolved, lease *workspaceLifecycleLeaseGuard, what runtime.HomeWipe, unqueue func(), record *store.HomeOperation, lock ...*sync.Mutex) *apiError {
	err := a.mgr.wipeHome(lease.Context(), res.ws, res.rt, what)
	if record != nil {
		// The clearing mark reads as `starting`, which Start would take for a launch
		// already under way.
		unqueue()
		a.mgr.finishMemberWipe(lease, *record, err)
		return nil
	}
	if err != nil {
		if leaseErr := lease.checkpoint(ctx); leaseErr != nil {
			return workspaceLifecycleLeaseError(leaseErr)
		}
		if errors.Is(err, runtime.ErrHomeTaskInFlight) {
			return &apiError{http.StatusConflict, errCodeHomeOperationInProgress, err.Error()}
		}
		return internalErr(err)
	}
	if err := lease.checkpoint(ctx); err != nil {
		return workspaceLifecycleLeaseError(err)
	}
	// The clearing mark reads as `starting`, which Start takes for a launch already under
	// way; it goes before the start, and the start replaces it with the real one.
	unqueue()
	for _, l := range lock {
		l.Lock()
		defer l.Unlock()
	}
	return a.ensureWorkspaceStartedRTLocked(lease.Context(), res, res.rt, lease)
}

// ensureWorkspaceStarted brings a stopped workspace up, enforcing the same
// max_workspaces quota as a manual start (docs/16 P3-4; 0/unset = unlimited,
// counted authoritatively via docker). No-op if already running. Shared by the
// explicit start/recreate handlers and P3-9 auto-start.
func (a workspaceAPI) ensureWorkspaceStarted(ctx context.Context, res *resolved) *apiError {
	return a.ensureWorkspaceStartedRT(ctx, res, res.rt)
}

// ensureWorkspaceReady is ensureWorkspaceStarted for the callers that immediately need
// the AGENT, not merely a running container: session create / fork / start, carried
// answers, the SSM node lookup. All of them proxy to the workspace in the very next
// line, and Start deliberately no longer guarantees reachability (Runtime port doc) —
// a cold boot can still be installing when it returns.
//
// So this is where the waiting lives now, and it is bounded twice over:
//   - agentReadyWait (55s by default) keeps the response inside the ingress idle timeout;
//     blocking past it does not deliver a slower success, it delivers a 504.
//   - past that we answer 409 workspace_starting — a code the Console already renders as
//     "starting up" and a caller can retry — instead of a 500 whose body was the raw
//     "agent did not become healthy within 15s". The boot keeps going either way.
func (a workspaceAPI) ensureWorkspaceReady(ctx context.Context, res *resolved) *apiError {
	// Fix the deadline ONCE, at the entrance. Start itself waits out its own synchronous
	// grace period, and not counting that makes "wait for the start + wait for
	// reachability" exceed the ingress limit, taking the response with it.
	deadline := time.Now().Add(runtime.AgentReadyWait())
	if aerr := a.ensureWorkspaceStarted(ctx, res); aerr != nil {
		return aerr
	}
	if res.rt.State(ctx) == "running" {
		return nil // Already answering (the starting mark is gone); not even a probe is needed.
	}
	if remaining := time.Until(deadline); remaining > 0 {
		err := runtime.WaitAgentHealthy(ctx, res.rt.Endpoint(), remaining)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return internalErr(err)
		}
	}
	return &apiError{http.StatusConflict, "workspace_starting",
		"workspace is still starting — try again in a moment"}
}

// ensureWorkspaceStartedUnattended is ensureWorkspaceStarted for a start nobody is
// watching (the scheduler's wake): the container comes up with unattendedStartEnv, so
// the entrypoint keeps the installed agent CLI versions instead of pulling @latest
// before the agent can listen. Falls back to the normal path if the override runtime
// cannot be built — a start with self-update is better than no start at all.
func (a workspaceAPI) ensureWorkspaceStartedUnattended(ctx context.Context, res *resolved) *apiError {
	return a.ensureWorkspaceStartedUnattendedIf(ctx, res, nil)
}

func (a workspaceAPI) ensureWorkspaceStartedUnattendedIf(ctx context.Context, res *resolved, allowed func(context.Context) *apiError) *apiError {
	rt, err := a.mgr.runtimeForUnattended(ctx, res)
	if err != nil {
		log.Printf("unattended runtime for ws %s: %v (falling back to normal start)", res.ws.ID, err)
		return a.ensureWorkspaceStartedRTIf(ctx, res, res.rt, allowed)
	}
	return a.ensureWorkspaceStartedRTIf(ctx, res, rt, allowed, runtime.UnattendedStartEnv)
}

// ensureWorkspaceStartedRT is the shared body, parameterized by the runtime that drives
// this particular start (they differ only in the container env they would apply).
// Serialized per workspace locally (startLockFor) and across CP replicas (owner
// lease): the state check and Start form a check-then-act that explicit starts,
// auto-starts and scheduler wake must not interleave.
func (a workspaceAPI) ensureWorkspaceStartedRT(ctx context.Context, res *resolved, rt runtime.Runtime, extraEnv ...string) *apiError {
	return a.ensureWorkspaceStartedRTIf(ctx, res, rt, nil, extraEnv...)
}

func (a workspaceAPI) ensureWorkspaceStartedRTIf(ctx context.Context, res *resolved, rt runtime.Runtime, allowed func(context.Context) *apiError, extraEnv ...string) *apiError {
	return a.withWorkspaceLifecycle(ctx, res, rt, func(ctx context.Context, lease *workspaceLifecycleLeaseGuard) *apiError {
		if allowed != nil {
			if aerr := allowed(ctx); aerr != nil {
				return aerr
			}
		}
		return a.ensureWorkspaceStartedRTLocked(ctx, res, rt, lease, extraEnv...)
	})
}

func (a workspaceAPI) withWorkspaceLifecycle(ctx context.Context, res *resolved, rt runtime.Runtime, op func(context.Context, *workspaceLifecycleLeaseGuard) *apiError) *apiError {
	lock := a.mgr.startLockFor(res.ws.ID)
	lock.Lock()
	defer lock.Unlock()
	lease, err := acquireWorkspaceLifecycleLease(ctx, a.mgr.store, res.mv.MembershipID)
	if err != nil {
		return workspaceLifecycleLeaseError(err)
	}
	defer lease.Close()
	releaseFence, err := a.mgr.acquireWorkspaceOperationFence(lease.Context(), res.ws.ID, rt)
	if err != nil {
		return workspaceLifecycleLeaseError(err)
	}
	defer releaseFence()
	return op(lease.Context(), lease)
}

func (a workspaceAPI) ensureWorkspaceStartedRTLocked(ctx context.Context, res *resolved, rt runtime.Runtime, lease *workspaceLifecycleLeaseGuard, extraEnv ...string) *apiError {
	if err := lease.checkpoint(ctx); err != nil {
		return workspaceLifecycleLeaseError(err)
	}
	// A reaper may have crashed after committing its stop intent but before
	// Runtime.Stop. This explicit lifecycle operation owns the replacement DB
	// lease and host fence, so reconcile the orphan even when State is running
	// and Start would otherwise return early.
	if err := a.mgr.store.ClearWorkspaceIdleStop(ctx, res.ws.ID); err != nil {
		return internalErr(err)
	}
	switch rt.State(ctx) {
	case "running":
		// Start is skipped here, and with it the address record a CP exit between the
		// container launch and that record left undone.
		if h, ok := rt.(runtime.AgentAddrHealer); ok {
			h.HealAgentAddr(ctx)
		}
		return nil
	case "starting":
		// A launch is already converging (ECS cold pull can take minutes). Calling
		// Start again would double-drive the service (fresh task def + forced
		// deployment), so return and let the poller observe the transition.
		return nil
	}
	// An unfinished operation on the home (home_operation.go) is the reconciler's to
	// finish; a start in between would run the workspace on a home its task is removing.
	if aerr := a.mgr.homeOperationOpenErr(ctx, res.ws, rt); aerr != nil {
		return aerr
	}
	t, err := a.mgr.store.GetTenant(ctx, res.ws.TenantID)
	if err != nil {
		return internalErr(err)
	}
	if lim := parseLimits(t.Limits); lim.MaxWorkspaces > 0 {
		n, err := a.mgr.countRunningInTenant(ctx, res.ws.TenantID)
		if err != nil {
			return internalErr(err)
		}
		if n >= lim.MaxWorkspaces {
			return &apiError{http.StatusTooManyRequests, "quota_workspaces",
				fmt.Sprintf("tenant workspace limit reached (%d)", lim.MaxWorkspaces)}
		}
	}
	// Stage the user guide into <dataDir>/docs so the container's agents can answer
	// environment questions from the authoritative documentation. Everyone receives the
	// same tree (ADR 0064); the developer tree is not baked into the CP image at all,
	// so no container ever holds the decision records or the frozen work journals.
	// Best-effort: a failure just means no docs mount, never a failed start.
	//
	// Only for the adapters that then MOUNT that directory. On ECS nothing would ever
	// read it (the task has no path into the CP's filesystem), so staging there would
	// just copy megabytes onto the CP's disk for nobody; that container pulls the same
	// tree over /internal/docs instead (docs_bridge.go).
	if _, mounts := rt.(runtime.DocsMounter); mounts {
		if err := stageWorkspaceDocs(a.mgr.rootedDataDir(res.ws)); err != nil {
			log.Printf("stage workspace docs (ws=%s): %v", res.ws.ID, err)
		}
	}
	if err := lease.checkpoint(ctx); err != nil {
		return workspaceLifecycleLeaseError(err)
	}
	// docs/log/81 §4: fix this container run's preview slug BEFORE the container is
	// created and start with a runtime that carries the URL in its env. In the other
	// order, an app that learns its own public URL from the env (Next.js NEXTAUTH_URL /
	// AUTH_URL / metadataBase) ends up in the "the URL is up but the app has the wrong
	// idea of where it lives" state. Where preview is disabled for the deployment, or no
	// slug could be prepared, use rt as-is — not getting a preview is no reason to block
	// the start.
	//
	// The credential-store keys are resolved here, for this start, and a failure fails it.
	// The runtime handed in may be a memo built long ago, holding keys a since-disabled KMS
	// key would no longer open; starting it would defeat the fail-closed rule in dek.go.
	// The bridge epoch this start's tokens are minted under (issue #3452), read BEFORE the env
	// is built: a rotation in between leaves the marker older than the env, which at worst asks
	// for one unneeded restart, never hides a needed one.
	startEpoch, startEpochOK := a.mgr.bridgeEpoch(ctx, res.ws.MembershipID)
	keys, home, err := a.mgr.resolveStartKeys(ctx, res.ws, res.ident.UserKey)
	if err != nil {
		return internalErr(fmt.Errorf("credential-store keys for ws %s: %w", res.ws.ID, err))
	}
	var homeStart string
	if home != nil {
		if homeStart, err = newHomeKeyStart(); err != nil {
			return internalErr(err)
		}
		extraEnv = append(append([]string(nil), extraEnv...), homeKeyStartEnv+"="+homeStart)
	}
	// The box is resolved ONCE for this start: the launch record and every runtime built below
	// take it from this answer, so a boost ending mid-start cannot leave them disagreeing.
	sized, override := a.mgr.withResolvedSizeSource(ctx, res.ws)
	startRes := *res
	startRes.ws = sized
	// The launch is recorded before Start and its id handed to the container, so the Agent's
	// minutes carry it (usage_history.go). The id is minted here, the runtime that starts is
	// built with it, and the record is read off that runtime below. Where the runtime names no
	// box there is no history.
	var launchID string
	if _, ok := usageHistoryRuntime(rt); ok {
		launchID = newLaunchID()
		extraEnv = append(append([]string(nil), extraEnv...), usagehistory.LaunchEnv+"="+launchID)
	}
	// Workspace SSH: this start's incarnation, recorded before the container is built with it.
	// Not when the runtime is up or coming up already: Start is then a no-op and the container
	// keeps the incarnation it was started with, which a new record would stop matching.
	var incarnation string
	if !a.mgr.sshRelayServed() {
		// nothing is asked of the runtime for SSH where SSH is not served
	} else if st := rt.State(ctx); st != "running" && st != "starting" {
		var env string
		if env, incarnation = a.mgr.openSSHIncarnation(ctx, res.ws); env != "" {
			extraEnv = append(append([]string(nil), extraEnv...), env)
		}
	}
	if armed := a.mgr.armPreviewForStart(ctx, &startRes, keys, extraEnv); armed != nil {
		rt = armed
	} else if fresh := a.mgr.refreshGitTokenForStart(ctx, &startRes, keys, extraEnv); fresh != nil {
		rt = fresh // armPreviewForStart built its env just now; this covers the other starts
	} else if a.mgr.rtFactory != nil {
		// Rebuilt for this start, keys or not: the memo's env was fixed when it was built,
		// and what the deployment switches at runtime (the dev IdP's env) must be read now.
		rt = a.mgr.runtimeFor(sized, keys, append(a.mgr.workspaceExtraEnv(ctx, sized), extraEnv...)...)
	}
	if launchID != "" && !a.mgr.recordLaunch(ctx, res.ws, rt, override, launchID) {
		launchID = "" // unrecorded: the Agent's minutes under this id are dropped, as before
	}
	// The previous automatic stop stops describing this workspace once a new launch is
	// attempted, whether or not it succeeds: a Start that fails (secrets, home, launch)
	// would otherwise read as the old deadline stop to the tenant admin.
	if err := a.mgr.store.ClearWorkspaceAutoStop(ctx, res.ws.ID); err != nil {
		log.Printf("clear auto-stop (ws=%s): %v", res.ws.ID, err)
	}
	if err := rt.Start(ctx); err != nil {
		a.mgr.closeSSHIncarnationIf(ctx, res.ws, incarnation) // no container came of this incarnation
		a.mgr.endLaunchFailed(ctx, res.ws.MembershipID, launchID)
		if errors.Is(err, runtime.ErrHomeTaskInFlight) {
			return &apiError{http.StatusConflict, errCodeHomeOperationInProgress, err.Error()}
		}
		return internalErr(err)
	}
	if err := lease.checkpoint(ctx); err != nil {
		// Before the start is aborted: the context here may be cancelled already, which the close
		// does not depend on.
		a.mgr.closeSSHIncarnationIf(ctx, res.ws, incarnation)
		if f, ok := rt.(runtime.StartFencer); ok {
			abortCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = f.AbortUncommittedStart(abortCtx)
			cancel()
		}
		a.mgr.endLaunchFailed(ctx, res.ws.MembershipID, launchID)
		return workspaceLifecycleLeaseError(err)
	}
	if f, ok := rt.(runtime.StartFencer); ok {
		f.CommitStart()
	}
	// The MCP call counters are on home too, on every runtime.
	go a.mgr.pullMCPCallsAfterStart(res.ws, rt)
	if incarnation != "" {
		go a.mgr.recordSSHHostKeyAfterStart(res.ws, rt, incarnation)
	}
	if launchID != "" {
		// The previous launches' minutes are still on home: fetch them once this container's
		// Agent answers, filed under their own launch ids.
		go a.mgr.pullUsageAfterStart(res.ws.MembershipID, rt)
	}
	if home != nil {
		go a.mgr.watchHomeDEK(rt, *home, homeStart)
	}
	if startEpochOK {
		if err := a.mgr.store.SetBridgeEpochStarted(ctx, res.ws.MembershipID, startEpoch); err != nil {
			log.Printf("record bridge epoch (ws=%s): %v", res.ws.ID, err)
		}
	}
	_ = a.mgr.store.SetWorkspaceState(ctx, res.ws.ID, "running")
	// A start IS activity: reset the in-memory idle clock too (SetWorkspaceState
	// already bumped DB last_active_at). Without this the reaper could stop the
	// freshly-started workspace on its next sweep off a stale in-memory lastSeen
	// (P3-9; see reaper.idleBase).
	_ = a.mgr.touchWorkspace(ctx, res.ws.ID)
	return nil
}

// startResolved starts the container (with quota) and writes the JSON result.
// Shared by the explicit start and recreate handlers. The reported state is the
// live one, not a hardcoded "running" — on ECS a successful Start can leave the
// service still "starting" (cold image pull), which the Console keeps polling.
func (a workspaceAPI) startResolved(w http.ResponseWriter, r *http.Request, res *resolved) {
	if aerr := a.ensureWorkspaceStarted(r.Context(), res); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": res.rt.Name(), "state": res.rt.State(r.Context())})
}

func (a workspaceAPI) stop(w http.ResponseWriter, r *http.Request, res *resolved) {
	// Serialize with starts/recreates and owner-approved shared operations. Once a
	// stop wins this lock, no shared operation may pass a stale running check;
	// once an approved operation wins it, stop waits for its durable outcome.
	lock := a.mgr.startLockFor(res.ws.ID)
	lock.Lock()
	defer lock.Unlock()
	lease, err := acquireWorkspaceLifecycleLease(r.Context(), a.mgr.store, res.mv.MembershipID)
	if err != nil {
		writeAPIErr(w, workspaceLifecycleLeaseError(err))
		return
	}
	defer lease.Close()
	releaseFence, err := a.mgr.acquireWorkspaceOperationFence(lease.Context(), res.ws.ID, res.rt)
	if err != nil {
		writeAPIErr(w, workspaceLifecycleLeaseError(err))
		return
	}
	defer releaseFence()
	if err := lease.checkpoint(r.Context()); err != nil {
		writeAPIErr(w, workspaceLifecycleLeaseError(err))
		return
	}
	if err := a.mgr.stopExplicitlyRecorded(lease.Context(), res.ws, res.rt); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if err := lease.checkpoint(r.Context()); err != nil {
		writeAPIErr(w, workspaceLifecycleLeaseError(err))
		return
	}
	_ = a.mgr.store.SetWorkspaceState(r.Context(), res.ws.ID, "stopped")
	writeJSON(w, http.StatusOK, map[string]any{"name": res.rt.Name(), "state": "stopped"})
}

// planReviewerWire is one plan file → reviewer session link of sessionWire.PlanReviewers.
type planReviewerWire struct {
	Path     string `json:"path"`
	Reviewer string `json:"reviewer"`
	// Auto: the automatic re-review loop of this link (the Agent's session.PlanAuto). Relayed
	// whole; absent = never set.
	Auto *planAutoWire `json:"auto,omitempty"`
}

// planAutoWire mirrors the Agent's session.PlanAuto field for field, so a value the Control
// Plane does not know about is not silently dropped on the way to the Console.
type planAutoWire struct {
	Enabled   bool   `json:"enabled"`
	Max       int    `json:"max"`
	Round     int    `json:"round"`
	Verdict   string `json:"verdict,omitempty"`
	VerdictAt string `json:"verdictAt,omitempty"`
	Plan      string `json:"plan,omitempty"`
	Stop      string `json:"stop,omitempty"`
	Gen       int    `json:"gen,omitempty"`
	Inflight  bool   `json:"inflight,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
}

// sessionPlaceWire mirrors the Agent's session.Place field for field (kind repo, worktree, space,
// home or other; id the folder under ~/repos or ~/spaces; parent a worktree's main working copy),
// so a key the Control Plane does not copy is not silently dropped on the way to the Console.
type sessionPlaceWire struct {
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Parent string `json:"parent,omitempty"`
}

// storePlace and wirePlace convert between the relay's place and the mirror row's.
func storePlace(p *sessionPlaceWire) *store.SessionPlace {
	if p == nil {
		return nil
	}
	return &store.SessionPlace{Kind: p.Kind, ID: p.ID, Parent: p.Parent}
}

func wirePlace(p *store.SessionPlace) *sessionPlaceWire {
	if p == nil {
		return nil
	}
	return &sessionPlaceWire{Kind: p.Kind, ID: p.ID, Parent: p.Parent}
}

// sessionWire is the session shape exchanged with the Agent and the Console. The
// CP mirrors it into the DB so it can be re-served while the container is down.
type sessionWire struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Driver (docs/log/27 P1.5): "managed" = a paneless session driven by the shared
	// runtime. This struct is a relay that decodes the Agent response and re-emits it, so
	// any field absent here is silently dropped — without this one the Console's
	// isManagedSession stays false forever and the managed UI never starts. The DB mirror
	// (re-serving while stopped) has no column for it, so a stopped session displays as
	// tui and returns to the right driver on the first poll after it resumes.
	Driver string `json:"driver,omitempty"`
	// Route is the session's explicit model route selection (ADR 0128), as the Agent reports it;
	// absent for a session with none. Same relay caveat as the fields around it, and the DB
	// mirror has no column, so it is known only from a live Agent answer: a scheduled fire to an
	// existing session reads it there.
	Route *agentroutes.Selection `json:"route,omitempty"`
	// LaunchRoute is what the session was launched on (ADR 0138 D11): the route its create
	// resolved to and the binding of the credential behind it, as the Agent recorded it. Absent
	// for a session created before the record existed. Same relay caveat as Route.
	LaunchRoute *agentroutes.Launch `json:"launchRoute,omitempty"`
	Dir         string              `json:"dir"`
	// Subdir: the folder BENEATH Dir the agent actually runs in ("" = Dir itself).
	// Same relay caveat as the fields around it — absent here, the Console never sees
	// which folder a session was launched in. The DB mirror has no column for it, so it is
	// absent while stopped.
	Subdir string `json:"subdir,omitempty"`
	Repo   string `json:"repo"`
	// Space: the space folder the session runs in (ADR 0142). Same relay caveat as its
	// neighbours: absent here, the Console files a space session under the repository that
	// happens to share its folder name. A pointer because a live Agent states "" when the
	// directory now resolves outside every space, which must reach the Console apart from
	// absent. No DB-mirror column, and the mirror fallback does not derive it from Place: a
	// space reported while stopped sends the Console asking a stopped Agent for space names,
	// and the live value follows the directory's current root, which the stored place does not.
	// The stopped list carries Place for the Console to group by instead (and no `space`).
	Space *string `json:"space,omitempty"`
	// SpaceFromRoot: the Agent judged Space on the root the session's process entered at launch,
	// so the Console reads it as where the process is, not as a guess from the stored place.
	// Same relay caveat as Space: dropped here, a running row's stale stored place keeps it in
	// the old space's busy mark and delete list. Absent while stopped (no DB-mirror column).
	SpaceFromRoot bool `json:"spaceFromRoot,omitempty"`
	// Place: where the session runs (repository, worktree, space or home), as the Agent stored it
	// once at create (#5219); absent for a session created before that. Same relay caveat as its
	// neighbours. Mirrored in the nullable session.place column, so a stopped Workspace's list
	// still tells a space from the repository that shares its folder name.
	Place         *sessionPlaceWire `json:"place,omitempty"`
	WorkingCopyID string            `json:"workingCopyId,omitempty"`
	// SSM: the non-secret target of an SSM session (ADR 0142 decision 10). Same relay caveat as
	// its neighbours: absent here, the Terminal view cannot group SSM sessions by machine. No
	// DB-mirror column; a stopped Workspace's list carries none.
	SSM *sessionSSMTarget `json:"ssm,omitempty"`
	// Title: the user-supplied display title, which the Console's displayName prefers above
	// everything else. Dropping it in the relay barely shows for claude kinds (title is
	// baked into label too) — only shell/ssm, which use no label, fall back to a wrong
	// display name. The DB mirror (re-serving while stopped) has no column for it.
	Title string `json:"title,omitempty"`
	// Terminal display facts are live-only and have no DB mirror columns.
	TermTitle      string `json:"termTitle,omitempty"`
	CurrentCommand string `json:"currentCommand,omitempty"`
	CurrentPath    string `json:"currentPath,omitempty"`
	LastUsedAt     string `json:"lastUsedAt,omitempty"`
	LastOutputAt   string `json:"lastOutputAt,omitempty"`
	// TitleSetBy: who last set Title — "user" (the Console's rename dialog), "parent" (the
	// session that spawned this one, rename_child_session) or absent for the title a create
	// carried (ADR 0073 decision 4). Same relay caveat as its neighbours: absent here it is
	// silently dropped and the Console can never tell a name its user typed from one a parent
	// wrote. No DB-mirror column — it describes a title whose writers both need the Agent
	// running, and a stale copy would claim authorship for a rename that has since changed.
	TitleSetBy string `json:"titleSetBy,omitempty"`
	// PlanReviewers: which session reviewed each plan file this session wrote (the Agent's
	// Meta.PlanReviewers), so "Review again" is offered on every device. Same relay caveat as
	// its neighbours. A pointer: absent = an Agent that predates the field (the Console then
	// trusts its local cache), [] = the Agent knows the field and holds no link. No DB-mirror column: the link is only
	// useful with the Agent up (the reviewer has to take a message).
	PlanReviewers *[]planReviewerWire `json:"planReviewers,omitempty"`
	Display       string              `json:"display"` // human-readable name from the Agent (title → label → repo@time)
	// Color: terminal background hue (hex; SSM sessions carry their host color).
	// Dropped in the relay, an SSM session's background always arrives through the CP as
	// the default colour. The DB mirror has no column for it, so it is absent while stopped.
	Color   string `json:"color,omitempty"`
	Label   string `json:"label"`
	Started string `json:"started"`
	// StoppedAt: when the Agent first saw the session stopped (RFC3339), "" while live or for a
	// session stopped before the Agent stamped it. Relayed live and mirrored in session.stopped_at,
	// so a stopped Workspace's list still tells the Console's Active view how recent a stop is.
	// Same relay caveat as its neighbours: absent here it is silently dropped.
	StoppedAt string `json:"stoppedAt,omitempty"`
	CreatedAt string `json:"createdAt"`
	RemoteUrl string `json:"remoteUrl"`
	State     string `json:"state"`
	Alive     bool   `json:"alive"`
	Resumable bool   `json:"resumable"`
	// Locked is the user's deletion lock. sessionWire decode→re-emits the Agent
	// response for both GET /api/sessions and SSE, so omitting this field makes a
	// successfully saved lock immediately disappear from the Console.
	Locked   bool `json:"locked,omitempty"`
	Archived bool `json:"archived,omitempty"`
	// BackgroundBusy passes through the Agent's "idle but a run_in_background task is
	// still running" flag so the Console can badge it. Not persisted to the DB mirror
	// (a stopped workspace has no live background work).
	BackgroundBusy bool `json:"backgroundBusy"`
	// BackgroundBusyReason passes through WHAT is running ("process" | "subagent" |
	// "shell"), which only picks the badge's wording. Dropping it here would not hide the
	// badge, just silently pin every session to the generic "running in background" wording.
	BackgroundBusyReason string `json:"backgroundBusyReason,omitempty"`
	// BackgroundSince / BackgroundAgeSec pass through when the current background-busy period
	// began (RFC3339) and its age on the Agent's clock, the value the reaper compares with
	// background_hold_max. Dropped here, a dev server's wrapper shell holds the Workspace
	// forever (#2338). Not persisted to the DB mirror.
	BackgroundSince  string `json:"backgroundSince,omitempty"`
	BackgroundAgeSec int    `json:"backgroundAgeSec,omitempty"`
	// ProgressAt passes through the Agent's last sign of progress for a busy row (RFC3339).
	// Dropped here, the reaper never sees it and a frozen "working" row holds the Workspace
	// forever. Not persisted to the DB mirror (a stopped workspace has no busy row).
	ProgressAt string `json:"progressAt,omitempty"`
	// ProgressAgeSec is the Agent-computed age of ProgressAt, the value the reaper compares
	// with its threshold (the CP's clock may disagree with the Workspace's). Dropped here,
	// nothing ever lapses.
	ProgressAgeSec int `json:"progressAgeSec,omitempty"`
	// StateSince passes through when the row's busy state began (RFC3339, approximate: the
	// Agent's first observation or its status file). Dropped here, the admin forecast cannot say
	// how long a session has been holding the Workspace. Not persisted to the DB mirror.
	StateSince string `json:"stateSince,omitempty"`
	// RateLimitResumeAt and StoppedLimit pass through the Agent's current limit observation.
	// Stopped workspace lists omit historical limits. The queue can use a mirrored stopped
	// limit to veto a stale clear report.
	RateLimitResumeAt string `json:"rateLimitResumeAt,omitempty"`
	StoppedLimit      string `json:"stoppedLimit,omitempty"`
	// ForkAtTerminal passes through whether a Terminal session can fork from a past message.
	// Dropped here, the Console never offers "fork from here" on an opencode 2 Terminal session.
	// No DB-mirror column: it describes a running pane's route.
	ForkAtTerminal bool `json:"forkAtTerminal,omitempty"`
	// AuthOkAt passes through when the agent's current login was written (RFC3339, claude
	// only). Dropped, an error block in the mirror goes on offering "re-authenticate" for a
	// failure the user already dealt with, and the Console cannot tell a fixed login failure
	// from a live one. No DB-mirror column: it describes the credentials in a RUNNING
	// workspace, and a stale copy would claim a login is current when nothing has been read.
	AuthOkAt string `json:"authOkAt,omitempty"`
	// Context: claude's remaining context (the source data for ContextBar). The shape is
	// owned by the Agent and the Console (chat view) and the CP does not interpret it, so
	// it is relayed as RawMessage. Dropped in the relay, ContextBar never appears through
	// the CP.
	Context json.RawMessage `json:"context,omitempty"`
	// Branch/worktree metadata passed through from the Agent (this struct decodes the
	// Agent's /sessions response and is re-emitted to the Console, so any field absent
	// here is silently dropped). Drives the branch-drift badge and the worktree branch-
	// rename menu. omitempty so the DB-mirror path (stopped workspace) omits them.
	Branch        string `json:"branch,omitempty"`
	CurrentBranch string `json:"currentBranch,omitempty"`
	BranchDrift   bool   `json:"branchDrift,omitempty"`
	Worktree      bool   `json:"worktree,omitempty"`
	// Exit cause of a STOPPED session (docs/log/26): "oom" | "killed" | "crashed"; empty
	// after a clean or deliberate stop. ExitCode is the pane's raw wait status (137 = OOM
	// SIGKILL), ExitSignal the derived signal number. Dropped in the relay, the docs/log/26
	// exit chip (OOM / crash) never shows through the CP. The DB mirror has no column, so
	// it is absent while stopped — an accepted trade-off, since only stopped sessions have
	// an exit and the chip therefore disappears while the Agent is down.
	// NOTE: the Agent wire also carries tmux ("claude_"+name), which the Console does not
	// use and could derive; it is deliberately not relayed. When adding a field to the
	// Agent-side wire (Session in internal/session), remember that forgetting it here is a
	// silent drop.
	ExitReason string `json:"exitReason,omitempty"`
	ExitCode   int    `json:"exitCode,omitempty"`
	ExitSignal int    `json:"exitSignal,omitempty"`
	// KeepAwakeUntil: the deadline until which the user declared this session protected
	// from idle auto-stop (RFC3339, docs/log/75). Absent here it is silently dropped and
	// the pin never reaches the reaper — "I pinned it and it stopped anyway". No DB-mirror
	// column: a stopped Workspace has no running job to protect (the Agent declares it
	// again the next time it wakes).
	KeepAwakeUntil string `json:"keepAwakeUntil,omitempty"`
	// StopAfterTurnAt: the session is armed to stop itself at the end of the turn it is
	// running (docs/log/85). Missing here it is silently dropped, and the row would give no
	// sign that the session is about to fold itself away — the arm is usually set from
	// inside the conversation, so the badge is the only place a user who is not reading the
	// transcript can see it, or cancel it. No DB-mirror column: a stopped session has no
	// turn to end, and every fold consumes the arm.
	StopAfterTurnAt string `json:"stopAfterTurnAt,omitempty"`
	// SpendCapUSD / SpendCapHitAt: the session's spend budget and when it was crossed
	// (#1054) — the budget dialog's value and the row's "paused: budget" badge. No DB-mirror
	// column: the budget is the Agent's (it is what enforces it), and a stopped Workspace's
	// rows simply show no badge until the Agent answers again.
	SpendCapUSD   float64 `json:"spendCapUsd,omitempty"`
	SpendCapHitAt string  `json:"spendCapHitAt,omitempty"`
	// Carried is the kind of interaction that was waiting for an answer when the session
	// was folded away (docs/log/75 §75.6.5). A gap in the relay is a silent drop, so it is
	// needed in BOTH this struct and the DB mirror: while running the list is built from
	// this Agent-supplied value, while stopped from the column baked in by ReplaceSessions.
	// With only one of the two, the badge lies by vanishing the moment the Workspace stops.
	Carried string `json:"carried,omitempty"`
	// CarriedLive is the kind of a carried interaction still there on a LIVE row: the session
	// was started again without answering it. It is only read (a message queue's run stays
	// open on it, ADR 0137 section 6), never mirrored: Carried above is the stopped-only badge.
	CarriedLive string `json:"carriedLive,omitempty"`
	// HandoffPending: the last successor's first prompt the session proposed has not been
	// launched. Missing here it is silently dropped, and the row goes back to the plain
	// "waiting for input" chip — which is the whole problem the flag exists for, since the
	// proposal is a card in the mirror and raises no notification. No DB-mirror column: the
	// proposals live in the Workspace's home, so while it is stopped there is nothing to read
	// them from and no launch can happen anyway.
	HandoffPending bool `json:"handoffPending,omitempty"`
	// LastSay: the opening line of the agent's newest utterance, already folded to one line
	// and capped by the Agent (ADR 0078 decision 12). Absent here it is silently dropped and
	// every card in the sessions overview loses the line — the whole feature, with the
	// Console's type check and its tests both silent about it, because the field is optional
	// and those tests build their Session objects by hand. No DB-mirror column: the text is
	// read out of the live transcript, so while the Workspace is stopped there is nothing to
	// read it from, and a stale copy would age silently on a card that offers no other clue
	// to how old it is.
	LastSay string `json:"lastSay,omitempty"`
	// LastAnswerAt / LastAnswerModel: when the agent's newest completed answer was recorded
	// and which model wrote it, the age and model the overview card shows beside LastSay.
	// Absent here they are silently dropped and the card loses both while the line beside
	// them keeps working. SelectedModel: the model the session is set to run, the card's
	// labelled fallback until an answer records its own. No DB-mirror columns, for the same
	// reason as lastSay: they are read out of the live store, and the offline Workspace
	// catalog stays free of anything the agent said.
	LastAnswerAt    string `json:"lastAnswerAt,omitempty"`
	LastAnswerModel string `json:"lastAnswerModel,omitempty"`
	SelectedModel   string `json:"selectedModel,omitempty"`
	// TokenSpends: each recent reply's newly-consumed tokens, the trend the overview card
	// draws beside its context gauge (ADR 0078 decision 13). Relayed as the plain number
	// series it is; absent here it is silently dropped and every card loses its sparkline
	// while the gauge beside it keeps working — the kind of half-working display that reads
	// as "this session has no token history" rather than as a missing field. No DB-mirror
	// column, for the same reason as lastSay: it is read out of the live transcript.
	TokenSpends []int `json:"tokenSpends,omitempty"`
	// PR: the GitHub pull request of the branch the session works on, with its state and CI
	// rollup (#1062). Relayed as raw JSON, like Context: the CP reads nothing in it. Absent here
	// it is silently dropped and no row shows a PR. No DB-mirror column: the Agent reads it from
	// a cache it keeps in memory, so while the Workspace is stopped there is nothing current to
	// show, and an old "open" left on a stopped row would outlive the merge that ended it.
	PR json.RawMessage `json:"pr,omitempty"`
	// Ports: the TCP ports the session's own processes listen on, each a link into the browser
	// pane (#1062). Absent here, every row loses them. No DB-mirror column: a port is only real
	// while the session runs.
	Ports []int `json:"ports,omitempty"`
	// Links: the work items and PRs the session is linked to (#3134). Relayed as raw JSON while
	// the Agent answers; absent here, every row loses its links. The DB mirror keeps them in
	// session_work_link (store.SessionLinksFromJSON), so a stopped Workspace's rows still show them.
	Links json.RawMessage `json:"links,omitempty"`
	// OriginSession: the session this one came from (ADR 0073). The left rail derives its
	// whole worktree hierarchy and its family colours from this one key (docs/log/94), and
	// it is the only link there is — a worktree's folder and branch carry a random slug.
	// Absent here it is silently dropped, every family collapses to size 1, and NOTHING of
	// that display appears; because the Console declares it optional, the type check never
	// complains either. The DB mirror keeps it, so the stopped list carries the lineage too.
	OriginSession string `json:"originSession,omitempty"`
	// ScheduleID: the schedule that started a session of origin "schedule". Absent here the
	// Schedules view cannot group scheduled sessions under their schedule. The DB mirror keeps
	// it, so the stopped list carries it too.
	ScheduleID string `json:"scheduleId,omitempty"`
	// QueueCategoryID: the message-queue category whose delivery started a session of origin
	// "queue". Absent here the Auto-run view files a run whose delivery has left its history
	// window under "Other runs". The DB mirror keeps it, so the stopped list carries it too.
	QueueCategoryID string `json:"queueCategoryId,omitempty"`
	// Origin: who raised the session (ADR 0073) — "session" marks a child another session
	// spawned, the one thing originSession cannot say (a fork or a launched handoff proposal
	// carries a lineage too). The Console's "don't notify when a child session is waiting for
	// input" setting reads it; absent here that setting silently does nothing.
	Origin string `json:"origin,omitempty"`
	// InboxOrigin: the inbox item a session was launched from and its sender (ADR 0111
	// decision 3). Filled from the CP's own record (applyInboxOrigins), never relayed from the
	// workspace; the Console's provenance badge reads it.
	InboxOrigin json.RawMessage `json:"inboxOrigin,omitempty"`
	// GeneratedImages / GeneratedImagesPath: how many images this session has generated and
	// the folder holding them, browse-root relative (ADR 0080 decision 8). They are what the
	// Console's "Generated images (N)" entry turns on, so a gap here does not degrade the
	// display — the entry never appears at all, on every session, for ever. Nothing else in
	// the stack would say so: the Console declares both optional and its own tests build
	// Session objects by hand, on the far side of this relay. No DB-mirror column: the gallery
	// reads the folder through the Agent's file API, so an entry offered while the Workspace
	// is stopped could only open a pane that cannot load.
	GeneratedImages     int    `json:"generatedImages,omitempty"`
	GeneratedImagesPath string `json:"generatedImagesPath,omitempty"`
	// Studio: the image studio this session is bound to (ADR 0100 decision 2). The Console
	// sends a studio session to the studio pane instead of the mirror, so a gap here opens
	// the same conversation in two panes that overwrite each other's draft and echo. It has a
	// DB-mirror column: which studio a session belongs to does not change while the
	// Workspace is stopped, and the pane has to route correctly on the first paint.
	Studio string `json:"studio,omitempty"`
	// InitialPromptState: how far the create's initial prompt got — pending / delivered /
	// failed / unknown (ADR 0100 decision 2). The studio pane offers a resend on it, and never
	// while it is pending. No DB-mirror column: a delivery only happens in a running
	// Workspace, and the Agent turns a pending it can no longer finish into unknown on start.
	InitialPromptState string `json:"initialPromptState,omitempty"`
	// InitialPromptReason: why a failed initial prompt failed, when the Agent knows
	// ("auth_expired": the Claude login has expired). The Console toasts it once, on seeing the
	// state move from pending to failed. No DB-mirror column, like the state.
	InitialPromptReason string `json:"initialPromptReason,omitempty"`
	// InitialPromptDetail narrows the reason ("model_load_failed" under "prompt_left_in_box":
	// the held text stayed because Copilot's model load failed). Dropped here, the Console falls
	// back to the reason's own line. No DB-mirror column, like the reason.
	InitialPromptDetail string `json:"initialPromptDetail,omitempty"`
	// Moving / MovedTo: the session this one is being moved to, or was moved to (ADR 0115
	// decision 11.7). Dropped here, a moved source's row cannot say where the conversation
	// went or offer "resume here anyway", and a pending move offers neither retry nor cancel.
	Moving  string `json:"moving,omitempty"`
	MovedTo string `json:"movedTo,omitempty"`
	// Retired: the Agent's retire mark is set, so an automatic start of this session is refused
	// (session_retired). Dropped here, the Schedules rail cannot warn that a schedule aimed at
	// the session will not resume it. No DB-mirror column: the badge is only read from a
	// Workspace that answers.
	Retired bool `json:"retired,omitempty"`
	// QueueReplaces preserves the earlier names of a queue node after its move.
	QueueReplaces  []string `json:"queueReplaces,omitempty"`
	QueueSuccessor string   `json:"queueSuccessor,omitempty"`
	// QueueDelivery is the ID of the queue launch this root owns. Reconciliation uses it when
	// the Agent cannot say what became of a create (memo_delivery.go). QueueReplaces recovers the
	// launch name if the root moved.
	// Dropped here, a create whose answer was lost is closed as unknown although its session
	// exists. No DB-mirror column: that lookup only happens with the Agent answering.
	QueueDelivery string `json:"queueDelivery,omitempty"`
	// InputNotDelivered: the Agent settled a session (hook-less kinds, opencode Terminal) to idle
	// because the input of its last turn never reached the CLI (status.PersistInputNotDelivered). Dropped here, the row
	// reads as an ordinary idle with an unsent prompt in the composer. No DB-mirror column: the
	// flag is only true for a live session, and the Agent clears it on resend or the next turn.
	InputNotDelivered bool `json:"inputNotDelivered,omitempty"`
	// Wakers is what would start the session again or put input into it while it waits (ADR 0137
	// section 6), as the Agent reports it, omitted when it holds nothing. WakersUnknown says the
	// Agent could not read its watch state, which is not the same as holding nothing. Only an
	// Agent that sends the envelope's queueReport says either, so an absent Wakers means "nothing"
	// only when that marker came with it (agentSessionsEnvelope.QueueReport). Dropped here, a
	// delivery would close under a session a watch can still wake. No DB-mirror column: the queue
	// keeps what it last read with the delivery instead (store MemoDelivery.HeldBy).
	Wakers        *sessionWakers `json:"wakers,omitempty"`
	WakersUnknown bool           `json:"wakersUnknown,omitempty"`
	// PendingPeers is the peer messages still on their way to the session, as the Agent reports
	// it, omitted when none are. A queue run is not closed while one is in transit to a member of
	// its tree (treePeerInTransit, #5270). An older Agent never sends it, which reads as none: the rule
	// such a workspace had before. No DB-mirror column, like Wakers.
	PendingPeers *sessionPendingPeers `json:"pendingPeers,omitempty"`
	// QueueTurn is how the first turn of the session's queue delivery ended, on the row of a
	// session that has QueueDelivery. The delivery keeps a copy when it first appears. No
	// DB-mirror column: the copy on the delivery is what survives a stop.
	QueueTurn *sessionQueueTurn `json:"queueTurn,omitempty"`
	// LastTurnStartAt is when the session's latest turn started (RFC 3339, the Agent's clock), ""
	// when none was seen. A hand-back (defer_queue_item) is dropped when a turn of the delivery's
	// tree started after the call. No DB-mirror column: only a running Agent's report applies one.
	LastTurnStartAt string `json:"lastTurnStartAt,omitempty"`
	// LastTurnRanFromAt is when the Agent's host first recorded that turn, on a start recorded
	// late, "" otherwise. The hand-back check reads it in place of LastTurnStartAt. No DB-mirror
	// column, like it.
	LastTurnRanFromAt string `json:"lastTurnRanFromAt,omitempty"`
	// LastTurnEndAt is when the session's newest turn ended (RFC 3339, the Agent's clock), "" while
	// mid-turn or when no end was seen. No DB-mirror column.
	LastTurnEndAt     string `json:"lastTurnEndAt,omitempty"`
	LastTurnEndReason string `json:"lastTurnEndReason,omitempty"`
	// TurnEndReadAt is, for a kind whose turn end the Agent polls (agy, copilot, cursor, kiro), the
	// instant (RFC 3339, the Agent's clock) it began to read this row: the session was idle then,
	// after the end of its own latest turn. "" when the Agent only inferred that end, for the other
	// kinds, and from an older Agent. No DB-mirror column.
	TurnEndReadAt string `json:"turnEndReadAt,omitempty"`
}

// sessionWakers is the Agent's count of the subscriptions a session owns that can start it: the
// ones with a due time (Timers) and the rest (Watches).
type sessionWakers struct {
	Watches int `json:"watches"`
	Timers  int `json:"timers"`
	// Listed is the Agent's count of what the member's watch list shows; nil from an older Agent.
	Listed *int `json:"listed,omitempty"`
	// Holders names the subscriptions counted above; nil from an older Agent.
	Holders []sessionWakerHolder `json:"holders,omitempty"`
}

// sessionPendingPeers mirrors the Agent's session.PendingPeers: how many peer messages to the
// session have not reached it, and the queue time of the newest (RFC 3339, the Agent's clock).
type sessionPendingPeers struct {
	Count    int    `json:"count"`
	NewestAt string `json:"newestAt"`
}

// sessionWakerHolder is one subscription counted in sessionWakers (id and source).
type sessionWakerHolder struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Builtin bool   `json:"builtin,omitempty"`
	Timer   bool   `json:"timer,omitempty"`
}

// sessionSSMTarget mirrors the Agent's session.SSMTarget.
type sessionSSMTarget struct {
	Target    string `json:"target"`
	Region    string `json:"region,omitempty"`
	AccountID string `json:"accountId,omitempty"`
	Profile   string `json:"profile,omitempty"`
	Document  string `json:"document,omitempty"`
}

// sessionQueueTurn is the end of a queue delivery's first turn. Outcome is clean, turn-failed or
// turn-aborted and empty for a kind that records no reason. EndedAt is RFC 3339.
type sessionQueueTurn struct {
	Outcome string `json:"outcome"`
	Ms      int64  `json:"ms"`
	EndedAt string `json:"endedAt"`
}

// sessionRows turns the Agent's session list into DB mirror rows. Every writer of the
// mirror goes through it: ReplaceSessions swaps the whole set, so a writer that leaves
// out Carried, Studio or Links erases them for the next reader (the stopped-workspace list).
func sessionRows(list []sessionWire) []store.SessionRow {
	rows := make([]store.SessionRow, 0, len(list))
	moveTargets := make(map[string]bool)
	for _, s := range list {
		if s.MovedTo != "" {
			moveTargets[s.MovedTo] = true
		}
	}
	for _, s := range list {
		state := "stopped"
		if s.Alive {
			state = "running"
		}
		rows = append(rows, store.SessionRow{
			Name: s.Name, Kind: s.Kind, Dir: s.Dir, Repo: s.Repo,
			Label: s.Label, CreatedAt: s.CreatedAt, State: state, StoppedAt: stoppedAtOf(s),
			Carried: s.Carried, Studio: s.Studio,
			Origin: s.Origin, OriginSession: s.OriginSession, ScheduleID: s.ScheduleID, QueueCategoryID: s.QueueCategoryID,
			Move: store.SessionMove{Moving: s.Moving, MovedTo: s.MovedTo, QueueReplaces: s.QueueReplaces, QueueSuccessor: s.QueueSuccessor,
				PromptPending: s.InitialPromptState == "pending" && (len(s.QueueReplaces) != 0 || moveTargets[s.Name]),
				StoppedLimit:  s.StoppedLimit},
			Place: storePlace(s.Place),
			Links: store.SessionLinksFromJSON(s.Links),
		})
	}
	return rows
}

// stoppedAtOf is the instant to mirror for s: only a stopped row has one, so a session that was
// revived keeps no stale stop in the mirror.
func stoppedAtOf(s sessionWire) string {
	if s.Alive {
		return ""
	}
	return s.StoppedAt
}

func fmtStarted(createdAt string) string {
	if t, err := time.Parse(time.RFC3339, createdAt); err == nil {
		return t.Local().Format("01/02 15:04")
	}
	return ""
}

// sessionsPayload composes the GET /api/sessions body. While the Workspace runs
// the Agent is authoritative: fetch its list and mirror it into the DB. While it
// is stopped (or the Agent is briefly unreachable) serve the last mirrored list
// from the DB — as stopped — so the user still sees, and can resume, their
// sessions. Shared by the REST handler and the /api/events push channel.
func (a workspaceAPI) sessionsPayload(ctx context.Context, res *resolved) map[string]any {
	return map[string]any{"sessions": a.applyInboxOrigins(ctx, res.mv, a.sessionsShared(ctx, res))}
}

// sessionsShared is sessionsPayload before the per-member part: the list every member of the
// workspace sees, from the Agent (mirrored into the DB) or, failing that, from the DB mirror. It
// reads nothing of res.mv, so the events hub builds it once per tick for all subscribers.
func (a workspaceAPI) sessionsShared(ctx context.Context, res *resolved) []sessionWire {
	if res.rt.State(ctx) == "running" {
		if env, readStart, err := a.mgr.agentSessionsShared(ctx, res.rt); err == nil {
			list := env.Sessions
			_ = a.mgr.mirrorSessions(ctx, res.ws.ID, readStart, list)
			return list
		}
		// Agent unreachable (e.g. mid-start): fall through to the DB mirror.
	}
	rows, err := a.mgr.store.ListSessions(ctx, res.ws.ID)
	if err != nil {
		rows = nil
	}
	// Links are an extra on a stopped list: when they cannot be read the rows are still served.
	links, err := a.mgr.store.ListSessionLinks(ctx, res.ws.ID)
	if err != nil {
		log.Printf("sessions: mirrored links (%s): %v", res.ws.ID, err)
	}
	out := make([]sessionWire, 0, len(rows))
	for _, r0 := range rows {
		row := sessionWire{
			Name: r0.Name, Kind: r0.Kind, Dir: r0.Dir, Repo: r0.Repo, Label: r0.Label,
			Started: fmtStarted(r0.CreatedAt), CreatedAt: r0.CreatedAt, Alive: false, StoppedAt: r0.StoppedAt,
			// Where it runs: without it the Console files a space session under a same-named
			// repository while the Workspace is stopped.
			Place: wirePlace(r0.Place),
			// Surface "something is still waiting for an answer" even while the
			// workspace is stopped (docs/log/75 §75.6.5).
			Carried: r0.Carried,
			// Which studio a session belongs to decides which pane opens it.
			Studio: r0.Studio,
			// Who raised it: the Console classifies runs (auto-run views vs. Sessions list) by these.
			Origin: r0.Origin, OriginSession: r0.OriginSession, ScheduleID: r0.ScheduleID, QueueCategoryID: r0.QueueCategoryID,
			// Which items it is on: the Console's rows and item details read them while stopped too.
			Links: store.SessionLinksJSON(links[r0.Name]),
			// Container is down: we can't check the dir, so assume resumable; the
			// Agent re-checks and refuses on actual attach if the dir is gone.
			Resumable: true,
		}
		row.applyMirrorMove(r0.Move)
		out = append(out, row)
	}
	return out
}

func (s *sessionWire) applyMirrorMove(m store.SessionMove) {
	s.Moving, s.MovedTo = m.Moving, m.MovedTo
	s.QueueReplaces, s.QueueSuccessor = m.QueueReplaces, m.QueueSuccessor
	if m.PromptPending {
		s.InitialPromptState = "pending"
	}
}

func (a workspaceAPI) sessionsList(w http.ResponseWriter, r *http.Request, res *resolved) {
	writeJSON(w, http.StatusOK, a.sessionsPayload(r.Context(), res))
}

// sessionCreate enforces the per-user session quota (docs/16 P3-4) then
// proxies POST /api/sessions to the Agent.
func (a workspaceAPI) sessionCreate(w http.ResponseWriter, r *http.Request, res *resolved) {
	take, aerr := takeHandoffFence(r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if take == nil {
		a.sessionCreateThen(w, r, res, nil)
		return
	}
	confirmed := false
	var snap store.SessionHandoffOffer
	tw := &teeWriter{ResponseWriter: w}
	a.sessionCreateThen(tw, r, res, func(ctx context.Context) *apiError {
		// Confirm, then reserve: the confirm is the atomic claim that this take sends its one
		// create, so a resend under a used take never reaches the Agent, not even to reserve
		// (a reservation there would vouch for a key an older Agent created under).
		if aerr := confirmHandoffTake(ctx, a.mgr.store, res.mv, *take); aerr != nil {
			return aerr
		}
		// What the late report falls back on if the offer is deleted before the Agent answers.
		snap = store.SessionHandoffOffer{ID: take.OfferID, RecipientMembershipID: res.mv.MembershipID}
		if o, ok, err := a.mgr.store.GetSessionHandoffOffer(ctx, take.OfferID); err == nil && ok {
			snap = o
		}
		if aerr := reserveHandoffCreate(ctx, res, *take); aerr != nil {
			// No create was sent under the take, so it goes back.
			if _, err := a.mgr.store.ReleaseSessionHandoffOffer(context.WithoutCancel(ctx), take.OfferID, res.mv.MembershipID, take.Token); err != nil {
				log.Printf("handoff: offer %s: releasing the take after a failed reserve: %v", take.OfferID, err)
			}
			return aerr
		}
		confirmed = true
		return nil
	})
	if confirmed {
		settleHandoffCreate(r.Context(), a.mgr, res, *take, snap, tw.status, tw.Header(), tw.buf)
	}
}

// sessionCreateThen is sessionCreate with one last check, run once the workspace is ready and
// the quota has passed, immediately before the Agent is asked. A non-nil answer is written
// instead and the Agent is not called. The inbox's request launch confirms its claim there
// (inbox_launch.go): any earlier, and a workspace start can outlast the claim.
func (a workspaceAPI) sessionCreateThen(w http.ResponseWriter, r *http.Request, res *resolved, before func(context.Context) *apiError) {
	ctx := r.Context()
	// Before anything with a side effect (the SSM rewrite, a cold Workspace's start, the quota
	// count): an unregistered kind would only be refused by the Agent after all of that.
	if err := agentkinds.CheckCreateKind(peekSessionKind(r)); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_kind", err.Error()})
		return
	}
	// A route selection (ADR 0128 decision 12) is checked against the snapshot at the same point,
	// for the same reason. Absent is the unchanged case and passes untouched.
	peek := peekSessionRoute(r)
	if aerr := checkCreateRoute(peekSessionKind(r), peek); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if peek.sel != nil {
		if aerr := providedRouteCreateRefusal(ctx, res.mv.MembershipID, peek.sel.Route); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		// The credential policy (ADR 0138 D12), before waking; the Agent judges again.
		if aerr := routePolicyCreateRefusal(ctx, a.mgr.store, res.mv.TenantID, peek.sel.Route); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}
	// SSM sessions (docs/log/p3-ssm-session.md): resolve the host bookmark
	// server-side and rewrite the body with the (non-secret) instance/document/SSO
	// coordinates before proxying — the client only sends ssm_host_id.
	if aerr := a.rewriteSSMCreate(ctx, res, r); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	origin, aerr := a.stampInboxOrigin(ctx, res, r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	// P3-9 auto-start: creating a session needs a running Agent, so bring a cold
	// (idle-stopped or manually stopped) workspace back up on demand first.
	if a.autostart {
		if aerr := a.ensureWorkspaceReady(ctx, res); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}
	// Once the Workspace runs, before the create is handed to it: a restricted member's create
	// goes only to an Agent that enforces the credential policy (ADR 0138 D12, Upgrade).
	if aerr := agentPolicyRefusal(ctx, a.mgr.store, res.mv.TenantID, peekSessionKind(r), res.rt); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if aerr := a.sessionQuotaExceeded(ctx, res, peekSessionKind(r)); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if before != nil {
		if aerr := before(ctx); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}
	// A request launch records its provenance with the request's session record
	// (FinishInboxLaunch), on the normal answer and on a recovered one alike; here only a
	// launch seeded from a taken-in memo is recorded.
	if _, fromRequest := ctx.Value(inboxOriginKey{}).(inboxOriginRef); origin == nil || fromRequest {
		a.proxy.rest(w, r, res)
		return
	}
	tw := &teeWriter{ResponseWriter: w}
	a.proxy.rest(tw, r, res)
	a.recordInboxOrigin(ctx, res, origin, tw)
}

// sessionFork forks a session's conversation into a new one (POST
// /api/sessions/{name}/fork). Like create, it auto-starts a cold workspace and
// enforces the per-user session quota (a fork adds a session), then proxies to the
// Agent's fork endpoint. The optional body (`{"at": …}` — a point fork, docs/log/55) is
// relayed verbatim by proxy.rest; the Agent owns validating the anchor.
func (a workspaceAPI) sessionFork(w http.ResponseWriter, r *http.Request, res *resolved) {
	ctx := r.Context()
	if a.autostart {
		if aerr := a.ensureWorkspaceReady(ctx, res); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}
	if aerr := a.sessionQuotaExceeded(ctx, res, ""); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	a.proxy.rest(w, r, res)
}

// sessionStart relaunches a stopped session (POST /api/sessions/{name}/start)
// without attaching — used by the SSM login modal's resume flow. Auto-starts a cold
// workspace first, then proxies to the Agent (which runs ensureSessionTmux). No quota
// check: resuming doesn't create a new session slot the user didn't already have.
func (a workspaceAPI) sessionStart(w http.ResponseWriter, r *http.Request, res *resolved) {
	if a.autostart {
		if aerr := a.ensureWorkspaceReady(r.Context(), res); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}
	a.proxy.rest(w, r, res)
}

// attention is the single bit "a human is touching this Console right now" (docs/log/75 P3).
//
// Presence is otherwise decided by terminal keystrokes, which makes someone who is reading
// back through the mirror — neither typing nor sending — look absent. If the Workspace stops
// while they read, the Agent goes down with it and even the transcript becomes unavailable
// (the mirror switches to "history cannot be fetched while stopped").
//
// What is reported is "a human acted", not "a tab is open": the Console posts here at most
// once every 60 seconds, on real interaction (pointerdown / keydown / wheel) while the
// document is visible. An idle open tab sends nothing, so "a socket alone keeps it warm",
// which P3 removed, does not come back.
//
// Deliberately not routed through auto-start: otherwise opening the tab of a stopped
// Workspace and clicking would bring the container up (the same reasoning that keeps
// terminal attach from auto-starting). Only an explicit user action wakes it.
func (a workspaceAPI) attention(w http.ResponseWriter, r *http.Request, res *resolved) {
	// A 409 from racing a stop is fine to ignore: one presence record is lost and the next
	// interaction sends another. The caller (a beacon) does not read the response either.
	_ = a.mgr.touchWorkspace(r.Context(), res.ws.ID)
	w.WriteHeader(http.StatusNoContent)
}

// sessionCarriedAnswer answers a carried interaction (docs/log/75): the question / plan /
// permission that was on screen when the session was folded away. Like sessionStart it
// auto-starts a cold workspace first — this is the ONE write whose whole point is to
// reach a workspace the idle-stop reaper turned off, and the user pressing "answer and
// resume" in the Console is exactly the deliberate "I am using this now" action auto-start
// is for.
// The Agent then resumes the session and delivers the answer as ordinary prose.
func (a workspaceAPI) sessionCarriedAnswer(w http.ResponseWriter, r *http.Request, res *resolved) {
	if a.autostart {
		if aerr := a.ensureWorkspaceReady(r.Context(), res); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}
	a.proxy.rest(w, r, res)
}

// ssmInstances resolves a member-owned SSO profile and proxies an online-node
// lookup to the workspace. AWS credentials never pass through the Control Plane.
func (a workspaceAPI) ssmInstances(w http.ResponseWriter, r *http.Request, res *resolved) {
	var in struct {
		ProfileID string `json:"profileId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	p, found, err := a.mgr.store.GetSSMProfile(r.Context(), strings.TrimSpace(in.ProfileID))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found || p.MembershipID != res.mv.MembershipID {
		writeAPIErr(w, &apiError{http.StatusNotFound, "not_found", "SSM profile not found"})
		return
	}
	if a.autostart {
		if aerr := a.ensureWorkspaceReady(r.Context(), res); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}
	src, aerr := ssmLoginSource(r.Context(), a.mgr.store, p)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	req := map[string]any{
		"Profile": ssmProfileName(p.Label), "Region": ssmProfileRegion(p, src), "StartURL": src.StartURL,
		"SSORegion": src.SSORegion, "AccountID": src.AccountID, "RoleName": src.RoleName,
	}
	ssmChainJSON(p, src, req, [5]string{"SourceProfile", "RoleARN", "ExternalID", "RoleSessionName", "DurationSeconds"})
	ssmSignInJSON(src, req, "ssoSession", "ssoOwnerId")
	body, _ := json.Marshal(req)
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	a.proxy.rest(w, r, res)
}

// sessionQuotaExceeded returns a 429 apiError when the caller is at its per-user
// (or tenant-default) concurrent-session cap, else nil. A member's 0/unset falls back
// to the tenant's max sessions, and a tenant 0/unset sets no cap; the exceptions
// below (unmetered kinds, the native runtime) are never capped. Shared
// by session create and fork (both add a running session). If the workspace isn't
// reachable the check is skipped — the proxy reports the real error.
//
// createKind is the kind of the session being created ("" for fork, which is always
// claude). shell/ssm are unmetered terminals, so creating one is never blocked (and
// countSessions already omits them from the running count). Native runtime is a
// single-user host with no shared-host contention, so the cap is not enforced there.
// peekSessionKind reads a create-session request body to extract its kind, then
// restores the body so the proxy can forward it unchanged. Returns "" on any read/
// parse failure — the quota check then treats it as a metered agent session (the
// safe default) and the Agent surfaces the real error.
func peekSessionKind(r *http.Request) string {
	body, err := readAllBody(r)
	if err != nil {
		return ""
	}
	restoreBody(r, body)
	var peek struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(body, &peek); err != nil {
		return ""
	}
	return peek.Kind
}

// routeSelectionPeek is a create body's route selection as the CP reads it: nothing, a
// selection, or a field that is not one (bad), which is refused here instead of being passed on
// to look like no selection.
type routeSelectionPeek struct {
	sel *agentroutes.Selection
	bad bool
}

// peekSessionRoute reads a create-session request body's route selection and restores the body.
// A body that cannot be read or parsed yields no selection: the Agent decodes the same body and
// surfaces the real error, and a selection can never be dropped on the way, since the body is
// forwarded unchanged.
func peekSessionRoute(r *http.Request) routeSelectionPeek {
	body, err := readAllBody(r)
	if err != nil {
		return routeSelectionPeek{}
	}
	restoreBody(r, body)
	var peek struct {
		Route json.RawMessage `json:"route"`
	}
	if err := json.Unmarshal(body, &peek); err != nil || len(peek.Route) == 0 || string(peek.Route) == "null" {
		return routeSelectionPeek{}
	}
	var sel agentroutes.Selection
	if err := json.Unmarshal(peek.Route, &sel); err != nil {
		return routeSelectionPeek{bad: true}
	}
	return routeSelectionPeek{sel: &sel}
}

// checkCreateRoute is the REST create's static route gate (agentroutes.CheckCreateRoute).
func checkCreateRoute(kind string, p routeSelectionPeek) *apiError {
	if p.bad {
		return &apiError{http.StatusBadRequest, agentroutes.CodeBadRoute, `route must be an object {"route": <id>, "connection": <ref>}`}
	}
	if code, err := agentroutes.CheckCreateRoute(kind, p.sel); err != nil {
		return &apiError{http.StatusBadRequest, code, err.Error()}
	}
	return nil
}

// sessionLimit is the member's concurrent-session cap: the member's own, else the tenant's
// max sessions, 0 for none. A queue fire reads it too (memo_delivery.go).
func (m *manager) sessionLimit(ctx context.Context, res *resolved) int {
	if ul, ok, _ := m.store.GetUserLimit(ctx, res.mv.MembershipID); ok && ul.MaxSessions > 0 {
		return ul.MaxSessions
	}
	if t, err := m.store.GetTenant(ctx, res.ws.TenantID); err == nil {
		return parseLimits(t.Limits).MaxSessions
	}
	return 0
}

func (a workspaceAPI) sessionQuotaExceeded(ctx context.Context, res *resolved, createKind string) *apiError {
	if a.mgr.nativeRuntime || isUnmeteredKind(createKind) {
		return nil
	}
	if lim := a.mgr.sessionLimit(ctx, res); lim > 0 {
		if n, err := a.mgr.countSessions(ctx, res.rt); err == nil && n >= lim {
			// Developer-facing fallback; the Console localizes by `code` (quota_sessions).
			return &apiError{http.StatusTooManyRequests, errCodeQuotaSessions,
				fmt.Sprintf("concurrent session limit reached (%d running, max %d)", n, lim)}
		}
	}
	return nil
}
