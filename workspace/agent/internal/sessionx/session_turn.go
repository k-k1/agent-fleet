package sessionx

// Semantic endpoints for session operations (docs/log/27 P1.5/P2). The Console's chat
// send / steer / interrupt arrive as turn/start, turn/steer and turn/interrupt, and answers
// to questions arrive as Interaction replies (§5). A managed-driver session goes through
// driverOf → ThreadHandle; a tui (legacy) session is delegated to the existing tmux path —
// the Console makes the same call without knowing which driver it is talking to. /input
// (raw keys/seq) stays for driving TUI modals on the CLI route: /turn is the semantic
// interface, /input the raw one.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/copilot"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/cursor"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/grok"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/kiro"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/lcpp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/muse"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/pi"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// managedDrivers is the kind → managed Driver registry (docs/log/27 §3). tui drivers are
// deliberately absent: they implement no ThreadHandle, and the /turn handler delegates them
// straight to the tmux path.
var managedDrivers = map[string]agents.Driver{
	session.KindOpencode: opencode.NewDriver(),
	session.KindCodex:    codex.NewDriver(),
	session.KindCopilot:  copilot.NewDriver(),
	session.KindCursor:   cursor.NewDriver(),
	session.KindGrok:     grok.NewDriver(),
	session.KindKiro:     kiro.NewDriver(),
	session.KindLcpp:     lcpp.NewDriver(),
	session.KindMuse:     muse.NewDriver(),
	session.KindPi:       pi.NewDriver(),
}

// driverOf resolves the managed driver for a session's kind. codex's comes guarded against a
// switch to Terminal (switch_guard.go).
func driverOf(m session.Meta) (agents.Driver, bool) {
	d, ok := managedDrivers[m.Kind]
	if ok && terminalSwitchNeedsStopped(m.Kind) {
		return switchGuardedDriver{d}, true
	}
	return d, ok
}

// turnReq is the wire body of POST /sessions/{name}/turn.
type turnReq struct {
	Op     string `json:"op"`
	Prompt string `json:"prompt"`
	// Attachments holds absolute paths of files to attach to this turn (docs/log/27 §10).
	// Only a managed driver interprets them (TurnInput.Attachments → API attachment); for tui
	// the Console weaves the paths into the prompt body itself, so this is accepted and ignored.
	Attachments []string `json:"attachments"`
	// ClientMessageID is an AF-assigned idempotency key (docs/log/27 §4) that lets a managed
	// driver's ledger dedupe resends. Empty means the driver assigns one.
	ClientMessageID string `json:"clientMessageID"`
	// FirstInstruction marks the Console's first input to a session it has just launched, sent
	// here rather than to /input because it carries attachments. A Managed start is then
	// delivered as /input delivers it (blocker check, chat mirror, session graph).
	FirstInstruction bool `json:"first_instruction"`
	// ConfirmSubmit asks for the prompt to be verified where the Terminal kind can do it (claude's
	// transcript, opencode's store). The success reply carries submit_confirmed so callers can
	// detect an older Agent; it is false when such a check could not reach a verdict.
	ConfirmSubmit bool `json:"confirm_submit"`

	// DiscardQueue is interrupt's emergency brake (ADR 0105 decision 3): stop and discard
	// everything still cancellable, whatever the stop episode says. Managed only.
	DiscardQueue bool `json:"discard_queue"`
	// ID names the queue entry or kept discard.
	ID string `json:"id"`
	// TurnID pins a queued report action to the turn visible to the member.
	TurnID string `json:"turn_id"`
}

// HandleSessionTurn (POST /sessions/{name}/turn) applies a semantic turn operation
// to a session. On tui, start and steer both collapse into the same type+submit (the TUI
// itself queues input aimed at a running turn); on managed they reach ThreadHandle.Send and
// Steer (opencode queues inside the driver and submits the steer as the next turn once the
// current one finishes).
func HandleSessionTurn(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	var req turnReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_body", "invalid JSON body")
		return
	}
	switch req.Op {
	case "start", "steer", "interrupt", "remove", "dismiss_discard", "steer_queued_report", "requeue_declined_report":
	default:
		httpx.WriteErr(w, http.StatusBadRequest, "bad_op", "op must be start, steer, interrupt, remove, dismiss_discard, steer_queued_report or requeue_declined_report")
		return
	}
	// Ahead of every side effect, on both drivers: the queue envelope is written only by a
	// queue's own create (session_queue.go).
	if (req.Op == "start" || req.Op == "steer") && queueEnvelopeForged(req.Prompt) {
		httpx.WriteErr(w, http.StatusBadRequest, "queue_forged_envelope", queueForgedMessage)
		return
	}
	// Hold the lifecycle lease for queue edits too, so a handover sees the report
	// either parked or restored to ordinary delivery.
	lease, ok := enterSessionGate(w, r, name)
	if !ok {
		return
	}
	defer lease.Release()
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	// A start or a steer is the member's own input (its origin is member on both drivers). The
	// other ops deliver nothing, and stopping work is not an act that keeps a session alive.
	if req.Op == "start" || req.Op == "steer" {
		notePersonAct(name)
	}
	// The queue ops belong to the Managed drivers (ADR 0105 decision 6): on Terminal the queue
	// lives inside the CLI and Agent Fleet can neither empty it nor list it. Refused before
	// any tmux probe, so it reads the same whether or not the pane is up.
	if meta.DriverKind() != session.DriverManaged && ((req.Op == "interrupt" && req.DiscardQueue) || req.Op == "remove" || req.Op == "dismiss_discard" || req.Op == "steer_queued_report" || req.Op == "requeue_declined_report") {
		httpx.WriteErr(w, http.StatusConflict, "not_managed",
			"the queue is held by the CLI in a Terminal session; stop and queue editing are Managed-only")
		return
	}
	if meta.DriverKind() == session.DriverManaged {
		handleManagedTurn(lease, w, meta, req)
		return
	}
	if req.Op == "interrupt" {
		interruptTerminal(w, meta, req)
		return
	}
	// Terminal: start and steer take /input's {prompt} path. The guards are shared, not copied: a
	// steer into a pane that shows something else misanswers it just the same.
	_, pane, ok := terminalPane(w, name)
	if !ok {
		return
	}
	if strings.TrimSpace(req.Prompt) == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "empty_prompt", "prompt is required for start/steer")
		return
	}
	if !reachComposer(w, name) {
		return
	}
	// /turn carries no origin: what it sends counts as the member's own, as on the Managed route.
	if !byAssistant(r) {
		memberWrote(name)
	}
	sent, ok := submitPromptTUI(r.Context(), lease, w, name, pane, req.Prompt, req.ConfirmSubmit, true)
	if !ok {
		return
	}
	// claude is confirmed inside submitPromptTUI (ObserveSubmit, which leaves sent empty).
	confirmed := true
	if req.ConfirmSubmit {
		if m, ok := session.ReadMeta(name); ok {
			var err error
			if confirmed, err = confirmSourceSubmit(r.Context(), m, sent); err != nil {
				httpx.WriteErr(w, http.StatusBadGateway, "delivery_unconfirmed", err.Error())
				return
			}
		}
	}
	writeTurnSent(w, name, req, confirmed)
}

// interruptTerminal is the stop of a Terminal session: the CLI's own stop keys.
func interruptTerminal(w http.ResponseWriter, meta session.Meta, req turnReq) {
	name := meta.Name
	tn := session.TmuxName(name)
	if !tmuxx.HasSession(tn) {
		httpx.WriteErr(w, http.StatusConflict, "not_running", "session is not running; start it first")
		return
	}
	pane := tmuxx.SessionPaneID(tn)
	if pane == "" {
		httpx.WriteErr(w, http.StatusInternalServerError, "no_pane", "could not resolve session pane")
		return
	}
	// The chat stop button. Which key stops a turn depends on the kind (docs/log/133 §1).
	planFor := func() tuiInterrupt {
		return tuiInterruptFor(meta.Kind, func() bool { return opencodeInSubagentView(tn) })
	}
	noteStopAsked(name)
	// A multi-key stop sleeps between keys while holding only the shared lease, so a
	// second click would interleave its keys and the later ones would stop the NEXT
	// queued turn. A stop already under way absorbs it.
	if _, busy := interruptsInFlight.LoadOrStore(name, struct{}{}); busy {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"sent": name, "op": req.Op, "interrupt_measured": planFor().measured, "coalesced": true,
		})
		return
	}
	// The absorbing covers the keys only. A stop pressed while this one watches the input box
	// for a restored prompt is meant for the turn that started since (claude runs a queued
	// prompt on Esc, docs/log/133 §1): it waits for the terminal lock and goes out.
	keysDone := sync.OnceFunc(func() { interruptsInFlight.Delete(name) })
	defer keysDone()
	// The stop keys never go out while a send types into the pane: an Esc between its text
	// and its Enter would land in the draft and the Enter would still submit it.
	unlock, locked := lockTerminal(name, stopLockWait)
	if !locked {
		httpx.WriteErr(w, http.StatusConflict, "terminal_busy",
			"このセッションへの送信がまだ終わっていません。少し待ってから停止し直してください / "+
				"a message is still being typed into this session; stop again in a moment")
		return
	}
	defer unlock()
	// The plan and the state are read once the pane is ours: the wait may have outlasted the
	// turn, and a screen-dependent plan may have changed with it.
	plan := planFor()
	// Ctrl+C is not a stop on an idle CLI: it can exit the CLI or signal the pane's
	// process, and docs/log/133 measured it only on a running turn. Send it only when
	// the kind's own live-state source says "working".
	if plan.needsWorking {
		if st := interruptLiveState(meta.Kind, meta); st != "working" {
			httpx.WriteErr(w, http.StatusConflict, "not_working",
				"the turn is not running (state: "+stateOrUnknown(st)+"); nothing to stop")
			return
		}
	}
	// Read before the keys: only a box that was empty can be told to hold a restored prompt.
	before := ""
	if restoresInterruptedPrompt(meta.Kind) {
		before = reclaimCapture(pane)
	}
	// After a chat key for a waiting plan the stop still goes out: its Escape approves nothing.
	// Noted when it is out, so that a plan that came meanwhile counts, and before the terminal is
	// given back, so that no chat key comes first. A stop for another pane than the launched one
	// says nothing about its plan, as raw keys through /input do (holdForPlanKeys).
	defer noteWaitingPlanKey(meta, boundedLookup(paneElsewhere(name, pane)), true, true, false)
	if err := sendNamedKeysGap(pane, plan.keys, plan.gap); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", err.Error())
		return
	}
	keysDone()
	noteStop(name)
	// An interrupt starts no turn, so do not mark working (same reason as /input: no Stop
	// hook fires and the session would stick at "working"). "interrupt_measured" is false
	// for a kind whose stop key was never measured: the keys went out, the effect is unknown.
	resp := map[string]any{"sent": name, "op": req.Op, "interrupt_measured": plan.measured}
	// "restored" is the stopped prompt taken back out of the CLI's input box, for the
	// Console to put into its own composer.
	if p := reclaimInterruptedPrompt(meta, pane, before); p != "" {
		resp["restored"] = p
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func writeTurnSent(w http.ResponseWriter, name string, req turnReq, confirmed bool) {
	if req.ConfirmSubmit {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"sent": name, "op": req.Op, "submit_confirmed": confirmed})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sent": name, "op": req.Op})
}

// handleManagedTurn routes a turn op to the session's ThreadHandle (docs/log/27 P2).
// Resume is idempotent — it returns the live handle if there is one — so calling it every
// time is safe, and it also brings the runtime back up on a halted → send sequence.
func handleManagedTurn(lease *lifegate.Lease, w http.ResponseWriter, meta session.Meta, req turnReq) {
	if err := lease.Check(meta.Name); err != nil {
		writeGateErr(w, err)
		return
	}
	d, ok := driverOf(meta)
	if !ok {
		httpx.WriteErr(w, http.StatusNotImplemented, "driver_unavailable",
			msgDriverUnavailable)
		return
	}
	if req.Op == "steer_queued_report" {
		handleQueuedReportSteer(w, d, meta, req)
		return
	}
	if req.Op == "requeue_declined_report" {
		handleDeclinedReportRequeue(w, d, meta, req)
		return
	}
	if req.Op == "remove" || req.Op == "dismiss_discard" {
		handleQueueEdit(w, d, meta, req)
		return
	}
	// A retry of an input already taken is answered before anything resumes or marks working. A
	// withdrawn one comes first: it was accepted, but answering it as accepted would leave the
	// sender waiting for a turn that never comes. Not tied to acceptedTurns, since a stored input
	// can be removed after a restart has emptied that list.
	if (req.Op == "start" || req.Op == "steer") && agents.Withdrawn.Has(meta.Name, req.ClientMessageID) {
		writeInputWithdrawn(w)
		return
	}
	// A project's first prompt is told apart by its id. Under one spent here the runtime's ledger
	// would drop the prompt as a repeat, and nobody would hear of it.
	if (req.Op == "start" || req.Op == "steer") && strings.HasPrefix(strings.TrimSpace(req.ClientMessageID), projectPromptIDPrefix) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "clientMessageID must not start with "+projectPromptIDPrefix)
		return
	}
	if (req.Op == "start" || req.Op == "steer") && acceptedTurns.Has(meta.Name, req.ClientMessageID) {
		writeTurnSent(w, meta.Name, req, true)
		return
	}
	if req.Op == "start" && req.FirstInstruction {
		memberWrote(meta.Name)
		handleManagedInputPrompt(lease, w, meta, req.Prompt, req.Attachments, req.ClientMessageID, "", "", "",
			agents.ScheduleRef{}, nil, true, false, arrival{})
		return
	}
	// An interrupt delivers nothing, so the credential policy does not stand in its way.
	// The Console's own start / steer is the member's message and starts a retired session; an
	// interrupt delivers nothing and never does.
	h, err := resumeManagedAs(d, meta, req.Op != "interrupt", req.Op == "start" || req.Op == "steer")
	if err != nil {
		writeRuntimeErr(w, err)
		return
	}
	// interrupt, remove and dismiss_discard start no turn: none of them may mark the session
	// working or cancel a stop-after-turn arm (the arm is cancelled by new work, not by a stop).
	switch req.Op {
	case "interrupt":
		res, err := h.Interrupt(agents.InterruptOpts{DiscardQueue: req.DiscardQueue})
		if err != nil {
			writeRuntimeErr(w, err)
			return
		}
		// discard is a typed nil pointer when nothing cancellable was queued: it goes out as
		// null, which the Console reads as "no notice".
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"sent": meta.Name, "op": req.Op, "stop": res.Stop, "discard": res.Discard,
		})
		return
	default: // start / steer
		if strings.TrimSpace(req.Prompt) == "" && len(req.Attachments) == 0 {
			httpx.WriteErr(w, http.StatusBadRequest, "empty_prompt", "prompt is required for start/steer")
			return
		}
		in := agents.TurnInput{Prompt: req.Prompt, Attachments: req.Attachments, ClientMessageID: req.ClientMessageID,
			Origin: agents.Origin{Kind: agents.OriginMember}}
		memberWrote(meta.Name) // the Console's composer of a Managed session
		if req.Op == "steer" {
			err = h.Steer(in)
		} else {
			err = h.Send(in)
		}
		if err != nil {
			if errors.Is(err, agents.ErrQuestionPending) {
				// Same wire contract as tui's submitPromptTUI: the Console uses this code
				// to undo the optimistic echo and steer the user to the question card.
				// The sentinel is shared across drivers.
				httpx.WriteErr(w, http.StatusConflict, "question_pending",
					"a question is awaiting an answer; answer it via the question card, not free text")
				return
			}
			writeRuntimeErr(w, err)
			return
		}
		// Asked again: a resend can lose its input to another tab while the runtime resumes, and
		// the driver's ledger then takes it for one it already has.
		if agents.Withdrawn.Has(meta.Name, req.ClientMessageID) {
			writeInputWithdrawn(w)
			return
		}
		acceptedTurns.Add(meta.Name, req.ClientMessageID)
		// The optimistic working mark has the same motive as on tui: a poll right after the
		// send must not read a stale idle.
		markSessionWorking(meta.Name)
		cancelStopArmOnNewPrompt(meta.Name) // new work supersedes a stop-after-turn arm (docs/log/85)
	}
	writeTurnSent(w, meta.Name, req, true)
}

func writeInputWithdrawn(w http.ResponseWriter) {
	httpx.WriteErr(w, http.StatusConflict, "input_withdrawn",
		"this input was already removed or discarded from the queue; it was not sent again")
}

// handleQueueEdit applies remove and dismiss_discard (ADR 0105 decisions 4-5)
// without resuming the runtime. A durable queue can also be edited while stopped.
func handleQueueEdit(w http.ResponseWriter, d agents.Driver, meta session.Meta, req turnReq) {
	if req.ID == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "missing_id", "id is required for "+req.Op)
		return
	}
	var h agents.ThreadHandle
	if lh, ok := d.(agents.LiveHandles); ok {
		h, _ = lh.LiveHandle(meta)
	} else {
		var err error
		if h, err = resumeManagedFor(d, meta, false); err != nil { // a queue edit delivers nothing
			writeRuntimeErr(w, err)
			return
		}
	}
	switch req.Op {
	case "remove":
		item, err := agents.QueueItem{}, agents.ErrNotQueued
		if durable, ok := d.(agents.DurableQueueRemover); ok {
			item, err = durable.RemoveDurableInput(meta, req.ID)
		} else if h != nil {
			item, err = h.RemoveQueued(req.ID)
		}
		switch {
		case errors.Is(err, agents.ErrAlreadyStarted):
			httpx.WriteErr(w, http.StatusConflict, "already_started", "the input has already started; it can no longer be removed")
		case errors.Is(err, agents.ErrNotQueued):
			httpx.WriteErr(w, http.StatusNotFound, "not_queued", "no such queued input")
		case err != nil:
			writeRuntimeErr(w, err)
		default:
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"sent": meta.Name, "op": req.Op, "removed": item})
		}
		return
	case "dismiss_discard":
		// Idempotent: false means another tab dismissed it first, or newer discards pushed it out.
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"sent": meta.Name, "op": req.Op, "dismissed": h != nil && h.DismissDiscard(req.ID),
		})
		return
	}
}

// respondKeysMsg: a Terminal question this route cannot answer is driven with keys.
const respondKeysMsg = "tui セッションの質問は keys/seq（/input）で TUI モーダルを駆動して答えます"

// HandleSessionRespond (POST /sessions/{name}/respond) answers a pending
// Interaction by id (docs/log/27 §5 — the general form of approvals and questions). It is for
// managed drivers, and for a tui session only when its driver can answer through the runtime's
// API (agents.TerminalResponder: opencode 2 on the shared serve). Any other tui question is
// answered through /input keys/seq, with the Console navigating the TUI modal, because a TUI
// modal offers no way to answer by id.
func HandleSessionRespond(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	lease, ok := enterSessionGate(w, r, name)
	if !ok {
		return
	}
	defer lease.Release()
	var reply agents.InteractionReply
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&reply); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_body", "invalid JSON body")
		return
	}
	if reply.ID == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_interaction", "interaction id is required")
		return
	}
	switch reply.Decision {
	case agents.DecisionAllow, agents.DecisionDeny, agents.DecisionCancel, agents.DecisionAnswer:
	default:
		httpx.WriteErr(w, http.StatusBadRequest, "bad_decision", "decision must be allow, deny, cancel or answer")
		return
	}
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	notePersonAct(name) // a person's click on a pending interaction
	var respond func(agents.InteractionReply) error
	if meta.DriverKind() != session.DriverManaged {
		// A Terminal slot whose runtime has an API for the pending Interaction (opencode 2 on
		// af's shared serve) is answered by id; every other one is driven with keys.
		d, _ := driverOf(meta)
		tr, ok := d.(agents.TerminalResponder)
		if !ok {
			httpx.WriteErr(w, http.StatusNotImplemented, "respond_unsupported", respondKeysMsg)
			return
		}
		respond = func(r agents.InteractionReply) error { return tr.RespondTerminal(meta, r) }
	} else {
		d, ok := driverOf(meta)
		if !ok {
			httpx.WriteErr(w, http.StatusNotImplemented, "driver_unavailable",
				msgDriverUnavailable)
			return
		}
		if live, onlyLive := d.(agents.LiveInteractionHandles); onlyLive {
			h, ok := live.LiveInteractionHandle(meta)
			if !ok || meta.Archived || isRetired(meta) {
				httpx.WriteErr(w, http.StatusConflict, errCodeInteractionNotPending, agents.ErrInteractionNotPending.Error())
				return
			}
			respond = h.Respond
		} else {
			h, err := resumeManaged(d, meta)
			if err != nil {
				writeRuntimeErr(w, err)
				return
			}
			respond = h.Respond
		}
	}
	if err := giveAnswer(name, arrival{}, func() error { return respond(reply) }); err != nil {
		if writeAnswerRefusal(w, err) {
			return
		}
		if errors.Is(err, agents.ErrTerminalRespond) {
			httpx.WriteErr(w, http.StatusNotImplemented, "respond_unsupported", respondKeysMsg)
			return
		}
		if errors.Is(err, agents.ErrInteractionNotPending) {
			httpx.WriteErr(w, http.StatusConflict, errCodeInteractionNotPending, err.Error())
			return
		}
		httpx.WriteErr(w, http.StatusConflict, "respond_failed", err.Error())
		return
	}
	// An answer resumes the turn, so mark working optimistically for the same reason tui does
	// after sending Enter. Declining a question whose turn has ended (codex's async one) starts
	// nothing, and the mark would stay.
	if !declinedIdle(meta, reply.Decision) {
		markSessionWorking(name)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"responded": name, "id": reply.ID})
}

// declinedIdle reports that a declined interaction left a Managed session with no turn to run.
func declinedIdle(m session.Meta, d agents.Decision) bool {
	if m.DriverKind() != session.DriverManaged || (d != agents.DecisionCancel && d != agents.DecisionDeny) {
		return false
	}
	rt, ok := managedRuntimeOf(m.Kind)
	return ok && !rt.Busy(m.Name)
}

// settingsReq is the wire body of POST /sessions/{name}/settings — a dynamic ThreadSettings
// update (docs/log/27 §9.4-3, managed only). An empty field means "leave unchanged". Mode
// switching on tui still goes through an /input key (planCycleKey).
type settingsReq struct {
	Model       string `json:"model"`
	Effort      string `json:"effort"`
	Mode        string `json:"mode"` // "plan" | "normal"
	ClearModel  bool   `json:"clearModel"`
	ClearEffort bool   `json:"clearEffort"`
}

// HandleSessionSettingsGet reports the settings that the managed driver will use
// for the next turn. Reading the latest transcript turn is insufficient: it is stale
// immediately after a settings change and empty before the first prompt.
//
// Resume starts the runtime of a stopped session, so the read holds the session's lease (ADR
// 0115 decision 11.1). A moving or moved source answers from its meta instead, without a
// runtime: the meta is where POST persists the next turn's settings, and such a source runs no
// turn that could make the driver's copy differ.
func HandleSessionSettingsGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	lease, err := lifegate.Enter(r.Context(), name)
	var moved *lifegate.MovedError
	switch {
	case errors.As(err, &moved):
	case err != nil:
		writeGateErr(w, err)
		return
	default:
		defer lease.Release()
	}
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	if meta.DriverKind() != session.DriverManaged {
		httpx.WriteErr(w, http.StatusNotImplemented, "settings_unsupported",
			"tui セッションの設定はターミナルで変更します")
		return
	}
	d, ok := driverOf(meta)
	if !ok {
		httpx.WriteErr(w, http.StatusNotImplemented, "driver_unavailable",
			msgDriverUnavailable)
		return
	}
	caps := d.Capabilities()
	if moved != nil {
		httpx.WriteJSON(w, http.StatusOK, managedThreadSettingsWire{
			Model: meta.Model, Effort: meta.Effort, Mode: meta.Mode,
			DynamicModel: caps.DynamicModel, DynamicEffort: caps.DynamicEffort, DynamicMode: caps.DynamicMode,
		})
		return
	}
	h, err := resumeManaged(d, meta)
	if err != nil {
		writeRuntimeErr(w, err)
		return
	}
	snap, err := h.Snapshot()
	if err != nil {
		writeRuntimeErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, managedThreadSettingsWire{
		Model: snap.Settings.Model, Effort: snap.Settings.Effort, Mode: snap.Settings.Mode,
		DynamicModel: caps.DynamicModel, DynamicEffort: caps.DynamicEffort, DynamicMode: caps.DynamicMode,
	})
}

// HandleSessionSettings (POST /sessions/{name}/settings) updates a managed
// session's dynamic thread settings: changing model, effort or mode on a running session,
// which managed drivers make possible for the first time (§9.4-3).
func HandleSessionSettings(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	var req settingsReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_body", "invalid JSON body")
		return
	}
	if req.Mode != "" && req.Mode != "plan" && req.Mode != "normal" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_mode", `mode must be "plan" or "normal"`)
		return
	}
	if req.Model == "" && req.Effort == "" && req.Mode == "" && !req.ClearModel && !req.ClearEffort {
		httpx.WriteErr(w, http.StatusBadRequest, "empty_settings", "nothing to update")
		return
	}
	// Refused on a moving or moved source, not only because Resume starts its runtime: the
	// change would land on a session whose conversation has gone to the target.
	lease, ok := enterSessionGate(w, r, name)
	if !ok {
		return
	}
	defer lease.Release()
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	if meta.DriverKind() != session.DriverManaged {
		httpx.WriteErr(w, http.StatusNotImplemented, "settings_unsupported",
			"tui セッションの設定はターミナル（/input のキー操作）で切り替えます")
		return
	}
	// A model change on a running session is refused exactly as launch is (model_deny.go).
	// The session's current model is left alone: the hidden-model setting stops a model from
	// being chosen from now on, it does not roll back work already under way.
	if ModelHidden(meta.Kind, req.Model) {
		httpx.WriteErr(w, http.StatusBadRequest, "model_hidden", hiddenModelError(strings.TrimSpace(req.Model)))
		return
	}
	d, ok := driverOf(meta)
	if !ok {
		httpx.WriteErr(w, http.StatusNotImplemented, "driver_unavailable",
			msgDriverUnavailable)
		return
	}
	h, err := resumeManaged(d, meta)
	if err != nil {
		writeRuntimeErr(w, err)
		return
	}
	patch := agents.ThreadSettings{
		Model: req.Model, Effort: req.Effort, Mode: req.Mode,
		ClearModel: req.ClearModel, ClearEffort: req.ClearEffort,
	}
	if err := h.UpdateSettings(patch); err != nil {
		writeRuntimeErr(w, err)
		return
	}
	// Persist the desired next-turn settings only after the native update succeeds.
	// This is especially important for opencode, whose driver owns variant/model state
	// in memory because serve has no thread-settings persistence endpoint.
	// Onto the meta as it is now, not the one read before the RPC above: that write-back would
	// roll back a lock set meanwhile (issue #950).
	UpdateSessionMeta(name, func(meta *session.Meta) bool {
		if req.ClearModel {
			meta.Model = ""
		} else if req.Model != "" {
			meta.Model = req.Model
		}
		if req.ClearEffort {
			meta.Effort = ""
		} else if req.Effort != "" {
			meta.Effort = req.Effort
		}
		if req.Mode != "" {
			meta.Mode = req.Mode
		}
		return true
	})
	snap, _ := h.Snapshot()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"updated": name, "model": snap.Settings.Model, "effort": snap.Settings.Effort, "mode": snap.Settings.Mode,
	})
}

// managedThreadSettingsWire is the response of GET /sessions/{name}/settings (the Console's
// `ManagedThreadSettings`, console/src/core/api/client.ts).
//
// was: map[string]any{"model":…, "effort":…, "mode":…, "dynamicModel":…,
//
//	"dynamicEffort":…, "dynamicMode":…}
//
// All six keys are unconditional, so none of them may take omitempty. model, effort and
// mode can legitimately be empty (unset = follow the CLI default), and omitempty would drop
// the key entirely, changing how the Console shows "unset".
type managedThreadSettingsWire struct {
	Model         string `json:"model"`
	Effort        string `json:"effort"`
	Mode          string `json:"mode"`
	DynamicModel  bool   `json:"dynamicModel"`
	DynamicEffort bool   `json:"dynamicEffort"`
	DynamicMode   bool   `json:"dynamicMode"`
}

// tuiInterrupt is the key sequence that stops a running turn in a Terminal pane.
type tuiInterrupt struct {
	keys []string
	// gap separates the keys; it is the whole delay between two presses of the same key.
	gap time.Duration
	// measured is false when docs/log/133 holds no observation of this kind's stop key.
	measured bool
	// needsWorking: the keys are harmful on an idle CLI, so send them only to a running turn.
	needsWorking bool
}

// interruptsInFlight holds the names of sessions whose stop keys are being sent.
var interruptsInFlight sync.Map

// interruptLiveState is the kind's own live-state verdict (agents.LiveStateTraits.State),
// replaceable in tests. Only a stop that needs a running turn (TUIInterruptTraits.NeedsWorking)
// reads it.
var interruptLiveState = func(kind string, m session.Meta) string {
	if st := liveStateTraits(kind).State; st != nil {
		return st(m)
	}
	return ""
}

func stateOrUnknown(st string) string {
	if st == "" {
		return "unknown"
	}
	return st
}

// TUIInterruptKeys is the stop sequence the chat's stop button sends to a kind's Terminal
// pane, and the pause between its keys. It exists so the caps drift probe presses the same
// keys as production instead of its own guess (a plain Escape does not stop copilot).
func TUIInterruptKeys(kind string) (keys []string, gap time.Duration) {
	p := tuiInterruptFor(kind, func() bool { return false })
	return p.keys, p.gap
}

// tuiInterruptFor picks the stop keys from the kind's agents.TUIInterrupter (docs/log/133 §1
// holds the observations). Never add a sequence without one there: a key the CLI ignores reads
// as "Stop did nothing". A kind without the capability (agy was never measured; shell, ssm,
// ...) and an unregistered kind get the historic single Escape, reported with measured=false.
func tuiInterruptFor(kind string, inOpencodeSubagentView func() bool) tuiInterrupt {
	if a, ok := RegisteredAgent(kind); ok {
		if t, ok := a.(agents.TUIInterrupter); ok {
			p := t.TUIInterrupt(inOpencodeSubagentView)
			return tuiInterrupt{keys: p.Keys, gap: p.Gap, measured: p.Measured, needsWorking: p.NeedsWorking}
		}
	}
	return tuiInterrupt{keys: []string{"Escape"}, gap: agents.TUIInterruptDefaultGap, measured: false}
}
