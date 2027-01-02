package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/managed"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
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
	return agents.Capabilities{ProcessModel: "per-session-child", Permissions: true}
}

type threadHandle struct {
	// wait is for the input put back because its mark did not stand.
	wait        agents.SettleWait
	launchMu    sync.Mutex
	mu          sync.Mutex
	meta        session.Meta
	child       *piRuntime
	revoked     bool
	settled     <-chan agents.TurnState
	retired     bool
	pumping     bool
	pumpDone    chan struct{}
	stopPump    context.CancelFunc
	cancel      context.CancelFunc
	state       agents.TurnState
	q           *agents.TurnQueue
	events      chan agents.Event
	approvals   []*agents.Interaction
	approvalCtx context.Context
	running     *runningInput // the input run() is working on, nil between turns
}

// runningInput locates the dispatched prompt in the native history. It is not changed
// after run() publishes it, so it can be read outside the handle lock.
type runningInput struct {
	id, prompt string
	start      agents.UnconfirmedStart
}

func (d driver) Resume(m session.Meta) (agents.ThreadHandle, error) {
	if m.Kind != session.KindPi || m.Route == nil || m.Route.Connection == "" {
		return nil, errors.New("Pi requires a bound credential route")
	}
	if !session.DirExists(m.CWD()) {
		return nil, agents.DirGoneErr(m.CWD())
	}
	h := lifecycle.GetOrAdd(m.Name, func() *threadHandle {
		queue := agents.NewTurnQueue(m.Name, ledger, agents.LedgerAtTake)
		queue.PersistAllInputs()
		return &threadHandle{
			meta: m, state: agents.TurnUnknown, events: make(chan agents.Event, 32), q: queue,
		}
	})
	h.launchMu.Lock()
	err := h.ensureStarted(m, d.bin)
	if err != nil {
		h.launchMu.Unlock()
		return nil, err
	}
	h.mu.Lock()
	if h.q.Head() == nil {
		store := openStore(m)
		agents.ResolveDurableStarts(m.Name, func(prompt string, attachments []string, start agents.UnconfirmedStart) bool {
			return store.received(promptMessage(prompt, attachments), start)
		})
	}
	h.mu.Unlock()
	h.launchMu.Unlock()
	agents.DeliverHeld(m.Name, h)
	h.mu.Lock()
	h.startPumpLocked()
	h.mu.Unlock()
	return h, nil
}

func (h *threadHandle) ensureStarted(m session.Meta, bin string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store := openStore(m)
	config := runtimeConfig{
		Name: m.Name, Dir: m.CWD(), Bin: bin, SessionDir: store.dir, AgentDir: store.dir,
		Model: m.Model, ApproveTools: true, FleetMCP: mcpPreviewEnabled(), Env: os.Environ(),
		ManagedInstructions: true,
	}
	var ref *agents.RouteRefusal
	authFile := ""
	if m.Route.Route == routes.RouteChatGPTSubscription {
		var registration chatGPTRegistration
		registration, ref = checkChatGPTRoute(ctx, *m.Route, m.Model)
		config.ChatGPT, authFile = &registration, registration.authFile
	} else {
		var key memberAPIKey
		key, _, ref = checkedKey(ctx, *m.Route, m.Model)
		config.MemberAPI = &key
	}
	h.mu.Lock()
	if h.retired {
		h.mu.Unlock()
		return errors.New("Pi session is stopping")
	}
	if ref != nil {
		if ref.Status == http.StatusServiceUnavailable {
			h.mu.Unlock()
			return ref
		}
		child := h.revokeLocked()
		h.mu.Unlock()
		stopRevoked(child)
		return ref
	}
	if h.availableLocked() && h.child.authFile == authFile {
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

	// A timed-out stop can detach the old handle while Pi still owns the JSONL.
	if agents.ManagedChildRunning(m.Name) {
		return errors.New("Pi is still waiting for its previous process to exit")
	}

	child, settled, err := store.start(ctx, config)
	if err != nil {
		return err
	}
	if config.ChatGPT != nil {
		current, ref := checkChatGPTRoute(ctx, *m.Route, m.Model)
		if ref != nil {
			return errors.Join(ref, child.stop())
		}
		if current.authFile != child.authFile {
			return errors.Join(errors.New("Pi's ChatGPT registration changed during launch"), child.stop())
		}
	}
	h.mu.Lock()
	if h.retired {
		h.mu.Unlock()
		return errors.Join(errors.New("Pi session is stopping"), child.stop())
	}
	h.child, h.settled, h.revoked = child, settled, false
	h.mu.Unlock()
	return nil
}

func (s sessionStore) start(ctx context.Context, config runtimeConfig) (*piRuntime, <-chan agents.TurnState, error) {
	record, err := s.load()
	switch {
	case err == nil:
		var bound agents.RouteSelection
		if config.MemberAPI != nil {
			key := config.MemberAPI
			bound = agents.RouteSelection{Route: string(key.Route), Connection: key.BoundConnection}
		}
		if config.ChatGPT != nil {
			bound = config.ChatGPT.bound
		}
		if bound.Route == "" || record.Route != bound || record.Model != config.Model {
			return nil, nil, errors.New("Pi conversation belongs to a different model or connection")
		}
		if _, err := resumeFilename(s.dir, record.Identity); err == nil {
			config.Resume = &record.Identity
		} else if record.Persisted || !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
	case !os.IsNotExist(err):
		return nil, nil, err
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, nil, err
	}
	settled := make(chan agents.TurnState, 1)
	gauge := &contextGauge{refresh: make(chan struct{}, 1), value: agents.LiveContext{Unknown: true}}
	var failed bool
	child, err := startRuntime(ctx, config, func(kind string, frame json.RawMessage) {
		switch kind {
		case "agent_start":
			failed = false
		case "compaction_start":
			gauge.compactionStarted()
		case "message_end":
			var event struct {
				Message struct{ Role, StopReason string }
			}
			if json.Unmarshal(frame, &event) == nil && event.Message.Role == "assistant" {
				failed = event.Message.StopReason == "error"
			}
		case "agent_settled":
			gauge.turnSettled()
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
	modelWindow := optionalContextNumber(child.modelWindow)
	if modelWindow <= 0 {
		modelWindow = record.ModelWindow
	}
	record = storedConversation{
		Identity: child.conversation, Route: child.route, Model: config.Model, Persisted: config.Resume != nil,
		ModelWindow: modelWindow,
	}
	if err := s.save(record); err != nil {
		return nil, nil, errors.Join(err, child.stop())
	}
	child.contextGauge = gauge
	go gauge.run(child.rpc, config.Model)
	if config.Resume != nil {
		gauge.request()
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
	return h.availableLocked()
}

func (h *threadHandle) availableLocked() bool {
	return !h.retired && !h.revoked && childAlive(h.child)
}

func (h *threadHandle) routeRefusal(ctx context.Context) *agents.RouteRefusal {
	if h.meta.Route.Route == routes.RouteChatGPTSubscription {
		chatGPTCurrent.RLock()
		defer chatGPTCurrent.RUnlock()
		if chatGPTUnconfirmedLocked() {
			return nil // Keep the input queued while the registration is being read.
		}
		return registrationRefusalLocked(h.child.authFile, *h.meta.Route, h.meta.Model)
	}
	_, _, ref := checkedKey(ctx, *h.meta.Route, h.meta.Model)
	return ref
}

func registrationRefusalLocked(authFile string, sel agents.RouteSelection, model string) *agents.RouteRefusal {
	r, ref := checkChatGPTRouteLocked(sel, model)
	if ref != nil {
		return ref
	}
	if r.authFile != authFile {
		return &agents.RouteRefusal{Status: http.StatusConflict, Code: routes.CodeRouteUnavailable, Message: "The Pi ChatGPT login was replaced; resume on its current registration"}
	}
	return nil
}

func (h *threadHandle) revokeLocked() *piRuntime {
	h.revoked = true
	if h.cancel != nil {
		h.cancel()
	}
	return h.child
}

func stopRevoked(child *piRuntime) {
	if child != nil {
		_ = child.stop()
	}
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
	h.wait.Stop() // shutdown waits for other sessions: a change stored meanwhile starts no turn here
	if h.stopPump != nil {
		h.stopPump()
	}
}

func (h *threadHandle) Down() func() {
	h.mu.Lock()
	h.retired = true
	h.wait.Stop()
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
	// Saved inputs wait for the next start. One whose save failed is only in this queue, and
	// goes with it.
	h.mu.Lock()
	h.q.DropAll()
	h.mu.Unlock()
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
	if strings.TrimSpace(promptMessage(in.Prompt, in.Attachments)) == "" {
		return false, errors.New("Pi requires a prompt or an attachment")
	}
	if in.Origin.Kind == "" {
		in.Origin.Kind = agents.OriginMember
	}
	h.mu.Lock()
	if !h.availableLocked() {
		h.mu.Unlock()
		return false, errors.New("Pi session is stopped")
	}
	if ref := h.routeRefusal(context.Background()); ref != nil {
		child := h.revokeLocked()
		h.mu.Unlock()
		stopRevoked(child)
		return false, ref
	}
	if _, dup := h.q.Accept(in); dup {
		h.mu.Unlock()
		return false, nil
	}
	queued := h.pumping || h.wait.Holds(h.q) // behind an input that waits for a change
	h.startPumpLocked()
	h.mu.Unlock()
	return queued, nil
}

func (h *threadHandle) startPumpLocked() {
	if h.pumping || h.q.Len() == 0 || !h.availableLocked() || h.wait.Holds(h.q) {
		return
	}
	for _, item := range agents.DurableQueueItems(h.meta.Name) {
		if item.State == agents.EntryUnconfirmed {
			return
		}
	}
	h.pumping = true
	h.pumpDone = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	h.stopPump = cancel
	h.setState(agents.TurnQueued)
	go h.pump(ctx, h.pumpDone)
}

func (h *threadHandle) pump(pumpCtx context.Context, done chan struct{}) {
	defer close(done)
	for {
		lease, err := lifegate.Enter(pumpCtx, h.meta.Name)
		h.mu.Lock()
		if err != nil || pumpCtx.Err() != nil || !h.availableLocked() || h.q.Len() == 0 || h.wait.Holds(h.q) {
			h.pumping = false
			h.mu.Unlock()
			if lease != nil {
				lease.Release()
			}
			return
		}
		opened := routepolicy.Active().WhenGateOpens()
		var retryDelay time.Duration
		if opened == nil && h.child.route.Route == routes.RouteChatGPTSubscription {
			opened, retryDelay = startChatGPTRead()
		}
		if opened != nil || retryDelay > 0 {
			child := h.child
			h.mu.Unlock()
			lease.Release()
			var retry <-chan time.Time
			if retryDelay > 0 {
				retry = time.After(retryDelay)
			}
			select {
			case <-opened:
				continue
			case <-retry:
				continue
			case <-pumpCtx.Done():
			case <-child.done:
			case <-child.rpc.done:
			}
			h.mu.Lock()
			if pumpCtx.Err() == nil && h.child != child && h.availableLocked() {
				h.mu.Unlock()
				continue
			}
			h.pumping = false
			h.mu.Unlock()
			return
		}
		if ref := h.routeRefusal(pumpCtx); ref != nil {
			var revoked *piRuntime
			if pumpCtx.Err() == nil {
				revoked = h.revokeLocked()
			}
			h.pumping = false
			h.mu.Unlock()
			lease.Release()
			stopRevoked(revoked)
			return
		}
		t := h.q.Take()
		if h.wait.Spent(h.q) {
			h.idleIfEmptyLocked()
		}
		if t == nil {
			h.pumping = false
			h.mu.Unlock()
			lease.Release()
			return
		}
		ctx, cancel := context.WithCancel(pumpCtx)
		h.cancel = cancel
		h.setState(agents.TurnStarting)
		child, settled := h.child, h.settled
		h.mu.Unlock()
		advance := h.run(ctx, child, settled, lease, t)
		cancel()
		if !advance {
			return
		}
	}
}

type promptAttempt struct {
	start     agents.UnconfirmedStart
	attempted bool // The pipe write began, so delivery may have happened.
	refused   bool
	waitGate  bool
	// unsettled is the mark that did not stand: nothing was written, and the input waits until
	// what changed is stored.
	unsettled *agents.SendMark
}

func (h *threadHandle) run(ctx context.Context, child *piRuntime, settled <-chan agents.TurnState, lease *lifegate.Lease, t *agents.Taken) bool {
	sid := session.UUID(h.meta.Dir, h.meta.Name)
	agents.MarkTurnStartingRun(sid, t.In)
	ctx, policy := routepolicy.Track(ctx, child.route.Route)
	defer policy.Done()
	state := agents.TurnCancelled
	message := promptMessage(t.In.Prompt, t.In.Attachments)
	store := openStore(h.meta)
	attempt := promptAttempt{start: agents.UnconfirmedStart{SessionID: child.conversation.ID, CommandID: t.ID()}}
	if offset, err := store.historyOffset(child.conversation); err != nil {
		state = agents.TurnFailed
	} else if ctx.Err() == nil {
		attempt.start.HistoryOffset = offset
		h.mu.Lock()
		h.running = &runningInput{id: t.ID(), prompt: message, start: attempt.start}
		h.mu.Unlock()
		state = h.prompt(ctx, child, settled, lease, t, sid, message, &attempt)
		if err := store.markPersisted(); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("pi: record persisted conversation: %v", err)
		}
	}
	lease.Release()
	h.mu.Lock()
	advance := false
	failure := ""
	var waits *agents.SendMark
	switch {
	case !attempt.attempted:
		requeued, cancelled, err := h.q.RequeueDurableStart(t)
		if err != nil {
			state, failure = agents.TurnFailed, err.Error()
		}
		advance = cancelled || requeued && attempt.waitGate
		if requeued && attempt.unsettled != nil {
			waits, state = attempt.unsettled, agents.TurnQueued
		}
	case attempt.refused:
		attempt.start.Refusal = "prompt_declined"
		h.q.RefuseDurableStart(t, &attempt.start)
		advance = true
	case state == agents.TurnCompleted || store.received(message, attempt.start):
		h.q.ResolveUnconfirmedStart(t)
		advance = true
	default:
		state = agents.TurnUnknown
	}
	h.q.Settle(t)
	h.running = nil
	h.cancel = nil
	h.approvals, h.approvalCtx = nil, nil
	if waits != nil {
		status.Persist(sid, "idle") // not a turn's end: nothing ran
	} else {
		agents.MarkTurnEndErr(sid, state, failure)
	}
	if !advance {
		h.pumping = false
	}
	h.setState(state)
	if waits != nil {
		h.wait.Start(&h.mu, t.ID(), *waits, h.startPumpLocked)
	}
	h.mu.Unlock()
	return advance
}

func (h *threadHandle) prompt(ctx context.Context, child *piRuntime, settled <-chan agents.TurnState, lease *lifegate.Lease, t *agents.Taken, sid, message string, attempt *promptAttempt) agents.TurnState {
	defer func() {
		// The reader processes agent_settled after this turn's UI frames.
		// A cancelled turn may have left a frame the pump didn't consume.
		for len(child.ui) > 0 {
			<-child.ui
		}
	}()
	// After writing the request, let the reply establish whether there is a
	// turn to abort. The writer still checks cancellation before committing.
	deadline := time.Now().Add(15 * time.Second)
	sendCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	writeCtx, stopWriting := context.WithDeadline(ctx, deadline)
	defer stopWriting()
	var reply struct{ Disposition string }
	err := child.rpc.callGuarded(sendCtx, writeCtx, rpcCommand{Type: "prompt", Message: &message}, &reply,
		func(write func() (bool, error)) error {
			return h.dispatch(ctx, child, t, attempt, write)
		})
	h.mu.Lock()
	attempted := attempt.attempted
	revoked := h.revoked
	h.mu.Unlock()
	lease.Release()
	var refused *rpcRefusal
	if errors.As(err, &refused) {
		attempt.refused = true
		return agents.TurnFailed
	}
	if !attempted {
		attempt.waitGate = errors.Is(err, routepolicy.ErrUnconfirmed) || errors.Is(err, routepolicy.ErrUnrecorded) || errors.Is(err, errChatGPTChanging) || errors.Is(err, errHeldBack)
		if revoked || routepolicy.Cancelled(ctx) || errors.Is(err, routepolicy.ErrCancelled) {
			stopRevoked(child)
		}
		return agents.TurnCancelled
	}
	if err != nil || reply.Disposition != "started" {
		// A lost or unexpected reply can leave work queued in the child.
		_ = child.stop()
		return agents.TurnUnknown
	}
	agents.MarkTurnStartRun(sid, t.In)
	agents.NoteInputTaken(h.q.Name(), t.In)
	h.mu.Lock()
	stop := h.q.Received(t)
	if !stop && ctx.Err() == nil {
		h.setState(agents.TurnRunning)
	}
	h.mu.Unlock()
	for !stop {
		select {
		case state := <-settled:
			return state
		case <-child.done:
			return agents.TurnAborted
		case <-child.rpc.done:
			return agents.TurnAborted
		case <-child.uiOverflow:
			_ = child.stop()
			return agents.TurnAborted
		case req := <-child.ui:
			if err := h.handleUIRequest(ctx, child, req); err != nil {
				if ctx.Err() != nil {
					stop = true
					continue
				}
				_ = child.stop()
				return agents.TurnAborted
			}
		case <-ctx.Done():
			stop = true
		}
	}
	abortChild(child, settled)
	return agents.TurnCancelled
}

// errHeldBack sends an input back to the queue, whose next Take lets it wait and goes on.
var errHeldBack = errors.New("the project was paused before the input was sent")

var errUnsettled = errors.New("the input has to be judged again")

func (h *threadHandle) dispatch(ctx context.Context, child *piRuntime, t *agents.Taken, attempt *promptAttempt, write func() (bool, error)) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !h.availableLocked() || h.child != child || h.q.Head() != t {
		return errors.New("Pi input was removed before dispatch")
	}
	// Taken before the draft is asked about: a change after that answer is seen at the write.
	mark := agents.MarkSend(t.In)
	// Before the secrets lock below: asking about a draft reads the same store.
	defer h.q.JudgeDraftAhead(t)()
	lock, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	commit := func() error {
		if err := lock.Err(); err != nil {
			return err
		}
		// Before the file names a command that might have been received: a crash from there on
		// leaves the input unconfirmed, which holds the queue.
		if !mark.Stands() {
			attempt.unsettled = &mark
			return errUnsettled
		}
		if !h.q.CommitDurableStart(t, &attempt.start) {
			return errors.New("Pi could not preserve the input before dispatch")
		}
		// Whatever refuses it below with nothing written, the file says queued again at once.
		defer func() {
			if !attempt.attempted {
				h.q.RevertDurableStart(t)
			}
		}()
		return routepolicy.Dispatch(lock, child.route.Route, func() error {
			if child.route.Route == routes.RouteChatGPTSubscription {
				chatGPTCurrent.RLock()
				defer chatGPTCurrent.RUnlock()
				if chatGPTUnconfirmedLocked() {
					return errChatGPTChanging
				}
				if ref := registrationRefusalLocked(child.authFile, child.route, h.meta.Model); ref != nil {
					h.revokeLocked()
					return ref
				}
			}
			if h.q.HeldBackNow(t.In) { // the wait for the policy can be long
				return errHeldBack
			}
			if !mark.Stands() { // the waits for the locks above can be long
				attempt.unsettled = &mark
				return errUnsettled
			}
			var err error
			attempt.attempted, err = write()
			return err
		})
	}
	if child.route.Route == routes.RouteChatGPTSubscription {
		return commit()
	}
	return secrets.Inspect(lock, func(data *secrets.Data) error {
		if err := checkPiRuntimeKey(data, child.route, h.meta.Model); err != nil {
			h.revokeLocked()
			return err
		}
		return commit()
	})
}

func checkPiRuntimeKey(data *secrets.Data, route agents.RouteSelection, model string) error {
	p, ok := apiModelRouteFor(route.Route)
	if !ok {
		return errors.New("The selected Pi API route is unavailable")
	}
	key, err := p.keyFromStore(data, route)
	if err == nil {
		_, err = key.bind(model, false)
	}
	if err != nil {
		return errors.New("Pi's bound API key is no longer available")
	}
	return nil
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
	if h.wait.Gone(h.q) {
		h.idleIfEmptyLocked()
	}
	if out.PauseQueue && h.stopPump != nil {
		h.stopPump()
	}
	switch out.Head {
	case agents.HeadCancelled:
		h.setState(agents.TurnCancelled)
		if !out.PauseQueue {
			h.startPumpLocked()
		}
	case agents.HeadStopNow, agents.HeadStopPending:
		h.setState(agents.TurnInterrupting)
		if h.cancel != nil {
			h.cancel()
		}
	}
	return out.Result, out.Err
}

func (h *threadHandle) RemoveQueued(id string) (agents.QueueItem, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, err := h.q.Remove(id)
	if errors.Is(err, agents.ErrNotQueued) {
		item, err = agents.RemoveDurableInput(h.meta.Name, id, ledger)
	}
	// The head can have left although Remove answers an error: a pause's drop took its file first.
	gone := h.wait.Gone(h.q)
	if gone {
		h.idleIfEmptyLocked()
	}
	if gone || err == nil {
		h.startPumpLocked()
	}
	return item, err
}

func (driver) RemoveDurableInput(m session.Meta, id string) (agents.QueueItem, error) {
	handlesMu.Lock()
	defer handlesMu.Unlock()
	if h := handles[m.Name]; h != nil {
		return h.RemoveQueued(id)
	}
	return agents.RemoveDurableInput(m.Name, id, ledger)
}

// recordedInput returns the running input's ID when turns, the history about to be shown,
// holds its prompt. The proof reads the file on its own, so it alone does not show that the
// member can see the row.
func (h *threadHandle) recordedInput(store sessionStore, turns []transcript.Turn) string {
	h.mu.Lock()
	in := h.running
	h.mu.Unlock()
	if in == nil {
		return ""
	}
	row, ok := store.receivedRow(in.prompt, in.start)
	if !ok || !slices.ContainsFunc(turns, func(t transcript.Turn) bool { return t.AnchorID == row }) {
		return ""
	}
	return in.id
}

// queueItemsLocked lists the live queue plus the saved inputs it no longer holds.
// recorded is recordedInput's answer for the history shown beside this list.
func (h *threadHandle) queueItemsLocked(recorded string) []agents.QueueItem {
	items := h.q.Items()
	indices := make(map[string]int, len(items))
	for i, item := range items {
		indices[item.ID] = i
	}
	for _, item := range agents.DurableQueueItems(h.meta.Name) {
		if i, ok := indices[item.ID]; ok {
			if item.State == agents.EntryCancelPending {
				items[i] = item
			}
			continue
		}
		// The running turn's receipt stays on disk after Pi acknowledged the prompt.
		if item.State == agents.EntryUnconfirmed && h.running != nil && item.ID == h.running.id {
			if item.ID == recorded {
				continue
			}
			// Pi acknowledges before it writes the row: keep the text visible, without a
			// warning only while the child can still write it.
			if h.availableLocked() {
				// The reason keeps the Console from counting it as input behind the turn.
				item.State, item.Reason = agents.EntryCommitted, "acknowledged"
			}
		}
		items = append(items, item)
	}
	return items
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
		TurnState: h.state, Interaction: h.activeApprovalLocked(), Settings: agents.ThreadSettings{Model: h.meta.Model},
	}, nil
}

func (h *threadHandle) setState(state agents.TurnState) {
	h.state = state
	select {
	case h.events <- agents.Event{Kind: "turn_state", TurnState: state}:
	default:
	}
}

// Steer queues like Send: the driver takes no input into a running turn. Refusing it failed
// every send made while Pi was busy, since the Console asks for a steer then.
func (h *threadHandle) Steer(in agents.TurnInput) error { return h.Send(in) }

func (h *threadHandle) UpdateSettings(settings agents.ThreadSettings) error {
	if !settings.ClearModel && !settings.ClearEffort && settings.Effort == "" && settings.Mode == "" &&
		(settings.Model == "" || settings.Model == h.meta.Model) {
		return nil
	}
	return fmt.Errorf("Pi uses its launch model %s", h.meta.Model)
}

// idleIfEmptyLocked lands a handle that reads as queued when the input it waited for has left the
// queue without becoming a turn and nothing else is there. The pump may still be on its way out.
func (h *threadHandle) idleIfEmptyLocked() {
	if h.state == agents.TurnQueued && h.q.Len() == 0 && h.q.Head() == nil {
		h.setState(agents.TurnCancelled)
	}
}
