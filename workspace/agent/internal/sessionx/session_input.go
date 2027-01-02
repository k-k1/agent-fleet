// The stages of POST /sessions/{name}/input. The typing itself (submitPromptTUI and below) is in
// session_io.go, shared with /turn and the Agent's own prompts.

package sessionx

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/cursor"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// inputReq is the body of POST /sessions/{name}/input.
//
// It is one of:
//
//	{prompt}      type text + Enter (the composer / a single-select answer).
//	{keys:[...]}  send named keys — drive the AskUserQuestion modal by navigation
//	              (Down/Space/Enter/Right).
//	{seq:[...]}   an ORDERED mix of named keys and literal text ({k}|{t}) — answer a
//	              question via its "Type something" free-text row: move down to it,
//	              type, Enter. This is what plain {keys} can't do.
type inputReq struct {
	Prompt string   `json:"prompt"`
	Keys   []string `json:"keys"`
	Seq    []struct {
		K string `json:"k"` // a whitelisted named key
		T string `json:"t"` // literal text (send-keys -l)
	} `json:"seq"`
	// ReportTo (docs/log/30) arms a one-shot session report to this conversation once
	// the prompt's turn reaches an awaiting-input state. Sent by the af_write MCP's
	// send_to_session, which carries its own conversation id (--conv).
	ReportTo string `json:"report_to"`
	// Confirm (docs/log/38, delivery confirmation) makes the {prompt} path block
	// until the prompt provably started a turn, self-heal once, and answer 502
	// delivery_unconfirmed otherwise. Set by unattended senders (the CP
	// scheduler's reuse send) whose prompt is always a real task; NOT for
	// turnless UI slash commands (/model …).
	Confirm bool `json:"confirm"`
	// WhenReady defers a {prompt} to the launch-task delivery loop
	// (deliverInitialPrompt): wait for tmux + the CLI's own composer, type, nudge
	// Enter once the paste window closed, verify. Answers 202 immediately — the
	// caller does not wait for the boot. It is the create call's `initial_prompt`
	// for the one case that cannot use it: the Console's Start work button
	// uploads pasted attachments TO the session, so the prompt text only becomes
	// final after the session exists. Plain {prompt} only, and not combined with
	// report_to / peer_from / confirm (those own their own delivery semantics).
	WhenReady bool `json:"when_ready"`
	// Source attributes an injection's origin for the mirror badge (docs/log/38):
	// "schedule" / "schedule-manual" from the CP scheduler; anything else alongside a
	// report_to (incl. empty — the operator MCP) records as "operator". Whitelisted
	// server-side. A schedule origin is remembered WITHOUT report_to as well: a
	// schedule with completion reporting off carries no report_to, but it was still
	// injected.
	Source string `json:"source"`
	// PeerFrom marks this as a session-to-session message and names the SENDING
	// session (docs/log/58 / ADR 0041). It is not a badge string the caller picks: the
	// server validates it, refuses report_to alongside it, builds the envelope
	// itself and applies the peer rate limit. See session_peer.go for why those
	// invariants live server-side.
	PeerFrom string `json:"peer_from"`
	// PeerIntent is the message's kind (request / question / answer / notice) and is
	// REQUIRED alongside peer_from. The server derives the reply policy from it and
	// puts both in the envelope (docs/log/58 §58.14) — the sender picks what it is, never
	// what the receiver owes back.
	PeerIntent string `json:"peer_intent"`
	// ScheduleID and ScheduleSlot name the scheduled run a CP scheduler send belongs to,
	// so a Managed session that drops the prompt before it runs can record that run as not
	// executed (#1257). Read only alongside a schedule source.
	ScheduleID   string `json:"schedule_id"`
	ScheduleSlot string `json:"schedule_slot"`
	// LimitResume says whether that schedule was a usage-limit resume when the scheduler took it
	// up (refuseScheduledResume). A Control Plane that does not send it leaves it nil.
	LimitResume *bool `json:"limit_resume"`
	// ScheduleDelivery is the run's own targets and silent sentinel (#1560), sent only
	// when the schedule asks for more than its report to report_to.
	ScheduleDelivery *chatx.ScheduleDelivery `json:"schedule_delivery"`
}

// inputRun is one input as it passes through HandleSessionInput's stages, in order: check, origin,
// delivery, record. Each stage either moves the input on or writes its answer and returns false;
// the caller then returns at once. The order is the contract
// (session_input_answers_test.go pins it), not the layout.
type inputRun struct {
	// w is the response writer. From the point where admitPeer counts a peer message it is a
	// statusRecorder, so settlePeer can tell whether the message was taken.
	w    http.ResponseWriter
	r    *http.Request
	name string
	req  *inputReq

	// lease holds the lifecycle gate from enterGate to the end of the request.
	lease *lifegate.Lease
	// settlePeerSend takes a counted peer message off the rate again when its answer was an error;
	// nil when nothing was counted.
	settlePeerSend func()
	// autoPeer: a peer message that is an automatic reviewer's reply (planReviewerAutoReply).
	autoPeer bool
	// delivery is the scheduled run's own delivery, nil for every other input.
	delivery *chatx.ScheduleDelivery

	// tn and pane are the Terminal session's tmux name and active pane, set by resolvePane.
	tn, pane string
	// held says the CLI has the prompt but no turn runs it yet, heldReason why when nothing will.
	held       bool
	heldReason string
}

// HandleSessionInput (POST /sessions/{name}/input {prompt}) types a prompt into a
// session and submits it. Returns immediately; the caller polls /status then
// /output for the reply.
func HandleSessionInput(w http.ResponseWriter, r *http.Request) {
	c := &inputRun{w: w, r: r, name: r.PathValue("name"), req: &inputReq{}}
	if !c.decode() || !c.checkShape() || !c.enterGate() {
		return
	}
	defer c.lease.Release()
	defer c.settlePeer()
	if !c.refuseCancelledBooking() || !c.refusePaused() || !c.admitPeer() {
		return
	}
	c.noteOrigin()
	// The member wrote, whether or not the delivery below succeeds.
	if c.byMember() && !c.isAuto() && !byAssistant(c.r) && strings.TrimSpace(c.req.Prompt) != "" {
		memberWrote(c.name)
	}
	c.deliver()
}

// byMember reports that the input carries no field of an automatic origin.
func (c *inputRun) byMember() bool {
	req := c.req
	return !inputCarriesOrigin(req.Source, req.PeerFrom, req.PeerIntent, req.ReportTo, req.ScheduleID, req.ScheduleSlot, req.ScheduleDelivery != nil)
}

// isAuto reports an input the Agent makes on its own (autoInputKey).
func (c *inputRun) isAuto() bool { return c.r.Context().Value(autoInputKey{}) != nil }

// --- check ----------------------------------------------------------------------------------

// decode reads the name and the body, and settles whether the input came over /mcp.
func (c *inputRun) decode() bool {
	if !session.ValidName(c.name) {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_name", "invalid session name")
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.w, c.r.Body, 1<<20)).Decode(c.req); err != nil {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_body", "invalid JSON body")
		return false
	}
	// True only when HandleSessionMCPInput (session_mcp.go) delegated here: its route is not in
	// the CP's agent-proxy allowlist, and the context key is unexported, so nothing a client
	// sends can claim the MCP origin on this route.
	fromMCP := c.r.Context().Value(mcpDeliveryKey{}) != nil
	// Source is a client-supplied field on the shared /input route, so the MCP origin is
	// stamped here from the route and a caller-supplied "mcp" is erased: otherwise the Console
	// could badge its own input as an assistant's.
	if fromMCP {
		c.req.Source = TurnSourceMCP
	} else if c.req.Source == TurnSourceMCP {
		c.req.Source = ""
	}
	return true
}

// checkShape refuses a body no session could take, before the session is looked at.
func (c *inputRun) checkShape() bool {
	w, req := c.w, c.req
	if len(req.Keys) == 0 && len(req.Seq) == 0 && strings.TrimSpace(req.Prompt) == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "empty_prompt", "prompt, keys or seq is required")
		return false
	}
	// The queue envelope is written only by a queue's own create (session_queue.go); typed
	// here it would make the text after it read as the member's standing instruction.
	if queueEnvelopeForged(req.Prompt) {
		httpx.WriteErr(w, http.StatusBadRequest, "queue_forged_envelope", queueForgedMessage)
		return false
	}
	// Each key/seq step is paced (~90ms gaps for TUI re-render), so an unbounded list
	// would let one request occupy the handler for minutes — cap it. Real drivers
	// (question modals, navigation) use a handful of steps.
	const maxInputSteps = 256
	if len(req.Keys) > maxInputSteps || len(req.Seq) > maxInputSteps {
		httpx.WriteErr(w, http.StatusBadRequest, "too_many_steps",
			fmt.Sprintf("keys/seq must have at most %d elements", maxInputSteps))
		return false
	}
	return true
}

// enterGate takes the lifecycle lease. The caller releases it once this returned true.
func (c *inputRun) enterGate() bool {
	// The lifecycle gate (ADR 0115 decision 11.1), held from every check below through the
	// commit: typed and confirmed, accepted by the driver, or spooled as a pending peer
	// message. A delivery that already holds the lease passes it on the request's context.
	lease, err := lifegate.Enter(c.r.Context(), c.name)
	if err != nil {
		var moved *lifegate.MovedError
		if errors.As(err, &moved) {
			noteBookingRefusedDuringMove(c.name, c.req.Source, c.req.ScheduleID, time.Now())
		}
		writeGateErr(c.w, err)
		return false
	}
	c.lease = lease
	return true
}

// refuseCancelledBooking refuses a usage-limit resume whose booking is dead.
func (c *inputRun) refuseCancelledBooking() bool {
	req := c.req
	// A usage-limit resume whose booking was cancelled (a route switch, an early move) is dead
	// even if the scheduler fired it before the delete reached it.
	if refuseScheduledResume(c.name, req.Source, req.Prompt, req.ScheduleID, req.LimitResume) {
		httpx.WriteErr(c.w, http.StatusConflict, "rate_limit_booking_cancelled",
			"this usage-limit resume was cancelled and is not delivered")
		return false
	}
	return true
}

// --- origin ---------------------------------------------------------------------------------

// admitPeer checks a message from another session, counts it against the sender's rate and puts the
// envelope on it. A message the target cannot take now is queued, and answered here.
func (c *inputRun) admitPeer() bool {
	w, name, req := c.w, c.name, c.req
	// Peer send (docs/log/58 / ADR 0041). Every invariant is satisfied here before the
	// request joins the ordinary injection path. It sits BEFORE the managed/tui split for
	// the same reason as the self-report hint line: otherwise one of the two paths slips
	// through unchecked.
	if req.PeerFrom == "" && strings.TrimSpace(req.PeerIntent) != "" {
		// An intent on a non-peer injection gets no envelope. Ignoring it silently would
		// let the caller send a bare prompt while believing it conveyed the reply policy,
		// so reject instead.
		httpx.WriteErr(w, http.StatusBadRequest, "peer_intent_without_from",
			"peer_intent は peer_from と一緒にのみ指定できます")
		return false
	}
	if req.PeerFrom == "" && len(req.Keys) == 0 && len(req.Seq) == 0 {
		req.Prompt = wrapRateLimitDelivery(name, req.Prompt, req.Source, req.ScheduleID)
	}
	if req.PeerFrom == "" {
		return true
	}
	// Non-interference with arming is enforced structurally: a request carrying both
	// is refused. If a caller bug put a peer message on the instruction ledger, the
	// reconciler would mistake it for a new user instruction (ADR 0041 decision 4;
	// same shape as the early-settle incident in docs/log/51).
	if req.ReportTo != "" {
		httpx.WriteErr(w, http.StatusBadRequest, "peer_with_report_to",
			"peer_from と report_to は同時に指定できません（peer メッセージは指示台帳に載せません）")
		return false
	}
	if len(req.Keys) > 0 || len(req.Seq) > 0 {
		httpx.WriteErr(w, http.StatusBadRequest, "peer_needs_prompt",
			"peer_from は {prompt} 経路でのみ使えます")
		return false
	}
	if err := peerValidateMessage(req.Prompt); err != nil {
		writePeerErr(w, err)
		return false
	}
	dst, err := peerPolicy(req.PeerFrom, name)
	if err != nil {
		writePeerErr(w, err)
		return false
	}
	c.autoPeer = planReviewerAutoReply(dst, req.PeerFrom)
	reply, err := peerResolveIntent(req.PeerIntent)
	if err != nil {
		writePeerErr(w, err)
		return false
	}
	delivery, isDelivery := pendingDeliveryOf(c.r)
	armedAt := time.Now()
	// accepted runs once a new send's answer says it arrived.
	var accepted func()
	if !isDelivery {
		// allow arms the duplicate guard before the outcome is known. A send that ends in an
		// error (delivery_unconfirmed included) is not known to have arrived, so it disarms
		// again: refusing the retry as a duplicate is what left the sender with no way to
		// get the message through (#2741). A 2xx, queued included, keeps it armed.
		rw := &statusRecorder{ResponseWriter: w}
		w, c.w = rw, rw
		msg := strings.TrimSpace(req.Prompt)
		c.settlePeerSend = func() {
			if rw.status >= 300 {
				peerRate.release(req.PeerFrom, name, msg, armedAt)
			} else if accepted != nil {
				accepted()
			}
		}
	}
	if isDelivery {
		// A queued message (peer_pending.go) was counted when it was queued; the rate is
		// re-checked here, not counted again.
		err = peerRate.check(req.PeerFrom, time.Now())
	} else {
		// A target waiting on its user takes the message into its pending spool rather than
		// refusing it, and so does one that already holds queued messages, which keeps
		// them in order (peer_pending.go).
		blockedOn, n, qerr := enqueueDecision(name, dst, req.PeerFrom, strings.TrimSpace(req.PeerIntent), req.Prompt, c.autoPeer || c.isAuto(),
			func() error {
				return peerRate.allow(req.PeerFrom, name, strings.TrimSpace(req.Prompt), armedAt)
			})
		if _, ok := qerr.(*peerRejection); ok {
			writePeerErr(w, qerr)
			return false
		} else if qerr != nil {
			httpx.WriteErr(w, http.StatusInternalServerError, "peer_queue_failed", qerr.Error())
			return false
		}
		if blockedOn != "" {
			// Queued behind the target's dialog, but the reviewer's verdict is final now.
			notePlanReviewerReply(dst, req.PeerFrom, req.Prompt)
			writePendingQueued(w, name, blockedOn, n)
			return false
		}
		err = peerRate.allow(req.PeerFrom, name, strings.TrimSpace(req.Prompt), armedAt)
	}
	if err != nil {
		writePeerErr(w, err)
		return false
	}
	// Fleet graph write site ⑥ (ADR 0041 / 0096 decision 4): recorded on the RAW message,
	// before the envelope wraps it — the excerpt is for a human reading the graph, not
	// the delivery machinery.
	if !isDelivery { // a queued message is recorded once it is delivered (peer_pending.go)
		fleetgraph.RecordPeer(req.PeerFrom, name, strings.TrimSpace(req.PeerIntent), req.Prompt)
		// Only once it arrived: a delivery can still be refused (a stopped planner at the session
		// limit), and a verdict taken from a reply nobody got would end the review loop.
		body := req.Prompt // before the envelope wraps it
		accepted = func() { notePlanReviewerReply(dst, req.PeerFrom, body) }
	}
	// The server builds the envelope; the caller never does, so it can neither be
	// forgotten nor forged.
	req.Prompt = peerEnvelope(req.PeerFrom, strings.TrimSpace(req.PeerIntent), reply, req.Prompt)
	if isDelivery {
		req.Prompt = agents.MarkHeldEnvelope(req.Prompt, delivery.queuedAt)
	}
	// Unattended path, so delivery confirmation is mandatory. Answering 200 on the
	// keystroke alone would let the sending model proceed as if the message landed.
	req.Confirm = true
	return true
}

// settlePeer runs settlePeerSend, once the answer is written.
func (c *inputRun) settlePeer() {
	if c.settlePeerSend != nil {
		c.settlePeerSend()
	}
}

// noteOrigin adds what the input's origin asks for: the report hint, the scheduled run's delivery,
// and the act of a person.
func (c *inputRun) noteOrigin() {
	name, req := c.name, c.req
	// docs/log/51 Phase 3, self-report fast path: only an instruction that owes a report
	// (one carrying report_to) gets the extra "call af_report when you are done" line. It
	// sits before the managed/tui split so both paths get the same line — after the split
	// one of them would miss it.
	c.delivery = scheduleDeliveryOf(req.Source, req.ScheduleID, req.ScheduleSlot, req.ScheduleDelivery)
	if req.ReportTo != "" || c.delivery != nil {
		if m, ok := session.ReadMeta(name); ok {
			req.Prompt = withSelfReportHint(req.Prompt, m)
		}
	}
	if c.delivery != nil {
		c.delivery.PromptSum = chatx.PromptSum(req.Prompt) // the text as it lands in the transcript
	}
	// What the member typed (a prompt, a key press, an answer's keys) is an act of a person; an
	// input that carries any field of an automatic origin is not.
	if c.byMember() {
		notePersonAct(name)
	}
}

// --- delivery -------------------------------------------------------------------------------

// deliver hands the input to whatever runs the session. Each way writes its own answer.
func (c *inputRun) deliver() {
	req := c.req
	// A managed session's {prompt} has no tmux pane (it goes through app-server), so route
	// it to ThreadHandle.Send before the tmux existence check. Callers that hit /input
	// directly — send_to_session (the af_write MCP tool) and friends — do not know about
	// tui vs managed, so without this branch a live session always got not_running. Same
	// reason as /turn's handleManagedTurn. {keys}/{seq} (raw TUI driving) stays tui-only.
	if len(req.Keys) == 0 && len(req.Seq) == 0 {
		if meta, ok := session.ReadMeta(c.name); ok && meta.DriverKind() == session.DriverManaged {
			handleManagedInputPrompt(c.lease, c.w, meta, req.Prompt, nil, "", req.ReportTo, req.Source, req.PeerFrom,
				scheduleRefOf(req.Source, req.ScheduleID, req.ScheduleSlot), c.delivery,
				!c.autoPeer && !c.isAuto() && deliberateInput(req.Source, req.PeerFrom, req.ScheduleID, req.ScheduleSlot, req.ScheduleDelivery != nil),
				// Only the member's own typing starts a stopped session past their session limit.
				!c.byMember() || c.isAuto() || byAssistant(c.r), arrivedOf(c.r.Context()))
			return
		}
	}
	if req.WhenReady {
		c.deliverWhenReady()
		return
	}
	if !c.resolvePane() {
		return
	}
	switch {
	case len(req.Keys) > 0:
		c.sendKeys()
	case len(req.Seq) > 0:
		c.sendSeq()
	default:
		if reachComposer(c.w, c.name) && c.typePrompt() {
			c.recordPrompt()
			c.answerPrompt()
		}
	}
}

// deliverWhenReady hands the prompt to the launch-task delivery and answers 202.
//
// when_ready (the first instruction to a just-launched session) must not take the
// "type it now" path below: tmux and the pane may not exist yet (not_running), and
// even when they do, keystrokes sent before the CLI draws its composer are eaten by
// the boot screen. Hand it to deliverInitialPrompt, which waits, nudges Enter a second
// time and confirms delivery, and answer 202. managed has no boot screen and was
// already sent by the branch above, so only tui reaches here.
func (c *inputRun) deliverWhenReady() {
	w, name, req := c.w, c.name, c.req
	if len(req.Keys) > 0 || len(req.Seq) > 0 {
		httpx.WriteErr(w, http.StatusBadRequest, "when_ready_needs_prompt",
			"when_ready は {prompt} 経路でのみ使えます")
		return
	}
	if req.ReportTo != "" || req.PeerFrom != "" || req.Confirm {
		httpx.WriteErr(w, http.StatusBadRequest, "when_ready_conflict",
			"when_ready は report_to / peer_from / confirm とは併用できません")
		return
	}
	// Read before tmux (see launchInFlight).
	starting := launchInFlight(name)
	meta, metaOK := session.ReadMeta(name)
	if !metaOK && !starting {
		// An unknown name is refused rather than waited for: a typo would just vanish after
		// 30s. A create in flight has no meta until its launch is done, and is waited for.
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	// A session that is stopped with no launch in flight will not come up by itself, so the
	// wait below could only end in a dropped prompt. Refuse it up front; holding the prompt
	// for a later start is not offered.
	if !starting && !tmuxx.HasSession(session.TmuxName(name)) {
		writeStoppedInput(w, meta, metaOK)
		return
	}
	// The delivery settles the state it raises when it ends, so a give-up is on the meta and
	// not only in the log. A delivered state is the session's first instruction and stays: a
	// follow-up when_ready (a route switch's carry-on) must not turn it back into a failure,
	// and a give-up of that one is then only in the log. A state already pending belongs to the delivery in
	// flight. A create still in flight has no meta yet, so it has no state either; its
	// give-up is only in the log too. The state of a session with a project's first prompt speaks
	// of that prompt alone: this input's receipt would pass for the task's, and hide the only copy
	// of a task that never arrived.
	var raised initialRaise
	if strings.TrimSpace(req.Prompt) != "" {
		UpdateSessionMeta(name, func(m *session.Meta) bool {
			if m.InitialPromptState == session.InitialPromptDelivered || m.InitialPromptState == session.InitialPromptPending || hasProjectPrompt(*m) {
				return false
			}
			m.InitialPromptState = session.InitialPromptPending
			m.InitialPromptReason, m.InitialPromptDetail = "", ""
			raised = raiseInitialPromptLocked(name)
			return true
		})
	}
	deliverInitialPromptAsync(name, req.Prompt, raised)
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"queued": name})
}

// resolvePane finds the running Terminal session's pane.
func (c *inputRun) resolvePane() (ok bool) {
	c.tn, c.pane, ok = terminalPane(c.w, c.name)
	return ok
}

// terminalPane is the tmux name and active pane an input to a Terminal session goes to, for /input
// and /turn. It answers the request when there is none.
func terminalPane(w http.ResponseWriter, name string) (tn, pane string, ok bool) {
	tn = session.TmuxName(name)
	if !tmuxx.HasSession(tn) {
		m, ok := session.ReadMeta(name)
		writeStoppedInput(w, m, ok)
		return "", "", false
	}
	// Resolve the active pane id. send-keys takes a target-PANE, where tmux's "="
	// exact-session prefix is read literally ("can't find pane: =claude_x"); a
	// globally-unique pane id (%N) is unambiguous and avoids tmux's prefix matching.
	pane = tmuxx.SessionPaneID(tn)
	if pane == "" {
		httpx.WriteErr(w, http.StatusInternalServerError, "no_pane", "could not resolve session pane")
		return "", "", false
	}
	return tn, pane, true
}

// sendKeys sends the named keys of a {keys} body.
func (c *inputRun) sendKeys() {
	w, name, pane := c.w, c.name, c.pane
	keys := c.req.Keys
	// opencode quirk: a plain Escape (the chat's stop button) interrupts from the main
	// view, but while opencode's SUBAGENT DETAIL view is up Escape only navigates it —
	// you must step out to the parent (Up) first. Detect that view by its nav footer
	// and prepend Up so the stop button works regardless of which view is showing.
	if len(keys) == 1 && keys[0] == "Escape" && opencodeInSubagentView(c.tn) {
		keys = []string{"Up", "Escape"}
	}
	// Named-key navigation. Send one at a time with a small gap so the TUI can
	// re-render between keys (e.g. after Enter advances to the next question page).
	for _, k := range keys {
		if !allowedKey(k) {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_key", "unsupported key: "+k)
			return
		}
	}
	if !allowViewNavKeys(name, keys) {
		writeViewNavErr(w)
		return
	}
	note, release, ok := holdForPlanKeys(w, name, pane, slices.Contains(keys, "Enter"),
		slices.Contains(keys, "Enter") || slices.Contains(keys, "Escape"))
	if !ok {
		return
	}
	defer release()
	defer HoldTyping(name)()
	send := beginSend(name)
	defer send.done()
	submitsNothing := emptyEnter(send, pane, keys)
	submit := &submitMark{name: name, submitsNothing: submitsNothing}
	defer submit.release()
	// Only an Enter alone leaves nothing behind it: any other key can fill the box.
	soleEnter := len(keys) == 1 && keys[0] == "Enter"
	give := func() error {
		note()
		if !soleEnter {
			noteUnsent(name)
		}
		return sendNamedKeysBefore(pane, keys, namedKeyGap, submit.before, submit.sent)
	}
	var err error
	if slices.Contains(keys, "Enter") {
		err = giveAnswer(name, arrivedOf(c.r.Context()), give)
	} else {
		err = give()
	}
	if err != nil {
		if writeAnswerRefusal(w, err) {
			return
		}
		noteUnsent(name)
		if submit.started() {
			markSessionWorking(name) // the keys before the failed one are in
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", err.Error())
		return
	}
	rememberCodexTUIMode(name, "", keys)
	// Only a submit (a key sequence containing Enter — answering a question) starts a
	// turn; pure navigation / mode-cycle (BTab, Tab) / stop (Escape) must NOT mark the
	// session working, or codex sticks on "in progress" after a plan-mode toggle (no
	// Stop hook fires to clear it).
	if submit.started() {
		markSessionWorking(name)
		if keys[len(keys)-1] == "Enter" {
			send.submitted()
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sent": name})
}

// sendSeq sends the ordered keys and texts of a {seq} body.
func (c *inputRun) sendSeq() {
	w, name, pane, req := c.w, c.name, c.pane, c.req
	// Validate up-front so a bad step doesn't half-drive the modal: each step is
	// either a whitelisted named key or literal text.
	var seqKeys []string
	for _, s := range req.Seq {
		if s.K != "" && !allowedKey(s.K) {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_key", "unsupported key: "+s.K)
			return
		}
		if s.K == "" && s.T == "" {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_seq", "each seq step needs k or t")
			return
		}
		// A line break goes in as the byte a TUI can read as Enter, and a submit that is no
		// Enter step would leave the turn it starts unrecorded.
		if s.K == "" && strings.ContainsAny(s.T, "\r\n") {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_seq",
				"a t step cannot hold a line break; send Enter as its own step, {\"k\":\"Enter\"}")
			return
		}
		seqKeys = append(seqKeys, s.K)
	}
	if !allowViewNavKeys(name, seqKeys) {
		writeViewNavErr(w)
		return
	}
	// A literal text step can pick a row by its number.
	note, release, ok := holdForPlanKeys(w, name, pane,
		slices.ContainsFunc(seqKeys, func(k string) bool { return k == "" || k == "Enter" }),
		slices.ContainsFunc(seqKeys, func(k string) bool { return k == "" || k == "Enter" || k == "Escape" }))
	if !ok {
		return
	}
	defer release()
	defer HoldTyping(name)()
	send := beginSend(name)
	defer send.done()
	submitsNothing := emptyEnter(send, pane, seqKeys)
	submit := &submitMark{name: name, submitsNothing: submitsNothing}
	defer submit.release()
	if err := giveAnswer(name, arrivedOf(c.r.Context()), func() error {
		note()
		if len(seqKeys) != 1 || seqKeys[0] != "Enter" {
			noteUnsent(name)
		}
		for i, s := range req.Seq {
			var cmd *exec.Cmd
			submit.before(s.K)
			if s.K != "" {
				cmd = tmuxx.Cmd("send-keys", "-t", pane, s.K)
			} else {
				// -l: literal, so the answer text is typed verbatim (no key-name interp). "--" ends
				// tmux's flags: text starting with "-" is otherwise parsed as one ("invalid flag --").
				cmd = tmuxx.Cmd("send-keys", "-t", pane, "-l", "--", s.T)
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				return errors.New(string(out))
			}
			submit.sent(s.K)
			if i < len(req.Seq)-1 {
				keyGapPause(namedKeyGap) // let the TUI re-render between steps
			}
		}
		return nil
	}); err != nil {
		if writeAnswerRefusal(w, err) {
			return
		}
		noteUnsent(name)
		if submit.started() {
			markSessionWorking(name) // as for keys above
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", err.Error())
		return
	}
	if submit.started() { // a submit (answering the question) starts a turn
		markSessionWorking(name)
		if seqKeys[len(seqKeys)-1] == "Enter" {
			send.submitted()
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sent": name})
}

// reachComposer refuses a pane whose input box is not the conversation's: text typed there would
// be taken as something else. Every prompt a member or another sender types through /input or /turn
// passes it before submitPromptTUI.
func reachComposer(w http.ResponseWriter, name string) bool {
	// While the usage-limit menu (/rate-limit-options) is up, typed characters become MENU
	// SELECTIONS — the same misdelivery class as the agents view below, so refuse here.
	// Unlike the agents view we do NOT recover in place (as LeaveAgentsView does), because
	// whether dismissing is safe depends on the screen: pressing is only allowed while the
	// default row 1 (wait for the reset) is highlighted, and must not be touched once a
	// person moved the cursor to row 2 (ask an administrator for more usage). Recovery is
	// owned by the dedicated loop (rate_limit_resume.go, docs/log/47 §4-4), which makes
	// that judgement and also handles the automatic resume at the reset time. This send
	// just reports "it cannot land right now" back to its caller (mirror, operator,
	// scheduled execution).
	if m, ok := session.ReadMeta(name); ok && callTrue(normalizedTerminalTraits(m.Kind).UsageLimitMenu, name) {
		httpx.WriteErr(w, http.StatusConflict, "rate_limit_modal",
			"session is parked on claude's usage-limit menu; typed text would become a menu "+
				"selection instead of a prompt. Choose an option in the pane (wait for the reset, "+
				"or ask for more usage) and send again.")
		return false
	}
	// When a claude pane's input box is bound to anything OTHER than the session's own
	// conversation, typed text never reaches the main conversation: with an agent selected
	// in the rail it becomes an interruption for that agent, and on the agents home screen
	// it is the "create a new session" box. In both cases the sender sees its own
	// characters echoed in the pane and assumes success, while nothing lands in the main
	// transcript or the mirror (measured 2026-07-30 on sannme2, reproduced with a control
	// probe — internal/tmuxx/testdata/footers).
	//
	// Recover when we can (the recovery steps are measured). Only when recovery fails do we
	// answer 409 — telling the caller it did not land beats misdelivering silently.
	if m, ok := session.ReadMeta(name); ok && callTrue(normalizedTerminalTraits(m.Kind).AgentsViewActive, name) {
		if !normalizedTerminalTraits(m.Kind).LeaveAgentsView(name) {
			httpx.WriteErr(w, http.StatusConflict, "agents_view",
				"session pane's input box is bound to a background agent / the agents screen, "+
					"not the session's conversation; typing there does not reach the session "+
					"(and could not be returned automatically — a draft may be open in the composer). "+
					"Return the pane to the main conversation and send again.")
			return false
		}
		log.Printf("input: %s's pane was on the agents view; returned it to the main conversation", name)
	}
	return true
}

// typePrompt types and submits the prompt and, when asked, waits for the proof that it started a
// turn.
func (c *inputRun) typePrompt() bool {
	w, name, req := c.w, c.name, c.req
	// Take the delivery-confirmation baseline BEFORE typing (only when confirm is set). A
	// session whose meta cannot be read is unverifiable and passes with the old semantics.
	var confirmMeta session.Meta
	var confirmBase deliverySnapshot
	if req.Confirm {
		if m, ok := session.ReadMeta(name); ok {
			confirmMeta = m
			confirmBase = deliveryBaseline(m)
		}
	}
	cursorTUI := confirmMeta.Name != "" && isCursorTerminal(confirmMeta)
	// An earlier prompt cursor handed back (or a half-typed one) is still in the composer, and
	// a paste lands after it: two instructions run as one. Refuse rather than clear it, which
	// would lose the earlier request.
	if cursorTUI && cursor.TerminalDraft(confirmMeta) {
		httpx.WriteErr(w, http.StatusConflict, "composer_not_empty",
			"the cursor session's input box still holds unsent text (a prompt its CLI refused, "+
				"or a draft); sending now would append to it and run both as one prompt. "+
				"Clear or send that text in the pane (or fix what made the CLI refuse it), then send again.")
		return false
	}
	// Record the mirror badge's origin BEFORE typing (see recordInjection's comment). After
	// delivery, a poll landing in the gap between the user row appearing in the transcript
	// and the record being written pins that turn on the user's screen with no origin. peer
	// always goes through delivery confirmation, so that gap is guaranteed to open — which
	// makes this the only correct position.
	if src := badgeOriginOf(req.PeerFrom, req.ReportTo, req.Source); src != "" {
		recordInjection(name, req.Prompt, src)
		if req.PeerFrom == "" { // peer was already recorded above, before the envelope wrap
			recordFleetGraphInstruct(name, src, req.ReportTo, "", req.Prompt)
		}
	}
	// workingRev names the optimistic "working" this send wrote, the one write an unconfirmed
	// delivery may take back: a record read back afterwards could already be a hook's.
	sent, ok := submitPromptTUI(c.r.Context(), c.lease, w, name, c.pane, req.Prompt, false, c.byMember())
	if !ok {
		return false
	}
	rememberCodexTUIMode(name, req.Prompt, nil)
	if cursorTUI {
		// cursor's JSONL gets the user row only once the server takes the turn, seconds after the
		// Enter, so what is caught here is a prompt the TUI hands back at submit.
		c.held, c.heldReason = confirmCursorSubmit(confirmMeta, req.Prompt)
	} else if req.Confirm && confirmMeta.Name != "" {
		var err error
		if c.held, err = confirmArrival(confirmMeta, c.pane, req.Prompt, confirmBase, sent.plan, arrivedOf(c.r.Context())); err != nil {
			withdrawOptimisticWorking(confirmMeta, confirmBase, sent.workingRev)
			var refused *sendRefused
			if errors.As(err, &refused) {
				writeSendRefusal(w, refused, confirmMeta.Kind)
				return false
			}
			// Never dress an unconfirmed delivery up as success: the caller (the CP
			// scheduler / the operator MCP) records and notifies it as an error instead
			// of manufacturing a false "fired" (docs/log/38, delivery confirmation).
			httpx.WriteErr(w, http.StatusBadGateway, "delivery_unconfirmed", err.Error())
			return false
		}
		if _, err := confirmSourceSubmit(c.r.Context(), confirmMeta, sent); err != nil {
			httpx.WriteErr(w, http.StatusBadGateway, "delivery_unconfirmed", err.Error())
			return false
		}
	}
	return true
}

// --- record ---------------------------------------------------------------------------------

// recordPrompt notes a prompt the session took: the usage-limit resume, the instruction ledger and
// the member's own typing.
func (c *inputRun) recordPrompt() {
	name, req := c.name, c.req
	// For the usage-limit auto-resume, the truth source for "resumed" is this point — where
	// delivery was confirmed — not the scheduled time. Deduplication and matching the
	// internal prompt are rate_limit_resume.go's job.
	notifyRateLimitResumeDelivered(name, req.Prompt, req.Source, req.ScheduleID, time.Now())
	// Each delivered instruction ADDS one ledger row (docs/log/51 Phase 2 — one instruction
	// = one report; it appends rather than overwrites, so a queued injection does not
	// clobber the instruction before it). Carrying report_to (operator / scheduler) is
	// itself remembered as the origin the mirror badges the user turn with (docs/log/30 ②
	// / docs/log/38, badges).
	switch {
	case req.PeerFrom != "":
		// peer never goes on the ledger (non-interference with arming — ADR 0041
		// decision 4). The only thing remembered is the mirror badge's origin, already
		// done before delivery. It is not mirrored to Discord either: that mirror exists
		// to reflect input a USER typed in the Console into the thread, and peer is not
		// that.
	case req.ReportTo != "" || c.delivery != nil:
		chatx.AddScheduledInstruction(name, req.ReportTo, injectionSource(req.Source), c.delivery, false)
	case req.Source == TurnSourceMCP:
		// An assistant's message over /mcp: not mirrored to Discord (that mirror reflects what
		// the member typed) and not on the ledger (no report_to). Badge origin already recorded.
	case scheduleInjectionSource(req.Source) != "":
		// A scheduled injection with completion reporting off (report_to is empty, so it
		// misses the branch above). It does not go on the ledger — there is no report
		// destination at all. Remembering only the origin is the same treatment as peer,
		// and is likewise already done before delivery. Not mirroring to Discord is
		// deliberate too: that mirror reflects input a USER typed in the Console into the
		// thread, and a scheduled injection is not that.
	default:
		// Genuine Console-typed input (not an operator/MCP injection): mirror it into
		// the session's Discord thread so the thread reflects both directions (docs/log/37
		// Fix ②). Best-effort + async — never blocks or fails the input.
		mirrorUserInputAsync(name, req.Prompt)
		// The fleet graph's own arrow for the same fact: a person, not a badge-carrying
		// injection, steered this session (ActorId "user", ADR 0096 decision 4). Skipped
		// for a keys/seq-only request, which carries no prompt text to show.
		if p := strings.TrimSpace(req.Prompt); p != "" {
			fleetgraph.RecordInstruct("user", name, "", p)
		}
	}
}

// answerPrompt writes the success answer of a typed prompt.
func (c *inputRun) answerPrompt() {
	resp := map[string]any{"sent": c.name}
	if c.held {
		// Same key and meaning as the managed path below: claude has only queued the prompt
		// behind a running turn (in memory, lost on a pane kill), so the sender must not
		// read this as "started a turn".
		resp["held"] = true
		if c.heldReason != "" {
			// A cursor prompt the TUI refused is not queued behind a turn: it sits in the
			// composer and nothing will run it. The sender has to hear why.
			resp["held_reason"] = c.heldReason
		}
	}
	httpx.WriteJSON(c.w, http.StatusOK, resp)
}
