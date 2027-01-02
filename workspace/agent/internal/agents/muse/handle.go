package muse

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/msp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// callTimeout bounds a command's ACKNOWLEDGEMENT, never its outcome. Every MSP command is
// admission-only — `turn/start` answers "accepted" and the turn runs on afterwards — so this
// is a liveness bound on the host, not a limit on how long a turn may take.
const callTimeout = 30 * time.Second

// clientVersion is the version AF reports in the MSP handshake. It names this DRIVER's
// contract with the protocol, not the Agent build — the same choice codex's app-server client
// already makes — so it moves when the driver's wire behaviour does, and a rebuild does not
// churn what the host records about its clients.
const clientVersion = "1"

// threadHandle is one session's `muse serve` child and its MSP connection.
type threadHandle struct {
	name    string
	dir     string
	slotSid string

	spawnMu sync.Mutex // serializes spawns for this handle

	// forkFrom / forkAt carry the pending fork for a slot that has never opened a session.
	// They live on the handle rather than being read from meta inside openSession because
	// openSession is also the RESUME path, and a fork is a one-time act at birth.
	forkFrom string
	// unsettled is the current conversation's record while the stored one does not say it all: its
	// write failed, or its MirrorFrom is mirrorUnknown (settleSession).
	unsettled atomic.Pointer[museSession]
	forkAt    string

	// sessionMCP records whether the host GRANTED the sessionMcp capability. It is asked once
	// at handshake and remembered: a capability the host did not grant is not a thing to send
	// anyway, and sending servers into a host that cannot take them is how a decode failure
	// becomes "the integration is broken".
	sessionMCP bool

	// bypass is the launch-time permission choice. It selects the session's approval mode and
	// is resolved on every Resume rather than carried in ThreadSettings, where "empty means
	// unchanged" cannot express a three-valued bool.
	bypass bool

	// contributor is the session's recorded contributor mode (session.Meta.MuseContributorMode),
	// refreshed from meta on every Resume and passed to each host spawned for it.
	contributor bool

	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	exited <-chan struct{}
	cl     *msp.Client
	sid    string // the muse session id (the UUIDv7 AF minted)
	path   string // the session.jsonl session/start reported
	model  string // the model the host last reported as selected
	// turnModel is model as it stood when the running turn started, stamped on that turn's
	// items: session/setModel is acknowledged at once but applied at the next model call, so
	// the latest model would mislabel the call already in flight.
	turnModel string
	alive     bool
	// down is set by a teardown and never cleared: this handle starts no other host.
	down bool
	// dropped: that teardown was DropHandle, which discards the queue; an Agent shutdown keeps
	// held inputs for the next boot.
	dropped bool
	state   agents.TurnState
	turnID  string // the running turn, for steer's expectedTurnId

	running bool
	// runGen moves every time the host reports a turn running, so the idle fallback
	// (settleIdle) closes only the turn it saw go idle.
	runGen uint64
	// q is the input queue and the whole of ADR 0105's stop rules (agents.TurnQueue); every
	// call holds mu. Read it through tq. Its head is the input whose turn/start is out (or
	// whose turn runs); turn/started is where the host holds it.
	q *agents.TurnQueue
	// starting is the commandId of the head's turn/start until the host reports it as
	// turn/started, and the handle counts as busy until it does. The ack comes back before
	// turn/started (measured on 1.4.0: ~30 ms apart), and a turn/start sent in that gap lands in
	// the host's own queue (disposition "queued"), which this driver neither shows nor stops.
	starting string
	// unreceipted are the inputs sent under a command id that the host has not shown to have yet
	// (agents.NoteInputTaken). Apart from starting, which a turn/started that names no command
	// clears although it can be another turn's.
	unreceipted map[string]agents.TurnInput
	// startingPumped distinguishes a queued send whose caller already got an acknowledgement.
	startingPumped bool
	startingAt     time.Time // when the latest start was committed, zero after a restart
	// firstRecorded is the host's earliest record of the turn of that start, user messages aside (a
	// queued input's can be written while the turn ahead still runs); zero until one arrives. It
	// bounds a start learnt of late (finishTurn).
	firstRecorded time.Time
	// startAckTimeout overrides the normal acknowledgement deadline for this handle's tests.
	startAckTimeout time.Duration
	// startDone lets a replacement host wait for the old turn/start verdict before reading
	// history. A turn can finish before its ACK, so Head alone cannot guard a second start.
	startDone chan struct{}
	// unconfirmed is still the committed head. If starting is set, the original host can still
	// start it. Otherwise the original session's history settles it on resume.
	unconfirmed         *agents.UnconfirmedStart
	unconfirmedReported bool
	// Requeue creates a new Taken. Match its client message ID before reusing the MSP ID.
	retryInput, retryCommand string
	// parked is set while a pump refused by a move waits for lifegate.Reopen, so the pumps
	// refused meanwhile do not each register a callback.
	parked   bool
	settings agents.ThreadSettings
	inter    *agents.Interaction
	pending  *pendingAsk // what inter is waiting on, in muse's own vocabulary
	// settledUserInputID and settledApprovalID block re-deliveries after an answer; one per
	// channel is enough because IDs are unique per session — only the last settled prompt can
	// arrive again before the host sends userInput/settled or approval/resolved.
	settledUserInputID string
	settledApprovalID  string
	events             chan agents.Event

	// streaming holds the item/delta fragments of items that have not completed yet, keyed
	// by item id. In memory only — see onDelta.
	streaming map[string]string

	// sentImages maps a commandId to the paths of the attachments that went out as `image`
	// parts under it, until the host's `userMessage` for that command arrives. The item echoes
	// image metadata only (no path, `[Image #N]` in its text), and the mirror finds thumbnails
	// by path, so without this the member's own screenshots vanish from the bubble.
	sentImages map[string][]string

	// bg is the tool calls still running, by item id, for BackgroundWork (background.go).
	bg map[string]bgEntry

	// holding and held keep live items out of the mirror while a resume backfills it
	// (holdItems).
	holding bool
	held    []heldItem

	// lostTurns and withheld keep the answer proof honest after a failed append (turnend.go):
	// lostTurns is the items the mirror failed to write, by the turn they belong to ("" for an
	// item that belongs to none), withheld the turns whose `completed` terminal was therefore
	// not recorded.
	lostTurns map[string][]itemRef
	withheld  []string

	// Live context fill (session/contextUsage). Separate lock from mu so onNotify
	// can record context without contending with turn plumbing. Read by ManagedContext.
	ctxMu       sync.Mutex
	ctxUsed     int64       // usedTokens from the latest session/contextUsage notification
	ctxWindow   *int64      // windowTokens; nil when the basis carries no limit
	ctxHasUsage bool        // false until the first notification arrives
	spends      []turnSpend // per-turn token trend from session/tokenUsage, newest last (context.go)

	// limit is set when the last turn failed on the usage limit and cleared when the next turn
	// starts (ratelimit.go). lastTurn is the newest turn this handle has seen start (or the
	// one session/resume restated): only that turn's terminal may set or clear limit, because
	// after settleIdle neither turnID nor starting is left to reject a late completion of an
	// older turn. Both guarded by mu.
	limit    *usageLimit
	lastTurn string
	// wait is for the input put back because its mark did not stand.
	wait agents.SettleWait
	// beforeWrite, when set, runs right before turn/start is written. Tests only.
	beforeWrite func()
}

// pendingAsk is the wire identity of the thing an Interaction is standing in for. Two
// channels arrive as separate notifications and are answered by separate commands, so the
// handle remembers which one it is holding rather than guessing from the Interaction.
type pendingAsk struct {
	// approvalID and requirement are set for an approval. requirement is echoed back
	// verbatim: it is the multi-stage race guard.
	approvalID  string
	requirement msp.ApprovalRequirementRef
	// allowChoice and abortChoice are the two choice ids onRequest mode offers.
	allowChoice string
	abortChoice string

	// userInputID and questions are set for a user-input prompt.
	userInputID string
	questions   []msp.UserInputQuestion
}

func (p *pendingAsk) isApproval() bool { return p != nil && p.approvalID != "" }

// tq returns the handle's queue, creating it on first use. Caller holds h.mu.
func (h *threadHandle) tq() *agents.TurnQueue {
	if h.q == nil {
		h.q = agents.NewTurnQueue(h.name, ledger, agents.LedgerAtAccept)
	}
	return h.q
}

// --- spawn -------------------------------------------------------------------

// spawn starts the host, runs the handshake and starts or reloads the muse session.
func (h *threadHandle) spawn(st agents.ThreadSettings) error {
	h.mu.Lock()
	contributor, startDone := h.contributor, h.startDone
	h.mu.Unlock()
	if startDone != nil {
		<-startDone
	}
	cmd := exec.Command(Bin(), serveArgs(contributor)...)
	cmd.Dir = h.dir
	// One host per session: this puts the name in the model's own shell as well, the way a
	// Terminal session has it. The af server gets it on the wire (mcp.go), since muse scrubs
	// its MCP children's environment.
	cmd.Env = agents.WithSessionEnv(childEnv(os.Environ()), h.name)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	// The host's own diagnostics go to stderr: keep them out of the Agent's log, but hold the
	// tail so a failed start can say why.
	exited := make(chan struct{})
	releaseChild := agents.TrackManagedChild(h.name, exited)
	tail, err := agents.StartWithStderrTail(cmd)
	if err != nil {
		close(exited)
		releaseChild()
		return fmt.Errorf("muse serve の起動に失敗しました: %w", err)
	}
	defer tail.Settle() // after any failure snapshot; see StderrTail.Release

	cl := msp.NewClient(stdin, stdout, msp.Handler{
		OnNotification: h.onNotify,
		OnRequest:      h.onRequest,
	})
	go func() {
		defer releaseChild()
		defer close(exited)
		h.watch(cmd, tail, cl)
	}()

	res, err := msp.Handshake(cl, clientVersion, []msp.CapabilityName{msp.CapabilityNameSessionMCP})
	if err != nil {
		err = tail.Wrap(fmt.Errorf("Muse Code との接続に失敗しました: %w", err))
		stopChild(cmd, stdin, exited)
		return err
	}
	// A drifted fingerprint is a warning, not a refusal: the schema says so, and refusing to
	// launch because a patch release re-rendered the bundle would be worse than decoding the
	// parts that did not move. The build-time lock is msp's fingerprint test; this line is what
	// explains a decode failure that follows.
	if d := msp.SchemaDrift(res); d != "" {
		log.Printf("muse: %s: %s", h.name, d)
	}

	h.mu.Lock()
	h.cmd, h.stdin, h.exited, h.cl = cmd, stdin, exited, cl
	h.settings = st
	h.sessionMCP = msp.Granted(res, msp.CapabilityNameSessionMCP)
	h.mu.Unlock()

	if err := h.openSession(cl, st); err != nil {
		err = tail.Wrap(err)
		stopChild(cmd, stdin, exited)
		h.mu.Lock()
		h.cmd, h.stdin, h.exited, h.cl = nil, nil, nil, nil
		h.mu.Unlock()
		return err
	}

	h.mu.Lock()
	if h.cl != cl {
		h.mu.Unlock()
		return errors.New("muse serve exited while opening the session")
	}
	h.alive = true
	reportUnconfirmed := false
	if !h.running {
		h.state = agents.TurnCompleted
		if h.unconfirmed != nil {
			h.state = agents.TurnFailed
			reportUnconfirmed = !h.unconfirmedReported
			h.unconfirmedReported = true
		}
	}
	h.mu.Unlock()
	if reportUnconfirmed {
		h.reportStartFailure(agents.ErrDeliveryUnconfirmed.Error() +
			". The queued input is held. Stop it to continue with the rest of the queue.")
	}
	go h.pump() // what a lost host left queued, in order, ahead of whatever Resume is for
	return nil
}

// sessionConfig is the construction-time config both `session/start` and `session/resume` carry:
// the integration (MCP) servers, per session (decision 11 / mcp.go). nil when the host did not
// grant `sessionMcp` or there is nothing to send. A registry failure logs and opens the session
// anyway — the posture materialisation takes for every other kind — because a broken
// integration must not cost the member their session.
func (h *threadHandle) sessionConfig() *msp.SessionConfig {
	h.mu.Lock()
	granted := h.sessionMCP
	h.mu.Unlock()
	if !granted {
		return nil
	}
	servers, err := sessionMCPServers(h.name)
	if err != nil {
		log.Printf("muse: %s: MCP servers unavailable, opening the session without them: %v", h.name, err)
		return nil
	}
	if len(servers) == 0 {
		return nil
	}
	return &msp.SessionConfig{MCPServers: servers}
}

// openSession reloads this slot's conversation, forks one, or starts a fresh one.
//
// The id is stored rather than derived: MSP refuses a retained or reserved id with
// `session_id_conflict`, so AF's usual deterministic UUIDv5 would work exactly once
// (decision 4). A stored id whose session the host no longer knows falls back to a fresh
// start rather than leaving the slot dead — losing the history is bad, refusing to launch is
// worse, and the old session.jsonl is still on disk either way.
func (h *threadHandle) openSession(cl *msp.Client, st agents.ThreadSettings) error {
	h.mu.Lock()
	if h.unconfirmed == nil {
		h.unconfirmed = h.tq().RestoreUnconfirmedStart()
		if t := h.tq().Head(); h.unconfirmed != nil && t != nil {
			h.awaitReceiptLocked(h.unconfirmed.CommandID, t.In)
		}
	}
	h.mu.Unlock()
	prev, stored, err := sessions.Load(h.slotSid)
	if err != nil && !errors.Is(err, fstore.ErrDamaged) {
		// It may be readable again later, and would then pass for the conversation started here.
		return fmt.Errorf("Muse Code セッションの記録を読み取れませんでした: %w", err)
	}
	if stored && prev.ID != "" {
		h.holdItems()
		defer h.releaseItems()
		var res msp.SessionResumeResult
		// The servers go on the resume too: the host keeps a session's MCP config only for the
		// life of its process, so a session reopened by a new host without them has none of af's
		// tools — no af_report, no peer messages — and says so as if it were a setting.
		cfg := h.sessionConfig()
		err := cl.CallInto(msp.MethodSessionResume, msp.SessionResumeParams{
			CommandID: msp.NewCommandID(),
			SessionID: prev.ID,
			Config:    cfg,
		}, callTimeout, &res)
		if cfg != nil && msp.HasCode(err, msp.ErrCodeInvalidParams) {
			// A config the host will not decode refuses the whole resume (measured: an undeclared
			// transport answers -32602 "invalid session/resume config"), and that error fails the
			// open outright. One member integration must not cost them the session, so reopen it
			// without servers — degraded, as it was before servers rode the resume — and say which.
			log.Printf("muse: %s: the host refused the MCP servers on session/resume (%v); reopening without them: %s",
				h.name, err, strings.Join(serverNames(cfg), ", "))
			err = cl.CallInto(msp.MethodSessionResume, msp.SessionResumeParams{
				CommandID: msp.NewCommandID(),
				SessionID: prev.ID,
			}, callTimeout, &res)
		}
		if err == nil {
			h.unsettled.Store(nil)
			if prev.MirrorFrom == mirrorUnknown {
				h.unsettled.Store(&prev)
			}
			items, full, ok, readLast := h.resumeHistory(cl, prev.ID, res.History)
			h.mu.Lock()
			h.reconcileQueuedStartLocked(prev.ID, items, full, res.LastTurn, readLast)
			h.sid, h.path = prev.ID, prev.Path
			h.setModelLocked(res.Session.ModelID)
			h.rebuildBgLocked(items)
			h.restoreLimitLocked(res.LastTurn)
			h.mu.Unlock()
			backfilled := ok && h.backfillMirror(items)
			whole := backfilled && full
			if whole {
				h.settleLostTurns()
				// A turn whose items are still missing is not proven by the host's lastTurn either.
				whole = !h.completionWithheld(res.LastTurn)
			}
			if err := openStore(h.slotSid).recordLastTurn(res.LastTurn, whole); err != nil {
				log.Printf("muse: %s: transcript turn end: %v", h.name, err)
			}
			return nil
		}
		if !msp.HasCode(err, msp.ErrCodeSessionNotFound) {
			return fmt.Errorf("Muse Code セッションの再開に失敗しました: %w", err)
		}
		log.Printf("muse: %s: stored session %s is gone; starting a fresh one", h.name, prev.ID)
	}
	h.resetUsage() // a different conversation from here on
	h.mu.Lock()
	h.bg = nil
	// The old conversation's limit is not this one's: a fresh session has no cut-off request
	// to resume, and a mark carried over would book a wake-up for it.
	h.limit, h.lastTurn = nil, ""
	h.mu.Unlock()

	// A slot born from a fork opens by copying the source rather than starting empty. It is
	// tried once, at birth: after this the slot has a stored session and takes the resume
	// path above, so a later failure can never re-fork an already-lived conversation.
	if h.forkFrom != "" {
		if err := h.forkSession(cl); err != nil {
			return err
		}
		// The handle lives on. When the host loses the copy later, the source must not be copied
		// over a conversation that has turns of its own.
		h.forkFrom, h.forkAt = "", ""
		return nil
	}

	// Said before the new conversation exists: if its record cannot be written afterwards, the old
	// one must not pass for the current one.
	h.unsettled.Store(nil)
	if stored {
		prev.MirrorFrom = mirrorUnknown
		if err := sessions.Write(h.slotSid, prev); err != nil {
			return fmt.Errorf("Muse Code セッションの記録に失敗しました: %w", err)
		}
	}

	sid := msp.NewCommandID()
	params := msp.SessionStartParams{
		CommandID:     msp.NewCommandID(),
		SessionID:     &sid,
		WorkspaceRoot: &h.dir,
		ApprovalMode:  approvalModeFor(h.bypass),
	}
	safe := ""
	if st.Model == "" {
		var err error
		if safe, err = SafeDefaultModel(cl); err != nil {
			return err
		}
	}
	if st.Model != "" {
		params.ModelID = &st.Model
	} else if safe != "" {
		// 🔴 Omitting modelId is not the neutral choice it looks like: the host's own default
		// is the contributor variant, whose catalogue description says the conversation may be
		// used for product improvement (decision 6 clamp 8). So "the member chose no model"
		// resolves HERE, to the newest row the vendor makes no such claim about, and it
		// resolves on every path that starts a session rather than in the Console — a
		// scheduled run and an MCP-created session get the same answer as a launch menu.
		params.ModelID = &safe
	}
	params.Config = h.sessionConfig()
	var res msp.SessionStartResult
	if err := cl.CallInto(msp.MethodSessionStart, params, callTimeout, &res); err != nil {
		return fmt.Errorf("Muse Code セッションの開始に失敗しました: %w", err)
	}
	h.mu.Lock()
	h.sid, h.path = res.Session.SessionID, res.Session.Path
	h.setModelLocked(res.Session.ModelID)
	h.mu.Unlock()
	h.unsettled.Store(&museSession{ID: res.Session.SessionID, Path: res.Session.Path, MirrorFrom: mirrorUnknown})
	h.settleSession()
	return nil
}

// setModelLocked adopts the model the host reports; nil or empty keeps the last known one.
// Caller holds h.mu.
func (h *threadHandle) setModelLocked(id *string) {
	if id != nil && *id != "" {
		h.model = *id
	}
}

// approvalModeFor maps the launch-time permission choice onto the session's approval mode. It
// is still sent explicitly rather than by omission, so the wire records a choice rather than a
// default — but 🔴 what it buys in a Workspace is measured, and it is nothing.
//
// Measured on 1.3.0-R3401.1 (ADR 0095 P2-6): the mode IS echoed back on the started session
// (`session.approvalMode.mode` = what was asked, source `startup`), yet the host's committed
// enforcement profile reports `approval: "on_request"` for every one of the four wire values —
// `allowAll`, `onRequest`, `promptUnmatched`, `denyUnmatched` — so the two layers disagree and
// which one governs is not settled here. What IS settled is that it does not matter under
// `--disable-sandbox`: with the filesystem unrestricted, tool calls resolve `allow:policy`
// before any approval layer, and no approval is ever raised (muse.go's Caps header carries the
// two turns that measured it).
//
// It stays wired anyway, at zero cost: the driver can answer an approval, so if a deployment
// ever regains a restricted posture the gate is already selected rather than needing a change.
//
// AF maps two of the four values. `promptUnmatched` and `denyUnmatched` are unmapped because
// nothing has measured what they do — and `denyUnmatched` is not even in the host's own
// `component_ceilings.approval` list (`on_request`, `prompt_unmatched`, `allow_all`).
func approvalModeFor(bypass bool) *msp.ApprovalMode {
	m := msp.ApprovalModeOnRequest
	if bypass {
		m = msp.ApprovalModeAllowAll
	}
	return &m
}

// watch turns a dead child into a dead handle. Without it a crashed host leaves the session
// reading as live with nothing behind it, and the next Send blocks until its own timeout.
func (h *threadHandle) watch(cmd *exec.Cmd, tail *agents.StderrTail, cl *msp.Client) {
	<-cl.Closed()
	_ = cmd.Wait()
	tail.Release()
	h.hostLost(cl)
}

// hostLost is watch's verdict once the child behind cl is gone.
func (h *threadHandle) hostLost(cl *msp.Client) {
	h.mu.Lock()
	if h.cl != cl {
		h.mu.Unlock() // already replaced by a newer spawn
		return
	}
	wasRunning := h.running || h.starting != ""
	// A head whose turn/start still awaits its ACK is left to the caller. A pumped start
	// whose receipt is unknown stays ahead of the queue until resume checks its history.
	if h.startDone == nil {
		h.settleDisconnectedStartLocked()
	}
	h.alive, h.running, h.cl = false, false, nil
	h.sentImages = nil // nothing this host was sent can be echoed any more
	h.bg = nil         // its tasks went with it; a resume rebuilds from the next host's fold
	h.streaming = nil  // fragments of items the dead host will never complete
	h.mu.Unlock()
	if wasRunning {
		// A turn cut off by a dead host is aborted, not failed: a resend fixes it, and the
		// two call for opposite actions from the operator.
		agents.MarkTurnEnd(h.slotSid, agents.TurnAborted)
		h.emit(agents.Event{Kind: "turn_state", TurnState: agents.TurnAborted})
	}
}

// settleDisconnectedStartLocked handles a start whose ACK wait ended. Caller holds h.mu.
func (h *threadHandle) settleDisconnectedStartLocked() {
	id := h.starting
	h.starting = ""
	if t := h.tq().Head(); t != nil {
		switch {
		case id != "" && h.stoppedByTeardownLocked():
			h.tq().Settle(t)
		case id != "" && h.startingPumped:
			h.holdUnconfirmedStartLocked(t, id, true)
		case id != "" && h.dropped:
			h.tq().Settle(t) // put back, the teardown would record it, and the host had it
		case id != "":
			h.tq().Requeue(t)
		case h.unconfirmed == nil:
			h.tq().Settle(t)
		}
	}
}

// holdUnconfirmedStartLocked preserves the input and its command identity across a respawn.
// A stop can abandon it once the original host can no longer start it. Caller holds h.mu.
func (h *threadHandle) holdUnconfirmedStartLocked(t *agents.Taken, id string, hostGone bool) {
	if hostGone && h.stoppedByTeardownLocked() {
		h.tq().Settle(t)
		return
	}
	if hostGone && h.tq().StopPending() {
		if _, err := h.tq().DiscardUnconfirmedStart(t, nil); err == nil {
			h.unconfirmed = nil
			return
		}
	}
	if h.unconfirmed == nil {
		h.unconfirmed = &agents.UnconfirmedStart{SessionID: h.sid, CommandID: id}
		h.unconfirmedReported = false
		h.tq().SaveUnconfirmedStart(t, h.unconfirmed)
	}
}

// stoppedByTeardownLocked reports a head that a teardown stopped after its turn/start went out. It
// is dropped without being recorded as withdrawn: a host whose stdin closes still runs what it
// has queued before it exits, and reports none of it (measured on 1.4.28). Caller holds h.mu.
func (h *threadHandle) stoppedByTeardownLocked() bool { return h.down && h.tq().StopPending() }

// --- notifications -----------------------------------------------------------

// onNotify runs on the client's read goroutine and must never block.
//
// The declared notification table is a decode map, not an allow-list: a host can emit a
// notification its bundle does not declare (1.3.0-R3401.1 sends `session/started` before the
// `session/start` response), so an unknown method is dropped rather than treated as a protocol
// error. `turn/foregroundCompleted` (explicitly non-terminal; `turn/completed` ends the turn) and
// `userInput/engaged` (a host-side countdown release with no timer on our side) are dropped the same way, on purpose.
func (h *threadHandle) onNotify(method string, params json.RawMessage) {
	switch method {
	case msp.NotificationTurnStarted:
		var p msp.TurnStartedParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.mu.Lock()
		h.receiptLocked(p.CommandID, p.TurnID)
		h.turnID, h.running = p.TurnID, true
		h.limit = nil // a turn that runs is past the limit, whatever happened before
		h.lastTurn = p.TurnID
		h.runGen++
		h.state = agents.TurnRunning
		h.turnModel = h.model
		// An empty commandId is a host that does not say whose turn this is; the turn is
		// running either way, so it is taken as ours rather than leaving the handle busy.
		// The head's turn/started is where the host holds that input (ADR 0105 decision 3): a
		// stop that found it committed left the delivery to this point.
		stop := false
		var run *agents.TurnInput
		if h.unconfirmed != nil && p.SessionID == h.unconfirmed.SessionID &&
			(p.CommandID == h.unconfirmed.CommandID || p.TurnID == h.unconfirmed.CommandID) {
			h.starting = h.unconfirmed.CommandID
			h.tq().ResolveUnconfirmedStart(h.tq().Head())
			h.unconfirmed = nil
		}
		if h.unconfirmed == nil && h.starting != "" && (p.CommandID == "" || p.CommandID == h.starting || p.TurnID == h.starting) {
			h.starting = ""
			if t := h.tq().Head(); t != nil {
				stop = h.tq().Received(t)
				in := t.In
				run = &in
			}
		}
		if stop {
			h.state = agents.TurnInterrupting
		}
		st := h.state
		h.mu.Unlock()
		if run != nil {
			agents.MarkTurnStartRun(h.slotSid, *run) // our head's turn: its input is the run
		} else {
			agents.MarkTurnStart(h.slotSid)
		}
		h.emit(agents.Event{Kind: "turn_state", TurnState: st})
		if stop {
			// Off the read goroutine: interrupt waits for the host's answer.
			go func() { _ = h.interruptTurn(p.TurnID) }()
		}

	case msp.NotificationTurnCompleted:
		var p msp.TurnCompletedParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.finishTurn(p)
		h.mu.Lock()
		h.turnModel = ""
		h.mu.Unlock()

	case msp.NotificationSessionClosed:
		// An unload: nothing of the session runs any more. It is broadcast to every
		// connection, so it is checked against this handle's own session.
		var p msp.SessionClosedParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.mu.Lock()
		if p.SessionID == h.sid {
			h.bg = nil
		}
		h.mu.Unlock()

	case msp.NotificationSessionStatusChanged:
		var p msp.SessionStatusChangedParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.onStatus(p)

	case msp.NotificationItemStarted:
		var p msp.ItemStartedParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.onItem(p.Item)

	case msp.NotificationItemUpdated, msp.NotificationItemCompleted:
		// Both carry a whole item; `completed` is the last word on it and `updated` is a
		// revision of one already recorded. The store folds them by revision on read, so
		// they take the same path in.
		var p msp.ItemCompletedParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.onItem(p.Item)

	case msp.NotificationItemDelta:
		var p msp.ItemDeltaParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.onDelta(p)

	case msp.NotificationApprovalRequested:
		var p msp.ApprovalRequestParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.onApproval(p)

	case msp.NotificationApprovalResolved:
		h.clearAsk(func(p *pendingAsk) bool { return p.isApproval() })

	case msp.NotificationUserInputRequested:
		var p msp.UserInputRequestParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.onUserInput(p)

	case msp.NotificationUserInputSettled:
		h.clearAsk(func(p *pendingAsk) bool { return !p.isApproval() })

	case msp.NotificationSessionContextUsage:
		// Context-window pressure for THIS session — stored on the handle, not process-wide.
		// windowTokens is absent when the basis has no limit; never fabricate a value for it.
		var p msp.SessionContextUsageParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.ctxMu.Lock()
		h.ctxUsed = p.UsedTokens
		h.ctxWindow = p.WindowTokens
		h.ctxHasUsage = true
		h.ctxMu.Unlock()

	case msp.NotificationSessionTokenUsage:
		var p msp.SessionTokenUsageParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.recordTokenUsage(p)

	case msp.NotificationSessionModelChanged:
		var p msp.SessionModelChangedParams
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.mu.Lock()
		h.setModelLocked(&p.ModelID)
		h.mu.Unlock()

	case msp.NotificationUsageChanged:
		// Unsolicited, and about the ACCOUNT rather than this session — so it is recorded
		// process-wide (usage.go) rather than on the handle. This is the only route by which
		// the quota chip learns anything without being asked.
		var p msp.SubscriptionUsage
		if json.Unmarshal(params, &p) != nil {
			return
		}
		recordQuota(p)
	}
}

// onItem persists one item and drops its streaming buffer once the item is terminal. A store failure is logged
// once and never fails the turn: the host owns the conversation of record, and refusing to
// carry on because AF could not mirror a line would trade a rendering gap for a dead session.
func (h *threadHandle) onItem(it msp.Item) {
	h.mu.Lock()
	// Only a terminal revision ends the stream: `started` and `updated` revisions of an
	// item still in progress are persisted while its deltas keep arriving.
	if it.Status != msp.ItemStatusInProgress {
		delete(h.streaming, it.ItemID)
	}
	sid, model := h.slotSid, h.turnModel
	if model == "" {
		model = h.model
	}
	var images []string
	if it.Kind == msp.ItemKindUserMessage && it.CommandID != nil {
		// Taken on the first revision only; the store's fold keeps the first stamp for the
		// revisions that follow, the same way it keeps the model.
		images = h.sentImages[*it.CommandID]
		delete(h.sentImages, *it.CommandID)
	}
	h.noteTurnRecordLocked(it)
	r := record{Item: it, Model: model, Images: images}
	// The turn is settled on arrival: a held item is written later, when the handle may be
	// running another one.
	turn := h.turnOfLocked(it)
	if h.holding {
		h.held = append(h.held, heldItem{record: r, turn: turn})
		h.mu.Unlock()
		return
	}
	h.trackBgLocked(it)
	if h.withholdCompletionLocked(it) {
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	h.settleSession()
	if err := openStore(sid).appendRecord(r); err != nil {
		log.Printf("muse: %s: transcript append: %v", h.name, err)
		h.noteLostItem(turn, it)
	}
}

// settleSession completes the stored record of the current conversation, and is tried again before
// each item until that worked. An item written before the place in the mirror is known counts as
// the conversation before.
func (h *threadHandle) settleSession() {
	p := h.unsettled.Load()
	if p == nil {
		return
	}
	s := *p
	if s.MirrorFrom == mirrorUnknown {
		s.MirrorFrom = openStore(h.slotSid).end()
	}
	if err := sessions.Write(h.slotSid, s); err != nil {
		log.Printf("muse: %s: the session could not be recorded: %v", h.name, err)
	} else if s.MirrorFrom != mirrorUnknown {
		h.unsettled.Store(nil)
		return
	}
	h.unsettled.Store(&s)
}

// noteTurnRecordLocked keeps the host's earliest recordedAt of an item of the start that is out
// (firstRecorded). Caller holds h.mu.
func (h *threadHandle) noteTurnRecordLocked(it msp.Item) {
	turn := str(it.TurnID)
	out := h.starting
	if h.unconfirmed != nil {
		out = h.unconfirmed.CommandID
	}
	if it.Kind == msp.ItemKindUserMessage || it.RecordedAt == nil || turn == "" || turn != out {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, *it.RecordedAt)
	if err == nil && (h.firstRecorded.IsZero() || at.Before(h.firstRecorded)) {
		h.firstRecorded = at
	}
}

// heldItem is a record held back during a resume, with the turn it was received in.
type heldItem struct {
	record
	turn string
}

// holdItems makes onItem keep live items in memory instead of writing them, from before
// session/resume is sent until the backfill has written the host's fold (releaseItems). The
// resume subscribes the connection, so a live item can reach the store before the fold does;
// first seen ahead of the history it follows, it would read as older than all of it.
func (h *threadHandle) holdItems() {
	h.mu.Lock()
	h.holding = true
	h.mu.Unlock()
}

// releaseItems writes the held items in arrival order and resumes direct writes. It writes
// under h.mu so an item arriving meanwhile cannot overtake them, and it tracks their
// background work only now, after the resume's rebuild would have replaced it.
func (h *threadHandle) releaseItems() {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := openStore(h.slotSid)
	if len(h.held) > 0 {
		h.settleSession()
	}
	for _, r := range h.held {
		h.trackBgLocked(r.Item)
		// Decided here, in write order: the items before it in the queue have been written or
		// have failed by now, which the terminal's arrival could not know.
		if h.withholdCompletionLocked(r.Item) {
			continue
		}
		if err := st.appendRecord(r.record); err != nil {
			log.Printf("muse: %s: transcript append: %v", h.name, err)
			h.noteLostItemLocked(r.turn, r.Item)
		}
	}
	h.held, h.holding = nil, false
}

// onDelta accumulates a streaming fragment. Deltas are NOT persisted: the `item/completed`
// that follows carries the whole text, so writing every fragment would multiply the store by
// the streaming granularity and then be thrown away. They live in memory only, and Transcript
// overlays them so the mirror streams while the turn runs.
func (h *threadHandle) onDelta(p msp.ItemDeltaParams) {
	// The schema names which member a delta extends; a delta for anything but the item's own
	// text is not something the mirror can splice, so it is dropped rather than appended to
	// the wrong field.
	if p.Field != nil && *p.Field != "" && *p.Field != "text" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.streaming == nil {
		h.streaming = map[string]string{}
	}
	h.streaming[p.ItemID] += p.Delta
}

// streamingText returns a copy of the in-flight fragments, for Transcript's overlay.
func (h *threadHandle) streamingText() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.streaming) == 0 {
		return nil
	}
	out := make(map[string]string, len(h.streaming))
	for k, v := range h.streaming {
		out[k] = v
	}
	return out
}

// onRequest answers the server-initiated form of the two must-answer prompts.
//
// Measured, a real host delivers both as NOTIFICATIONS and this form may never arrive at all;
// answering only this one leaves the turn parked on approvalPending forever. The receipt
// acknowledges presentation and changes no state — the decision travels as its own command —
// so it is safe to send here and let the notification path build the Interaction.
func (h *threadHandle) onRequest(id json.RawMessage, method string, params json.RawMessage) {
	switch method {
	case msp.ServerRequestApprovalRequest:
		var p msp.ApprovalRequestParams
		if json.Unmarshal(params, &p) == nil {
			h.onApproval(p)
		}
	case msp.ServerRequestUserInputRequest:
		var p msp.UserInputRequestParams
		if json.Unmarshal(params, &p) == nil {
			h.onUserInput(p)
		}
	}
	h.mu.Lock()
	cl := h.cl
	h.mu.Unlock()
	if cl != nil {
		_ = cl.Respond(id, msp.RequestReceipt{})
	}
}

// onStatus maps the session's load state onto the turn state machine. It is the contract
// every other kind has to scrape for: running / idle / notLoaded, plus the attention flags
// that say the host is waiting on a human.
func (h *threadHandle) onStatus(p msp.SessionStatusChangedParams) {
	waiting := false
	for _, a := range p.Attention {
		if a == msp.AttentionFlagApprovalPending || a == msp.AttentionFlagInputPending {
			waiting = true
		}
	}
	h.mu.Lock()
	switch {
	case waiting:
		h.state = agents.TurnWaitingInteraction
	case p.Status == msp.SessionStatusRunning:
		h.state = agents.TurnRunning
		h.running = true
		h.runGen++
	case p.Status == msp.SessionStatusIdle:
		// Idle closes a turn only when one was running; a session sitting idle from the
		// start has no turn to end. It shows the turn as done but does not release the queue:
		// the host sends idle BEFORE turn/completed (measured on 1.4.0, same millisecond), so
		// releasing here would start the next turn ahead of the completion that ends this one.
		// settleIdle is the fallback for a completion that never comes.
		if h.running {
			h.state = agents.TurnCompleted
			gen := h.runGen
			time.AfterFunc(idleSettleGrace, func() { h.settleIdle(gen) })
		}
	case p.Status == msp.SessionStatusNotLoaded:
		h.state = agents.TurnUnknown
	}
	st := h.state
	h.mu.Unlock()
	h.emit(agents.Event{Kind: "turn_state", TurnState: st})
}

// idleSettleGrace is how long an idle status waits for its turn/completed before settleIdle
// closes the turn by itself. The two arrive together on a healthy host, so this only bounds
// how long a lost completion can hold the queue.
var idleSettleGrace = 3 * time.Second

// settleIdle closes a turn that went idle without a turn/completed, and releases the queue.
func (h *threadHandle) settleIdle(gen uint64) {
	h.mu.Lock()
	if !h.running || h.runGen != gen {
		h.mu.Unlock()
		return
	}
	h.running, h.turnID, h.turnModel = false, "", ""
	h.streaming = nil // an item still in flight when the turn ends will not complete
	h.state = agents.TurnCompleted
	h.settleHeadLocked()
	h.dropResumedLocked(true)
	h.mu.Unlock()
	agents.MarkTurnEnd(h.slotSid, agents.TurnCompleted)
	h.emit(agents.Event{Kind: "turn_state", TurnState: agents.TurnCompleted})
	h.pump()
}

func (h *threadHandle) finishTurn(p msp.TurnCompletedParams) {
	readAt := time.Now() // before anything here that can wait
	st := agents.TurnCompleted
	switch p.Terminal {
	case msp.TurnTerminalFailed:
		st = agents.TurnFailed
	case msp.TurnTerminalCancelled:
		st = agents.TurnCancelled
	}
	// A turn that ended only because the member is not signed in is not a failure a resend
	// cannot fix: it is aborted, so the operator is told to fix the credential and nudge it
	// rather than being shown a completed answer that never existed.
	failure := ""
	var limit *usageLimit
	if p.Error != nil {
		failure = turnFailureText(p.Error)
		if p.Error.Kind == museAuthRequired {
			st = agents.TurnAborted
		}
		if lim, ok := usageLimitOf(p.Error); ok && st == agents.TurnFailed {
			limit = &lim
		}
	}
	// Recorded before the stale-completion guard below: the guard only protects the state of
	// the turn that replaced this one, and a failure that was received must not vanish with it
	// (the host writes no item for it, so nothing could restore it).
	if p.Error != nil && p.Terminal != msp.TurnTerminalCancelled {
		h.onItem(turnErrorItem(p))
	}
	// The per-turn proof the answer reader needs (turnend.go), recorded for every terminal and
	// before the stale-completion guard: it describes the turn that ended, not the one that
	// replaced it.
	if p.TurnID != "" {
		h.onItem(turnEndItem(p.TurnID, p.Terminal))
	}
	h.mu.Lock()
	h.receiptLocked(p.TurnID)
	matched := h.unconfirmed != nil && p.SessionID == h.unconfirmed.SessionID && p.TurnID == h.unconfirmed.CommandID
	if matched {
		h.tq().ResolveUnconfirmedStart(h.tq().Head())
		h.unconfirmed = nil
		h.starting = ""
		if h.running && h.turnID != "" && p.TurnID != h.turnID {
			h.settleHeadLocked() // the pending command ended beside a different running turn
			h.mu.Unlock()
			return
		}
	}
	newest := matched || p.TurnID == "" || h.lastTurn == "" || p.TurnID == h.lastTurn || p.TurnID == h.starting
	// A completion for a turn this handle no longer tracks (settleIdle already closed it and
	// the queue has moved on) must not end the turn that replaced it.
	if !matched && p.TurnID != "" && (h.turnID != "" || h.starting != "") && p.TurnID != h.turnID && p.TurnID != h.starting {
		h.mu.Unlock()
		return
	}
	sentAt, firstRecorded := h.startingAt, h.firstRecorded
	var unseen *agents.TurnInput // the input of a turn that ended before it was ever reported started
	ours := matched
	if h.unconfirmed == nil && p.TurnID != "" && p.TurnID == h.starting {
		h.starting, ours = "", true
	}
	if t := h.tq().Head(); ours && t != nil {
		in := t.In
		unseen = &in
	}
	h.settleHeadLocked()
	h.dropResumedLocked(true)
	h.running, h.state, h.turnID = false, st, ""
	h.streaming = nil // an item still in flight when the turn ends will not complete
	if newest {
		h.limit = limit
		if p.TurnID != "" {
			h.lastTurn = p.TurnID
		}
	}
	h.mu.Unlock()
	if unseen != nil {
		// Its start is recorded late rather than not at all: with none, an end in the second the
		// turn before it ended in reads as a repeat of that end (status.sameSecondEnd), and is
		// attributed to that turn's input. Not at the pump, where the host may never get the input.
		// Its time is when the input went out, or the end of the turn it waited behind. That end
		// is stamped when it was read, which a slow reader does after this turn already ran, so
		// the turn's own first sign goes with it: a hand-back the turn asked for is judged
		// against that, and must not read as made before it started.
		at := sentAt
		end, _ := status.LatestTurnEnd(h.slotSid)
		if ahead, err := time.Parse(time.RFC3339Nano, end); err == nil && ahead.After(at) {
			at = ahead
		}
		ranFrom := earliestSince(sentAt, firstRecorded, turnBegan(p, readAt))
		agents.MarkTurnStartRunAt(h.slotSid, *unseen, at, ranFrom)
	}
	agents.MarkTurnEndErr(h.slotSid, st, failure)
	h.emit(agents.Event{Kind: "turn_state", TurnState: st})
	// Never on this goroutine: finishTurn runs on the client's reader, and pump waits for the
	// turn/start ack that only the reader can deliver — the reader would stall until the call
	// timed out, with every notification behind it.
	go h.pump()
}

// turnBegan is when a turn whose completion was read at readAt began, by the length the host gives
// it; zero when it gives none. It is there also when the turn's first items carry no time. The host
// counts from the turn's own start, not from the input's arrival: measured on 1.4.28, a turn queued
// for 13.8 s and then run for 11.6 s says 11660 ms. The read is never earlier than the end, so the
// result is never earlier than the start, and a hand-back from before the turn stays before it.
func turnBegan(p msp.TurnCompletedParams, readAt time.Time) time.Time {
	if p.DurationMs == nil || *p.DurationMs <= 0 {
		return time.Time{}
	}
	return readAt.Add(-time.Duration(*p.DurationMs) * time.Millisecond)
}

// earliestSince is the earliest of times that is not before from, zero when there is none.
func earliestSince(from time.Time, times ...time.Time) time.Time {
	var first time.Time
	for _, t := range times {
		if !t.IsZero() && !t.Before(from) && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	return first
}

// settleHeadLocked releases the head once the turn it became has ended. A head still waiting
// for its turn/started (a completion of a turn this handle did not start, ahead of it in the
// host's queue) stays. Caller holds h.mu.
func (h *threadHandle) settleHeadLocked() {
	if t := h.tq().Head(); t != nil && h.starting == "" && h.unconfirmed == nil {
		h.tq().Settle(t)
	}
}

// museAuthRequired is the error kind a turn ends with when no credential is configured. It is
// the failure a fresh deployment hits first, and it is recoverable by signing in, so it must
// not read as a completed turn.
const museAuthRequired = "authRequired"

// turnFailureText is the reason shown for a failed turn: the host's own message, with a short
// next step appended for the kinds the member can act on. Kinds are an open enum, so an
// unknown one (an older or newer host) simply keeps its message; the hint is added only for
// kinds this driver knows, and a blank message still yields a readable line instead of "".
func turnFailureText(e *msp.TurnError) string {
	var hint string
	switch e.Kind {
	case msp.TurnErrorKindContextOverflow:
		hint = "The conversation no longer fits the model's context window. Compact it or start a new session, then resend."
	case msp.TurnErrorKindReasoningReplayRefused:
		hint = "The model provider refused to replay the earlier reasoning. Start a new session or switch model, then resend."
	default:
		return e.Message
	}
	if strings.TrimSpace(e.Message) == "" {
		return hint
	}
	return e.Message + " — " + hint
}

// --- approvals and questions -------------------------------------------------

// onApproval turns a pending approval into an approval-kind Interaction.
//
// This is the kind ADR 0095 decision 13 calls AF's first: an approval asks whether a tool may
// run, and refusing it stops that tool, so it carries the SUBJECT rather than a list of
// options. Folding it into a two-option question — the reuse kiro's ACP
// session/request_permission and lcpp's own gate make — would keep the command line and
// discard the tool name, the protected-write marking, the judge escalation and the parsed
// argv of every stage of a pipeline, which is most of what a member decides with.
func (h *threadHandle) onApproval(p msp.ApprovalRequestParams) {
	h.mu.Lock()
	settled := h.settledApprovalID
	h.mu.Unlock()
	if p.ApprovalID == settled {
		return // re-delivery after Respond cleared the ask; approval/resolved is still in flight
	}
	ask := &pendingAsk{approvalID: p.ApprovalID, requirement: p.CurrentRequirementID}
	for _, c := range p.AvailableChoices {
		switch c.Decision {
		case msp.ApprovalDecisionApproved:
			if ask.allowChoice == "" {
				ask.allowChoice = c.ChoiceID
			}
		case msp.ApprovalDecisionAbort, msp.ApprovalDecisionDenied:
			if ask.abortChoice == "" {
				ask.abortChoice = c.ChoiceID
			}
		}
	}
	summary := approvalSummary(p)
	req := &agents.ApprovalRequest{
		Summary:        summary,
		Tool:           p.ToolName,
		ProtectedWrite: p.ProtectedWrite,
		JudgeEscalated: p.JudgeEscalated,
	}
	if p.Subject.Command != nil {
		req.Command = *p.Subject.Command
	}
	for _, st := range p.Subject.Stages {
		if len(st.Argv) > 0 {
			req.Stages = append(req.Stages, st.Argv)
		}
	}
	h.setAsk(ask, &agents.Interaction{
		ID:       "approval-" + p.ApprovalID,
		Kind:     agents.InteractionApproval,
		Prompt:   summary,
		Approval: req,
	})
}

// approvalSummary renders what the member has to decide about. The shell subject carries the
// command plus the parsed argv per stage; everything else falls back to the tool name, which
// is the one field every subject kind has.
func approvalSummary(p msp.ApprovalRequestParams) string {
	if p.Subject.Command != nil && *p.Subject.Command != "" {
		return *p.Subject.Command
	}
	for _, s := range p.Subject.Stages {
		if len(s.Argv) > 0 {
			return strings.Join(s.Argv, " ")
		}
	}
	if p.ToolName != "" {
		return p.ToolName
	}
	return "ツールの実行"
}

// onUserInput maps a user-input prompt onto AF's question Interaction, which it fits field
// for field — this is the channel AF already has, and it is a different one from approvals.
func (h *threadHandle) onUserInput(p msp.UserInputRequestParams) {
	h.mu.Lock()
	settled := h.settledUserInputID
	h.mu.Unlock()
	if p.UserInputID == settled {
		return // re-delivery after Respond cleared the ask; userInput/settled is still in flight
	}
	inter := &agents.Interaction{ID: "ask-" + p.UserInputID, Kind: agents.InteractionQuestion}
	for _, q := range p.Questions {
		// Every question carries the INTERACTION id, not the model's own question id: the
		// Console answers and cancels with `pending[0].id`, and Respond refuses anything but
		// inter.ID. The wire answer is keyed by ask.questions, so the model's id is not lost.
		tq := transcript.Question{ID: inter.ID, Header: q.Header, Question: q.Question,
			MultiSelect: q.Selection.Mode == msp.UserInputSelectionModeMultiple}
		for _, o := range q.Options {
			opt := transcript.Option{Label: o.Label}
			if o.Description != nil {
				opt.Description = *o.Description
			}
			tq.Options = append(tq.Options, opt)
		}
		inter.Questions = append(inter.Questions, tq)
	}
	h.setAsk(&pendingAsk{userInputID: p.UserInputID, questions: p.Questions}, inter)
}

// setAsk records a pending prompt. Both channels RE-DELIVER, so an arriving prompt that
// matches the one already held is not a second question — replacing it in place keeps the
// Console from stacking duplicates.
func (h *threadHandle) setAsk(ask *pendingAsk, inter *agents.Interaction) {
	h.mu.Lock()
	h.pending, h.inter = ask, inter
	h.state = agents.TurnWaitingInteraction
	h.mu.Unlock()
	h.emit(agents.Event{Kind: "interaction", TurnState: agents.TurnWaitingInteraction, Interaction: inter})
}

// clearAsk drops the pending prompt once the host says it is settled — including when it was
// settled by someone else, which is why it is driven by the notification rather than by our
// own answer returning.
func (h *threadHandle) clearAsk(match func(*pendingAsk) bool) {
	h.mu.Lock()
	if h.pending == nil || !match(h.pending) {
		h.mu.Unlock()
		return
	}
	if h.pending.isApproval() {
		h.settledApprovalID = h.pending.approvalID
	} else {
		h.settledUserInputID = h.pending.userInputID
	}
	h.pending, h.inter = nil, nil
	if h.running {
		h.state = agents.TurnRunning
	}
	st := h.state
	h.mu.Unlock()
	h.emit(agents.Event{Kind: "turn_state", TurnState: st})
}

// --- ThreadHandle ------------------------------------------------------------

// Send starts a turn, queueing it when one is already running. MSP would accept a queued turn
// itself (turn/start has an ifBusy policy), but AF owns the queue for every managed kind and
// the Console renders it, so the queue stays here.
func (h *threadHandle) Send(in agents.TurnInput) error {
	_, err := h.accept(in, false)
	return err
}

// SendQueued is Send reporting whether the input was held behind a running turn.
func (h *threadHandle) SendQueued(in agents.TurnInput) (bool, error) { return h.accept(in, false) }

// Steer injects input into the RUNNING turn. MSP carries it natively, so unlike the ACP kinds
// this is not a queue in disguise — but a steer with no turn to steer is a plain send.
func (h *threadHandle) Steer(in agents.TurnInput) error {
	_, err := h.accept(in, true)
	return err
}

// accept starts, steers or queues the input. queued reports that it waits behind a running
// turn: in this driver's queue, or in the host's own (disposition "queued").
//
// Starting at once still goes through the queue (Accept, then Take): input whose turn/start is
// out while no other turn runs is the turn a first stop stops (ADR 0105 decision 1), and the
// queue is where that rule lives.
func (h *threadHandle) accept(in agents.TurnInput, steer bool) (queued bool, err error) {
	h.mu.Lock()
	if !h.alive || h.cl == nil {
		h.mu.Unlock()
		return false, errors.New("Muse Code のホストが起動していません")
	}
	running, turnID := h.running, h.turnID
	if steer && running && turnID != "" {
		// A native steer bypasses the queue, but not its resend check and ledger record, and new
		// member input ends a stop episode however it is delivered.
		if _, dup := h.tq().AcceptOutside(in); dup {
			h.mu.Unlock()
			return false, nil // a resend after a reconnect must not steer twice
		}
		h.mu.Unlock()
		return false, h.steerNow(in, turnID)
	}
	if _, dup := h.tq().Accept(in); dup {
		h.mu.Unlock()
		return false, nil // a resend after a reconnect must not start a second turn
	}
	// Behind a running turn, a turn/start still out, or older queued input: it waits. The last
	// case is a queue a lost host left behind; checking only running would let this input start
	// at once, ahead of it.
	if running || h.startDone != nil || h.tq().Head() != nil || h.tq().Len() > 1 {
		h.mu.Unlock()
		// Not on this goroutine: the caller holds the session's lease, and the pump takes one of
		// its own, which queues behind a waiting move that waits for the caller's.
		go h.pump()
		return true, nil
	}
	t := h.tq().Take()
	if t == nil { // a gate or a pause keeps it for later
		h.mu.Unlock()
		return true, nil
	}
	id, mark, ok := h.commitLocked(t, false)
	h.mu.Unlock()
	if !ok {
		return false, nil // a drop reported it as not run (TurnQueue.Commit)
	}

	queued, err = h.launch(t, id, mark)
	if err != nil {
		// The caller is told, so the input is not kept for a retry it does not know about.
		h.startFailed(t, id, err)
		go h.pump() // input queued behind the failed start would otherwise wait for the next Send
	}
	return queued, err
}

// commitLocked commits the taken head and marks its turn/start out, returning the commandId.
// Nothing waits between taking and sending, so the two share one critical section: from here a
// stop reaches the input only through the turn it becomes. false: Commit refused it (a drop
// reported it as not run), and nothing is out. Caller holds h.mu.
func (h *threadHandle) commitLocked(t *agents.Taken, fromPump bool) (string, agents.SendMark, bool) {
	mark := agents.MarkSend(t.In) // before Commit judges
	if !h.tq().Commit(t) {
		return "", mark, false
	}
	if h.retryInput != "" && h.retryInput == t.ID() {
		h.starting = h.retryCommand
	} else {
		h.starting = msp.NewCommandID()
	}
	h.retryInput, h.retryCommand = "", ""
	h.startingAt, h.firstRecorded = time.Now(), time.Time{}
	h.startingPumped = fromPump
	h.startDone = make(chan struct{})
	return h.starting, mark, true
}

// awaitReceiptLocked keeps in, sent under the command id, until the host names it.
func (h *threadHandle) awaitReceiptLocked(id string, in agents.TurnInput) {
	if h.unreceipted == nil {
		h.unreceipted = map[string]agents.TurnInput{}
	}
	h.unreceipted[id] = in
}

// receiptLocked reports the inputs sent under one of ids: the host named them, so it has them.
func (h *threadHandle) receiptLocked(ids ...string) {
	for _, id := range ids {
		if in, ok := h.unreceipted[id]; ok {
			delete(h.unreceipted, id)
			agents.NoteInputTaken(h.name, in)
		}
	}
}

// launch sends the head's turn/start and records the host's answer. queued is the host's own
// answer that the input waits behind a turn running there (disposition "queued"): one this
// handle did not start, since its own turns keep it busy until turn/started.
func (h *threadHandle) launch(t *agents.Taken, id string, mark agents.SendMark) (queued bool, err error) {
	h.mu.Lock()
	h.awaitReceiptLocked(id, t.In)
	h.mu.Unlock()
	disp, err := h.startTurn(t.In, id, mark)
	if errors.Is(err, msp.ErrNotAdmitted) {
		return h.putBack(t, id, mark), nil
	}
	h.mu.Lock()
	var refused *msp.Error
	switch {
	case errors.As(err, &refused):
		delete(h.unreceipted, id)
	case err == nil && (disp == msp.TurnStartDispositionStarted || disp == msp.TurnStartDispositionSteered):
		// Not queued, and not an answer without a disposition: neither shows that the input ran.
		h.receiptLocked(id)
	}
	var stop bool
	redirectTo, redirect := "", false
	if err == nil && h.starting == id {
		switch disp {
		case msp.TurnStartDispositionSteered:
			// It joined a turn already running, so no turn/started of its own will come. A stop
			// aimed at it is a stop of that turn.
			h.starting = ""
			stop = h.tq().Received(t)
			h.tq().Settle(t)
		case msp.TurnStartDispositionQueued:
			// Held in the host's queue behind a turn this handle did not start: queued, not the
			// turn being stopped, so a first stop lets it continue (decision 1). A first stop that
			// came before this answer took the input for the turn being started; it belongs to
			// the turn running ahead of it, and goes there the way Interrupt stops that turn.
			if h.tq().Hold(t, true) {
				redirect, redirectTo = true, h.turnID
			}
		}
	}
	if err == nil {
		// Only once the host is gone: during a teardown it still holds the input, which the
		// teardown then reclaims or stops.
		if h.cl == nil {
			h.settleDisconnectedStartLocked()
		}
		h.finishStartLocked()
		if h.canTakeLocked() {
			go h.pump()
		}
	}
	h.mu.Unlock()
	if stop {
		_ = h.interruptTurn("")
	}
	if redirect {
		_ = h.interruptTurn(redirectTo)
	}
	return disp == msp.TurnStartDispositionQueued, err
}

// putBack takes back the start whose turn/start was not written because mark did not stand: the
// input stays queued unless the member stopped it or the handle is detached, and then reports
// true. The start ends in the same critical section as the input returns: a stop in between would
// take the queued input for one behind a running turn, and let it go out later.
func (h *threadHandle) putBack(t *agents.Taken, id string, mark agents.SendMark) (queued bool) {
	h.mu.Lock()
	delete(h.unreceipted, id)
	delete(h.sentImages, id)
	if h.starting != id || h.tq().Head() != t {
		h.finishStartLocked() // a teardown or a lost host settled it
		h.mu.Unlock()
		return false
	}
	h.starting = ""
	h.retryInput, h.retryCommand = t.ID(), id // an unwritten id can be used again
	back := h.tq().PutBack(t, h.tq().StopPending() && !h.down, h.dropped)
	h.finishStartLocked()
	if back {
		h.wait.Start(&h.mu, t.ID(), mark, h.resumeLocked)
	} else if h.canTakeLocked() {
		go h.pump()
	}
	st := agents.TurnState("")
	if !h.running && h.alive {
		st = agents.TurnCancelled
		if back {
			st = agents.TurnQueued
		}
		h.state = st
	}
	h.mu.Unlock()
	if st != "" {
		h.emit(agents.Event{Kind: "turn_state", TurnState: st})
	}
	return back
}

// resumeLocked is the wait's callback; the pump takes its own locks.
func (h *threadHandle) resumeLocked() { go h.pump() }

// finishStartLocked releases the start slot. Caller holds h.mu.
func (h *threadHandle) finishStartLocked() {
	close(h.startDone)
	h.startDone = nil
}

// startFailed resolves a start whose ACK wait failed. A pumped input whose ACK was lost stays
// committed until either a matching notification or history can settle it. It reports whether
// the caller should report a definitive failure and continue draining the queue.
func (h *threadHandle) startFailed(t *agents.Taken, id string, err error) (report bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer func() {
		h.finishStartLocked()
		// A completion may have arrived while the call was still out and left work behind it.
		// A live refusal is reported by the caller before it moves on.
		if !report && h.canTakeLocked() {
			go h.pump()
		}
	}()
	if h.tq().Head() != t {
		delete(h.sentImages, id)
		return false
	}
	hostGone := !h.alive || h.cl == nil || errors.Is(err, msp.ErrClosed)
	if h.starting != id {
		if hostGone {
			h.tq().Settle(t)
		}
		return false // turn/started already proved delivery
	}
	if h.startingPumped && errors.Is(err, msp.ErrAckLost) {
		h.holdUnconfirmedStartLocked(t, id, hostGone)
		if hostGone {
			h.starting = ""
			delete(h.sentImages, id)
		} else if !h.running && !h.tq().StopPending() {
			h.state = agents.TurnFailed
			h.reportStartFailure(agents.ErrDeliveryUnconfirmed.Error() +
				". The queue is waiting for Muse to report the turn.")
		}
		return false
	}
	delete(h.sentImages, id)
	h.starting = ""
	if hostGone && h.startingPumped {
		h.tq().Requeue(t)
		return false
	}
	if errors.Is(err, msp.ErrAckLost) {
		h.tq().Settle(t)
	} else {
		h.tq().Drop(t) // refused or never written: a resend must not read as accepted
	}
	if h.startingPumped && !hostGone {
		h.state = agents.TurnFailed
		return true
	}
	return false
}

// startTurn submits a turn under commandId id and returns the host's disposition.
func (h *threadHandle) startTurn(in agents.TurnInput, id string, mark agents.SendMark) (msp.TurnStartDisposition, error) {
	h.mu.Lock()
	cl, sid, effort := h.cl, h.sid, h.settings.Effort
	h.mu.Unlock()
	if cl == nil {
		return "", errors.New("Muse Code のホストが起動していません")
	}
	parts, images := inputPartsImages(in)
	h.noteImages(id, images)
	params := msp.TurnStartParams{
		CommandID: id,
		SessionID: sid,
		Input:     skillPart(cl, sid, parts),
	}
	if e := reasoningEffort(effort); e != nil {
		params.ReasoningEffort = e
	}
	timeout := h.startAckTimeout
	if timeout == 0 {
		timeout = callTimeout
	}
	if h.beforeWrite != nil {
		h.beforeWrite()
	}
	raw, err := cl.CallAdmitted(msp.MethodTurnStart, params, timeout, mark.Stands)
	if err != nil {
		return "", unconfirmedIfAckLost(err)
	}
	// Read leniently: the turn is already admitted, so an answer without a disposition (or in
	// another shape) must not turn it into a failed send. It reads as started, as before.
	// turn/started follows as a notification and is what actually moves the state; marking
	// running here would race it into a stuck "working" if the host refused the turn after
	// accepting the command.
	var res struct {
		Disposition msp.TurnStartDisposition `json:"disposition"`
	}
	_ = json.Unmarshal(raw, &res)
	return res.Disposition, nil
}

func (h *threadHandle) steerNow(in agents.TurnInput, turnID string) error {
	h.mu.Lock()
	cl, sid := h.cl, h.sid
	h.mu.Unlock()
	if cl == nil {
		return errors.New("Muse Code のホストが起動していません")
	}
	id := msp.NewCommandID()
	parts, images := inputPartsImages(in)
	h.noteImages(id, images)
	err := cl.CallInto(msp.MethodTurnSteer, msp.TurnSteerParams{
		CommandID:      id,
		SessionID:      sid,
		ExpectedTurnID: turnID,
		Input:          skillPart(cl, sid, parts),
	}, callTimeout, nil)
	if err != nil {
		h.mu.Lock()
		delete(h.sentImages, id) // a refused steer echoes nothing
		h.mu.Unlock()
	}
	return unconfirmedIfAckLost(err)
}

// unconfirmedIfAckLost tags a turn command whose acknowledgement was lost after it was written
// (msp.ErrAckLost) as agents.ErrDeliveryUnconfirmed, so the caller can tell "the host may have
// the input" from "the host never got it". Every other error, nil included, passes through; the
// original stays in the chain (msp.ErrClosed still reads as a lost host to startFailed).
func unconfirmedIfAckLost(err error) error {
	if errors.Is(err, msp.ErrAckLost) {
		return fmt.Errorf("%w: %w", agents.ErrDeliveryUnconfirmed, err)
	}
	return err
}

// noteImages remembers which paths went out as image parts under commandId id, for onItem to
// stamp on the `userMessage` the host echoes back. Noted before the call rather than after:
// the item can arrive before the call returns.
func (h *threadHandle) noteImages(id string, images []string) {
	if len(images) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sentImages == nil {
		h.sentImages = map[string][]string{}
	}
	h.sentImages[id] = images
}

// pump starts the next queued turn once the previous one has settled. It is safe to call at
// any time: while a turn runs or a start is out it does nothing.
//
// Each entry gets a lease of its own on the session's lifecycle gate (ADR 0115 decision 11.1),
// taken before it leaves the queue and held until its start is settled or awaiting reconciliation.
// An unconfirmed start keeps the head committed, so a move cannot capture an input whose host
// may already hold it.
func (h *threadHandle) pump() {
	for {
		// Most calls find a turn running or nothing queued; they return without the gate, which
		// a move may be holding.
		if !h.canTake() {
			return
		}
		// Taken without h.mu: a move reads the queue under h.mu while it holds the gate.
		lease, err := lifegate.Enter(context.Background(), h.name)
		if err != nil {
			h.parkForMove(err)
			return
		}
		h.mu.Lock()
		if !h.canTakeLocked() {
			h.mu.Unlock()
			lease.Release()
			return
		}
		t := h.tq().Take()
		if h.wait.Spent(h.tq()) {
			h.idleIfEmptyLocked()
		}
		if t == nil {
			h.mu.Unlock()
			lease.Release()
			return
		}
		id, mark, ok := h.commitLocked(t, true)
		h.mu.Unlock()
		if !ok {
			lease.Release()
			continue
		}
		_, err = h.launch(t, id, mark)
		if err == nil {
			lease.Release()
			return
		}
		report := h.startFailed(t, id, err)
		lease.Release()
		if !report {
			return
		}
		// Refused by a live host: resending the same input would be refused again, so it is
		// dropped — but as a failed turn the member can see, not a log line — and the queue
		// moves on.
		log.Printf("muse: %s: queued turn failed to start: %v", h.name, err)
		h.reportStartFailure(err.Error())
	}
}

func (h *threadHandle) reportStartFailure(failure string) {
	agents.MarkTurnEndErr(h.slotSid, agents.TurnFailed, failure)
	h.emit(agents.Event{Kind: "turn_state", TurnState: agents.TurnFailed})
}

// canTake reports whether pump would take an entry now.
func (h *threadHandle) canTake() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.canTakeLocked()
}

func (h *threadHandle) canTakeLocked() bool {
	if !h.alive || h.cl == nil || h.running || h.startDone != nil || h.tq().Head() != nil || h.tq().Len() == 0 ||
		h.wait.Holds(h.tq()) {
		return false
	}
	select {
	case <-h.cl.Closed():
		return false
	default:
		return true
	}
}

// parkForMove stops a pump that a move refused, leaving its input queued for the move's
// snapshot. If the move rolls back, the gate reopens and the pump starts again. The second look
// covers a reopen that ran before the callback was registered.
//
// A meta the gate could not read is not a move: nothing will reopen it, so the pump looks again
// after a pause instead.
func (h *threadHandle) parkForMove(err error) {
	if errors.Is(err, lifegate.ErrMetaUnreadable) {
		time.AfterFunc(time.Second, h.pump)
		return
	}
	h.mu.Lock()
	registered := h.parked
	h.parked = true
	h.mu.Unlock()
	if !registered {
		lifegate.WhenReopened(h.name, h.unpark)
	}
	if !lifegate.Closed(h.name) {
		h.unpark()
	}
}

// unpark starts the pump of a parked handle again. Never on the caller's goroutine: Reopen runs
// it inside a move's rollback, which must not wait for a turn/start.
func (h *threadHandle) unpark() {
	h.mu.Lock()
	h.parked = false
	h.mu.Unlock()
	go h.pump()
}

// maxInlineImageBytes caps what AF will base64 into a single frame. The upload endpoint accepts
// 64 MiB (internal/fsx/fs.go's defaultMaxUpload) and base64 inflates by a third, so an uncapped read would
// put an 85 MB line on a pipe whose reader is bounded at 16 MiB (msp/client.go). Eight is far
// above any screenshot and well under both limits; anything larger takes the path route below,
// which still works — the workspace is trusted and the host's filesystem is unrestricted, so
// muse can open the file itself.
const maxInlineImageBytes = 8 << 20

// inputPartsImages renders a TurnInput as MSP input parts: the prompt, then one part per attachment.
//
// An IMAGE becomes a real `image` part — the wire takes base64 rather than a path, so the file
// is read here. Everything else rides as a text part naming the path, which is the same
// treatment codex gives a non-image attachment (buildInput): mentioning a path is enough for an
// agent that can read files.
//
// Every failure falls back to that text part rather than failing the turn or dropping the
// attachment. A member who pasted a screenshot must never end up with a turn that mentions
// nothing at all, and the path is still useful to the model.
//
// It also returns the paths that became `image` parts — only those: a path that fell back to a text part is already in the item's text, and listing it again
// would show it twice.
func inputPartsImages(in agents.TurnInput) ([]msp.TurnInputPart, []string) {
	parts := []msp.TurnInputPart{{Type: msp.TurnInputPartTypeText, Text: strPtr(in.Prompt)}}
	var images []string
	for _, a := range in.Attachments {
		if strings.TrimSpace(a) == "" {
			continue
		}
		if p, ok := imagePart(a); ok {
			parts = append(parts, p)
			images = append(images, a)
			continue
		}
		parts = append(parts, msp.TurnInputPart{Type: msp.TurnInputPartTypeText, Text: strPtr(a)})
	}
	return parts, images
}

// imagePart reads an attachment into an `image` part, or reports false so the caller keeps the
// path as text.
func imagePart(path string) (msp.TurnInputPart, bool) {
	mediaType, ok := imageMediaType(path)
	if !ok {
		return msp.TurnInputPart{}, false
	}
	st, err := os.Stat(path)
	switch {
	case err != nil:
		log.Printf("muse: attachment %s is not readable, sending its path instead: %v", path, err)
		return msp.TurnInputPart{}, false
	case !st.Mode().IsRegular():
		return msp.TurnInputPart{}, false
	case st.Size() > maxInlineImageBytes:
		log.Printf("muse: attachment %s is %d bytes (> %d), sending its path instead", path, st.Size(), maxInlineImageBytes)
		return msp.TurnInputPart{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		log.Printf("muse: attachment %s could not be read, sending its path instead: %v", path, err)
		return msp.TurnInputPart{}, false
	}
	// An empty payload is `invalidParams` on the wire, and that costs the whole turn rather
	// than the attachment. Checked after the read rather than off the stat above, so a file
	// emptied in between is caught by the same line (and so that the branch has one reason to
	// exist rather than two, one of which no test could tell apart).
	if len(b) == 0 {
		return msp.TurnInputPart{}, false
	}
	data := base64.StdEncoding.EncodeToString(b)
	return msp.TurnInputPart{
		Type:       msp.TurnInputPartTypeImage,
		MediaType:  &mediaType,
		Base64Data: &data,
	}, true
}

// imageMediaType is the fixed extension → media type map, deliberately not
// `mime.TypeByExtension`: that reads the container's /etc/mime.types, which may be absent, and
// `mediaType` is REQUIRED on an image part — an empty or surprising one costs the turn, not the
// attachment. The four types are exactly what the paste endpoint itself accepts
// (sessionx/session_paste.go's imageExt), so a file that arrived by paste always has one.
func imageMediaType(path string) (string, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".gif":
		return "image/gif", true
	case ".webp":
		return "image/webp", true
	}
	return "", false
}

// Interrupt is the Console's stop (ADR 0105): the queue decides what the stop is and what
// happens to the queued input; this delivers it to the host. A first stop ends the running turn
// and the queue continues; a second one (or DiscardQueue) also discards what is still queued.
func (h *threadHandle) Interrupt(opts agents.InterruptOpts) (agents.InterruptResult, error) {
	return h.interrupt(opts, false)
}

// RemoveQueued takes a queued entry out while it is cancellable (decision 5). Input the host
// holds (disposition "queued") is not: turn/unqueue is unmeasured.
func (h *threadHandle) RemoveQueued(id string) (agents.QueueItem, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, err := h.tq().Remove(id)
	// The head can have left although Remove answers an error: a pause's drop took its file first.
	if h.wait.Gone(h.tq()) {
		h.idleIfEmptyLocked()
		go h.pump()
	}
	return item, err
}

// DismissDiscard drops a kept discard once the member restored or dismissed it (decision 4).
func (h *threadHandle) DismissDiscard(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tq().DismissDiscard(id)
}

// interruptAll is the stop for teardown (DropHandle, Agent shutdown): the whole queue goes and
// nothing is kept for return (decision 8), because it would be started on the host being shut
// down.
func (h *threadHandle) interruptAll() error {
	h.reclaimHostQueued()
	_, err := h.interrupt(agents.InterruptOpts{DiscardQueue: true}, true)
	return err
}

// reclaimTimeout bounds the wait for a reclaim, which a teardown has to sit out.
const reclaimTimeout = 3 * time.Second

// reclaimHostQueued takes back the input the host holds behind another turn. It has to come before
// that turn is interrupted, which would launch the input. An accepted turn/unqueue is the host's
// word that the turn never runs (measured on 1.4.28: it is gone after session/resume too), so only
// then is the input recorded as withdrawn.
func (h *threadHandle) reclaimHostQueued() {
	h.mu.Lock()
	t, id, cl, sid := h.tq().Head(), h.starting, h.cl, h.sid
	held := h.tq().HeadHeld() && id != "" && h.unconfirmed == nil
	h.mu.Unlock()
	if !held || cl == nil {
		return
	}
	err := cl.CallInto(msp.MethodTurnUnqueue, msp.TurnUnqueueParams{
		CommandID: msp.NewCommandID(), SessionID: sid, TurnID: id,
	}, reclaimTimeout, nil)
	if err != nil {
		log.Printf("muse: %s: the host kept a queued input at teardown: %v", h.name, err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tq().Head() == t && h.starting == id { // not reported as started meanwhile
		h.starting = ""
		h.tq().Drop(t)
	}
}

func (h *threadHandle) interrupt(opts agents.InterruptOpts, teardown bool) (agents.InterruptResult, error) {
	h.mu.Lock()
	if teardown {
		h.tq().DropAll()
	}
	turnID, running := h.turnID, h.running
	if teardown && h.unconfirmed != nil {
		h.mu.Unlock()
		if running {
			return agents.InterruptResult{}, h.interruptTurn(turnID)
		}
		return agents.InterruptResult{}, nil
	}
	out := h.tq().Interrupt(opts, running)
	if h.wait.Gone(h.tq()) {
		h.idleIfEmptyLocked()
		go h.pump()
	}
	pending := out.Head == agents.HeadStopPending
	stoppedUnconfirmed := pending && h.unconfirmed != nil && h.starting == "" && (!running || out.Result.Stop != agents.StopFirst)
	if stoppedUnconfirmed {
		var err error
		out.Result.Discard, err = h.tq().DiscardUnconfirmedStart(h.tq().Head(), out.Result.Discard)
		out.Err = errors.Join(out.Err, err)
		stoppedUnconfirmed = err == nil
		if stoppedUnconfirmed {
			h.unconfirmed = nil
		}
	}
	if pending && running && out.Result.Stop == agents.StopFirst {
		// The head is waiting behind the running turn. Holding it lifts the pending stop
		// from the head so the first stop goes to the running turn below.
		if t := h.tq().Head(); t != nil && h.tq().Hold(t, true) {
			pending = false
		}
	}
	cancelled := (out.Head == agents.HeadCancelled || stoppedUnconfirmed) && !running
	switch {
	case cancelled:
		h.state = agents.TurnCancelled
	case running || pending:
		h.state = agents.TurnInterrupting
	}
	h.mu.Unlock()
	if cancelled {
		// Stopping the waiting input lets the pump proceed when the host is idle.
		h.emit(agents.Event{Kind: "turn_state", TurnState: agents.TurnCancelled})
		if stoppedUnconfirmed {
			go h.pump()
		}
		return out.Result, out.Err
	}
	if pending && !running {
		// The head's turn/start is out and no turn exists yet: a bare turn/interrupt would find
		// nothing to stop. turn/started delivers it.
		return out.Result, out.Err
	}
	// Everything else stops the turn that runs: the head's own, or one this handle did not start
	// (taken over, or the one the host queued the head behind).
	return out.Result, errors.Join(out.Err, h.interruptTurn(turnID))
}

// interruptTurn sends turn/interrupt, for turnID when known.
func (h *threadHandle) interruptTurn(turnID string) error {
	h.mu.Lock()
	cl, sid := h.cl, h.sid
	h.mu.Unlock()
	if cl == nil {
		return errors.New("Muse Code のホストが起動していません")
	}
	params := msp.TurnInterruptParams{CommandID: msp.NewCommandID(), SessionID: sid}
	if turnID != "" {
		params.TurnID = &turnID
	}
	return cl.CallInto(msp.MethodTurnInterrupt, params, callTimeout, nil)
}

// UpdateSettings changes the model and the reasoning effort of a RUNNING session. Mode is not
// accepted: MSP has no method that sets AF's plan mode, and DynamicMode is false for that
// reason — silently ignoring it here instead would make the Console show a control that does
// nothing.
//
// "Back to the default" is a real request, not an absence: ClearModel and ClearEffort exist
// because an empty string means "unchanged" and cannot also mean "reset". Both are honoured
// below, and for the model that means AF's default (the non-data-sharing row), never the
// host's — reverting to the host's default would move the member onto the contributor variant
// by way of a control labelled "Default".
func (h *threadHandle) UpdateSettings(s agents.ThreadSettings) error {
	h.mu.Lock()
	cl, sid := h.cl, h.sid
	h.mu.Unlock()
	if cl == nil {
		return errors.New("Muse Code のホストが起動していません")
	}
	model := s.Model
	if s.ClearModel {
		var err error
		if model, err = SafeDefaultModel(cl); err != nil {
			return err
		}
	}
	if model != "" {
		err := cl.CallInto(msp.MethodSessionSetModel, msp.SessionSetModelParams{
			CommandID: msp.NewCommandID(),
			SessionID: sid,
			Model:     msp.ModelSelection{ModelID: model},
		}, callTimeout, nil)
		if err != nil {
			return err
		}
		h.mu.Lock()
		h.settings.Model = model
		h.model = model
		h.mu.Unlock()
	}
	if s.ClearEffort {
		// No wire call: the effort a turn runs at is `turn/start.reasoningEffort`, which AF omits
		// when it holds none, so forgetting it here is exactly "let the host decide from now on".
		// `session/setReasoningEffort` can unset the session default with an explicit null, but
		// that is not wired up: the generated field is omitempty and could not send it.
		h.mu.Lock()
		h.settings.Effort = ""
		h.mu.Unlock()
	}
	if s.Effort != "" {
		e := reasoningEffort(s.Effort)
		if e == nil {
			return fmt.Errorf("Muse Code が解釈できる reasoning effort ではありません: %s", s.Effort)
		}
		err := cl.CallInto(msp.MethodSessionSetReasoningEffort, msp.SessionSetReasoningEffortParams{
			CommandID:       msp.NewCommandID(),
			SessionID:       sid,
			ReasoningEffort: e,
		}, callTimeout, nil)
		if err != nil {
			return err
		}
		h.mu.Lock()
		h.settings.Effort = s.Effort
		h.mu.Unlock()
	}
	h.mu.Lock()
	cur := h.settings
	h.mu.Unlock()
	h.emit(agents.Event{Kind: "settings", Settings: &cur})
	return nil
}

// reasoningEffort maps AF's effort string onto the wire enum, or nil when the string names
// nothing MSP knows. Returning nil rather than a default is deliberate: sending a guessed
// effort is a silent behaviour change the member did not ask for.
//
// The accepted set is the generated one, not a copy: the same list is what the Console's
// picker offers (models.go), and a hand-kept second copy is how a value the vendor adds in a
// later bundle ends up offered but refused, or accepted but never offered.
func reasoningEffort(s string) *msp.ReasoningEffort {
	want := msp.ReasoningEffort(strings.ToLower(strings.TrimSpace(s)))
	for _, e := range msp.ReasoningEffortValues {
		if e == want {
			return &e
		}
	}
	return nil
}

// userInputCancelReason is what a declined question tells the host. Free text: the host
// records it, and nothing in AF reads it back.
const userInputCancelReason = "declined by the user"

// Respond answers whichever prompt is pending.
//
// Both channels re-deliver and both refuse a second answer with their own "already settled"
// code. That is success, not failure: the member's click landed, and reporting an error would
// send them to click again on a prompt nobody is waiting for.
func (h *threadHandle) Respond(reply agents.InteractionReply) error {
	h.mu.Lock()
	cl, sid, ask, inter := h.cl, h.sid, h.pending, h.inter
	h.mu.Unlock()
	if cl == nil {
		return agents.ReplyNotTaken(errors.New("Muse Code のホストが起動していません"))
	}
	if ask == nil || inter == nil {
		return fmt.Errorf("応答を待っている質問がありません: %w", agents.ErrInteractionNotPending)
	}
	if reply.ID != "" && reply.ID != inter.ID {
		return fmt.Errorf("応答先の質問が一致しません: %s: %w", reply.ID, agents.ErrInteractionNotPending)
	}

	var err error
	switch {
	case ask.isApproval():
		err = h.decideApproval(cl, sid, ask, reply)
	case reply.Decision == agents.DecisionCancel || reply.Decision == agents.DecisionDeny:
		// Declining a question is the runtime's own refusal (ADR 0105 decision 7): the tool call
		// resolves as cancelled and the turn goes on, so the queue is not touched. Answering
		// every question with nothing instead would read to the model as a real answer.
		// `reason` is optional in the schema but required by the host: measured on
		// 1.4.2-R4684.1, a cancel without it is refused -32602 "missing field `reason`".
		err = cl.CallInto(msp.MethodUserInputCancel, msp.UserInputCancelParams{
			CommandID:   msp.NewCommandID(),
			SessionID:   sid,
			UserInputID: ask.userInputID,
			Reason:      strPtr(userInputCancelReason),
		}, callTimeout, nil)
	default:
		err = h.answerUserInput(cl, sid, ask, reply)
	}
	if err != nil && !msp.Settled(err) {
		if errors.Is(err, msp.ErrAckLost) {
			return err
		}
		return agents.ReplyNotTaken(err)
	}
	// The next prompt may be here already.
	h.clearAsk(func(p *pendingAsk) bool { return p.userInputID == ask.userInputID && p.approvalID == ask.approvalID })
	if err != nil && reply.Strict {
		return fmt.Errorf("%w: %w", err, agents.ErrInteractionNotPending)
	}
	return nil
}

func (h *threadHandle) decideApproval(cl *msp.Client, sid string, ask *pendingAsk, reply agents.InteractionReply) error {
	choice := ask.abortChoice
	if approved(reply) {
		choice = ask.allowChoice
	}
	if choice == "" {
		return errors.New("Muse Code が提示した選択肢に該当するものがありません")
	}
	return cl.CallInto(msp.MethodApprovalDecide, msp.ApprovalDecideParams{
		CommandID:     msp.NewCommandID(),
		SessionID:     sid,
		ApprovalID:    ask.approvalID,
		ChoiceID:      choice,
		RequirementID: ask.requirement, // echoed verbatim: the multi-stage race guard
	}, callTimeout, nil)
}

// approved reads an InteractionReply as allow or deny. The reply arrives in either vocabulary
// because the Interaction is built as a question: an explicit allow/deny decision, or an
// answer selecting option 0 (allow) or 1 (deny).
func approved(reply agents.InteractionReply) bool {
	switch reply.Decision {
	case agents.DecisionAllow:
		return true
	case agents.DecisionDeny, agents.DecisionCancel:
		return false
	}
	for _, a := range reply.Answers {
		for _, i := range a.Options {
			return i == 0
		}
	}
	return false
}

func (h *threadHandle) answerUserInput(cl *msp.Client, sid string, ask *pendingAsk, reply agents.InteractionReply) error {
	answers := make([]msp.UserInputAnswer, 0, len(ask.questions))
	for i, q := range ask.questions {
		var r agents.InteractionAnswer
		if i < len(reply.Answers) {
			r = reply.Answers[i]
		}
		answers = append(answers, userInputAnswer(q, r))
	}
	return cl.CallInto(msp.MethodUserInputAnswer, msp.UserInputAnswerParams{
		CommandID:   msp.NewCommandID(),
		SessionID:   sid,
		UserInputID: ask.userInputID,
		Answers:     answers,
	}, callTimeout, nil)
}

// userInputAnswer builds one question's answer. The host takes EXACTLY ONE of selectedLabel
// (single mode), selectedLabels (multiple mode) or freeText, plus an optional note, and refuses
// anything else -32057 userInputAnswerInvalid — the schema leaves all four optional, so only the
// host's own field docs say so (read out of 1.4.2-R4684.1; sending both label fields was refused
// with reason invalid_target). Typed text beside a pick therefore rides as the note.
func userInputAnswer(q msp.UserInputQuestion, r agents.InteractionAnswer) msp.UserInputAnswer {
	a := msp.UserInputAnswer{QuestionID: q.ID}
	// The wire takes LABELS, not indexes, so an out-of-range index is dropped rather than sent
	// as a label the host would refuse.
	var labels []string
	for _, idx := range r.Options {
		if idx >= 0 && idx < len(q.Options) {
			labels = append(labels, q.Options[idx].Label)
		}
	}
	text := strings.TrimSpace(r.Text)
	switch {
	case len(labels) == 0:
		if text != "" {
			a.FreeText = strPtr(text)
		}
		return a
	case q.Selection.Mode == msp.UserInputSelectionModeMultiple:
		a.SelectedLabels = labels
	default:
		a.SelectedLabel = strPtr(labels[0])
	}
	if text != "" {
		a.Note = strPtr(text)
	}
	return a
}

func (h *threadHandle) Events() <-chan agents.Event { return h.events }

// Snapshot is the reconciliation view (§6): where this thread stands, for settling the turn
// state after a disconnect. It reads the handle rather than the wire — the host is the source
// of truth for the live state, and it reaches the handle through the notifications above.
func (h *threadHandle) Snapshot() (agents.ThreadSnapshot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return agents.ThreadSnapshot{
		TurnState:   h.state,
		Interaction: h.inter,
		Settings:    h.settings,
	}, nil
}

// emit publishes an event, dropping it when nobody is draining. The channel is deliberately
// lossy: Events is a live subscription with no replay (EventReplay is false for every kind),
// and recovery is Snapshot reconciliation, so blocking the read goroutine on a full channel
// would stall the whole connection to save an event the design already says may be missed.
func (h *threadHandle) emit(ev agents.Event) {
	select {
	case h.events <- ev:
	default:
	}
}

func strPtr(s string) *string { return &s }

// forkSession opens this slot by copying the source conversation (decision 13 — MSP carries
// `session/fork`).
//
// Two copies happen, and both are needed: the HOST's history through `session/fork`, and AF's
// own item store through store.ForkAt, because the store is what `Transcript` reads and a
// forked session with an empty one would show the member nothing (transcript.go's header).
//
// Unlike `session/start`, AF does not mint the id: the host returns the new session, so the
// stored id is read out of the result rather than chosen. That also means a retry cannot be
// made idempotent by the id — which is why this runs only for a slot with no stored session.
func (h *threadHandle) forkSession(cl *msp.Client) error {
	prev, ok := readSession(h.forkFrom)
	if !ok || prev.ID == "" {
		return errors.New("フォーク元の Muse Code セッションが見つかりません")
	}
	params := msp.SessionForkParams{
		CommandID: msp.NewCommandID(),
		SessionID: prev.ID,
	}
	if h.forkAt != "" {
		params.CutPoint = &msp.ForkCutPoint{LastTurnID: h.forkAt}
	}
	var res msp.SessionForkResult
	if err := cl.CallInto(msp.MethodSessionFork, params, callTimeout, &res); err != nil {
		return fmt.Errorf("Muse Code セッションのフォークに失敗しました: %w", err)
	}
	h.mu.Lock()
	h.sid, h.path = res.Session.SessionID, res.Session.Path
	h.setModelLocked(res.Session.ModelID)
	h.mu.Unlock()
	writeSession(h.slotSid, museSession{ID: res.Session.SessionID, Path: res.Session.Path})
	// The store copy is deliberately AFTER the host's fork succeeded and is deliberately not
	// fatal: the conversation exists either way, and refusing the session because AF could not
	// mirror its history would trade a rendering gap for a dead session — the same posture
	// onItem takes for every other write to this store.
	if err := openStore(h.forkFrom).ForkAt(h.slotSid, h.forkAt); err != nil {
		log.Printf("muse: %s: fork: transcript copy failed: %v", h.name, err)
	}
	h.attachServersToFork(cl, res.Session.SessionID)
	return nil
}

// attachServersToFork gives a just-forked session its MCP servers. `session/fork` has no
// `config` member, and the host keeps a session's servers only for the life of its process, so
// without this the forked session's first turn runs without af's tools (no af_report, no peer
// messages).
//
// A `session/resume` with the config is refused while the fork is still loaded
// (`session_configuration_conflict`, measured on muse 1.4.14: its runtime was built without
// servers), so the fork is unloaded with `session/leave` first and then resumed. The leave
// finishes asynchronously; the resume answers a retryable `runtime_busy` until it has.
//
// Never fatal: the fork and its stored id already exist, and a failure here costs only the
// tools until the next reopen, which takes the resume path in openSession and sends them again
// (provided the session is held again, see the end of the function).
// If the resume with servers fails for good, the session is reopened without them.
func (h *threadHandle) attachServersToFork(cl *msp.Client, sid string) {
	cfg := h.sessionConfig()
	if cfg == nil {
		return
	}
	fail := func(err error) {
		log.Printf("muse: %s: fork: the MCP servers could not be attached (%v); the forked session runs without them until it is reopened: %s",
			h.name, err, strings.Join(serverNames(cfg), ", "))
	}
	if err := cl.CallInto(msp.MethodSessionLeave, msp.SessionLeaveParams{CommandID: msp.NewCommandID(), SessionID: sid}, callTimeout, nil); err != nil {
		fail(err)
		return
	}
	var res msp.SessionResumeResult
	var err error
	for deadline := time.Now().Add(forkLeaveWait); ; time.Sleep(forkLeavePoll) {
		err = cl.CallInto(msp.MethodSessionResume, msp.SessionResumeParams{
			CommandID: msp.NewCommandID(),
			SessionID: sid,
			Config:    cfg,
		}, callTimeout, &res)
		if err == nil || !hostBusy(err) || !time.Now().Before(deadline) {
			break
		}
	}
	if err != nil {
		fail(err)
		// The leave released the host's ownership, so a handle left like this would trust a
		// session the host no longer holds and every turn would fail until a reopen. A config
		// the host refuses is the usual cause, and the same session opens without it: take the
		// session back, tools or not. (This bare resume is for ownership, unlike the one
		// openSession's retry makes for the same refusal on a session that was never left.)
		bare := msp.SessionResumeParams{CommandID: msp.NewCommandID(), SessionID: sid}
		if berr := cl.CallInto(msp.MethodSessionResume, bare, callTimeout, &res); berr != nil {
			log.Printf("muse: %s: fork: the forked session could not be reopened after the unload: %v", h.name, berr)
		}
	}
}

// How long attachServersToFork waits for the host to finish unloading the fork, and how often
// it asks. Variables so a test need not sit through them.
var (
	forkLeaveWait = 10 * time.Second
	forkLeavePoll = 100 * time.Millisecond
)

// hostBusy reports a rejection the host itself marks retryable (`runtime_busy`).
func hostBusy(err error) bool {
	var e *msp.Error
	if !errors.As(err, &e) || e.Code != msp.ErrCodeCommandRejected {
		return false
	}
	d := e.Detail()
	return d != nil && d.Retryable != nil && *d.Retryable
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
