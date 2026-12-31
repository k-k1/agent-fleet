package opencode

// The RuntimeSupervisor for opencode serve (docs/log/27 §3 / §7, P2). It starts and
// watches one shared `opencode serve` process (HTTP + SSE on loopback) and provides the
// runtime for managed sessions. Its only responsibility is the PROCESS LIFETIME — what a
// thread (an opencode session) is made to do belongs to driver.go's ThreadHandle.
//
// Measured (opencode 2, docs/log/27 has the opencode 1 history):
//   - Auth: every request carries Basic auth (user `opencode`). A new daemon starts with a
//     random OPENCODE_SERVER_PASSWORD (measured on 2.0.28: 401 without it, SSE included);
//     serveapi.go's transport adds it to every client, and the file it is kept in lets a
//     restarted Agent adopt the daemon. Terminal sessions attach to this daemon too (shared.go):
//     their TUIs read the password from the pane environment, so the daemon keeps ONE password
//     across generations, because a TUI whose server restarted reconnects only with the
//     password it started with. The password is not a boundary against the agent itself: the
//     serve process environment and the file are readable by the same uid.
//   - Provider keys are env-injected (auth.go's env()), so a key change requires a
//     restart: generation + drain (§7) IS the path that applies it.
//   - The read layer goes through the daemon's API (v2state.go), and reads opencode.db only
//     when the daemon is gone (v2store.go).
//
// Exit recording (docs/log/26, §10.2-2): the daemon is the supervisor's child process, so
// cmd.Wait()'s wait status is available directly. An unexpected death goes (a) to the log
// as generation history and (b) at thread level to every live managed session via
// status.PersistExit (sharing the existing session-exit store and reason enum); a session
// that recovers through reconcile is cleared by the baseline write.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// serveStartTimeout bounds the wait for a spawned daemon to answer its probe.
var serveStartTimeout = 20 * time.Second

// restoreLeast is the least time the first process of a start has to restore the Terminal
// environments, also when it answered late. Within what callers allow beyond serveStartTimeout.
var restoreLeast = 5 * time.Second

// serveBeforeView runs between the connection gate and the policy reading a spawn builds its pin
// from. A seam for tests of a policy that moves in that gap; nil in production.
var serveBeforeView func()

const serveAddrEnv = "AF_OPENCODE_SERVE_ADDR"

// sharedServeEnv is set in the environment of a daemon af started for shared Terminal sessions.
const sharedServeEnv = "AF_OPENCODE_SHARED_SERVE"

// defaultServeAddr sits next to the codex app-server (:7798). It is loopback inside the
// container's network namespace, so the collision risk is limited to processes in this
// container.
const defaultServeAddr = "http://127.0.0.1:7799"

// serveClient is the short-timeout HTTP client for the control calls (create, interrupt,
// forms, active list). Only the prompt (turnClient, no time limit) uses a client of its own,
// in driver.go.
var serveClient = &http.Client{Timeout: 10 * time.Second, Transport: authTransport{}}

// Supervisor owns the shared `opencode serve` daemon: idempotent start, health,
// generation counter, drain and restart (the RuntimeSupervisor of docs/log/27 §3).
type Supervisor struct {
	mu  sync.Mutex
	gen int       // runtime generation (§7); ++ every time Ensure starts a new process
	cmd *exec.Cmd // this generation's child process (nil for an adopted one)
	up  bool
	// stopping marks a deliberate teardown (Restart/Shutdown) so the waiter doesn't
	// record it as a crash or trigger reconciliation.
	stopping bool
	// askedStop is the exact process this supervisor asked to end (stopIfIdle / Restart /
	// Shutdown). Process identity is the only honest test of "was this death deliberate":
	// deriving it from s.cmd files every crash as an orderly stop, because a daemon that
	// dies on its own is replaced by the next Ensure — the Console polls Resume — before
	// the waiter can take the lock. Measured: 727 daemon generations in one workspace log,
	// not one exit record among them.
	askedStop *exec.Cmd
	// watching: one zero-demand watcher (agents.WatchIdle, idlestop.go) is running.
	watching bool
	// credGen is the credential generation of the daemon this supervisor started
	// (credentialGen): the policy's pin and keys it was given. "" for an adopted daemon, whose
	// environment is unknown. securing: a security restart is replacing the daemon, and no
	// turn is admitted to it meanwhile (policy_restart.go).
	credGen string
	// customPin is the custom pin digest (customPinDigest) the daemon was started with, "" for
	// none or an adopted daemon; a turn judged on another pin is refused (servePinMatches).
	customPin string
	securing  bool
	// lifting: a restart of a daemon started under a since-lifted restriction is running
	// (liftRestartLocked), so a second one is not started.
	lifting bool
	// exited is closed by waitDaemon once the process in cmd is reaped. It stays set after cmd
	// is cleared, so a stop that began earlier can still be told apart from a live process.
	exited chan struct{}
	// lastExit is the unix-nano time of the last owned daemon's exit (log context only).
	lastExit atomic.Int64
	// firstReading replaces the account reading a published daemon starts (readAccountAfterPublish).
	// A seam for tests: it lets one Supervisor observe that reading without swapping the shared
	// refreshOAuthAsync, which any other reader of the account cache would also reach.
	firstReading func()
	// resubscribeAfter replaces the timer of the event monitor's resubscribe wait. A seam for
	// tests: it tells one that the monitor is in that wait, and holds it there.
	resubscribeAfter func() <-chan time.Time
	// accountDropped is closed once the daemon this supervisor started last has dropped the
	// account view (readAccountAfterPublish); nil before any (waitAccountDropped).
	accountDropped chan struct{}
}

// readAccountAfterPublish is the first account reading of a published daemon's life: the cached
// view stops being current, then one reading starts in the background. The account is kept in
// opencode's own store and a new daemon does not change it, so the last reading is still held:
// dropping it would make the daemon just started look stale until the reading lands.
func (s *Supervisor) readAccountAfterPublish() {
	if s.firstReading != nil {
		s.firstReading()
		return
	}
	expireOAuthStatus()
	refreshOAuthAsync()
}

var supervisor = &Supervisor{}

// dependents is the total number of things that need the shared daemon.
//
// Managed handles count, and so does every live Terminal pane attached to this daemon
// (sharedTerminals): the idle stop must not pull the server out from under its TUI. The OAuth
// device flow is the one more exception: it is the only path that starts the daemon while still
// unconnected, so unless it counts as demand for its duration, the daemon gets folded up from
// under a login in progress. A launch whose record was read from the serve counts until it has
// confirmed the record (launch_hold.go).
//
// Counting REGISTERED rather than live handles is for the same reason as on the codex
// side: when the daemon dies runtimeLost clears alive, so counting live would make the
// very situation that needs recovery look like zero demand.
func dependents() int {
	handlesMu.Lock()
	n := 0
	for _, h := range handles {
		if !h.routed {
			n++ // a session on a route runs on its own server (route_serve.go)
		}
	}
	handlesMu.Unlock()
	if oauthBusy() {
		n++
	}
	// A default-model record read from the serve and not yet confirmed (launch_hold.go).
	n += launchHolding()
	return n + sharedTerminals()
}

// idleGraceEnv / defaultIdleGrace: fold the daemon up after this much continuous zero
// demand; 0 disables the automatic stop. serve is a measured ~305 MB RSS, so there is no
// reason to let it sit there for as long as managed goes unused.
const idleGraceEnv = "AF_OPENCODE_SERVE_IDLE_SEC"
const defaultIdleGrace = 2 * time.Minute

// --- lifecycle ledger --------------------------------------------------------
//
// §9.5 makes the log the generation ledger, but in a workspace that log is the container's
// stdout, which nothing inside the container can read — not the Console, not the MCP
// tools, not a shell. A daemon that keeps being replaced kills whatever turn it lands on,
// so the transitions are kept here too and ride out on GET /connections next to
// last_limit; otherwise that failure is only diagnosable from outside the container.

const lifecycleKeep = 16

// LifecycleEvent is one daemon transition: what happened, when, and who asked for it.
type LifecycleEvent struct {
	At     string `json:"at"`            // RFC3339
	Event  string `json:"event"`         // started | adopted | stopped | restart | died
	Gen    int    `json:"gen,omitempty"` // the runtime generation it refers to
	Reason string `json:"reason,omitempty"`
}

var (
	lifecycleMu sync.Mutex
	lifecycle   []LifecycleEvent
)

func recordLifecycle(event string, gen int, reason string) {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	lifecycle = append(lifecycle, LifecycleEvent{
		At: time.Now().Format(time.RFC3339), Event: event, Gen: gen, Reason: reason,
	})
	if len(lifecycle) > lifecycleKeep {
		lifecycle = lifecycle[len(lifecycle)-lifecycleKeep:]
	}
}

// Lifecycle returns the recent daemon transitions, oldest first.
func Lifecycle() []LifecycleEvent {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	return append([]LifecycleEvent(nil), lifecycle...)
}

// --- pending restart ----------------------------------------------------------
//
// Provider keys arrive as environment (cmd.Env) and the engine provider block as a config
// file, so `opencode serve` reads both once, at start: only a new process picks a change
// up. Applying one on our own initiative costs whoever is mid-turn — the drain kills a
// running turn after drainTimeout — and the change is rarely urgent, so the choice of
// moment belongs to the person who made it. The change is recorded here and the Console
// offers the restart (Settings → Agents).

// pendingReasonsKeep bounds the list shown in the Console; the count is what matters, not
// every entry.
const pendingReasonsKeep = 8

// PendingRestart is the set of changes waiting for a new serve process.
type PendingRestart struct {
	Reasons []string `json:"reasons"`
	Since   string   `json:"since"` // RFC3339, when the first one landed
}

var (
	pendingMu      sync.Mutex
	pendingRestart PendingRestart
)

// NotePendingRestart records a change only a new serve process will pick up.
//
// It is deliberately a no-op while no daemon is running: there is nothing stale to replace,
// and the next start reads the new value anyway. Saying "restart to apply" about a daemon
// that does not exist is the kind of false alarm that teaches people to ignore the notice.
func NotePendingRestart(reason string) {
	if !supervisor.Running() {
		return
	}
	pendingMu.Lock()
	defer pendingMu.Unlock()
	if pendingRestart.Since == "" {
		pendingRestart.Since = time.Now().Format(time.RFC3339)
	}
	for _, r := range pendingRestart.Reasons {
		if r == reason {
			return // the same setting toggled twice is still one pending change
		}
	}
	pendingRestart.Reasons = append(pendingRestart.Reasons, reason)
	if len(pendingRestart.Reasons) > pendingReasonsKeep {
		pendingRestart.Reasons = pendingRestart.Reasons[len(pendingRestart.Reasons)-pendingReasonsKeep:]
	}
}

// PendingRestartInfo returns the changes waiting to be applied, and whether there are any.
func PendingRestartInfo() (PendingRestart, bool) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	if len(pendingRestart.Reasons) == 0 {
		return PendingRestart{}, false
	}
	out := PendingRestart{Since: pendingRestart.Since, Reasons: append([]string(nil), pendingRestart.Reasons...)}
	return out, true
}

// ClearPendingRestart forgets the pending changes — they have been applied, or the daemon
// they were stale against is gone.
func ClearPendingRestart() {
	pendingMu.Lock()
	pendingRestart = PendingRestart{}
	pendingMu.Unlock()
}

// Running reports whether a daemon is up, which decides whether a setting change is stale
// (NotePendingRestart) or will simply be read at the next start.
func (s *Supervisor) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.up
}

// Serve returns the package-wide supervisor instance.
func Serve() *Supervisor { return supervisor }

// MayBeRunning reports whether a daemon this package adopts at start (Ensure / AdoptIfRunning)
// may be up, started by the previous Agent: only a refused connection says it is not.
func (s *Supervisor) MayBeRunning() bool { return agents.ListenerMayBeUp(serveAddr()) }

func serveAddr() string {
	if v := os.Getenv(serveAddrEnv); v != "" {
		return v
	}
	return defaultServeAddr
}

// Disabled reports whether managed opencode is switched off for this workspace.
func (s *Supervisor) Disabled() bool { return os.Getenv("AF_OPENCODE_SERVE_DISABLE") == "1" }

// genSnap is the runtime generation readable without s.mu (bind_intervals.go reads it from paths that
// must not wait on the supervisor).
var genSnap atomic.Int64

// serveStarting is true from the spawn of a daemon until it is published or given up.
var serveStarting atomic.Bool

// serveSpawns counts the daemons spawned. A reading over which it did not move, begun while none was
// starting, came from no unpublished daemon.
var serveSpawns atomic.Int64

// Generation returns the current runtime generation (§7).
func (s *Supervisor) Generation() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen
}

// Addr returns the serve base URL (also when not yet ensured — callers only use it
// after a successful Ensure).
func (s *Supervisor) Addr() string { return serveAddr() }

// healthy is a cheap liveness probe (serveapi.go): a JSON answer that names an opencode 2
// server, not a status code, because paths it does not serve answer 200 with HTML.
func healthy(addr string) bool { return probeServe(addr) }

// ErrNotConnected: opencode is not connected (no key, no Console login, no explicit
// free-tier choice), so the shared daemon is not started. serve would happily listen
// without looking at auth at all, but at a measured ~305 MB RSS there is no reason to keep
// it resident in a workspace that does not use it.
var ErrNotConnected = errors.New("opencode が未接続のため serve を起動しません / opencode is not connected, so serve is not started")

// Ensure starts (or adopts) the shared serve daemon, idempotently. Returns the
// base URL and the runtime generation the caller should stamp on its handles.
func (s *Supervisor) Ensure() (string, int, error) { return s.ensure(false) }

// ensure is the body of Ensure. allowUnauthed is an escape hatch for the OAuth device
// flow only: that path logs in THROUGH the daemon's API, so refusing to start it for being
// unconnected makes logging in impossible forever (chicken and egg). Every other entry
// point must pass false.
func (s *Supervisor) ensure(allowUnauthed bool) (string, int, error) {
	var start serveStart
	addr, gen, err := s.ensureOnce(allowUnauthed, &start)
	if errors.Is(err, errServeAccountRead) {
		addr, gen, err = s.ensureOnce(allowUnauthed, &start) // on the reading the first start took
	}
	return addr, gen, err
}

// serveStart is what the processes of one start share.
type serveStart struct {
	// by is the deadline, set by the first process: a caller's own budget allows for one
	// serveStartTimeout. Zero until then.
	by time.Time
	// shared is whether the daemon starts the shared way. The answer can take a tmux call, which
	// the second process has no time of its own for.
	shared bool
}

// ensureOnce is one attempt of ensure, with at most one process.
func (s *Supervisor) ensureOnce(allowUnauthed bool, start *serveStart) (string, int, error) {
	second := !start.by.IsZero()
	if s.Disabled() {
		return "", 0, errors.New("opencode serve is disabled (AF_OPENCODE_SERVE_DISABLE=1)")
	}
	// One reading for this start: the binary and the migration check both come from it.
	spec := CurrentLaunch()
	s.mu.Lock()
	defer s.mu.Unlock()
	addr := serveAddr()
	// Under a restriction, a daemon is only used when this supervisor started it with the
	// policy's current credentials (policy_restart.go).
	if err := s.policyAdmitLocked(addr); err != nil {
		return "", 0, err
	}
	if s.up && healthy(addr) {
		return addr, s.gen, nil
	}
	// Adopt a serve already listening (a previous Agent process spawned it and we
	// restarted — same pattern as connectCodexAppServer's connect-first). No cmd:
	// exit recording degrades to SSE-disconnect detection for an adopted daemon.
	if healthy(addr) {
		s.credGen = ""
		s.customPin = ""
		s.gen++
		genSnap.Store(int64(s.gen))
		s.cmd = nil
		s.up = true
		s.stopping = false
		s.armIdleWatchLocked()
		s.startEventMonitor(addr, s.gen)
		log.Printf("opencode serve: adopted running daemon at %s (gen %d)", addr, s.gen)
		recordLifecycle("adopted", s.gen, addr)
		noteDaemonUnknown(s.gen) // its environment was set by an earlier Agent process
		return addr, s.gen, nil
	}
	// Past this point a new process starts, i.e. new memory is paid for. Do not pay
	// while unconnected. (An adopt is memory already paid for, so it passed above.)
	var viaCustom bool
	var gateAcct oauthState
	if !allowUnauthed {
		ok, via, oa := serveGate()
		if !ok {
			return "", 0, ErrNotConnected
		}
		viaCustom, gateAcct = via, oa
	}
	host, port, err := splitServeAddr(addr)
	if err != nil {
		return "", 0, err
	}
	// Something already answers 401 on the port: a daemon whose password we lost. Spawning
	// would only collide, and rotating the password would make the loss permanent.
	if serveRejectsAuth(addr) {
		return "", 0, fmt.Errorf("opencode serve が %s で認証を要求しています（パスワードが一致しません）。起動済みのデーモンを止めてください / "+
			"opencode serve at %[1]s is asking for authentication (the password does not match); stop the daemon that is already running", addr)
	}
	// The candidate is only adopted for the probe below; the previous password comes back
	// unless the new daemon proves it holds this one, so a failed start (or an Ensure that
	// raced a slow-but-alive daemon) cannot lock the Agent out of it.
	prevPassword := servePassword()
	// Decided once: the password policy and the environment flag must agree, and a second read
	// could see a Terminal slot come or go in between.
	if !second {
		start.shared = sharedDaemonWanted()
	}
	sharedWanted := start.shared
	password, err := nextServePassword(prevPassword, sharedWanted)
	if err != nil {
		return "", 0, fmt.Errorf("opencode serve のパスワードを用意できません / cannot prepare the opencode serve password: %w", err)
	}
	useServePassword(password)
	started := false
	defer func() {
		if !started {
			useServePassword(prevPassword)
		}
	}()
	// A database still holding 1.x data is migrated before the daemon opens it (migrate.go).
	if err := PrepareStart(spec); err != nil {
		return "", 0, err
	}
	// A process this supervisor asked to stop may still be exiting although its listener is
	// already gone; a replacement must not start beside it. Bounded, and waitDaemon closes
	// exited before it needs this lock.
	if s.askedStop != nil && s.exited != nil {
		select {
		case <-s.exited:
		case <-time.After(stopTermWait + stopKillWait):
			log.Printf("opencode serve: starting while the previous daemon is still exiting")
		}
	}
	cmd := exec.Command(spec.Bin, "serve", "--hostname", host, "--port", port)
	// Provider keys are env-injected (auth.go) — the same set a TUI launch gets, so
	// managed turns authenticate identically. Re-keying requires a Restart (§7). The
	// auth variables come last: a duplicate key keeps its final value.
	cmd.Env = append(append(withoutEnv(os.Environ(), "AF_SESSION_SID", "AF_SESSION_NAME"), spec.Env()...),
		"OPENCODE_SERVER_USERNAME="+serveUser, "OPENCODE_SERVER_PASSWORD="+password)
	// Under a restriction the serve runs isolated (policy_isolation.go): no config file may
	// override its provider pin, and it gets only the keys and providers the policy allows.
	if serveBeforeView != nil {
		serveBeforeView()
	}
	view := readView() // one reading: the gate, the file check, the pin and the generation agree on the connection
	// The gate above judged the connection on its own reading. Under a restriction the pin is built
	// from this view, so the connection is judged again on it (serveGateFrom): a key or connection
	// deleted, a restriction lifted or the route switched ("off" above all) since would otherwise start
	// a serve whose pin lacks what the gate counted. A policy moving after the view is caught by the
	// comparison before the daemon is published.
	gated := func(v policyView) bool { return allowUnauthed || serveGateFrom(v, viaCustom, gateAcct) }
	if !gated(view) {
		return "", 0, ErrNotConnected
	}
	if err := policyConfigErrFrom(globalConfigFiles(), view); err != nil {
		return "", 0, err
	}
	cmd.Env, _ = servePolicyEnvFrom(cmd.Env, view)
	credGen := credentialGenFrom(view)
	// The pin opens a provider only on a current account reading, and after an idle stop there is
	// none: no daemon ran to report a change. This one then reads the account before it is
	// published, and is replaced by one pinned on that reading when it matters, rather than under
	// the first turn. The older reading is dropped: the pin does not rest on it.
	needsAccount := startNeedsAccount(view)
	if needsAccount {
		dropHeldAccount()
	}
	if sharedWanted {
		// Tells the plugins this is af's shared server: no AF_SESSION_SID here, sessions are told
		// apart by metadata, and shell commands wait for their environment (agent-fleet-shared.js).
		cmd.Env = append(cmd.Env, sharedServeEnv+"=1")
	}
	cmd.Dir = paths.HomeDir()
	if second && !time.Now().Before(start.by) {
		return "", 0, errServeStartTimeout // no time is left for it
	}
	spawn := stampNow()
	serveStarting.Store(true)
	serveSpawns.Add(1)
	defer serveStarting.Store(false)
	tail, err := agents.StartWithStderrTail(cmd)
	if err != nil {
		return "", 0, fmt.Errorf("opencode serve の起動に失敗しました / failed to start opencode serve: %w", err)
	}
	defer tail.Settle() // after any failure snapshot; see StderrTail.Release
	began := time.Now()
	if !second {
		start.by = began.Add(serveStartTimeout)
	}
	deadline := start.by
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		// A probe that hangs ends with the start: nothing is published on an answer after it.
		if healthyBy(addr, deadline) {
			// The candidate was built from a policy read before the file check and the spawn. A
			// policy accepted meanwhile finds no daemon up (onPolicyChange) and restarts nothing, so
			// the generation is compared with the current one before the daemon is published: one
			// that no longer matches is not adopted, and the caller retries on the current policy.
			//
			// The connection is also judged again here: the saved route going to "off" while the
			// daemon came up leaves the pin and the generation of a custom-only start as they were
			// (same custom provider list), so the generation comparison cannot detect it. A usage
			// change can mark a pending restart but does not stop the daemon.
			//
			// A replacement on the account just read must fit in the same deadline. When it may not,
			// this daemon is published on its cautious pin, and the next Ensure replaces it.
			took := time.Since(began)
			replace := needsAccount && readStartAccount(addr, deadline) && time.Until(deadline) > 2*took
			cur := readServeView()
			if needsAccount && !replace {
				cur.acct = view.acct // the pin assumed the least, whatever was read
			}
			if credGen != credentialGenFrom(cur) || !gated(cur) {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				tail.Release()
				if replace {
					return "", 0, errServeAccountRead
				}
				return "", 0, ErrServePolicyMoved
			}
			started = true
			// The environment is fixed for this process's life. Recorded only once the daemon
			// answers and this process is still running: one that exited (the port was taken) did
			// not answer, and its environment must not stand for whoever did.
			if ownsListener(cmd.Process.Pid, port) {
				noteDaemonStart(spawn, cmd.Env, s.gen+1)
			} else {
				noteDaemonUnknown(s.gen + 1)
			}
			if err := persistServePassword(password); err != nil {
				log.Printf("opencode serve: password not saved, a restarted Agent cannot adopt this daemon: %v", err)
			}
			// Environments go back BEFORE the daemon counts as up: the Console polls Resume and
			// the reconnecting TUIs submit as soon as they can.
			// It has the rest of the start's time; what is left out is put when the session asks.
			restoreBy := deadline
			if least := time.Now().Add(restoreLeast); !second && restoreBy.Before(least) {
				restoreBy = least
			}
			restoreTerminalEnvsBy(addr, restoreBy)
			s.gen++
			genSnap.Store(int64(s.gen))
			serveStarting.Store(false) // before the first reading of its life starts below
			s.cmd = cmd
			s.up = true
			s.stopping = false
			s.credGen = credGen
			s.customPin = customPinDigest(view.p, view.engines, view.custom)
			gen := s.gen
			s.armIdleWatchLocked()
			exited := make(chan struct{})
			s.exited = exited
			go s.waitDaemon(cmd, tail, gen, exited)
			s.startEventMonitor(addr, gen)
			// The first account reading of this daemon's life: calls bind only after it
			// (bind_intervals.go), so do not wait for the next Console poll.
			dropped := make(chan struct{})
			s.accountDropped = dropped
			go func() { // not under s.mu: oauthMu is held across a daemon round trip
				defer close(dropped)
				s.readAccountAfterPublish()
			}()
			log.Printf("opencode serve: started (gen %d, pid %d, %s) in %v, %s", gen, cmd.Process.Pid, addr,
				time.Since(began).Round(time.Millisecond), s.sinceOldExit())
			recordLifecycle("started", gen, fmt.Sprintf("pid %d", cmd.Process.Pid))
			return addr, gen, nil
		}
	}
	log.Printf("opencode serve: start attempt gave up after %v (pid %d, %s)", time.Since(began).Round(time.Millisecond), cmd.Process.Pid, s.sinceOldExit())
	err = tail.Wrap(errServeStartTimeout) // before the kill adds noise
	_ = cmd.Process.Kill()
	_ = cmd.Wait() // reap: waitDaemon is only started on success — Kill alone leaves a zombie
	tail.Release()
	return "", 0, err
}

var errServeStartTimeout = errors.New("opencode serve が時間内に起動しませんでした / opencode serve did not start in time")

// ErrServePolicyMoved: the credential policy changed while the shared serve was starting, so the
// daemon started for the old one was stopped instead of published; the caller retries.
var ErrServePolicyMoved = errors.New("the credential policy changed while opencode was starting; try again")

// armIdleWatchLocked starts the "fold up on zero demand" watcher, at most one at a time.
// The caller must hold s.mu.
func (s *Supervisor) armIdleWatchLocked() {
	if s.watching {
		return
	}
	s.watching = true
	idleWatch.start(func(ctx context.Context) {
		agents.WatchIdleUntil(ctx.Done(), "opencode serve", dependents, s.stopIfIdle,
			agents.IdleGrace(idleGraceEnv, defaultIdleGrace))
	})
}

// idleWatch and eventMonitors track the shared serve's background loops, so that a test can end
// them before it swaps or waits on a global they use (terminalSlots, reconcileInflight).
// Production never calls stop.
var idleWatch, eventMonitors serveLoops

type serveLoops struct {
	mu     sync.Mutex
	ended  *sync.Cond // on mu; signalled as each loop returns
	ctx    context.Context
	cancel context.CancelFunc
	live   int // loops that have not returned
}

// initLocked sets up the current context. The caller holds l.mu.
func (l *serveLoops) initLocked() {
	if l.ended == nil {
		l.ended = sync.NewCond(&l.mu)
	}
	if l.cancel == nil {
		l.ctx, l.cancel = context.WithCancel(context.Background())
	}
}

func (l *serveLoops) start(run func(ctx context.Context)) {
	l.mu.Lock()
	l.initLocked()
	ctx := l.ctx
	l.live++
	l.mu.Unlock()
	go func() {
		defer func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.live--
			l.ended.Broadcast()
		}()
		run(ctx)
	}()
}

func (l *serveLoops) running() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.live
}

// stop ends every loop and waits for them to return.
func (l *serveLoops) stop() { l.stopAround(func() {}) }

// stopAround ends every loop, waits for them, runs during and waits again. A loop started before
// it returns gets the canceled context, so nothing started meanwhile can hold up the wait.
func (l *serveLoops) stopAround(during func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.initLocked()
	l.cancel()
	l.waitLocked()
	l.mu.Unlock()
	func() {
		defer l.mu.Lock()
		during()
	}()
	l.waitLocked()
	l.ctx, l.cancel = nil, nil
}

// waitLocked waits, releasing l.mu, until no loop is running.
func (l *serveLoops) waitLocked() {
	for l.live > 0 {
		l.ended.Wait()
	}
}

// StopServeLoopsForTest ends the event monitors and zero-demand watchers and waits for them and for
// the reconciles they started. A test that starts or adopts a serve calls it before it returns: a
// loop left behind reads globals that a later test replaces, and a monitor that then sees its fake
// daemon gone starts a reconcile while that test is waiting on reconcileInflight.
func StopServeLoopsForTest() {
	// The monitors first: one can still start a reconcile. A reconcile can start a monitor.
	eventMonitors.stopAround(reconcileInflight.Wait)
	idleWatch.stop()
}

// stopIfIdle re-checks zero demand INSIDE THE LOCK before folding the daemon up. A Resume
// or an OAuth start landing between the watch loop's decision and the stop would pull the
// ground out from under something that is running, so this is the one place the race is
// closed. false = demand came back (keep watching).
func (s *Supervisor) stopIfIdle() bool {
	s.mu.Lock()
	if !s.up {
		s.watching = false
		s.mu.Unlock()
		return true // already down (daemon death etc.) — the watcher steps off
	}
	if dependents() > 0 {
		s.mu.Unlock()
		return false
	}
	addr := serveAddr()
	cmd, exited := s.cmd, s.exited
	gen := s.gen // read under the lock: the ledger write below runs without it
	s.stopping, s.up, s.watching = true, false, false
	s.askedStop = cmd
	s.mu.Unlock()

	if cmd == nil {
		// An adopted daemon has no process handle, so it cannot be signalled. Just
		// step off the watch; it will apply the next time we start an owned one.
		log.Printf("opencode serve: zero demand, but this daemon was adopted and cannot be stopped")
	} else {
		// Zero demand means no managed turn is running, so no drain is needed.
		stopProcess(cmd, exited, addr)
		log.Printf("opencode serve: stopped (zero demand)")
		recordLifecycle("stopped", gen, "zero demand")
	}
	s.mu.Lock()
	if s.cmd == cmd { // a concurrent Ensure may have installed a replacement meanwhile
		s.cmd = nil
	}
	s.mu.Unlock()
	// stopping is deliberately NOT cleared, so a late SSE disconnect (monitorEvents) is
	// not misread as an unintended loss. The next successful Ensure resets it to false.
	return true
}

// nextServePassword is the password a daemon about to start gets. A daemon that Terminal TUIs
// attach to keeps its password across generations: a TUI whose server went away retries forever
// and reconnects only with the password it started with (measured on 2.0.28). Every other daemon
// gets a fresh one.
func nextServePassword(prev string, shared bool) (string, error) {
	if shared && prev != "" {
		return prev, nil
	}
	return genServePassword()
}

// splitServeAddr derives --hostname/--port from the configured http URL.
func splitServeAddr(addr string) (host, port string, err error) {
	rest, ok := strings.CutPrefix(addr, "http://")
	if !ok {
		return "", "", fmt.Errorf("unsupported %s (http://host:port only): %s", serveAddrEnv, addr)
	}
	host, port, ok = strings.Cut(strings.TrimSuffix(rest, "/"), ":")
	if !ok || host == "" || port == "" {
		return "", "", fmt.Errorf("unsupported %s (http://host:port only): %s", serveAddrEnv, addr)
	}
	return host, port, nil
}

// waitDaemon records WHY the owned daemon exited (§10.2-2: exit recording moved from the
// pane wrapper's record-exit into the supervisor) and kicks reconciliation for the
// surviving sessions.
func (s *Supervisor) waitDaemon(cmd *exec.Cmd, tail *agents.StderrTail, gen int, exited chan struct{}) {
	err := cmd.Wait()
	// Before s.mu: an Ensure holding it may be waiting for exactly this.
	s.lastExit.Store(time.Now().UnixNano())
	if exited != nil {
		close(exited)
	}
	tail.Release()
	s.mu.Lock()
	// Deliberate means WE asked THIS process to end. Comparing gen alone would misread a
	// Restart (it clears stopping without changing gen), and comparing s.cmd would call
	// every crash deliberate the moment a concurrent Ensure replaced it — see askedStop.
	deliberate := s.askedStop == cmd
	if s.askedStop == cmd {
		s.askedStop = nil
	}
	if s.cmd == cmd {
		s.up = false
		s.cmd = nil
	}
	s.mu.Unlock()
	if deliberate {
		return // Restart/Shutdown own this teardown; they log/rebuild themselves
	}
	// sig comes from the wait status alone: a daemon that exits normally with 143 on its own
	// is a crash, and reading the signal back out of the exit code would file it as stopped.
	code, sig := 0, 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				sig = int(ws.Signal())
				code = 128 + sig
			} else {
				code = ee.ExitCode()
			}
		} else {
			code = -1
		}
	}
	oomNow, okOOM := status.OOMKillCount()
	// Generation history (§9.5 operational metadata): in P2 the log IS the ledger.
	log.Printf("opencode serve: daemon died unexpectedly (gen %d, code %d, sig %d, oomCount ok=%v)", gen, code, sig, okOOM)
	recordLifecycle("died", gen, fmt.Sprintf("code %d, sig %d", code, sig))
	// Thread-level record, on every managed session that was live. A session that
	// recovers is cleared by reconcile's baseline write (same as a tui restart).
	for _, h := range sharedHandles() {
		base, _ := status.ReadExit(h.name)
		oom := okOOM && oomNow > base.OOMBase
		status.PersistExit(h.name, status.ExitInfo{
			Reason: status.ExitReasonFor(code, sig, oom),
			Code:   code, Signal: sig,
			At:      time.Now().Format(time.RFC3339),
			OOMBase: base.OOMBase,
		})
		h.runtimeLost()
	}
	goReconcile("daemon death")
}

// Restart is the path that applies an auth or config change (§7): generation++ → drain →
// respawn → re-resume every handle. The daemon is shared, so the drain is a switchover
// window for every opencode managed session in the workspace at once (by design, §7).
// replaced reports whether the daemon process was really replaced. An adopted daemon has no
// process handle to signal, so the restart cannot apply a new environment; the caller must
// say so rather than report success, because the whole point of a restart is the change it
// carries.
func (s *Supervisor) Restart(reason string) (replaced bool) {
	s.mu.Lock()
	if !s.up {
		s.mu.Unlock()
		// Not running: nothing to replace and nothing stale — the next Ensure reads the
		// new configuration on its own.
		ClearPendingRestart()
		return true
	}
	addr := serveAddr()
	cmd, exited := s.cmd, s.exited
	s.stopping = true
	s.askedStop = cmd
	s.mu.Unlock()

	log.Printf("opencode serve: restart requested (%s) — draining", reason)
	recordLifecycle("restart", s.Generation(), reason)
	s.drain(addr)
	if cmd == nil {
		// Adopted: no process handle to signal, so nothing was replaced and the old
		// environment is still in force. Leaving s.up alone matters — clearing it would send
		// the next Ensure to adopt the very same daemon again, gaining nothing.
		s.mu.Lock()
		s.stopping = false
		s.mu.Unlock()
		return false
	}
	stopProcess(cmd, exited, addr)
	s.finishTeardown(cmd)
	goReconcile("restart: " + reason)
	ClearPendingRestart()
	return true
}

// finishTeardown drops the supervisor's view of cmd — but only while cmd is still the
// process it describes.
//
// Restart deliberately holds no lock across drain and stopProcess, both of which take
// seconds, and Ensure runs under that lock with the Console calling Resume about once a
// second. So a replacement can legitimately be installed while the old process is being
// signalled. Clearing s.cmd unconditionally then orphans that live daemon: it keeps serving
// while the supervisor believes it owns nothing, which costs the idle stop, exit recording,
// and any further restart — including the button that started this.
func (s *Supervisor) finishTeardown(cmd *exec.Cmd) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishTeardownLocked(cmd)
}

// finishTeardownLocked is finishTeardown with s.mu held.
func (s *Supervisor) finishTeardownLocked(cmd *exec.Cmd) {
	s.stopping = false
	if s.cmd != cmd {
		return // somebody already installed a replacement; it is theirs, not ours to forget
	}
	s.up = false
	s.cmd = nil
}

// Shutdown drains and stops the daemon (graceful workspace stop, §10.2-8).
func (s *Supervisor) Shutdown() {
	s.mu.Lock()
	if !s.up {
		s.mu.Unlock()
		return
	}
	addr := serveAddr()
	cmd, exited := s.cmd, s.exited
	s.stopping = true
	s.up = false
	s.watching = false
	s.askedStop = cmd
	s.mu.Unlock()
	s.drain(addr)
	stopProcess(cmd, exited, addr)
}

// drainTimeout bounds how long a drain waits for running turns to finish before
// aborting them (§7: wait for completion, interrupt on timeout).
func drainTimeout() time.Duration {
	if v := os.Getenv("AF_OPENCODE_DRAIN_TIMEOUT_SEC"); v != "" {
		if d, err := time.ParseDuration(v + "s"); err == nil && d > 0 {
			return d
		}
	}
	return 60 * time.Second
}

// drain waits for the busy sessions to go idle, then aborts the stragglers: managed handles and,
// on v2, the live Terminal slots, whose turns run on this same daemon.
func (s *Supervisor) drain(addr string) { s.drainUntil(addr, nil) }

// drainUntil is drain that also ends, aborting nothing, once over reports true: the daemon being
// drained is gone, and the turns now at addr belong to whatever replaced it.
func (s *Supervisor) drainUntil(addr string, over func() bool) {
	ended := func() bool { return over != nil && over() }
	deadline := time.Now().Add(drainTimeout())
	for time.Now().Before(deadline) {
		if ended() {
			return
		}
		if len(busyManaged(addr)) == 0 && len(busyTerminals(addr)) == 0 {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	if ended() {
		return
	}
	for _, h := range busyManaged(addr) {
		log.Printf("opencode serve: drain timeout — aborting session %s", h.sessionID())
		// Mark it ours BEFORE the abort lands, or runTurn wakes up to an abort it cannot
		// account for and reports the turn as killed by something unknown.
		h.mu.Lock()
		h.abortAsked = true
		h.mu.Unlock()
		abortSession(addr, h.sessionID())
	}
	for _, ses := range busyTerminals(addr) {
		log.Printf("opencode serve: drain timeout — aborting terminal session %s", ses)
		abortSession(addr, ses)
	}
	// Give the aborts a moment to unwind the blocked turn goroutines.
	time.Sleep(2 * time.Second)
}

// busyTerminals lists the opencode session ids of the live Terminal slots that are running a
// turn. The v2 active list is global, so one read covers every slot.
func busyTerminals(addr string) []string {
	slots := terminalSlots()
	if len(slots) == 0 {
		return nil
	}
	m, err := activeSessions(addr)
	if err != nil {
		return nil
	}
	var out []string
	for _, slot := range slots {
		if ses := sids.Read(session.UUID(slot.Dir, slot.Name)); ses != "" {
			if st, ok := m[ses]; ok && st != "idle" {
				out = append(out, ses)
			}
		}
	}
	return out
}

// busyManaged lists the opencode sessions that are (a) busy per the runtime and
// (b) owned by a managed handle — a TUI-attached user's own experiments outside AF
// sessions are not ours to wait on.
func busyManaged(addr string) []*threadHandle {
	hs := sharedHandles()
	if len(hs) == 0 {
		return nil
	}
	m, err := activeSessions(addr)
	if err != nil {
		return nil
	}
	var out []*threadHandle
	for _, h := range hs {
		// Measured: the active list omits idle, so being listed = busy/retry.
		if st, ok := m[h.sessionID()]; ok && st != "idle" {
			out = append(out, h)
		}
	}
	return out
}

func abortSession(addr, ses string) { _ = serveAbort(addr, ses) }

// Process exit is observable through Supervisor.exited, closed by waitDaemon, the only caller of
// Wait on an owned daemon (cmd.ProcessState would race with it). A listener that stopped
// answering is not an exit: the old process can still be flushing or holding its database while
// the next start is already under way, which a security restart must not allow.

// sinceOldExit is a log fragment only: how long ago an owned daemon last exited.
func (s *Supervisor) sinceOldExit() string {
	ns := s.lastExit.Load()
	if ns == 0 {
		return "no earlier exit seen"
	}
	return "previous daemon exited " + time.Since(time.Unix(0, ns)).Round(time.Millisecond).String() + " earlier"
}

// Bounds of the wait for an owned daemon to be gone: SIGTERM, then SIGKILL.
var (
	stopTermWait = 6 * time.Second
	stopKillWait = 3 * time.Second
)

// stopProcess terminates the owned daemon (SIGTERM → SIGKILL) and returns once the process has
// exited (exited is the channel waitDaemon closes; callers read it with cmd under s.mu).
// Ensure also waits for a process in the middle of such a stop before it spawns. Both waits are bounded; a process that
// survives SIGKILL is logged and left, never waited on forever. For an adopted daemon
// (cmd == nil) there is no handle to signal — best-effort skip.
func stopProcess(cmd *exec.Cmd, exited <-chan struct{}, addr string) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if exited == nil {
		// No exit channel (not started by Ensure): the listener is the only signal there is.
		_ = cmd.Process.Signal(syscall.SIGTERM)
		deadline := time.Now().Add(stopTermWait)
		for time.Now().Before(deadline) {
			if !healthy(addr) {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = cmd.Process.Kill()
		return
	}
	select {
	case <-exited:
		return // already reaped: nothing to signal, nothing worth logging
	default:
	}
	began := time.Now()
	ok, killed := awaitStop(func() { _ = cmd.Process.Signal(syscall.SIGTERM) },
		func() { _ = cmd.Process.Kill() }, exited, stopTermWait, stopKillWait)
	if !ok {
		log.Printf("opencode serve: pid %d still alive %v after SIGTERM and SIGKILL; not waiting further", cmd.Process.Pid, time.Since(began).Round(time.Millisecond))
		return
	}
	log.Printf("opencode serve: pid %d exited %v after SIGTERM (killed=%v)", cmd.Process.Pid, time.Since(began).Round(time.Millisecond), killed)
}

// awaitStop sends term, waits termWait for exited, then sends kill and waits killWait more.
// ok: the process exited; killed: it took a kill to get there.
func awaitStop(term, kill func(), exited <-chan struct{}, termWait, killWait time.Duration) (ok, killed bool) {
	select {
	case <-exited:
		return true, false // already reaped: nothing to signal
	default:
	}
	term()
	t := time.NewTimer(termWait)
	defer t.Stop()
	select {
	case <-exited:
		return true, false
	case <-t.C:
	}
	kill()
	k := time.NewTimer(killWait)
	defer k.Stop()
	select {
	case <-exited:
		return true, true
	case <-k.C:
		return false, true
	}
}

// --- SSE event monitor ------------------------------------------------------

// startEventMonitor runs monitorEvents for one generation, tracked by eventMonitors.
func (s *Supervisor) startEventMonitor(addr string, gen int) {
	eventMonitors.start(func(ctx context.Context) { s.monitorEvents(ctx, addr, gen) })
}

// monitorEvents subscribes to the serve's SSE stream (GET /api/event, every project) and
// dispatches to the thread handles. Unlike codex, no attach is needed. A disconnect while the
// generation is still current means the daemon is gone or wedged: verify via health and reconcile.
func (s *Supervisor) monitorEvents(ctx context.Context, addr string, gen int) {
	for {
		if s.Generation() != gen {
			return // superseded generation — its monitor exits quietly
		}
		err := s.streamEvents(ctx, addr, gen)
		if ctx.Err() != nil || s.Generation() != gen {
			return
		}
		if !healthy(addr) {
			// Owned daemon death is recorded by waitDaemon; an ADOPTED daemon's death
			// is only visible here. Either way handles must fall to unknown (§6-1).
			s.mu.Lock()
			wasUp := s.up
			ownerless := s.cmd == nil
			if s.up && s.gen == gen {
				s.up = false
			}
			s.mu.Unlock()
			if wasUp && ownerless {
				log.Printf("opencode serve: adopted daemon lost (gen %d): %v", gen, err)
				for _, h := range sharedHandles() {
					h.runtimeLost()
				}
				goReconcile("adopted daemon lost")
			}
			return
		}
		// Daemon alive, socket dropped (transient): resubscribe.
		select {
		case <-ctx.Done():
			return
		case <-s.resubscribeTimer():
		}
	}
}

func (s *Supervisor) resubscribeTimer() <-chan time.Time {
	if s.resubscribeAfter != nil {
		return s.resubscribeAfter()
	}
	return time.After(time.Second)
}

// sseClient has no timeout, and carries the same auth as every other call.
var sseClient = &http.Client{Transport: authTransport{}}

// streamEvents reads one SSE connection until it breaks. Returns the read error.
func (s *Supervisor) streamEvents(ctx context.Context, addr string, gen int) error {
	// Whatever ends this stream (EOF, a failed or refused reconnect, a hang) leaves a window
	// in which the daemon can start a tool nobody hears about, so the in-flight sets stop being
	// trusted the moment the stream is gone, not when the next one connects. A superseded
	// generation's monitor must not touch the handles of the current one.
	defer func() {
		if s.Generation() == gen {
			for _, h := range sharedHandles() {
				h.tools.Unknown()
			}
		}
	}()
	req, err := http.NewRequestWithContext(ctx, "GET", eventURL(addr), nil)
	if err != nil {
		return err
	}
	// No timeout: SSE is a long-lived stream (heartbeats keep it warm).
	res, err := sseClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("event stream: HTTP %d", res.StatusCode) // a 401 must not read as a clean EOF
	}
	// Events are not replayed across a reconnect, so a tool call announced during the gap is
	// invisible: the in-flight sets are unknown until a turn boundary shows up on this stream.
	for _, h := range sharedHandles() {
		h.tools.Unknown()
	}
	// A reading taken from here on is covered by this stream, one from before is not: a credential
	// event may be among the missed ones (oauthHeldLive).
	if stream := accountStreamUp(gen); stream != 0 {
		defer accountStreamDown(stream)
		coverAccount(stream)
	}
	return readServeEvents(res.Body, func() bool { return s.Generation() == gen })
}

// readServeEvents hands every event of an SSE body to handleServeEvent while current says the
// stream still belongs to the server that is running.
func readServeEvents(body io.Reader, current func() bool) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		if !current() {
			return nil
		}
		handleServeEvent([]byte(data))
	}
	return sc.Err()
}

// WithControlCtx builds a request context for short control calls.
func controlCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

// withoutEnv returns environ without the named variables.
func withoutEnv(environ []string, names ...string) []string {
	out := make([]string, 0, len(environ))
next:
	for _, kv := range environ {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}
