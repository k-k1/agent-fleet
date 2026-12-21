package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/managed"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var (
	handlesMu sync.Mutex
	handles   = map[string]*threadHandle{}
	ledger    = agents.NewMsgLedger("pi-msgledger")
	lifecycle = managed.Lifecycle[*threadHandle]{
		Kind: session.KindPi, Name: "Pi", Mu: &handlesMu, Handles: &handles, Ledger: ledger,
	}
)

func init() {
	lifecycle.Resume = func(m session.Meta) error {
		_, err := (driver{bin: executable}).Resume(m)
		return err
	}
}

type driver struct {
	agentImpl
	bin string
}

func NewDriver() agents.Driver { return driver{bin: executable} }
func (driver) Capabilities() agents.Capabilities {
	return agents.Capabilities{ProcessModel: "per-session-child"}
}

type threadHandle struct {
	launchMu sync.Mutex
	mu       sync.Mutex
	meta     session.Meta
	child    *piRuntime
	settled  <-chan agents.TurnState
	retired  bool
	pumping  bool
	pumpDone chan struct{}
	stopPump context.CancelFunc
	cancel   context.CancelFunc
	state    agents.TurnState
	q        *agents.TurnQueue
	events   chan agents.Event
}

func (d driver) Resume(m session.Meta) (agents.ThreadHandle, error) {
	if m.Kind != session.KindPi || m.Route == nil || m.Route.Connection == "" {
		return nil, errors.New("Pi requires a bound Gemini API route")
	}
	if !session.DirExists(m.CWD()) {
		return nil, agents.DirGoneErr(m.CWD())
	}
	h := lifecycle.GetOrAdd(m.Name, func() *threadHandle {
		return &threadHandle{
			meta: m, state: agents.TurnUnknown, events: make(chan agents.Event, 32),
			q: agents.NewTurnQueue(m.Name, ledger, agents.LedgerAtTake),
		}
	})
	h.launchMu.Lock()
	err := h.ensureStarted(m, d.bin)
	h.launchMu.Unlock()
	if err != nil {
		return nil, err
	}
	agents.DeliverHeld(m.Name, h)
	return h, nil
}

func (h *threadHandle) ensureStarted(m session.Meta, bin string) error {
	h.mu.Lock()
	if h.retired {
		h.mu.Unlock()
		return errors.New("Pi session is stopping")
	}
	if childAlive(h.child) {
		current := h.child.route
		h.mu.Unlock()
		if current != *m.Route {
			return errors.New("Pi is already running with a different connection")
		}
		return nil
	}
	if h.q.Head() != nil {
		h.mu.Unlock()
		return errors.New("Pi is still settling the previous turn")
	}
	old := h.child
	h.mu.Unlock()
	if old != nil {
		if err := old.stop(); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	key, _, ref := checkedKey(ctx, *m.Route, m.Model)
	if ref != nil {
		return ref
	}
	store := openStore(m)
	child, settled, err := store.start(ctx, runtimeConfig{
		Name: m.Name, Dir: m.CWD(), Bin: bin, SessionDir: store.dir, AgentDir: store.dir,
		Model: m.Model, MemberAPI: &key, NoTools: true, Env: os.Environ(),
	})
	if err != nil {
		return err
	}
	h.mu.Lock()
	if h.retired {
		h.mu.Unlock()
		return errors.Join(errors.New("Pi session is stopping"), child.stop())
	}
	h.child, h.settled = child, settled
	h.mu.Unlock()
	return nil
}

func (s sessionStore) start(ctx context.Context, config runtimeConfig) (*piRuntime, <-chan agents.TurnState, error) {
	record, err := s.load()
	switch {
	case err == nil:
		key := config.MemberAPI
		if key == nil || record.Route != (agents.RouteSelection{Route: string(key.Route), Connection: key.BoundConnection}) ||
			record.Model != config.Model {
			return nil, nil, errors.New("Pi conversation belongs to a different model or connection")
		}
		if _, err := resumeFilename(s.dir, record.Identity); err == nil {
			config.Resume = &record.Identity
		} else if record.Started || !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
	case !os.IsNotExist(err):
		return nil, nil, err
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, nil, err
	}
	settled := make(chan agents.TurnState, 1)
	var failed bool
	child, err := startRuntime(ctx, config, func(kind string, frame json.RawMessage) {
		switch kind {
		case "agent_start":
			failed = false
		case "message_end":
			var event struct {
				Message struct{ Role, StopReason string }
			}
			if json.Unmarshal(frame, &event) == nil && event.Message.Role == "assistant" {
				failed = event.Message.StopReason == "error"
			}
		case "agent_settled":
			var event struct{ Aborted bool }
			_ = json.Unmarshal(frame, &event)
			state := agents.TurnCompleted
			if event.Aborted {
				state = agents.TurnCancelled
			} else if failed {
				state = agents.TurnFailed
			}
			select {
			case settled <- state:
			default:
			}
		}
	})
	if err != nil {
		return nil, nil, err
	}
	record = storedConversation{
		Identity: child.conversation, Route: child.route, Model: config.Model, Started: record.Started,
	}
	if err := s.save(record); err != nil {
		return nil, nil, errors.Join(err, child.stop())
	}
	return child, settled, nil
}

func childAlive(child *piRuntime) bool {
	if child == nil {
		return false
	}
	select {
	case <-child.done:
		return false
	case <-child.rpc.done:
		return false
	default:
		return true
	}
}

func (h *threadHandle) Alive() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.retired && childAlive(h.child)
}

func (h *threadHandle) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.q.Len() > 0 || h.q.Head() != nil
}

func (h *threadHandle) HoldsEntry() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.q.Head() != nil
}

func (h *threadHandle) Abort() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopPump != nil {
		h.stopPump()
	}
}

func (h *threadHandle) Down() func() {
	h.mu.Lock()
	h.retired = true
	if h.stopPump != nil {
		h.stopPump()
	}
	if h.cancel != nil {
		h.cancel()
	}
	h.mu.Unlock()
	return func() {
		h.launchMu.Lock()
		defer h.launchMu.Unlock()
		h.mu.Lock()
		child, finished := h.child, h.pumpDone
		h.mu.Unlock()
		if child != nil {
			_ = child.stop()
		}
		if finished != nil {
			<-finished
		}
	}
}

func dropHandle(name string) {
	h, ok := lifecycle.Get(name)
	if !ok {
		return
	}
	h.Down()()
	handlesMu.Lock()
	if handles[name] == h {
		delete(handles, name)
	}
	handlesMu.Unlock()
}

func (agentImpl) ManagedRuntime() agents.ManagedRuntimeOps {
	return agents.ManagedRuntimeOps{
		Alive: lifecycle.Alive, Busy: lifecycle.Busy, InFlight: lifecycle.InFlight,
		Drop: dropHandle, RemoveLedger: lifecycle.RemoveLedger,
	}
}

func (agentImpl) ManagedLifecycle() agents.ManagedLifecycle {
	return agents.ManagedLifecycle{
		Reconcile: lifecycle.Reconcile, Abort: lifecycle.Abort, Shutdown: lifecycle.Shutdown,
	}
}

func (driver) LiveHandle(m session.Meta) (agents.ThreadHandle, bool) {
	h, ok := lifecycle.Get(m.Name)
	return h, ok && h.Alive()
}

func (h *threadHandle) Send(in agents.TurnInput) error {
	_, err := h.SendQueued(in)
	return err
}

func (h *threadHandle) SendQueued(in agents.TurnInput) (bool, error) {
	if strings.TrimSpace(in.Prompt) == "" || len(in.Attachments) != 0 {
		return false, errors.New("Pi requires a text prompt without attachments")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired || !childAlive(h.child) {
		return false, errors.New("Pi session is stopped")
	}
	if _, dup := h.q.Accept(in); dup {
		return false, nil
	}
	queued := h.pumping
	if !queued {
		h.pumping = true
		h.pumpDone = make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		h.stopPump = cancel
		h.setState(agents.TurnQueued)
		go h.pump(ctx, h.pumpDone)
	}
	return queued, nil
}

func (h *threadHandle) pump(pumpCtx context.Context, done chan struct{}) {
	defer close(done)
	for {
		lease, err := lifegate.Enter(pumpCtx, h.meta.Name)
		h.mu.Lock()
		if err != nil || h.retired || !childAlive(h.child) {
			h.pumping = false
			h.mu.Unlock()
			if lease != nil {
				lease.Release()
			}
			return
		}
		t := h.q.Take()
		if t == nil {
			h.pumping = false
			h.mu.Unlock()
			lease.Release()
			return
		}
		if !h.q.Commit(t) {
			h.q.Settle(t)
			h.mu.Unlock()
			lease.Release()
			continue
		}
		ctx, cancel := context.WithCancel(pumpCtx)
		h.cancel = cancel
		h.setState(agents.TurnStarting)
		child, settled := h.child, h.settled
		h.mu.Unlock()
		h.run(ctx, child, settled, lease, t)
		cancel()
	}
}

func (h *threadHandle) run(ctx context.Context, child *piRuntime, settled <-chan agents.TurnState, lease *lifegate.Lease, t *agents.Taken) {
	sid := session.UUID(h.meta.Dir, h.meta.Name)
	agents.MarkTurnStartingRun(sid, t.In)
	ctx, policy := routepolicy.Track(ctx, child.route.Route)
	defer policy.Done()
	state := agents.TurnCancelled
	if ctx.Err() == nil {
		if openStore(h.meta).markStarted() == nil {
			state = h.prompt(ctx, child, settled, lease, t, sid)
		} else {
			state = agents.TurnFailed
		}
	}
	lease.Release()
	agents.MarkTurnEnd(sid, state)
	h.mu.Lock()
	h.q.Settle(t)
	h.cancel = nil
	h.setState(state)
	h.mu.Unlock()
}

func (h *threadHandle) prompt(ctx context.Context, child *piRuntime, settled <-chan agents.TurnState, lease *lifegate.Lease, t *agents.Taken, sid string) agents.TurnState {
	// Once committed, finish the hand-off before sending abort so it
	// cannot reach Pi before the prompt it is meant to cancel.
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	var reply struct{ Disposition string }
	err := child.rpc.call(sendCtx, rpcCommand{Type: "prompt", Message: &t.In.Prompt}, &reply)
	lease.Release()
	if err != nil || reply.Disposition != "started" {
		// A lost or unexpected reply can leave work queued in the child.
		_ = child.stop()
		return agents.TurnAborted
	}
	agents.MarkTurnStartRun(sid, t.In)
	h.mu.Lock()
	stop := h.q.Received(t)
	if !stop && ctx.Err() == nil {
		h.setState(agents.TurnRunning)
	}
	h.mu.Unlock()
	if !stop {
		select {
		case state := <-settled:
			return state
		case <-child.done:
			return agents.TurnAborted
		case <-child.rpc.done:
			return agents.TurnAborted
		case <-ctx.Done():
		}
	}
	abortChild(child, settled)
	return agents.TurnCancelled
}

func abortChild(child *piRuntime, settled <-chan agents.TurnState) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if child.interrupt(ctx) == nil {
		select {
		case <-settled:
		default:
			_ = child.stop()
		}
	}
}

func (h *threadHandle) Interrupt(opts agents.InterruptOpts) (agents.InterruptResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.q.Interrupt(opts, h.q.Head() != nil)
	switch out.Head {
	case agents.HeadCancelled:
		h.setState(agents.TurnCancelled)
	case agents.HeadStopNow, agents.HeadStopPending:
		h.setState(agents.TurnInterrupting)
		if h.cancel != nil {
			h.cancel()
		}
	}
	return out.Result, nil
}

func (h *threadHandle) RemoveQueued(id string) (agents.QueueItem, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.q.Remove(id)
}

func (h *threadHandle) DismissDiscard(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.q.DismissDiscard(id)
}

func (h *threadHandle) Events() <-chan agents.Event { return h.events }

func (h *threadHandle) Snapshot() (agents.ThreadSnapshot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return agents.ThreadSnapshot{
		TurnState: h.state, Settings: agents.ThreadSettings{Model: h.meta.Model},
	}, nil
}

func (h *threadHandle) setState(state agents.TurnState) {
	h.state = state
	select {
	case h.events <- agents.Event{Kind: "turn_state", TurnState: state}:
	default:
	}
}

func (h *threadHandle) Steer(agents.TurnInput) error {
	return errors.New("Pi steering is unavailable")
}

func (h *threadHandle) UpdateSettings(agents.ThreadSettings) error {
	return fmt.Errorf("Pi uses its launch model %s", h.meta.Model)
}

func (h *threadHandle) Respond(agents.InteractionReply) error {
	return agents.ErrInteractionNotPending
}
