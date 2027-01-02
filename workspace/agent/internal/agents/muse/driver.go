package muse

import (
	"errors"
	"io"
	"log"
	"os/exec"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/managed"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// ledger makes a resend idempotent: the same ClientMessageID never starts two turns.
var ledger = agents.NewMsgLedger("muse-msgledger")

// NewDriver returns the muse managed driver for the driver registry.
func NewDriver() agents.Driver { return managedDriver{} }

type managedDriver struct{ agentImpl }

// Capabilities.
//
// ProcessModel is per-session-child: MSP can host several sessions per process, but the
// posture a host fixes for its lifetime includes --trust-workspace, and trust is a decision
// about a WORKING COPY. A shared host would trust the first session's repository on behalf of
// every repository loaded after it, which is not a trade to make for 73 MiB idle
// (ADR 0095 decision 3).
//
// Steer, DynamicModel and DynamicEffort are true because the wire really carries them
// (turn/steer, session/setModel, session/setReasoningEffort) and UpdateSettings below calls
// them. DynamicMode is false: Mode is AF's plan mode, and MSP has no method that sets it —
// session/setApprovalMode changes the approval posture, which decision 5 already maps to the
// launch-time permission choice. Reading one wire method as two different AF axes is how a
// capability table starts lying.
//
// Permissions is true, and muse is the first kind to declare it. Decision 13 calls it the one
// genuinely new capability, and what it declares is that this driver SUPPORTS the approval
// Interaction kind: it raises one, the read layer sends it out as `pendingApproval`, and the
// mirror's ApprovalCard answers it allow/deny through /respond. All of that is built and tested.
//
// ⚠️ It is not a promise that one will ever arrive. Measured (ADR 0095 P2-6), a muse session in
// a Workspace raises no approval at all, because the sandbox waiver gate A forced leaves the
// host's filesystem unrestricted and every tool call resolves `allow:policy` before the approval
// layer. That is why `Caps.PermissionChoice` — the member-visible half, a launch control — is
// FALSE while this stays true: this field has no consumer outside this process and promises the
// member nothing, and the code it describes is correct and ready if the posture ever changes.
// muse.go's Caps header carries the measurement.
//
// Questions is separately true and is a DIFFERENT channel: userInput/requested maps onto AF's
// existing question interaction field for field. Fork is true: `session/fork` is the wire
// method, and the agent's ForkSource / ResolveForkAt with the driver's forkSession are the
// path — measured end to end against the real host, cut point and all.
func (managedDriver) Capabilities() agents.Capabilities {
	return agents.Capabilities{
		ProcessModel:  "per-session-child",
		Steer:         true,
		DynamicModel:  true,
		DynamicEffort: true,
		Questions:     true,
		Permissions:   true,
		Fork:          true,
	}
}

// Resume returns the session's ThreadHandle, spawning `muse serve` and starting or reloading
// the muse session when needed.
func (managedDriver) Resume(m session.Meta) (agents.ThreadHandle, error) {
	h, err := managedDriver{}.resume(m)
	if err != nil {
		return nil, err
	}
	// Peer messages a halt, a shutdown or a crash left held become the first turns (#1255).
	agents.DeliverHeld(m.Name, h)
	return h, nil
}

// resume is Resume without the held peer messages.
func (managedDriver) resume(m session.Meta) (agents.ThreadHandle, error) {
	if m.Kind != session.KindMuse {
		return nil, errors.New("muse driver は muse セッション専用です")
	}
	if !session.DirExists(m.Dir) {
		return nil, agents.DirGoneErr(m.Dir)
	}
	if !Installed() {
		return nil, errors.New("Muse Code がインストールされていません（workspace-agent install-muse）")
	}
	// Fail-close, and here rather than in StartManagedSession: Resume is reached directly from
	// the turn, answer, carried-session and bridge paths and from the boot-time
	// ReconcileManaged, so a restart or a dead child would otherwise start an unclamped host —
	// eight subagents, workflows and the bundled foreign readers all enabled. Unlike MCP
	// materialisation, which logs and launches anyway by design, this refuses the start.
	if err := EnsureClamps(); err != nil {
		return nil, err
	}
	// No credential, no turn. `serve` has no `--provider echo` equivalent, so an unauthenticated
	// host accepts `session/start` and then ends every turn `authRequired` (P2-1) — a session
	// that looks healthy in the Console and can never answer. Refusing here names the fix
	// instead; the connection card is where it gets done (auth.go).
	//
	// It runs after the clamp gate deliberately: the clamps are the safety mechanism and must
	// be applied on every path that could spawn a host, and a sign-in that arrives later must
	// not find an unclamped file waiting for it.
	if !readCredential().Present {
		return nil, errors.New("Muse Code にログインしていません（設定 > エージェント > Muse Code でログイン）")
	}

	handlesMu.Lock()
	h := handles[m.Name]
	if h == nil {
		h = &threadHandle{
			name:    m.Name,
			dir:     m.CWD(),
			slotSid: slotSid(m),
			events:  make(chan agents.Event, 64),
			state:   agents.TurnUnknown,
		}
		handles[m.Name] = h
	}
	handlesMu.Unlock()

	h.mu.Lock()
	alive := h.alive && h.cl != nil
	h.mu.Unlock()
	if alive {
		return h, nil
	}

	// Serialize spawns per handle: boot's ReconcileManaged and a /turn arriving right after it
	// both call Resume, and an unserialized check-then-spawn starts two hosts for one session.
	h.spawnMu.Lock()
	defer h.spawnMu.Unlock()
	h.mu.Lock()
	if h.alive && h.cl != nil {
		h.mu.Unlock()
		return h, nil
	}
	if h.settings.Model == "" {
		h.settings.Model = m.Model
	}
	if h.settings.Effort == "" {
		h.settings.Effort = m.Effort
	}
	// The pending fork, carried until the slot actually opens a session. Cleared by the same
	// stored-session check openSession makes, so a slot that has already lived never re-forks
	// even though its meta keeps the provenance forever.
	if _, opened, err := sessions.Load(h.slotSid); !opened && (err == nil || errors.Is(err, fstore.ErrDamaged)) {
		h.forkFrom, h.forkAt = m.ForkFrom, m.ForkAt
	}
	// Whether to skip the permission prompt is resolved from meta and ui-prefs on every
	// Resume, not carried in ThreadSettings: "empty means unchanged" cannot make a bool
	// three-valued, so a re-spawn after a settings change still uses the value resolved here.
	h.bypass = agents.SkipPermissions(m)
	// From meta, never from the current setting: a session keeps the mode it was created with
	// across a stop and start, an Agent restart and a crashed host (#2535).
	h.contributor = m.MuseContributorMode
	st := h.settings
	h.mu.Unlock()

	if err := h.spawn(st); err != nil {
		return nil, err
	}

	base, _ := status.OOMKillCount()
	status.PersistExit(m.Name, status.ExitInfo{OOMBase: base})
	return h, nil
}

// --- handle registry ---------------------------------------------------------

var handlesMu sync.Mutex
var handles = map[string]*threadHandle{}

// managedKind is the shared scaffold over this registry (managed.Lifecycle); its hooks are set in
// init because they reach the registry themselves.
var managedKind = &managed.Lifecycle[*threadHandle]{
	Kind:    session.KindMuse,
	Name:    "muse",
	Mu:      &handlesMu,
	Handles: &handles,
	Ledger:  ledger,
}

// Shutdown stops a handle's child only through managed.Downer: a Down that drifts from it would be
// skipped without a word.
var _ managed.Downer = (*threadHandle)(nil)

func init() {
	managedKind.Resume = func(m session.Meta) error {
		_, err := managedDriver{}.Resume(m)
		return err
	}
	// A live host needs no reattach (the stopped check comes first).
	managedKind.SkipReconcile = func(m session.Meta) bool { return ManagedAlive(m.Name) }
	managedKind.LogReconcile = func(m session.Meta, reason string, err error) {
		log.Printf("muse: reconcile (%s) %s: %v", reason, m.Name, err)
	}
}

// Alive, Busy, HoldsEntry, Abort and Down are what managed.Lifecycle asks of a handle. A turn
// still starting (h.starting) counts as running.

func (h *threadHandle) Alive() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.alive
}

func (h *threadHandle) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.running || h.starting != "" || h.tq().Head() != nil || h.tq().Len() > 0
}

func (h *threadHandle) HoldsEntry() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.running || h.starting != "" || h.tq().Head() != nil
}

func (h *threadHandle) Abort() {
	h.mu.Lock()
	h.wait.Stop() // shutdown waits for other sessions: a change stored meanwhile starts no turn here
	running := h.running || h.starting != ""
	h.mu.Unlock()
	if running {
		_ = h.interruptAll()
	}
}

func (h *threadHandle) Down() (stop func()) {
	h.mu.Lock()
	h.alive, h.down = false, true
	h.wait.Stop()
	cmd, stdin, exited := h.cmd, h.stdin, h.exited
	h.mu.Unlock()
	return func() { stopChild(cmd, stdin, exited) }
}

func handleFor(name string) *threadHandle {
	h, _ := managedKind.Get(name)
	return h
}

func liveHandles() []*threadHandle { return managedKind.Live() }

// LiveHandle returns the session's handle without starting anything (agents.LiveHandles): the
// /turn queue edits must not bring a runtime up only to find nothing queued. The handle stays
// registered from Resume to DropHandle, a runtime death in between included, and the queue and
// the kept discards live on it for that whole time, so an entry the messages payload still
// shows can be removed without a respawn.
func (managedDriver) LiveHandle(m session.Meta) (agents.ThreadHandle, bool) {
	h := handleFor(m.Name)
	if h == nil {
		return nil, false
	}
	return h, true
}

var _ agents.LiveHandles = managedDriver{}

// DropHandle detaches a managed session from its host (stop / halt / archive / recreate):
// interrupt any running turn, close the child's stdin so it exits on its own terms, forget
// the handle. The conversation stays in muse's own session.jsonl, and a later Resume reloads
// it with session/resume.
func DropHandle(name string) {
	h, ok := managedKind.Take(name)
	if !ok {
		return
	}
	h.mu.Lock()
	h.alive, h.down, h.dropped = false, true, true
	h.wait.Stop()
	h.tq().DropAll() // teardown discards the queue (ADR 0105 decision 8)
	cmd, stdin, exited, running := h.cmd, h.stdin, h.exited, h.running || h.starting != ""
	h.mu.Unlock()
	if running {
		_ = h.interruptAll()
	}
	stopChild(cmd, stdin, exited)
}

// RemoveLedger drops the ClientMessageID ledger (/stop only — halt and archive keep it
// because they can be resumed).
func RemoveLedger(name string) { managedKind.RemoveLedger(name) }

// ManagedAlive reports whether the session has a live host.
func ManagedAlive(name string) bool { return managedKind.Alive(name) }

// ManagedBusy reports a turn running or queued — the refusal condition for an exclusive
// driver switch, and the wait condition for graceful shutdown.
func ManagedBusy(name string) bool { return managedKind.Busy(name) }

// ManagedInFlight reports that the handle holds an entry it took from the queue and has not
// settled. The pump gives its move-gate lease back once the runtime has the input, which can be
// before the runtime's own record (and so DriveState) shows the turn; a move asks this, under the
// exclusive gate, so it never starts in that window (ADR 0115 decision 11.2). Entries still
// queued do not count: the move carries them.
func ManagedInFlight(name string) bool { return managedKind.InFlight(name) }

// AbortManaged interrupts every running managed turn (the equivalent of the per-pane Ctrl-C
// in graceful shutdown).
func AbortManaged() { managedKind.Abort() }

// Shutdown terminates every host on agent exit. The conversation of record is muse's own
// session.jsonl, so the next boot's ReconcileManaged reattaches with session/resume.
func Shutdown() { managedKind.Shutdown() }

// ReconcileManaged re-attaches managed muse sessions after an Agent boot or a child death.
// It is mandatory for a per-session-child kind: without it a restart leaves every session
// showing as live with no host behind it. On failure the session stays stopped and the
// member's resume click retries.
func ReconcileManaged(reason string) { managedKind.Reconcile(reason) }

// stopChild closes stdin and waits briefly for the host to exit on its own before killing it.
// The graceful path matters: muse holds a flock on its settings file while it writes, and a
// SIGKILL mid-write is how a lock outlives the process that took it.
func stopChild(cmd *exec.Cmd, stdin io.Closer, exited <-chan struct{}) {
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd == nil || cmd.Process == nil {
		return
	}
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
	}
}
