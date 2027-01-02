package codex

// The managed codex driver (docs/log/27 P3): the second implementation of the Driver
// types (agents.Driver/ThreadHandle). It maps the turn state machine (§4), Interaction
// (§5) and reconciliation (§6) onto the shared app-server's WS JSON-RPC.
//
// API choices, from measurements (0.144.4, docs/log/27 §12.3):
//   - A turn is driven by `turn/start`. The response returns the turn id immediately
//     (status=inProgress); completion arrives as a `turn/completed` notification
//     (status: completed | interrupted | failed).
//   - `turn/steer` is real mid-turn injection, keyed on expectedTurnId (measured: the
//     user message joins the turn that is already running and shows up in the rest of
//     its answer). Unlike opencode's "queue it until the turn finishes", codex Steer
//     maps natively; it degrades to the queue only when no turn is running.
//   - interrupt = `turn/interrupt {threadId, turnId}` → turn/completed(interrupted).
//   - A settings change = `thread/settings/update` (requires experimentalApi, §12.1-4).
//     Model and effort are plain fields; the mode (plan/normal) folds into
//     collaborationMode {mode: plan|default, settings:{model, reasoning_effort}}.
//   - A question = the server-initiated request `item/tool/requestUserInput` (the
//     per-thread config `features.default_mode_request_user_input=true` has to be asked
//     for on both thread/start and thread/resume — by default it answers "unavailable in
//     this mode", measured). The reply is the JSON-RPC response
//     {answers: {qid: {answers: [label…]}}}. An unanswered request survives a dropped
//     connection: thread/resume redelivers it to the new connection (measured), which is
//     what makes reconciliation of a waiting question work by itself.
//   - After thread/resume a thread's approvalPolicy / sandboxPolicy can have fallen back
//     to the config defaults (measured: a thread created with dangerFullAccess looked
//     readOnly after resume). Re-assert never + dangerFullAccess with
//     thread/settings/update right after resume, to keep bypass operation (§5).
//
// ClientMessageID (§4) idempotency uses the kind-agnostic persistent ledger
// (agents.MsgLedger — the cross-process persistence of §9.5), and the id is also sent to
// codex as clientUserMessageId (measured: it round-trips in the item's clientId, for
// diagnostics and future matching).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/managed"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// ledger is the persistent ClientMessageID ledger: cross-process idempotency for resends (§9.5).
var ledger = agents.NewMsgLedger("codex-msgledger")

// NewDriver returns the managed codex Driver (driverOf looks it up from /turn and
// /respond). The read layer is kept as is by embedding agentImpl.
func NewDriver() agents.Driver { return managedDriver{} }

type managedDriver struct{ agentImpl }

// Capabilities (§3.1). Steer maps natively onto turn/steer. TUIAttach is false: codex's
// CLI route is an exclusive switch (stop→drain→resume, §2), not a parallel channel.
func (managedDriver) Capabilities() agents.Capabilities {
	return agents.Capabilities{
		ProcessModel:  "shared-daemon",
		Steer:         true,
		Fork:          true,
		DynamicModel:  true,
		DynamicEffort: true,
		DynamicMode:   true,
		Questions:     true,
	}
}

// threadFeatures is the per-thread config passed on every thread/start and thread/resume.
// The request_user_input tool is disabled by default on app-server threads (measured:
// "unavailable in this mode"), and the TUI does not enable it either (measured 0.144.3 /
// 0.144.5: in Default mode the TUI is refused the same way, only Plan mode turns it on
// automatically). The CLI route stays symmetric: buildProgram passes the same feature
// with -c.
var threadFeatures = map[string]any{"default_mode_request_user_input": true}

// threadConfig is the per-thread config: the features above, AF_SESSION_NAME and AF_WORK_DIR
// for the thread's shell tool calls (shell_environment_policy.set — the shared app-server's own environment
// cannot carry a per-session value), plus the MCP servers scoped to THIS session
// (docs/log/27 §9.3.1).
//
// A managed session's MCP child is spawned by the one shared app-server, so the
// process environment cannot carry a per-session AF_SESSION_NAME the way tmux does
// for the TUI route. The thread config is the only channel that varies per session,
// and it was measured to reach the spawned child — so the session name is stamped
// there and `propose_session_handoff` stops guessing from cwd.
//
// A thread map MERGES with the file config layers — $CODEX_HOME/config.toml and a
// trusted project's own .codex/config.toml both still apply — and for a shared name
// the thread definition wins (measured 0.147.0, docs/log/27 §9.3.1). So mcpreg restates
// ONLY the af entry: everything else, including servers af does not manage at all,
// comes through untouched. When there is nothing to override the key is omitted and
// the thread inherits everything, which is also the safe failure for an unreadable
// registry — the session name degrades to the cwd fallback and nothing else changes.
func threadConfig(slot string) map[string]any {
	cfg := map[string]any{"features": threadFeatures}
	set := map[string]any{}
	if session.ValidName(slot) {
		set[agents.SessionNameEnvVar] = slot
	}
	if wd := agents.SessionWorkDir(slot); wd != "" {
		set[agents.WorkDirEnvVar] = wd
	}
	if len(set) > 0 {
		cfg["shell_environment_policy"] = map[string]any{"set": set}
	}
	if servers, ok := threadMCPServers(slot); ok {
		cfg["mcp_servers"] = servers
	}
	return cfg
}

// sessionMCPDefs is a seam: the real registry reads the user's encrypted store, which
// a unit test must not touch.
var sessionMCPDefs = func() ([]mcpreg.ServerDef, error) { return mcpreg.ForSession(session.KindCodex) }

func threadMCPServers(slot string) (map[string]any, bool) {
	if slot == "" {
		return nil, false
	}
	defs, err := sessionMCPDefs()
	if err != nil {
		// Inherit config.toml rather than fail the thread: an unreadable registry
		// must not stop a session from starting.
		log.Printf("codex managed: cannot read the MCP registry, omitting the per-thread config (%s): %v", slot, err)
		return nil, false
	}
	return mcpreg.CodexThreadServers(defs, mcpreg.CodexThreadOpts{SessionName: slot})
}

// bypassPolicies is AF's unattended-operation policy: the same meaning as the TUI route's
// --dangerously-bypass-… flags, with the container as the sandbox.
func bypassPolicies() map[string]any {
	return map[string]any{
		"approvalPolicy": "never",
		"sandboxPolicy":  map[string]any{"type": "dangerFullAccess"},
	}
}

// Resume returns the session's ThreadHandle, creating the runtime thread when
// none exists yet (Driver interface: start a new one when there is none). It doubles as
// the shared reconciliation procedure of §6: secure the runtime and writer connection →
// resolve the thread (resume/fork/start) → re-assert the policies → apply the snapshot.
// Live subscription is permanent per generation on the writer connection.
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
func (d managedDriver) resume(m session.Meta) (agents.ThreadHandle, error) {
	if m.Kind != session.KindCodex {
		return nil, errors.New("codex driver は codex セッション専用です")
	}
	if !session.DirExists(m.Dir) {
		return nil, agents.DirGoneErr(m.Dir)
	}
	cl, gen, err := Serve().Ensure()
	if err != nil {
		return nil, err
	}
	return d.resumeThread(m, cl, gen)
}

func (managedDriver) resumeThread(m session.Meta, cl *appClient, gen int) (agents.ThreadHandle, error) {
	var err error
	slotSid := session.UUID(m.Dir, m.Name) // identity: the working copy, never the subdir
	cwd := m.CWD()                         // where the thread runs (Dir, or a chosen subdir)
	handlesMu.Lock()
	h := handles[m.Name]
	if h == nil {
		h = &threadHandle{
			name:    m.Name,
			dir:     cwd,
			slotSid: slotSid,
			events:  make(chan agents.Event, 64),
		}
		handles[m.Name] = h
	}
	handlesMu.Unlock()

	h.resumeMu.Lock()
	defer h.resumeMu.Unlock()

	h.mu.Lock()
	if h.alive && h.gen == gen && h.tid != "" {
		h.mu.Unlock()
		return h, nil
	}
	if h.settings.Model == "" {
		h.settings.Model = m.Model // launch-time default (UpdateSettings overwrites it on a change)
	}
	if h.settings.Effort == "" {
		h.settings.Effort = m.Effort
	}
	if h.settings.Mode == "" {
		h.settings.Mode = m.Mode
	}
	tid := h.tid
	h.mu.Unlock()

	if tid == "" {
		tid = sids.Read(slotSid)
	}
	h.project.reconnected(cl) // before its reader can hear of the thread
	var st threadSnapshotWire
	if tid != "" {
		st, err = threadResume(cl, tid, cwd, m.Name)
		if err != nil {
			// A thread whose daemon restarted before its first turn has no rollout and
			// cannot be resumed (§12.1-5); the conversation is still empty, so replace it
			// with a fresh start. On any other error, minting a new thread would repoint
			// sids and hide the conversation, so fail honestly instead.
			if !strings.Contains(err.Error(), "no rollout found") {
				return nil, err
			}
			tid = ""
		}
	}
	// A reset that stopped between its two writes goes first, before anything moves the recorded
	// thread past it and makes it read as done.
	if err := dropUnfinishedReset(slotSid); err != nil {
		return nil, err
	}
	// A conversation that was reset is not forked again when its empty thread is lost.
	wasReset := len(left(slotSid, sids.Read(slotSid))) > 0
	if tid == "" {
		if m.ForkFrom != "" && !wasReset {
			st, err = threadFork(cl, m.ForkFrom, cwd, m.ForkAt, m.Name)
		} else {
			if err := prepareFreshLaunch(); err != nil {
				return nil, err
			}
			st, err = threadStart(cl, cwd, firstNonEmpty(h.settings.Model, m.Model), m.Name)
		}
		if err != nil {
			return nil, err
		}
		tid = st.threadID
		// The same slot mapping as the TUI route's hook capture (RememberSid): the read
		// layer's rolloutPath (sids.Read) and the exclusive switch (one conversation kept
		// across cli⇄managed) both ride on it.
		// Before input is taken: a turn in a thread the disk does not name would be lost.
		if err := sids.Put(slotSid, tid); err != nil {
			return nil, err
		}
		rolloutPaths.forget(tid)
		if wasReset {
			h.project.note(blockGone) // the block the reset put in went with the thread it replaces
		}
	}
	// A stop had the observer stay off this thread (release.go); the managed session owns it
	// again now.
	RestoreObservedThread(tid)
	watchAFStartup(tid, m.Name)
	// After resume the policies can have fallen back to the config defaults (measured), so
	// re-assert them. A failure is not fatal: the turn still runs, only on the readOnly side.
	if _, err := cl.call("thread/settings/update", mergeMaps(map[string]any{"threadId": tid}, bypassPolicies()), 10*time.Second); err != nil {
		log.Printf("codex managed: policy re-assert %s: %v", m.Name, err)
	}

	h.project.subscribed() // before the handle takes input again
	h.mu.Lock()
	h.client, h.gen, h.tid, h.alive = cl, gen, tid, true
	if st.model != "" {
		h.curModel = st.model
		if h.settings.Model == "" {
			h.settings.Model = st.model // so GET /settings returns the effective value
		}
	}
	// reconcile (§6-4): the server state resume returned is the truth. A turn still running
	// (started by the previous Agent process) has its turnId taken over here and is settled
	// by the turn/completed notification. If a question is pending, the request is
	// redelivered right after (measured).
	switch {
	case st.active && st.waitingInput:
		h.state = agents.TurnWaitingInteraction
	case st.active:
		h.state = agents.TurnRunning
	default:
		h.state = agents.TurnCompleted
	}
	h.running = st.active
	h.turnID = st.inProgressTurn
	if !st.waitingInput {
		h.inter = nil
	}
	h.restoreAsks(cl, st.asks)
	h.mu.Unlock()

	// thread/start only accepts model; effort and collaboration mode belong to
	// thread/settings/update. Re-apply the value chosen in the creation UI and the dynamic
	// settings persisted in Meta to the native thread before the first turn (and after a
	// daemon reconnect or a fork). Making this best-effort would let the UI selection and
	// the real inference settings diverge silently, so when the user specified something a
	// failure is returned as a Resume failure.
	if m.Model != "" || m.Effort != "" || m.Mode != "" {
		if err := h.UpdateSettings(agents.ThreadSettings{Model: m.Model, Effort: m.Effort, Mode: m.Mode}); err != nil {
			h.mu.Lock()
			h.alive = false // retry applying the settings on the next Resume
			h.mu.Unlock()
			return nil, fmt.Errorf("codex thread の実行設定を反映できませんでした: %w", err)
		}
	}

	_ = h.settleProject(cl)

	// After a daemon death ends the pump, already-sent input can still sit in the queue
	// (§31). Unless Resume restarts it here, submitted prompts stay stranded.
	h.mu.Lock()
	if h.tq().Len() > 0 && !h.pumping && !h.running {
		h.pumping = true
		go h.pump()
	}
	h.mu.Unlock()

	// Baseline for exit recording (the same role as in the opencode driver and tui startSessionTmux).
	base, _ := status.OOMKillCount()
	status.PersistExit(m.Name, status.ExitInfo{OOMBase: base})
	return h, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func mergeMaps(dst map[string]any, src map[string]any) map[string]any {
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// --- thread RPC helpers --------------------------------------------------------

// threadSnapshotWire is what Resume needs back from thread/start, resume and fork.
type threadSnapshotWire struct {
	threadID       string
	model          string
	active         bool
	waitingInput   bool
	inProgressTurn string
	asks           []*asyncAsk // the async questions still open in the thread
}

func parseThreadResult(res json.RawMessage) (threadSnapshotWire, error) {
	var p struct {
		Model  string `json:"model"`
		Thread struct {
			ID     string `json:"id"`
			Status struct {
				Type        string   `json:"type"`
				ActiveFlags []string `json:"activeFlags"`
			} `json:"status"`
			Turns []wireTurn `json:"turns"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(res, &p); err != nil || p.Thread.ID == "" {
		return threadSnapshotWire{}, errors.New("thread 応答を解釈できません")
	}
	st := threadSnapshotWire{threadID: p.Thread.ID, model: p.Model}
	st.active = p.Thread.Status.Type == "active"
	for _, f := range p.Thread.Status.ActiveFlags {
		if f == "waitingOnUserInput" {
			st.waitingInput = true
		}
	}
	for _, t := range p.Thread.Turns {
		if t.Status == "inProgress" {
			st.inProgressTurn = t.ID
		}
	}
	st.asks = openAsks(p.Thread.Turns)
	return st, nil
}

func threadStart(cl *appClient, cwd, model, slot string) (threadSnapshotWire, error) {
	return threadStartWithin(cl, cwd, model, slot, 30*time.Second)
}

func threadStartWithin(cl *appClient, cwd, model, slot string, limit time.Duration) (threadSnapshotWire, error) {
	params := mergeMaps(map[string]any{"cwd": cwd, "config": threadConfig(slot)}, bypassPolicies())
	if model != "" {
		params["model"] = model
	}
	res, err := cl.call("thread/start", params, limit)
	if err != nil {
		return threadSnapshotWire{}, fmt.Errorf("codex thread の作成に失敗しました: %w", err)
	}
	return parseThreadResult(res)
}

func threadResume(cl *appClient, tid, cwd, slot string) (threadSnapshotWire, error) {
	params := map[string]any{"threadId": tid, "cwd": cwd, "config": threadConfig(slot)}
	res, err := cl.call("thread/resume", params, 30*time.Second)
	if err != nil {
		return threadSnapshotWire{}, err
	}
	return parseThreadResult(res)
}

// threadFork copies src into a NEW thread. lastTurnId, when non-empty, is the last turn
// the fork keeps — **inclusive**: codex omits every turn after it (docs/log/55 §55.2). The
// translation from the Console's exclusive anchor happened in ResolveForkAt; by the time
// it reaches here it is already "the turn to fork through". Empty = the whole thread.
func threadFork(cl *appClient, src, cwd, lastTurnID, slot string) (threadSnapshotWire, error) {
	params := mergeMaps(map[string]any{"threadId": src, "cwd": cwd, "config": threadConfig(slot)}, bypassPolicies())
	if lastTurnID != "" {
		params["lastTurnId"] = lastTurnID
	}
	res, err := cl.call("thread/fork", params, 30*time.Second)
	if err != nil {
		if lastTurnID != "" {
			// codex refuses a turn that is still in progress; that is about the anchor we
			// sent, not about the daemon, so don't report it as a generic fork failure.
			return threadSnapshotWire{}, fmt.Errorf("codex が分岐点を受け付けませんでした: %w", err)
		}
		return threadSnapshotWire{}, fmt.Errorf("codex thread の分岐に失敗しました: %w", err)
	}
	return parseThreadResult(res)
}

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

// --- handle registry ---------------------------------------------------------

var handlesMu sync.Mutex
var handles = map[string]*threadHandle{}

// managedKind is the shared scaffold over this registry (managed.Lifecycle); its hooks are set in
// init because they reach the registry themselves.
var managedKind = &managed.Lifecycle[*threadHandle]{
	Kind:    session.KindCodex,
	Name:    "codex",
	Mu:      &handlesMu,
	Handles: &handles,
	Ledger:  ledger,
}

func init() {
	managedKind.Resume = func(m session.Meta) error {
		_, err := managedDriver{}.Resume(m)
		return err
	}
	// ReconcileClaim is read at each call: sessionx fills the seam after init.
	managedKind.Claim = func(name string) (func(), bool) { return ReconcileClaim(name) }
}

// Alive, Busy, HoldsEntry and Abort are what managed.Lifecycle asks of a handle.

func (h *threadHandle) Alive() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.alive
}

func (h *threadHandle) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.running || h.turnID != "" || h.tq().Len() > 0
}

func (h *threadHandle) HoldsEntry() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.running || h.turnID != "" || h.tq().Head() != nil
}

func (h *threadHandle) Abort() {
	h.mu.Lock()
	running := h.running
	h.wait.Stop() // shutdown waits for other sessions: a change stored meanwhile starts no turn here
	h.mu.Unlock()
	if running {
		_ = h.interruptAll()
	}
}

func handleFor(name string) *threadHandle {
	h, _ := managedKind.Get(name)
	return h
}

// handleByTid finds the live handle owning a codex thread id.
func handleByTid(tid string) *threadHandle {
	if tid == "" {
		return nil
	}
	handlesMu.Lock()
	defer handlesMu.Unlock()
	for _, h := range handles {
		h.mu.Lock()
		match := h.tid == tid
		h.mu.Unlock()
		if match {
			return h
		}
	}
	return nil
}

func liveHandles() []*threadHandle { return managedKind.Live() }

// DropHandle detaches a managed session from its runtime handle (stop / halt /
// archive / exclusive switch): interrupt any running turn, unsubscribe the writer
// connection from the thread, have the observer let go of it too (release.go), forget
// the handle. The conversation's source of truth (the rollout) stays, and a later Resume
// (or the TUI's `codex resume`, once the server has unloaded the thread) reattaches.
func DropHandle(name string) {
	h, ok := managedKind.Take(name)
	if !ok {
		return
	}
	h.mu.Lock()
	cl, tid, turnID, running := h.client, h.tid, h.turnID, h.running
	h.alive = false
	h.dropped = true
	h.wait.Stop()
	// A stop carried the question over before it came here (sessionx.PromoteCarriedFor).
	h.withdrawAsks("")
	// Teardown discards the queue (ADR 0105 decision 8). An input whose turn/start is in flight
	// is left a pending stop, so the turn it creates is interrupted when the answer names it.
	h.tq().DropAll()
	h.tq().Interrupt(agents.InterruptOpts{DiscardQueue: true}, running || turnID != "")
	// The handle is out of the registry, so the turn/completed our turn/interrupt produces
	// reaches nobody: end the pump's wait here, or it lives until the connection drops. A turn
	// still starting reads it once turn/start answers, after delivering its pending stop.
	if end := h.turnEnd; end != nil {
		select {
		case end <- agents.TurnCancelled:
		default:
		}
	}
	h.mu.Unlock()
	if tid != "" {
		forgetAFStartup(tid)
		ReleaseObservedThread(tid)
		// The observer's turn/completed is what clears a compaction cut off without its
		// item/completed; released, it never sees the interrupted turn end, and the thread would
		// read "compacting" on its next Resume or Terminal launch.
		SetCompacting(tid, false)
	}
	if cl == nil {
		return
	}
	if running && turnID != "" {
		_, _ = cl.call("turn/interrupt", map[string]any{"threadId": tid, "turnId": turnID}, 10*time.Second)
	}
	if tid != "" {
		// Do not leave a thread on a connection nobody watches (saves daemon memory and notifications).
		_, _ = cl.call("thread/unsubscribe", map[string]any{"threadId": tid}, 10*time.Second)
	}
}

// RemoveLedger drops a session's ClientMessageID ledger (/stop only, where the slot's
// identity is discarded with it; halt/archive keep it because the session can resume).
func RemoveLedger(name string) { managedKind.RemoveLedger(name) }

// ManagedAlive reports whether the session has a live runtime handle — the
// managed counterpart of tmuxx.HasSession for the sessions list.
func ManagedAlive(name string) bool { return managedKind.Alive(name) }

// ManagedBusy reports a turn is running or queued (the wait/refuse condition for a
// graceful shutdown and for the exclusive switch).
func ManagedBusy(name string) bool { return managedKind.Busy(name) }

// ManagedInFlight reports that the handle holds an entry it took from the queue and has not
// settled. The pump gives its move-gate lease back once the runtime has the input, which can be
// before the runtime's own record (and so DriveState) shows the turn; a move asks this, under the
// exclusive gate, so it never starts in that window (ADR 0115 decision 11.2). Entries still
// queued do not count: the move carries them.
func ManagedInFlight(name string) bool { return managedKind.InFlight(name) }

// AbortManaged interrupts every running managed turn (the equivalent of graceful
// shutdown's per-pane Ctrl-C, §10.2-8).
func AbortManaged() { managedKind.Abort() }

// Shutdown stops the shared daemon through its supervisor (Serve). Call it only after
// AbortManaged, so the daemon's drain has no turn left to wait for.
func Shutdown() { Serve().Shutdown() }

// ReconcileManaged re-attaches managed codex sessions after an Agent boot,
// daemon restart or writer loss (§6). It covers every managed meta that is not treated as
// stopped. On failure the session stays stopped and is retried when the user clicks resume
// (/start).
func ReconcileManaged(reason string) { managedKind.Reconcile(reason) }

// ReconcileClaim is the seam package sessionx fills with its switch guard: ReconcileManaged
// resumes from a meta it read before a switch to Terminal may have begun, so it takes the same
// claim as every other Managed Resume, or it would load the thread again behind Terminal
// metadata. ok=false skips the session; release ends the claim.
var ReconcileClaim = func(name string) (release func(), ok bool) { return func() {}, true }

// reconcileAll is the supervisor-facing wrapper (serve.go, after a daemon death or restart).
func reconcileAll(reason string) { ReconcileManaged(reason) }

// --- thread handle -----------------------------------------------------------

type threadHandle struct {
	name    string
	dir     string
	slotSid string

	// resumeMu serializes Resume end-to-end: its check-then-act (no tid → start a
	// new native thread + sids.Write) spans network calls, and two concurrent
	// Resumes (waitDaemon + writerLost reconcile, or a user /start) would mint two
	// threads and orphan one (§32).
	resumeMu sync.Mutex

	mu      sync.Mutex
	client  *appClient
	gen     int
	tid     string
	alive   bool
	state   agents.TurnState
	running bool // the runtime has an active turn (pump-driven, or taken over by resume)
	pumping bool
	// beside counts the turn records written outside the pump (a completion no pump waits for), so
	// pumping does not show them. Production never waits; a test must, since they write under HOME.
	beside  sync.WaitGroup
	turnID  string // the active turn (the target of turn/steer and turn/interrupt)
	turnEnd chan agents.TurnState
	// dropped is set by DropHandle. A pump that committed an input just before it installs
	// turnEnd after the teardown, which could no longer end its wait; runTurn reads this instead.
	dropped bool
	// wait is for the input put back because its mark did not stand.
	wait agents.SettleWait
	// stopAsked is a stop of the member's aimed at a turn still on its way out.
	stopAsked bool
	// q is the input queue and the whole of ADR 0105's stop rules (agents.TurnQueue); every
	// call holds mu. Read it through tq.
	q             *agents.TurnQueue
	settings      agents.ThreadSettings
	curModel      string              // latest effective model (from settings/updated and thread responses; required as collaborationMode.settings.model on a mode switch)
	inter         *agents.Interaction // pending question (the contents of waiting_interaction)
	interQ        []string            // question ids (keys of the answer map, same order as Interaction.Questions)
	interReq      json.RawMessage     // JSON-RPC id of the server request (scoped to the interCl connection)
	interCl       *appClient
	interSent     *agents.Interaction  // the pending one that a reply is out for: it takes no second
	asks          []*asyncAsk          // async questions waiting, oldest first (async_question.go); read the one shown through pending
	askDone       map[string]bool      // async question ids answered or withdrawn
	answering     map[string]*asyncAsk // ClientMessageID of an answer on its way -> its question
	instead       string               // ClientMessageID of the member's input on its way in place of an answer (replaceAsks)
	events        chan agents.Event
	turnStartedAt time.Time   // when runTurn began the current/last turn (the failure's start for the login recovery)
	lastErr       *codexError // failure detail of the last turn (errors.go); managedEnrich appends
	// it as a synthetic trailing error turn until clearLastError runs at the next turn start.

	bg bgCache // the thread's background terminals, for BackgroundWork (background.go)

	// act stamps every message the runtime sends for this handle, for the busy-row progress bound
	// (ManagedProgress). items holds the items (tool calls, messages) started and not completed.
	act   agents.Activity
	items agents.InFlight

	project projectDebt // the project's block that a compaction took (project_block.go)
}

// tq returns the handle's queue, creating it on first use. Caller holds h.mu.
func (h *threadHandle) tq() *agents.TurnQueue {
	if h.q == nil {
		h.q = agents.NewTurnQueue(h.name, ledger, agents.LedgerAtAccept)
	}
	return h.q
}

// setLastError / clearLastError / turnError manage the failure detail managedEnrich
// injects as a synthetic transcript turn (§10.2-5). In-memory only — matches h.inter's
// lifetime, since neither survives a process restart and both are re-derived by
// reconciliation instead of persisted.
func (h *threadHandle) setLastError(e codexError) {
	h.mu.Lock()
	ce := e
	if ce.at.IsZero() {
		ce.at = time.Now()
	}
	if ce.started.IsZero() {
		ce.started = h.turnStartedAt
	}
	h.lastErr = &ce
	h.mu.Unlock()
}

func (h *threadHandle) clearLastError() {
	h.mu.Lock()
	h.lastErr = nil
	h.mu.Unlock()
}

func (h *threadHandle) turnError() *codexError {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastErr
}

// emit pushes an event without ever blocking a state transition (drop on overflow —
// events are advisory; the source of truth is Snapshot + the native store, §6).
func (h *threadHandle) emit(e agents.Event) {
	select {
	case h.events <- e:
	default:
	}
}

func (h *threadHandle) setState(st agents.TurnState) {
	h.mu.Lock()
	h.state = st
	h.mu.Unlock()
	h.emit(agents.Event{Kind: "turn_state", TurnState: st})
}

// runtimeLost drops the handle to unknown (§6-1: the honest state on disconnect). The pump's
// wait (if any) unblocks via turnEnd and keeps unknown until reconcile resolves it.
func (h *threadHandle) runtimeLost() {
	h.items.Unknown()
	h.mu.Lock()
	h.alive = false
	h.state = agents.TurnUnknown
	end := h.turnEnd
	h.mu.Unlock()
	if end != nil {
		select {
		case end <- agents.TurnUnknown:
		default:
		}
	}
	h.emit(agents.Event{Kind: "turn_state", TurnState: agents.TurnUnknown})
}

// --- ThreadHandle interface ---------------------------------------------------

// Send starts a turn (turn/start), queueing behind a running one.
func (h *threadHandle) Send(in agents.TurnInput) error {
	_, err := h.SendQueued(in)
	return err
}

// SendQueued is Send reporting whether the input was held behind a running turn.
func (h *threadHandle) SendQueued(in agents.TurnInput) (bool, error) {
	h.mu.Lock()
	steer := h.memberSteersPastAsk(in)
	h.mu.Unlock()
	if steer {
		return false, h.Steer(in)
	}
	return h.accept(in)
}

// Steer injects a follow-up into the RUNNING turn via native turn/steer (measured: keyed
// on expectedTurnId, it joins the same turn). When no turn is running (a race just after
// one completed, say) it degrades to the queue and goes in as the next turn.
func (h *threadHandle) Steer(in agents.TurnInput) error {
	if strings.TrimSpace(in.Prompt) == "" && len(in.Attachments) == 0 {
		return errors.New("empty prompt")
	}
	in.ClientMessageID = agents.NormalizeMsgID(in.ClientMessageID)
	h.mu.Lock()
	if !h.alive {
		h.mu.Unlock()
		return errors.New("runtime が停止しています（再開してください）")
	}
	if h.refusesInput(in) {
		h.mu.Unlock()
		return agents.ErrQuestionPending
	}
	cl, tid, turnID, running := h.client, h.tid, h.turnID, h.running
	h.mu.Unlock()
	if !running || turnID == "" {
		_, err := h.accept(in)
		return err
	}
	// A native steer bypasses the queue, but not its resend check and ledger record, and new
	// member input ends a stop episode however it arrives.
	h.mu.Lock()
	_, dup := h.tq().AcceptOutside(in)
	if !dup {
		h.replaceAsks(in)
	}
	h.mu.Unlock()
	if dup {
		return nil // resend: the ledger makes it idempotent (§4)
	}
	if err := h.afterProject(cl, func(admit func() bool) error { return steerTurn(cl, tid, turnID, in, admit) }); err != nil {
		// The turn just ended, or similar: keep the intent (the follow-up input) as the next turn.
		h.mu.Lock()
		h.tq().AcceptRecorded(in)
		start := !h.pumping
		if start {
			h.pumping = true
		}
		h.mu.Unlock()
		if start {
			go h.pump()
		}
		return nil
	}
	agents.NoteInputTaken(h.name, in)
	h.mu.Lock()
	h.insteadOver(in.ClientMessageID)
	h.noteIdleAsk() // the turn that took it can have ended before the reply came
	h.mu.Unlock()
	return nil
}

// accept queues the input and starts the pump when none runs. queued reports that the input
// waits behind a running turn (or behind earlier queued input) rather than starting now.
func (h *threadHandle) accept(in agents.TurnInput) (queued bool, err error) {
	if strings.TrimSpace(in.Prompt) == "" && len(in.Attachments) == 0 {
		return false, errors.New("empty prompt")
	}
	in.ClientMessageID = agents.NormalizeMsgID(in.ClientMessageID)
	h.mu.Lock()
	if !h.alive {
		h.mu.Unlock()
		return false, errors.New("runtime が停止しています（再開してください）")
	}
	if h.refusesInput(in) {
		// Free text sent while a question is pending invites a wrong answer (the same
		// judgement as /input's question_pending guard); steer to the structured
		// answer (Respond).
		h.mu.Unlock()
		return false, agents.ErrQuestionPending
	}
	if _, dup := h.tq().Accept(in); dup {
		h.mu.Unlock()
		return false, nil // resend: the ledger makes it idempotent (§4)
	}
	// The running turn can be asleep until its question is answered, and an OwnTurn input waits for
	// that turn to end: withdrawing the question here would block both.
	if !in.OwnTurn || !h.running {
		h.replaceAsks(in)
	}
	// An externally running turn taken over by Resume has no pump goroutine. In that case
	// wait until the turn/completed dispatcher wakes the queue, so no second turn/start is
	// issued.
	start := !h.pumping && !h.running
	if start {
		h.pumping = true
	}
	queued = h.running || h.tq().Len() > 1
	if queued && h.state != agents.TurnInterrupting && h.state != agents.TurnWaitingInteraction {
		h.state = agents.TurnQueued
	}
	h.mu.Unlock()
	if start {
		go h.pump()
	}
	return queued, nil
}

// pump processes the queue serially: run one turn/start, wait for its
// turn/completed (the dispatcher delivers it through turnEnd), repeat.
func (h *threadHandle) pump() {
	for {
		// Each entry gets a lease of its own on the session's lifecycle gate (ADR 0115 decision
		// 11.1), taken before it leaves the queue and held until turn/start is answered. The input
		// path that queued it released its lease at the accept, so a move finds every accepted
		// entry either in the thread or still queued, where its snapshot reads it. Taken without
		// h.mu: a move reads the queue under h.mu while it holds the gate.
		lease, err := lifegate.Enter(context.Background(), h.name)
		if err != nil {
			h.parkForMove(err)
			return
		}
		h.mu.Lock()
		var t *agents.Taken
		if h.alive && !h.running && !h.wait.Holds(h.tq()) {
			t = h.tq().Take()
		}
		if h.wait.Spent(h.tq()) {
			h.idleIfEmptyLocked()
		}
		if t == nil {
			// Settle the stop inside the same lock accept takes. A gap between the empty
			// check and a defer would strand input arriving in it: it sees pumping=true
			// and never starts a pump.
			h.pumping = false
			h.mu.Unlock()
			lease.Release()
			return
		}
		// Nothing waits between taking and sending, so the entry is committed at once: from
		// here a stop can only reach it through the turn it becomes (runTurn's Received).
		// Refused: a drop reported it as not run (TurnQueue.Commit), so it never starts.
		if !h.tq().CommitKeeping(t) {
			h.mu.Unlock()
			lease.Release()
			continue
		}
		h.running, h.stopAsked = true, false
		gen := h.gen
		h.mu.Unlock()

		if h.runTurn(t, gen, lease) {
			return // put back: putBack has ended the turn and this pump
		}

		h.turnSettled(t, gen)
	}
}

func (h *threadHandle) turnSettled(t *agents.Taken, gen int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tq().Settle(t)
	if h.gen == gen {
		h.running = false
	}
	h.noteIdleAsk() // after a reconnect too: what this turn was to settle is settled nowhere else
}

// parkForMove stops a pump that a move refused, leaving its input queued for the move's
// snapshot. If the move rolls back, the gate reopens and the pump starts again. The second look
// covers a reopen that ran before the callback was registered or while pumping was still set,
// when resumePump would have found nothing to do.
//
// A meta the gate could not read is not a move: nothing will reopen it, so the pump looks again
// after a pause instead.
func (h *threadHandle) parkForMove(err error) {
	if errors.Is(err, lifegate.ErrMetaUnreadable) {
		h.mu.Lock()
		h.pumping = false
		h.mu.Unlock()
		time.AfterFunc(time.Second, h.resumePump)
		return
	}
	lifegate.WhenReopened(h.name, h.resumePump)
	h.mu.Lock()
	h.pumping = false
	h.mu.Unlock()
	if !lifegate.Closed(h.name) {
		h.resumePump()
	}
}

// resumePump starts the pump for what is queued, unless one runs or a turn does (its
// turn/completed wakes the queue).
func (h *threadHandle) resumePump() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.resumePumpLocked()
}

func (h *threadHandle) resumePumpLocked() {
	if !h.pumping && !h.running && h.alive && h.tq().Len() > 0 {
		h.pumping = true
		go h.pump()
	}
}

// runTurn executes ONE turn: turn/start → wait for the dispatcher-delivered
// terminal state. The dispatcher (turn/started, turn/completed) owns the status store
// (the stand-in for hooks, read by WireLive's fallback and by anySessionWorking); here
// only the optimistic working mark is written ahead of it.
//
// lease is the entry's hold on the lifecycle gate (pump), released once turn/start is answered:
// from then the input is in the thread, or the start failed and it is gone either way. A turn
// can run for hours and must not hold a move off.
//
// waits reports that the input is back in the queue because its mark did not stand: the turn and
// the pump have ended, and h.wait starts the next one.
func (h *threadHandle) runTurn(t *agents.Taken, gen int, lease *lifegate.Lease) (waits bool) {
	defer lease.Release()
	in := t.In
	agents.MarkTurnStartingRun(h.slotSid, in)
	h.clearLastError() // a new turn starting means the previous turn's synthetic error is done
	h.mu.Lock()
	h.turnStartedAt = time.Now()
	h.mu.Unlock()
	h.setState(agents.TurnStarting)
	changes := h.beginTurnChanges() // before turn/start: nothing of the turn has run yet
	h.mu.Lock()
	cl, tid := h.client, h.tid
	end := make(chan agents.TurnState, 1)
	h.turnEnd = end
	if h.dropped {
		// DropHandle ran between the pump's commit and here. The committed input still goes out
		// and its pending stop is delivered below; only the wait must not outlive the handle.
		end <- agents.TurnCancelled
	}
	h.mu.Unlock()

	var res json.RawMessage
	lost := false // a drop claimed the input
	var mark agents.SendMark
	stale := false // mark did not stand: nothing was written, and the input goes back
	err := h.afterProject(cl, func(admit func() bool) (err error) {
		// A pause can have come or a draft lapsed since Commit, and the wait for the project's
		// block can be long.
		mark = agents.MarkSend(in)
		h.mu.Lock()
		held := h.tq().HeldBackNow(in)
		h.mu.Unlock()
		if held {
			return errHeldBack
		}
		if !mark.Stands() {
			return errUnsettled
		}
		res, err = cl.callIf("turn/start", map[string]any{
			"threadId":            tid,
			"input":               buildInput(in),
			"clientUserMessageId": in.ClientMessageID,
		}, 30*time.Second, func() bool {
			write, gone := h.tq().Claim(t, func() bool {
				stale = !mark.Stands()
				return !stale && (admit == nil || admit())
			})
			lost = gone
			return write
		})
		// Said here: errNotAdmitted would have afterProject settle the block again first, with the
		// lease held, for an input that is not going out.
		if errors.Is(err, errNotAdmitted) {
			switch {
			case lost:
				return errUnsent
			case stale:
				return errUnsettled
			}
		}
		return err
	})
	if errors.Is(err, errUnsettled) {
		return h.putBack(t, gen, end, mark)
	}
	if errors.Is(err, errHeldBack) || errors.Is(err, errUnsent) {
		// Before the lease goes: a move must find the input queued or waiting.
		h.unsend(t, gen, end)
		return false
	}
	h.tq().Claim(t, nil) // also when the send ended before the writer: the start failed, and nothing resends it
	lease.Release()
	if err != nil {
		_, refused := codexErrorFromRPC(err)
		agents.NoteInputNotTaken(h.name, in, refused)
		h.mu.Lock()
		sameGen := h.gen == gen
		if h.turnEnd == end {
			h.turnEnd = nil
		}
		alive := h.alive
		h.reopenAsk(in.ClientMessageID)
		h.insteadOver(in.ClientMessageID)
		waiting := h.waitingAsk("")
		h.mu.Unlock()
		if !sameGen {
			return false // reconciliation already installed a new-generation snapshot
		}
		st := agents.TurnUnknown // disconnected: left to §6, and not reported
		failure := ""
		if alive {
			log.Printf("codex managed: turn/start %s: %v", h.name, err)
			st = agents.TurnFailed
			// When turn/start is refused outright with a JSON-RPC error (measured: sending
			// with the usage limit exhausted), no turn is created and nothing is written to
			// the rollout, not even the user's own message. Without picking up the reason,
			// the notification and the report carry an empty string and can only say
			// "failed", and the mirror's pending echo never finds anything to match and
			// never clears (pendingEcho.echoLanded). The error turn synthesized here stands
			// in for both, through managedEnrich.
			if ce, ok := codexErrorFromRPC(err); ok {
				failure = ce.summary()
				h.setLastError(ce)
			} else {
				failure = "[error] " + err.Error()
			}
		}
		agents.MarkTurnEndLeaving(h.slotSid, st, failure, agents.TurnLeft{Waiting: waiting})
		h.setState(st)
		return false
	}
	var tr struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(res, &tr)
	if tr.Turn.ID != "" {
		// Only the answer names the input: a turn/started of the thread can be another one's.
		agents.NoteInputTaken(h.name, in)
		if m, ok := session.ReadMeta(h.name); ok && agents.TurnStarted != nil {
			agents.TurnStarted(m, tid)
		}
	} else {
		agents.NoteInputNotTaken(h.name, in, false)
	}
	// Ahead of the generation check: a turn that started runs on after a reconnect, and its
	// completion looks for the baseline.
	bindTurnChanges(changes, tid, tr.Turn.ID)
	h.mu.Lock()
	h.answerDelivered(in)
	if h.gen != gen {
		if h.turnEnd == end {
			h.turnEnd = nil
		}
		h.mu.Unlock()
		return false // do not let an old generation's response overwrite a new-generation handle
	}
	h.turnID = tr.Turn.ID
	// The answer naming the turn is where the runtime holds this input (ADR 0105 decision 3):
	// a stop that found it committed left the delivery to us.
	stop := h.tq().Received(t) && tr.Turn.ID != ""
	h.mu.Unlock()
	if tr.Turn.ID != "" {
		status.ConfirmTurnStart(h.slotSid, in.ClientMessageID)
	}
	if stop {
		h.setState(agents.TurnInterrupting)
		if _, err := cl.call("turn/interrupt", map[string]any{"threadId": tid, "turnId": tr.Turn.ID}, 15*time.Second); err != nil {
			log.Printf("codex managed: turn/interrupt %s after a stop during turn/start: %v", h.name, err)
		}
	} else {
		h.setState(agents.TurnRunning)
	}

	final := <-end // turn/completed (dispatcher) or runtimeLost always delivers one
	h.mu.Lock()
	sameGen := h.gen == gen
	if h.turnEnd == end {
		h.turnEnd = nil
	}
	if sameGen {
		h.turnID = ""
		h.inter = nil // the turn ended, so no question is pending any more
	}
	h.mu.Unlock()
	if sameGen {
		h.setState(final)
	}
	// Here rather than in the dispatcher, so the pump cannot start the next turn before this one's
	// end has been read.
	h.finishTurnChanges(tid, tr.Turn.ID, final)
	return false
}

var (
	errHeldBack = errors.New("the project was paused before the turn was sent")
	errUnsent   = errors.New("the input was dropped before the turn was sent")
	// errUnsettled means a pause or what a draft is judged from changed before the write.
	errUnsettled = errors.New("the input has to be judged again")
)

// unsend takes back the turn of t, which was announced as starting and never written.
func (h *threadHandle) unsend(t *agents.Taken, gen int, end chan agents.TurnState) {
	h.mu.Lock()
	h.tq().Unsend(t, h.stopAsked)
	if h.turnEnd == end {
		h.turnEnd = nil
	}
	sameGen := h.gen == gen
	h.mu.Unlock()
	if !sameGen {
		return
	}
	// Not a turn's end: nothing ran, so nothing is reported as finished.
	status.Persist(h.slotSid, "idle")
	h.setState(agents.TurnCancelled)
}

// putBack takes back the turn of t as unsend does, but leaves the input queued unless the
// member stopped it or the handle is detached, and then reports true. The turn ends in the same
// critical section as the input returns: a stop in between would take the queued input for one
// behind a running turn, and let it go out later.
func (h *threadHandle) putBack(t *agents.Taken, gen int, end chan agents.TurnState, mark agents.SendMark) (waits bool) {
	h.mu.Lock()
	sameGen := h.gen == gen
	h.mu.Unlock()
	if sameGen {
		// Not a turn's end: nothing ran, so nothing is reported as finished.
		status.Persist(h.slotSid, "idle")
	}
	h.mu.Lock()
	back := h.tq().PutBack(t, h.stopAsked, h.dropped)
	if h.turnEnd == end {
		h.turnEnd = nil
	}
	st := agents.TurnCancelled
	if back {
		st = agents.TurnQueued
		h.pumping = false
		h.wait.Start(&h.mu, t.ID(), mark, h.resumePumpLocked)
	}
	if h.gen == gen {
		h.running, h.state = false, st
	} else {
		sameGen = false
	}
	h.noteIdleAsk()
	h.mu.Unlock()
	if sameGen {
		h.emit(agents.Event{Kind: "turn_state", TurnState: st})
	}
	return back
}

// Interrupt is the Console's stop (ADR 0105): the queue decides what the stop is and what
// happens to the queued input; this delivers it to the turn. A first stop ends the running turn
// and the queue continues; a second one (or DiscardQueue) also discards what is still queued.
func (h *threadHandle) Interrupt(opts agents.InterruptOpts) (agents.InterruptResult, error) {
	return h.interrupt(opts, false)
}

// RemoveQueued takes a queued entry out while it is cancellable (decision 5).
func (h *threadHandle) RemoveQueued(id string) (agents.QueueItem, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, err := h.tq().Remove(id)
	// The head can have left although Remove answers an error: a pause's drop took its file first.
	if h.wait.Gone(h.tq()) {
		h.idleIfEmptyLocked()
		h.resumePumpLocked()
	}
	if errors.Is(err, agents.ErrNotQueued) {
		return h.tq().RemoveParkedSteer(id)
	}
	if err == nil {
		h.reopenAsk(id) // the member took their answer back
		h.insteadOver(id)
		h.noteIdleAsk()
		item.Text = readableReply(item.Text)
	}
	return item, err
}

// DismissDiscard drops a kept discard once the member restored or dismissed it (decision 4).
func (h *threadHandle) DismissDiscard(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tq().DismissDiscard(id)
}

// interruptAll is the stop for teardown (Agent shutdown, daemon drain): the whole queue goes
// and nothing is kept for return (decision 8), because there is no runtime left to run it on.
func (h *threadHandle) interruptAll() error {
	_, err := h.interrupt(agents.InterruptOpts{DiscardQueue: true}, true)
	return err
}

func (h *threadHandle) interrupt(opts agents.InterruptOpts, teardown bool) (agents.InterruptResult, error) {
	h.mu.Lock()
	queued := h.insteadQueued()
	if teardown {
		h.tq().DropAll()
		h.wait.Stop()
	}
	cl, tid, turnID := h.client, h.tid, h.turnID
	running := h.running || turnID != "" // turnID only: a running turn taken over after an agent restart
	out := h.tq().Interrupt(opts, running)
	// Kept apart from the queue's pending stop, which a teardown sets too and must not be taken for it.
	h.stopAsked = h.stopAsked || !teardown && out.Head == agents.HeadStopPending
	h.withdrawAsks("")
	h.withdrawDiscarded(out.Result.Discard)
	if h.wait.Gone(h.tq()) {
		h.idleIfEmptyLocked()
		h.resumePumpLocked()
	}
	if queued && !h.insteadQueued() {
		h.instead = "" // one that was not queued is in a steer, which says itself what came of it
	}
	h.noteIdleAsk()
	if d := out.Result.Discard; d != nil {
		shown := readableDiscard(*d)
		out.Result.Discard = &shown
	}
	switch {
	case out.Head == agents.HeadCancelled:
		// Accepted into an idle thread but not yet taken by the pump: the input was the turn
		// being started, and it never becomes one.
		h.state = agents.TurnCancelled
	case running:
		h.state = agents.TurnInterrupting
	}
	st := h.state
	h.mu.Unlock()
	if running || out.Head == agents.HeadCancelled {
		h.emit(agents.Event{Kind: "turn_state", TurnState: st})
	}
	// HeadStopPending: turn/start is in flight and there is no id to name yet; runTurn delivers
	// the stop when the answer names the turn. Every other case stops the turn that runs now,
	// whether it came from this queue or was taken over by Resume.
	if out.Head == agents.HeadStopPending || !running || turnID == "" {
		return out.Result, out.Err
	}
	_, err := cl.call("turn/interrupt", map[string]any{"threadId": tid, "turnId": turnID}, 15*time.Second)
	return out.Result, errors.Join(out.Err, err)
}

// settingsParams is the change s as thread/settings/update takes it, without the thread: next is the
// settings with it applied, model the effective one.
func settingsParams(s, next agents.ThreadSettings, model string) (map[string]any, error) {
	params := map[string]any{}
	if s.ClearModel {
		params["model"] = nil
	} else if s.Model != "" {
		params["model"] = s.Model
	}
	if s.ClearEffort {
		params["effort"] = nil
	} else if s.Effort != "" {
		params["effort"] = s.Effort
	}
	if s.Mode != "" {
		// The mode is a collaborationMode preset (ModeKind: plan | default). settings.model
		// is required, so the effective model is sent with it (reasoning_effort may be null).
		kind := "default"
		if s.Mode == "plan" {
			kind = "plan"
		}
		if model == "" {
			return nil, errors.New("モデルが未確定のためモードを切り替えられません")
		}
		cm := map[string]any{"mode": kind, "settings": map[string]any{"model": model}}
		if e := next.Effort; e != "" {
			cm["settings"].(map[string]any)["reasoning_effort"] = e
		}
		params["collaborationMode"] = cm
	}
	return params, nil
}

// UpdateSettings applies dynamic thread settings via thread/settings/update (§9.4-3:
// changing model / effort / mode on a running session).
func (h *threadHandle) UpdateSettings(s agents.ThreadSettings) error {
	h.mu.Lock()
	cl, tid := h.client, h.tid
	next := h.settings
	if s.ClearModel {
		next.Model = ""
	} else if s.Model != "" {
		next.Model = s.Model
	}
	if s.ClearEffort {
		next.Effort = ""
	} else if s.Effort != "" {
		next.Effort = s.Effort
	}
	if s.Mode != "" {
		next.Mode = s.Mode
	}
	model := firstNonEmpty(next.Model, h.curModel)
	alive := h.alive
	h.mu.Unlock()
	if !alive {
		return errors.New("runtime が停止しています（再開してください）")
	}
	params, err := settingsParams(s, next, model)
	if err != nil {
		return err
	}
	params["threadId"] = tid
	if _, err := cl.call("thread/settings/update", params, 15*time.Second); err != nil {
		return err
	}
	// Advance the local snapshot only after the RPC succeeds, so a failure cannot leave the
	// mode chip ahead of the real runtime.
	h.mu.Lock()
	if s.ClearModel {
		h.settings.Model = ""
	} else if s.Model != "" {
		h.settings.Model = s.Model
	}
	if s.ClearEffort {
		h.settings.Effort = ""
	} else if s.Effort != "" {
		h.settings.Effort = s.Effort
	}
	if s.Mode != "" {
		h.settings.Mode = s.Mode
	}
	cur := h.settings
	h.mu.Unlock()
	h.emit(agents.Event{Kind: "settings", Settings: &cur})
	return nil
}

// Respond answers the pending Interaction (§5), questions only. An async question takes its answer
// as user input (respondAsync). For a server request, answer/allow becomes the JSON-RPC response to the server request (answers[qid] = the list of labels); cancel/deny
// means "stop the turn without answering" and maps to turn/interrupt, because codex has no
// reject entry point.
func (h *threadHandle) Respond(reply agents.InteractionReply) error {
	if handled, err := h.respondAsync(reply); handled {
		return err
	}
	h.mu.Lock()
	inter, qids, reqID, cl := h.inter, h.interQ, h.interReq, h.interCl
	h.mu.Unlock()
	if inter == nil || inter.ID != reply.ID {
		return fmt.Errorf("interaction %s is not pending: %w", reply.ID, agents.ErrInteractionNotPending)
	}
	switch reply.Decision {
	case agents.DecisionCancel, agents.DecisionDeny:
		_, err := h.Interrupt(agents.InterruptOpts{})
		return err
	case agents.DecisionAnswer, agents.DecisionAllow:
		labels, err := replyLabels(inter, reply)
		if err != nil {
			return err
		}
		answers := map[string]any{}
		for i, l := range labels {
			answers[qids[i]] = map[string]any{"answers": l}
		}
		if cl == nil || !cl.alive() {
			return agents.ReplyNotTaken(errors.New("質問の要求元接続が失われています（再開で再配送されます）"))
		}
		if err := h.afterProject(cl, func(admit func() bool) error {
			// Two callers can have read the same request above, and codex would get both replies. A stop
			// lets go of the handle and leaves its question and the shared connection as they are.
			h.mu.Lock()
			if h.dropped || h.inter != inter || h.interSent == inter {
				h.mu.Unlock()
				return fmt.Errorf("interaction %s is not pending: %w", reply.ID, agents.ErrInteractionNotPending)
			}
			h.interSent = inter
			h.mu.Unlock()
			err := cl.writeIf(map[string]any{"id": reqID, "result": map[string]any{"answers": answers}}, admit)
			if err != nil {
				h.mu.Lock()
				if h.interSent == inter {
					h.interSent = nil
				}
				h.mu.Unlock()
			}
			return err
		}); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported decision: %s", reply.Decision)
	}
	h.mu.Lock()
	if h.inter != inter { // the turn ended, or its next question is already here
		h.mu.Unlock()
		return nil
	}
	h.inter, h.interSent = nil, nil
	if h.running {
		h.state = agents.TurnRunning
	}
	h.mu.Unlock()
	h.emit(agents.Event{Kind: "turn_state", TurnState: agents.TurnRunning})
	return nil
}

func (h *threadHandle) Events() <-chan agents.Event { return h.events }

// Snapshot (§6-3) reports the current position, for reconciliation.
func (h *threadHandle) Snapshot() (agents.ThreadSnapshot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return agents.ThreadSnapshot{
		TurnState:   h.shownState(),
		Interaction: h.pending(),
		Settings:    h.settings,
	}, nil
}

// queuedPrompts surfaces the driver-held queue for the mirror's queued badge.
func (h *threadHandle) queuedPrompts() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, p := range h.tq().Texts() {
		if t := strings.TrimSpace(readableReply(p)); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// hasQuestion reports a pending Interaction (read by WireLive's question projection: for
// managed sessions the handle is more accurate and cheaper than a rollout tail probe).
func (h *threadHandle) hasQuestion() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pending() != nil
}

// ManagedQuestionState is "question" while a Managed session waits on one, "" otherwise. The status
// store cannot say it: the driver writes turn boundaries there, and an async question waits both
// while the turn runs and after it ended.
func ManagedQuestionState(m session.Meta) string {
	if m.DriverKind() != session.DriverManaged {
		return ""
	}
	if h := handleFor(m.Name); h != nil && h.hasQuestion() {
		return "question"
	}
	return ""
}

// PendingInteraction returns the marshaled []transcript.Question a managed codex
// session is currently blocked on, read straight from the live handle WITHOUT
// resuming the runtime (a notification-poll caller must stay cheap). ok=false when no
// live handle / no pending question. Used to enrich the codex-question notification
// with P2b option buttons (docs/log/37, managed option buttons). The bytes are the SAME shape
// bridge_answer fingerprints from Snapshot at answer time (identical []transcript.
// Question marshaled the same way), so the send-side fingerprint matches the
// answer-side one for an unchanged question.
func PendingInteraction(name string) (json.RawMessage, bool) {
	h := handleFor(name)
	if h == nil {
		return nil, false
	}
	h.mu.Lock()
	inter := h.pending()
	h.mu.Unlock()
	if inter == nil || len(inter.Questions) == 0 {
		return nil, false
	}
	b, err := json.Marshal(inter.Questions)
	if err != nil {
		return nil, false
	}
	return b, true
}

// managedEnrich folds the driver-side state into the read layer's TranscriptData (called
// from readTranscript, same shape as opencode): it stamps the Interaction id onto the
// pending question, merges the driver-held queue into the queued list, and makes the mode
// chip update immediately.
func managedEnrich(m session.Meta, td *agents.TranscriptData) {
	if m.DriverKind() != session.DriverManaged {
		return
	}
	h := handleFor(m.Name)
	if h == nil {
		return
	}
	h.mu.Lock()
	inter := h.pending()
	modeSet := h.settings.Mode
	q := h.tq()
	td.QueuedItems = q.Items()
	if turnID := h.steerableTurn(); turnID != "" {
		for i := range td.QueuedItems {
			item := &td.QueuedItems[i]
			if item.State == agents.EntryQueued && h.childReport(item.Origin, item.Text) {
				item.SteerTurnID = turnID
			}
		}
	}
	td.QueuedItems = append(td.QueuedItems, q.ParkedSteers()...)
	td.Discards = h.tq().Discards()
	h.mu.Unlock()
	for i := range td.QueuedItems {
		td.QueuedItems[i].Text = readableReply(td.QueuedItems[i].Text)
	}
	for i, d := range td.Discards {
		td.Discards[i] = readableDiscard(d)
	}
	if inter != nil {
		qs := make([]transcript.Question, len(inter.Questions))
		copy(qs, inter.Questions)
		for i := range qs {
			qs[i].ID = inter.ID
		}
		td.Pending, td.PendingID = qs, inter.ID
	}
	td.Queued = append(td.Queued, h.queuedPrompts()...)
	if modeSet != "" {
		td.Mode = modeSet // right after a switch the rollout is stale; the driver setting is the truth for the next turn
	}
	// A turn rejected at turn/start (errors.go — usage limit exhausted, in the field) never
	// creates a Turn, so nothing — not even the user's own prompt — reaches the rollout.
	// Without this, the mirror's optimistic echo has no real turn to reconcile against and
	// sits pending forever (pendingEcho.echoLanded requires a landed turn). Appending a
	// synthetic trailing turn gives both the echo (any post-cutoff error turn resolves it,
	// console/src/features/mirror/pendingEcho.ts) and the Console (ErrorBlock, same Kind
	// opencode's errors.go targets) something to show. Cleared by clearLastError the moment
	// the next turn starts (runTurn), so it never lingers past a successful retry.
	//
	td.Turns = withLastError(td.Turns, h.turnError())
}

// withLastError appends ce as the synthetic trailing error turn (see managedEnrich), for a
// turn/start rejection only.
//
// A turn that did start and then failed (ce.turnID set) is left to the rollout: codex writes
// the same failure on its task_complete record (the app-server builds turn/completed's error
// from that field), and the parser renders it there. A copy would take a slot in the Console's
// turn-count cursor from a snapshot read before the record landed; when it lands among turns
// that arrived in between, the copy stays beside it and the cursor skips a real turn.
//
// The turn carries the time of the refusal, with its fraction, and not the time of the read: the
// Control Plane compares it with a turn end to tell the run's own refusal from a later turn's
// (control-plane memoafter.PinnedAnswer), and takes a whole second for an older Agent's read time.
func withLastError(turns []transcript.Turn, ce *codexError) []transcript.Turn {
	if ce == nil || ce.turnID != "" {
		return turns
	}
	idx := 0
	if n := len(turns); n > 0 {
		idx = turns[n-1].Idx + 1
	}
	return append(turns, transcript.Turn{
		Role: "assistant", Parts: []transcript.Part{ce.part()}, Text: ce.summary(),
		Idx: idx, TS: ce.at.Format(time.RFC3339Nano),
	})
}

// splitAttachments sorts what buildInput attaches: pictures go as localImage items, the other
// files as paths in the text.
func splitAttachments(attachments []string) (pictures, files []string) {
	for _, p := range attachments {
		if strings.TrimSpace(p) == "" {
			continue
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
			pictures = append(pictures, p)
		default:
			files = append(files, p)
		}
	}
	return pictures, files
}

// fileList is how the text names the files. The Console strips it by the same words
// (CODEX_FILES_PROMPT).
func fileList(files []string) string { return "添付ファイル:\n" + strings.Join(files, "\n") }

// PromptOfTurn is agents.AttachmentEcho. A logged turn has after its prompt the list of files,
// then one tag pair per picture: Codex writes the pair around each localImage item as two text
// items, joined to the rest with nothing between (measured, 0.180.0).
func (agentImpl) PromptOfTurn(text string, attachments []string) (string, bool) {
	pictures, files := splitAttachments(attachments)
	if len(pictures)+len(files) == 0 {
		return "", false
	}
	for i := len(pictures) - 1; i >= 0; i-- {
		head, ok := strings.CutSuffix(text, ` path="`+pictures[i]+`"></image>`)
		at := strings.LastIndex(head, "<image name=")
		if !ok || at < 0 {
			return "", false
		}
		text = head[:at]
	}
	text = strings.TrimSpace(text)
	if len(files) > 0 {
		head, ok := strings.CutSuffix(text, fileList(files))
		if !ok {
			return "", false
		}
		text = strings.TrimSpace(head)
	}
	return text, true
}

// buildInput assembles the turn/start and turn/steer input items: prompt text plus
// attachments (§10.2-3: managed attaches through the API instead of pasting into tmux).
// Images become localImage items; other files have their paths written into the text,
// because mentioning a path is enough to trigger view_image / reading in codex, in the TUI
// too — the same treatment as the existing imagePaste route.
func buildInput(in agents.TurnInput) []map[string]any {
	var items []map[string]any
	text := strings.TrimSpace(in.Prompt)
	pictures, files := splitAttachments(in.Attachments)
	for _, p := range pictures {
		items = append(items, map[string]any{"type": "localImage", "path": p})
	}
	if len(files) > 0 {
		if text != "" {
			text += "\n\n"
		}
		text += fileList(files)
	}
	if text != "" {
		// Put the text first in input: "text → image" is the order the TUI's attachment
		// uses, not "image → text".
		items = append([]map[string]any{{"type": "text", "text": text}}, items...)
	}
	return items
}

// --- notification / server-request dispatch ------------------------------------

// userInputRequest is the wire params of item/tool/requestUserInput (measured, §12.3:
// questions[{id, header, question, isOther, options[{label, description}]}]).
type userInputRequest struct {
	ThreadID  string `json:"threadId"`
	TurnID    string `json:"turnId"`
	ItemID    string `json:"itemId"`
	Questions []struct {
		ID       string `json:"id"`
		Header   string `json:"header"`
		Question string `json:"question"`
		IsOther  bool   `json:"isOther"`
		Options  []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
	} `json:"questions"`
}

// deliverUserInputRequest lands a server question on its handle (from appclient.go's
// handleServerRequest). ItemID becomes the Interaction id: it is stable across a
// redelivery on another connection (measured), and the Console's /respond answers with it.
func deliverUserInputRequest(c *appClient, reqID json.RawMessage, p userInputRequest) {
	h := handleByTid(p.ThreadID)
	if h == nil {
		log.Printf("codex managed: requestUserInput for unknown thread %s", p.ThreadID)
		return
	}
	inter := &agents.Interaction{ID: p.ItemID, Kind: "question"}
	var qids []string
	for _, q := range p.Questions {
		tq := transcript.Question{ID: p.ItemID, Question: q.Question, Header: q.Header}
		for _, o := range q.Options {
			tq.Options = append(tq.Options, transcript.Option{Label: o.Label, Description: o.Description})
		}
		inter.Questions = append(inter.Questions, tq)
		qids = append(qids, q.ID)
	}
	h.mu.Lock()
	h.inter = inter
	h.interQ = qids
	h.interReq = append(json.RawMessage(nil), reqID...)
	h.interCl = c
	h.state = agents.TurnWaitingInteraction
	h.mu.Unlock()
	h.emit(agents.Event{Kind: "interaction", TurnState: agents.TurnWaitingInteraction, Interaction: inter})
}

// dispatchNotification routes a server notification to the owning handle (from
// appclient.go's readLoop). This is where the turn state machine (§4) is decided; the
// pump receives the terminal state through turnEnd.
func dispatchNotification(cl *appClient, msg rpcMsg) {
	// Any notification naming a thread is a sign of life for its handle. The account-wide ones
	// (rate limits) name none and must not keep every session looking alive.
	var named struct {
		ThreadID string `json:"threadId"`
		Item     struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	if json.Unmarshal(msg.Params, &named) == nil {
		if h := handleByTid(named.ThreadID); h != nil {
			h.act.Touch()
			switch msg.Method {
			case "turn/started", "turn/completed":
				// A turn boundary seen on this connection: nothing from before it is still
				// running, and the in-flight set is trustworthy again.
				h.items.Reset()
			case "item/started":
				h.items.Add(named.Item.ID)
			case "item/completed":
				h.items.Done(named.Item.ID)
			}
		}
	}
	switch msg.Method {
	case "mcpServer/startupStatus/updated":
		noteMCPStartup(msg.Params)
	case "turn/started":
		var p struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(msg.Params, &p) != nil {
			return
		}
		if h := handleByTid(p.ThreadID); h != nil {
			h.mu.Lock()
			h.turnID = p.Turn.ID
			// The pump named its input before the RPC. The event confirms it actually started.
			head := h.tq().Head()
			pumped := h.turnEnd != nil
			h.mu.Unlock()
			if pumped && head != nil {
				status.ConfirmTurnStart(h.slotSid, head.In.ClientMessageID)
			} else {
				agents.MarkTurnStart(h.slotSid)
			}
		}
	case "turn/completed":
		var p struct {
			ThreadID string `json:"threadId"`
			Turn     struct {
				ID     string          `json:"id"`
				Status string          `json:"status"`
				Error  json.RawMessage `json:"error"` // TurnError; populated only when Status=="failed"
			} `json:"turn"`
		}
		if json.Unmarshal(msg.Params, &p) != nil {
			return
		}
		if h := handleByTid(p.ThreadID); h != nil {
			st := agents.TurnCompleted
			failure := ""
			switch p.Turn.Status {
			case "failed":
				st = agents.TurnFailed
				if ce, ok := decodeCodexError(p.Turn.Error); ok {
					ce.turnID = p.Turn.ID
					failure = ce.summary()
					h.setLastError(ce)
					if ce.retryable() {
						st = agents.TurnAborted
					}
				}
			case "interrupted":
				st = agents.TurnCancelled
			}
			// Do not end the running turn because a different turn completed (late
			// delivery, multiple connections). Reject only when both ids are known and
			// differ: a taken-over turn that never saw turn/started (h.turnID == "") still
			// counts as terminal.
			h.mu.Lock()
			mismatch := h.turnID != "" && p.Turn.ID != "" && h.turnID != p.Turn.ID
			left := agents.TurnLeft{Question: h.leftOpen(st)}
			if st == agents.TurnCompleted {
				left.Waiting = h.waitingAsk("")
			} else {
				left.Waiting = h.waitingAsk(p.Turn.ID)
			}
			h.mu.Unlock()
			if mismatch {
				return
			}
			agents.MarkTurnEndLeaving(h.slotSid, st, failure, left)
			h.kickBg()
			h.mu.Lock()
			end := h.turnEnd
			if h.turnID == p.Turn.ID {
				h.turnID = ""
			}
			h.inter = nil
			if st != agents.TurnCompleted {
				h.withdrawAsks(p.Turn.ID)
			}
			pumpDriven := end != nil
			startQueued := false
			if !pumpDriven {
				h.running = false
				h.noteIdleAsk()
				startQueued = h.tq().Len() > 0 && !h.pumping && h.alive
				if startQueued {
					h.pumping = true
				}
			}
			h.mu.Unlock()
			if pumpDriven {
				select {
				case end <- st:
				default:
				}
			} else {
				// A completion no pump is waiting for, e.g. a turn taken over across an Agent restart.
				h.setState(st)
			}
			switch {
			case !pumpDriven && turnChangesOn():
				h.beside.Add(1)
				go func() {
					h.finishTurnChanges(p.ThreadID, p.Turn.ID, st)
					h.beside.Done()
					if startQueued {
						h.pump()
					}
				}()
			case startQueued:
				go h.pump()
			}
		}
	case "thread/settings/updated":
		var p struct {
			ThreadID       string `json:"threadId"`
			ThreadSettings struct {
				Model             string `json:"model"`
				Effort            string `json:"effort"`
				CollaborationMode struct {
					Mode string `json:"mode"`
				} `json:"collaborationMode"`
			} `json:"threadSettings"`
		}
		if json.Unmarshal(msg.Params, &p) != nil {
			return
		}
		if h := handleByTid(p.ThreadID); h != nil {
			h.mu.Lock()
			if p.ThreadSettings.Model != "" {
				h.curModel = p.ThreadSettings.Model
				h.settings.Model = p.ThreadSettings.Model
			}
			if p.ThreadSettings.Effort != "" {
				h.settings.Effort = p.ThreadSettings.Effort
			}
			if p.ThreadSettings.CollaborationMode.Mode != "" {
				h.settings.Mode = p.ThreadSettings.CollaborationMode.Mode
				if h.settings.Mode == "default" {
					h.settings.Mode = "normal"
				}
			}
			cur := h.settings
			h.mu.Unlock()
			h.emit(agents.Event{Kind: "settings", Settings: &cur})
		}
	case "serverRequest/resolved":
		// The question was resolved elsewhere (another connection, an automatic resolution).
		// The id is connection-scoped, so match by thread: close the pending Interaction and
		// go back to the turn running.
		var p struct {
			ThreadID string `json:"threadId"`
		}
		if json.Unmarshal(msg.Params, &p) != nil {
			return
		}
		if h := handleByTid(p.ThreadID); h != nil {
			h.mu.Lock()
			had := h.inter != nil
			h.inter = nil
			if had && h.running {
				h.state = agents.TurnRunning
			}
			h.mu.Unlock()
			if had {
				h.emit(agents.Event{Kind: "turn_state", TurnState: agents.TurnRunning})
			}
		}
	case "item/started", "item/completed":
		// Compaction detection (the same projection as the P1 observer; the writer
		// connection receives it too, for redundancy).
		var p struct {
			ThreadID string   `json:"threadId"`
			TurnID   string   `json:"turnId"`
			Item     wireItem `json:"item"`
		}
		if json.Unmarshal(msg.Params, &p) != nil || p.ThreadID == "" {
			return
		}
		switch p.Item.Type {
		case "contextCompaction":
			SetCompacting(p.ThreadID, msg.Method == "item/started")
			if h := handleByTid(p.ThreadID); h != nil && msg.Method == "item/completed" {
				// Noted here, before the turn's end can be read, and presented elsewhere: this loop
				// reads the answer to the call.
				h.project.compacted()
				goPresent(func() { h.presentProject(cl) })
			}
		case "agentMessage", "userMessage":
			if h := handleByTid(p.ThreadID); h != nil {
				h.noteItem(cl, p.TurnID, p.Item)
			}
		}
	}
}

// idleIfEmptyLocked lands a handle that reads as queued when the input it waited for has left the
// queue without becoming a turn and nothing else is there.
func (h *threadHandle) idleIfEmptyLocked() {
	if h.state != agents.TurnQueued || h.running || h.tq().Len() > 0 || h.tq().Head() != nil {
		return
	}
	h.state = agents.TurnCancelled
	h.emit(agents.Event{Kind: "turn_state", TurnState: agents.TurnCancelled})
}
