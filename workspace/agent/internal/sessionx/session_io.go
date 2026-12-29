package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/agy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/cursor"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/teamsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// PaneMode reads the session's CURRENT permission/collaboration mode straight from the
// terminal (what the TUI displays), so it reflects toggles made in the terminal too — not
// just via the chat. Returns the DISPLAY label the Console shows in the composer's mode
// chip: "Plan" (plan mode, the special one) or the agent's non-plan mode name — claude
// "Bypass"/"Accept Edits", codex "Default", opencode "Build" (or another agent's name).
// "" = unknown (composer not drawn / stopped) → the Console shows no mode. Matching is
// confined to the pane's tail (status line region) so conversation content can't spoof it.
func PaneMode(kind, tn string) string {
	r, ok := paneModeReader(kind)
	if !ok {
		return ""
	}
	s := tmuxx.CapturePane(tn)
	if s == "" {
		return ""
	}
	return r.PaneMode(s)
}

// paneModeReader is kind's agents.PaneModeReader, by exact registry key.
func paneModeReader(kind string) (agents.PaneModeReader, bool) {
	a, _ := RegisteredAgent(kind)
	r, ok := a.(agents.PaneModeReader)
	return r, ok
}

// Programmatic session I/O for the MCP drive tools (docs/decisions/0006, P3-6 E).
// A user's own Claude (via the CP /mcp endpoint) drives the claude sessions in
// their Workspace: send a prompt, poll status, read the reply. Built on the
// existing primitives — tmux send-keys, the session-status hooks (working|idle|
// question), and the claude jsonl transcript — so this is the only new Agent code.

// HandleSessionInput (POST /sessions/{name}/input {prompt}) types a prompt into a
// session and submits it. Returns immediately; the caller polls /status then
// /output for the reply.
func HandleSessionInput(w http.ResponseWriter, r *http.Request) {
	// True only when HandleSessionMCPInput (session_mcp.go) delegated here: its route is not in
	// the CP's agent-proxy allowlist, and the context key is unexported, so nothing a client
	// sends can claim the MCP origin on this route.
	fromMCP := r.Context().Value(mcpDeliveryKey{}) != nil
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	// Body is one of:
	//   {prompt}      type text + Enter (the composer / a single-select answer).
	//   {keys:[...]}  send named keys — drive the AskUserQuestion modal by navigation
	//                 (Down/Space/Enter/Right).
	//   {seq:[...]}   an ORDERED mix of named keys and literal text ({k}|{t}) — answer a
	//                 question via its "Type something" free-text row: move down to it,
	//                 type, Enter. This is what plain {keys} can't do.
	var body struct {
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
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_body", "invalid JSON body")
		return
	}
	// Source is a client-supplied field on the shared /input route, so the MCP origin is
	// stamped here from the route and a caller-supplied "mcp" is erased: otherwise the Console
	// could badge its own input as an assistant's.
	if fromMCP {
		body.Source = TurnSourceMCP
	} else if body.Source == TurnSourceMCP {
		body.Source = ""
	}
	if len(body.Keys) == 0 && len(body.Seq) == 0 && strings.TrimSpace(body.Prompt) == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "empty_prompt", "prompt, keys or seq is required")
		return
	}
	// The queue envelope is written only by a queue's own create (session_queue.go); typed
	// here it would make the text after it read as the member's standing instruction.
	if queueEnvelopeForged(body.Prompt) {
		httpx.WriteErr(w, http.StatusBadRequest, "queue_forged_envelope", queueForgedMessage)
		return
	}
	// Each key/seq step is paced (~90ms gaps for TUI re-render), so an unbounded list
	// would let one request occupy the handler for minutes — cap it. Real drivers
	// (question modals, navigation) use a handful of steps.
	const maxInputSteps = 256
	if len(body.Keys) > maxInputSteps || len(body.Seq) > maxInputSteps {
		httpx.WriteErr(w, http.StatusBadRequest, "too_many_steps",
			fmt.Sprintf("keys/seq must have at most %d elements", maxInputSteps))
		return
	}
	// The lifecycle gate (ADR 0115 decision 11.1), held from every check below through the
	// commit: typed and confirmed, accepted by the driver, or spooled as a pending peer
	// message. A delivery that already holds the lease passes it on the request's context.
	lease, err := lifegate.Enter(r.Context(), name)
	if err != nil {
		var moved *lifegate.MovedError
		if errors.As(err, &moved) {
			noteBookingRefusedDuringMove(name, body.Source, body.ScheduleID, time.Now())
		}
		writeGateErr(w, err)
		return
	}
	defer lease.Release()
	// A usage-limit resume whose booking was cancelled (a route switch, an early move) is dead
	// even if the scheduler fired it before the delete reached it.
	if refuseScheduledResume(name, body.Source, body.Prompt, body.ScheduleID, body.LimitResume) {
		httpx.WriteErr(w, http.StatusConflict, "rate_limit_booking_cancelled",
			"this usage-limit resume was cancelled and is not delivered")
		return
	}
	// Peer send (docs/log/58 / ADR 0041). Every invariant is satisfied here before the
	// request joins the ordinary injection path. It sits BEFORE the managed/tui split for
	// the same reason as the self-report hint line: otherwise one of the two paths slips
	// through unchecked.
	if body.PeerFrom == "" && strings.TrimSpace(body.PeerIntent) != "" {
		// An intent on a non-peer injection gets no envelope. Ignoring it silently would
		// let the caller send a bare prompt while believing it conveyed the reply policy,
		// so reject instead.
		httpx.WriteErr(w, http.StatusBadRequest, "peer_intent_without_from",
			"peer_intent は peer_from と一緒にのみ指定できます")
		return
	}
	autoPeer := false // a peer message that is an automatic reviewer's reply (planReviewerAutoReply)
	if body.PeerFrom == "" && len(body.Keys) == 0 && len(body.Seq) == 0 {
		body.Prompt = wrapRateLimitDelivery(name, body.Prompt, body.Source, body.ScheduleID)
	}
	if body.PeerFrom != "" {
		// Non-interference with arming is enforced structurally: a request carrying both
		// is refused. If a caller bug put a peer message on the instruction ledger, the
		// reconciler would mistake it for a new user instruction (ADR 0041 decision 4;
		// same shape as the early-settle incident in docs/log/51).
		if body.ReportTo != "" {
			httpx.WriteErr(w, http.StatusBadRequest, "peer_with_report_to",
				"peer_from と report_to は同時に指定できません（peer メッセージは指示台帳に載せません）")
			return
		}
		if len(body.Keys) > 0 || len(body.Seq) > 0 {
			httpx.WriteErr(w, http.StatusBadRequest, "peer_needs_prompt",
				"peer_from は {prompt} 経路でのみ使えます")
			return
		}
		if err := peerValidateMessage(body.Prompt); err != nil {
			writePeerErr(w, err)
			return
		}
		dst, err := peerPolicy(body.PeerFrom, name)
		if err != nil {
			writePeerErr(w, err)
			return
		}
		autoPeer = planReviewerAutoReply(dst, body.PeerFrom)
		reply, err := peerResolveIntent(body.PeerIntent)
		if err != nil {
			writePeerErr(w, err)
			return
		}
		delivery, isDelivery := pendingDeliveryOf(r)
		armedAt := time.Now()
		if !isDelivery {
			// allow arms the duplicate guard before the outcome is known. A send that ends in an
			// error (delivery_unconfirmed included) is not known to have arrived, so it disarms
			// again: refusing the retry as a duplicate is what left the sender with no way to
			// get the message through (#2741). A 2xx, queued included, keeps it armed.
			rw := &statusRecorder{ResponseWriter: w}
			w = rw
			msg := strings.TrimSpace(body.Prompt)
			defer func() {
				if rw.status >= 300 {
					peerRate.release(body.PeerFrom, name, msg, armedAt)
				}
			}()
		}
		if isDelivery {
			// A queued message (peer_pending.go) was counted when it was queued; the rate is
			// re-checked here, not counted again.
			err = peerRate.check(body.PeerFrom, time.Now())
		} else {
			// A target waiting on its user takes the message into its pending spool rather than
			// refusing it, and so does one that already holds queued messages, which keeps
			// them in order (peer_pending.go).
			blockedOn, n, qerr := enqueueDecision(name, dst, body.PeerFrom, strings.TrimSpace(body.PeerIntent), body.Prompt, autoPeer || r.Context().Value(autoInputKey{}) != nil,
				func() error {
					return peerRate.allow(body.PeerFrom, name, strings.TrimSpace(body.Prompt), armedAt)
				})
			if _, ok := qerr.(*peerRejection); ok {
				writePeerErr(w, qerr)
				return
			} else if qerr != nil {
				httpx.WriteErr(w, http.StatusInternalServerError, "peer_queue_failed", qerr.Error())
				return
			}
			if blockedOn != "" {
				// Queued behind the target's dialog, but the reviewer's verdict is final now.
				notePlanReviewerReply(dst, body.PeerFrom, body.Prompt)
				writePendingQueued(w, name, blockedOn, n)
				return
			}
			err = peerRate.allow(body.PeerFrom, name, strings.TrimSpace(body.Prompt), armedAt)
		}
		if err != nil {
			writePeerErr(w, err)
			return
		}
		// Fleet graph write site ⑥ (ADR 0041 / 0096 decision 4): recorded on the RAW message,
		// before the envelope wraps it — the excerpt is for a human reading the graph, not
		// the delivery machinery.
		if !isDelivery { // a queued message is recorded once it is delivered (peer_pending.go)
			fleetgraph.RecordPeer(body.PeerFrom, name, strings.TrimSpace(body.PeerIntent), body.Prompt)
			notePlanReviewerReply(dst, body.PeerFrom, body.Prompt)
		}
		// The server builds the envelope; the caller never does, so it can neither be
		// forgotten nor forged.
		body.Prompt = peerEnvelope(body.PeerFrom, strings.TrimSpace(body.PeerIntent), reply, body.Prompt)
		if isDelivery {
			body.Prompt = agents.MarkHeldEnvelope(body.Prompt, delivery.queuedAt)
		}
		// Unattended path, so delivery confirmation is mandatory. Answering 200 on the
		// keystroke alone would let the sending model proceed as if the message landed.
		body.Confirm = true
	}
	// docs/log/51 Phase 3, self-report fast path: only an instruction that owes a report
	// (one carrying report_to) gets the extra "call af_report when you are done" line. It
	// sits before the managed/tui split so both paths get the same line — after the split
	// one of them would miss it.
	delivery := scheduleDeliveryOf(body.Source, body.ScheduleID, body.ScheduleSlot, body.ScheduleDelivery)
	if body.ReportTo != "" || delivery != nil {
		if m, ok := session.ReadMeta(name); ok {
			body.Prompt = withSelfReportHint(body.Prompt, m)
		}
	}
	if delivery != nil {
		delivery.PromptSum = chatx.PromptSum(body.Prompt) // the text as it lands in the transcript
	}
	// What the member typed (a prompt, a key press, an answer's keys) is an act of a person; an
	// input that carries any field of an automatic origin is not.
	if !inputCarriesOrigin(body.Source, body.PeerFrom, body.PeerIntent, body.ReportTo, body.ScheduleID, body.ScheduleSlot, body.ScheduleDelivery != nil) {
		notePersonAct(name)
	}
	// A managed session's {prompt} has no tmux pane (it goes through app-server), so route
	// it to ThreadHandle.Send before the tmux existence check. Callers that hit /input
	// directly — send_to_session (the af_write MCP tool) and friends — do not know about
	// tui vs managed, so without this branch a live session always got not_running. Same
	// reason as /turn's handleManagedTurn. {keys}/{seq} (raw TUI driving) stays tui-only.
	if len(body.Keys) == 0 && len(body.Seq) == 0 {
		if meta, ok := session.ReadMeta(name); ok && meta.DriverKind() == session.DriverManaged {
			handleManagedInputPrompt(lease, w, meta, body.Prompt, nil, "", body.ReportTo, body.Source, body.PeerFrom,
				scheduleRefOf(body.Source, body.ScheduleID, body.ScheduleSlot), delivery,
				!autoPeer && r.Context().Value(autoInputKey{}) == nil && deliberateInput(body.Source, body.PeerFrom, body.ScheduleID, body.ScheduleSlot, body.ScheduleDelivery != nil))
			return
		}
	}
	// when_ready (the first instruction to a just-launched session) must not take the
	// "type it now" path below: tmux and the pane may not exist yet (not_running), and
	// even when they do, keystrokes sent before the CLI draws its composer are eaten by
	// the boot screen. Hand it to deliverInitialPrompt, which waits, nudges Enter a second
	// time and confirms delivery, and answer 202. managed has no boot screen and was
	// already sent by the branch above, so only tui reaches here.
	if body.WhenReady {
		if len(body.Keys) > 0 || len(body.Seq) > 0 {
			httpx.WriteErr(w, http.StatusBadRequest, "when_ready_needs_prompt",
				"when_ready は {prompt} 経路でのみ使えます")
			return
		}
		if body.ReportTo != "" || body.PeerFrom != "" || body.Confirm {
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
		// give-up is only in the log too.
		var raised initialRaise
		if strings.TrimSpace(body.Prompt) != "" {
			UpdateSessionMeta(name, func(m *session.Meta) bool {
				if m.InitialPromptState == session.InitialPromptDelivered || m.InitialPromptState == session.InitialPromptPending {
					return false
				}
				m.InitialPromptState = session.InitialPromptPending
				m.InitialPromptReason, m.InitialPromptDetail = "", ""
				raised = raiseInitialPromptLocked(name)
				return true
			})
		}
		deliverInitialPromptAsync(name, body.Prompt, raised)
		httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"queued": name})
		return
	}
	tn := session.TmuxName(name)
	if !tmuxx.HasSession(tn) {
		m, ok := session.ReadMeta(name)
		writeStoppedInput(w, m, ok)
		return
	}
	// Resolve the active pane id. send-keys takes a target-PANE, where tmux's "="
	// exact-session prefix is read literally ("can't find pane: =claude_x"); a
	// globally-unique pane id (%N) is unambiguous and avoids tmux's prefix matching.
	pane := tmuxx.SessionPaneID(tn)
	if pane == "" {
		httpx.WriteErr(w, http.StatusInternalServerError, "no_pane", "could not resolve session pane")
		return
	}
	if len(body.Keys) > 0 {
		keys := body.Keys
		// opencode quirk: a plain Escape (the chat's stop button) interrupts from the main
		// view, but while opencode's SUBAGENT DETAIL view is up Escape only navigates it —
		// you must step out to the parent (Up) first. Detect that view by its nav footer
		// and prepend Up so the stop button works regardless of which view is showing.
		if len(keys) == 1 && keys[0] == "Escape" && opencodeInSubagentView(tn) {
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
		release, ok := holdForPlanKeys(w, name, pane, slices.Contains(keys, "Enter"),
			slices.Contains(keys, "Enter") || slices.Contains(keys, "Escape"))
		if !ok {
			return
		}
		defer release()
		send := beginSend(name)
		defer send.done()
		submitsNothing := emptyEnter(send, pane, keys)
		submit := &submitMark{name: name, submitsNothing: submitsNothing}
		defer submit.release()
		// Only an Enter alone leaves nothing behind it: any other key can fill the box.
		soleEnter := len(keys) == 1 && keys[0] == "Enter"
		if !soleEnter {
			noteUnsent(name)
		}
		if err := sendNamedKeysBefore(pane, keys, namedKeyGap, submit.before, submit.sent); err != nil {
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
		return
	}
	if len(body.Seq) > 0 {
		// Validate up-front so a bad step doesn't half-drive the modal: each step is
		// either a whitelisted named key or literal text.
		var seqKeys []string
		for _, s := range body.Seq {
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
		release, ok := holdForPlanKeys(w, name, pane,
			slices.ContainsFunc(seqKeys, func(k string) bool { return k == "" || k == "Enter" }),
			slices.ContainsFunc(seqKeys, func(k string) bool { return k == "" || k == "Enter" || k == "Escape" }))
		if !ok {
			return
		}
		defer release()
		send := beginSend(name)
		defer send.done()
		submitsNothing := emptyEnter(send, pane, seqKeys)
		submit := &submitMark{name: name, submitsNothing: submitsNothing}
		defer submit.release()
		if len(seqKeys) != 1 || seqKeys[0] != "Enter" {
			noteUnsent(name)
		}
		for i, s := range body.Seq {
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
				noteUnsent(name)
				if submit.started() {
					markSessionWorking(name) // as for keys above
				}
				httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", string(out))
				return
			}
			submit.sent(s.K)
			if i < len(body.Seq)-1 {
				keyGapPause(namedKeyGap) // let the TUI re-render between steps
			}
		}
		if submit.started() { // a submit (answering the question) starts a turn
			markSessionWorking(name)
			if seqKeys[len(seqKeys)-1] == "Enter" {
				send.submitted()
			}
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"sent": name})
		return
	}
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
		return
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
			return
		}
		log.Printf("input: %s's pane was on the agents view; returned it to the main conversation", name)
	}
	// Take the delivery-confirmation baseline BEFORE typing (only when confirm is set). A
	// session whose meta cannot be read is unverifiable and passes with the old semantics.
	var confirmMeta session.Meta
	var confirmBase deliverySnapshot
	if body.Confirm {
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
		return
	}
	// Record the mirror badge's origin BEFORE typing (see recordInjection's comment). After
	// delivery, a poll landing in the gap between the user row appearing in the transcript
	// and the record being written pins that turn on the user's screen with no origin. peer
	// always goes through delivery confirmation, so that gap is guaranteed to open — which
	// makes this the only correct position.
	if src := badgeOriginOf(body.PeerFrom, body.ReportTo, body.Source); src != "" {
		recordInjection(name, body.Prompt, src)
		if body.PeerFrom == "" { // peer was already recorded above, before the envelope wrap
			recordFleetGraphInstruct(name, src, body.ReportTo, "", body.Prompt)
		}
	}
	// workingRev names the optimistic "working" this send wrote, the one write an unconfirmed
	// delivery may take back: a record read back afterwards could already be a hook's.
	byMember := !inputCarriesOrigin(body.Source, body.PeerFrom, body.PeerIntent, body.ReportTo, body.ScheduleID, body.ScheduleSlot, body.ScheduleDelivery != nil)
	sent, ok := submitPromptTUI(r.Context(), lease, w, name, pane, body.Prompt, false, byMember)
	if !ok {
		return
	}
	rememberCodexTUIMode(name, body.Prompt, nil)
	held, heldReason := false, ""
	if cursorTUI {
		// cursor's JSONL gets the user row only once the server takes the turn, seconds after the
		// Enter, so what is caught here is a prompt the TUI hands back at submit.
		held, heldReason = confirmCursorSubmit(confirmMeta, body.Prompt)
	} else if body.Confirm && confirmMeta.Name != "" {
		var err error
		if held, err = confirmPromptDelivery(confirmMeta, pane, body.Prompt, confirmBase, sent.plan); err != nil {
			withdrawOptimisticWorking(confirmMeta, confirmBase, sent.workingRev)
			var refused *sendRefused
			if errors.As(err, &refused) {
				writeSendRefusal(w, refused, confirmMeta.Kind)
				return
			}
			// Never dress an unconfirmed delivery up as success: the caller (the CP
			// scheduler / the operator MCP) records and notifies it as an error instead
			// of manufacturing a false "fired" (docs/log/38, delivery confirmation).
			httpx.WriteErr(w, http.StatusBadGateway, "delivery_unconfirmed", err.Error())
			return
		}
		if _, err := confirmSourceSubmit(r.Context(), confirmMeta, sent); err != nil {
			httpx.WriteErr(w, http.StatusBadGateway, "delivery_unconfirmed", err.Error())
			return
		}
	}
	// For the usage-limit auto-resume, the truth source for "resumed" is this point — where
	// delivery was confirmed — not the scheduled time. Deduplication and matching the
	// internal prompt are rate_limit_resume.go's job.
	notifyRateLimitResumeDelivered(name, body.Prompt, body.Source, body.ScheduleID, time.Now())
	// Each delivered instruction ADDS one ledger row (docs/log/51 Phase 2 — one instruction
	// = one report; it appends rather than overwrites, so a queued injection does not
	// clobber the instruction before it). Carrying report_to (operator / scheduler) is
	// itself remembered as the origin the mirror badges the user turn with (docs/log/30 ②
	// / docs/log/38, badges).
	switch {
	case body.PeerFrom != "":
		// peer never goes on the ledger (non-interference with arming — ADR 0041
		// decision 4). The only thing remembered is the mirror badge's origin, already
		// done before delivery. It is not mirrored to Discord either: that mirror exists
		// to reflect input a USER typed in the Console into the thread, and peer is not
		// that.
	case body.ReportTo != "" || delivery != nil:
		chatx.AddScheduledInstruction(name, body.ReportTo, injectionSource(body.Source), delivery, false)
	case body.Source == TurnSourceMCP:
		// An assistant's message over /mcp: not mirrored to Discord (that mirror reflects what
		// the member typed) and not on the ledger (no report_to). Badge origin already recorded.
	case scheduleInjectionSource(body.Source) != "":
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
		mirrorUserInputAsync(name, body.Prompt)
		// The fleet graph's own arrow for the same fact: a person, not a badge-carrying
		// injection, steered this session (ActorId "user", ADR 0096 decision 4). Skipped
		// for a keys/seq-only request, which carries no prompt text to show.
		if p := strings.TrimSpace(body.Prompt); p != "" {
			fleetgraph.RecordInstruct("user", name, "", p)
		}
	}
	resp := map[string]any{"sent": name}
	if held {
		// Same key and meaning as the managed path below: claude has only queued the prompt
		// behind a running turn (in memory, lost on a pane kill), so the sender must not
		// read this as "started a turn".
		resp["held"] = true
		if heldReason != "" {
			// A cursor prompt the TUI refused is not queued behind a turn: it sits in the
			// composer and nothing will run it. The sender has to hear why.
			resp["held_reason"] = heldReason
		}
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// inputMirrors counts the detached Discord/Slack mirror goroutines. In production nobody
// waits on them (fire-and-forget is correct — a slow mirror must not delay the input
// response), but a TEST that does not wait touches the real environment: the mirror reads
// the credential store via secrets.Load(), so running after `t.Setenv("HOME")` has been
// restored opens the user's real `~/.config/agent-fleet` and leaves a `secrets.enc.lock`
// behind (measured). With a bridge configured, a test's input can even be mirrored into a
// real thread. Register the waiter AFTER withTempHome's t.Setenv, since Cleanup is LIFO.
var inputMirrors sync.WaitGroup

// WaitInputMirrors blocks until every in-flight input mirror has finished (test-only).
func WaitInputMirrors() { inputMirrors.Wait() }

// Bounds on the detached mirrors. A mirror is a best-effort echo of what the user typed, so
// when it cannot run promptly it is dropped, never queued behind the input path: blocking
// the caller adds latency before the user's keystroke echoes, and an unbounded queue only
// moves the goroutine pile elsewhere. Both are vars so tests can shrink them.
var (
	// maxInputMirrors caps the mirrors in flight. Each one is one credential-store read plus a
	// few chat HTTP calls (10 s each), so a healthy fleet never has more than a handful.
	maxInputMirrors = 16
	// inputMirrorLockWait bounds the wait on the credential store's mutex / flock, the only
	// step with no timeout of its own.
	inputMirrorLockWait = 15 * time.Second

	inputMirrorMu        sync.Mutex
	inputMirrorsInFlight int
)

// mirrorUserInputAsync starts a detached mirror unless maxInputMirrors are already in flight,
// in which case it drops this one with a log line. The slot and the WaitGroup entry are
// released by the same deferred call, so no exit path leaks either.
func mirrorUserInputAsync(name, prompt string) {
	if !acquireInputMirrorSlot() {
		log.Printf("input mirror for %s dropped: %d mirrors already in flight", name, maxInputMirrors)
		return
	}
	inputMirrors.Add(1)
	go func() {
		defer inputMirrors.Done()
		defer releaseInputMirrorSlot()
		ctx, cancel := context.WithTimeout(context.Background(), inputMirrorLockWait)
		defer cancel()
		bridge.MirrorUserInputContext(ctx, name, prompt)
	}()
}

func acquireInputMirrorSlot() bool {
	inputMirrorMu.Lock()
	defer inputMirrorMu.Unlock()
	if inputMirrorsInFlight >= maxInputMirrors {
		return false
	}
	inputMirrorsInFlight++
	return true
}

func releaseInputMirrorSlot() {
	inputMirrorMu.Lock()
	inputMirrorsInFlight--
	inputMirrorMu.Unlock()
}

// initialDeliveries counts the detached when_ready deliveries (deliverInitialPrompt). Like
// inputMirrors, production never waits; a test must, because delivery writes the session's
// status under HOME (markSessionWorking, settleInitialPrompt) after the tmux traffic a test
// can observe has already finished.
var initialDeliveries sync.WaitGroup

// WaitInitialDeliveries blocks until every detached when_ready delivery has finished (test-only).
func WaitInitialDeliveries() { initialDeliveries.Wait() }

func deliverInitialPromptAsync(name, prompt string, raised initialRaise) {
	run := initialInputOrder.enqueue(name,
		func() { deliverInitialPrompt(name, prompt, raised) },
		func() {
			log.Printf("initial prompt NOT typed for %s: an earlier input to it never finished", name)
			settleInitialPrompt(name, raised, session.InitialPromptFailed)
		})
	initialDeliveries.Add(1)
	go func() {
		defer initialDeliveries.Done()
		run()
	}()
}

// writeStoppedInput answers an input to a Terminal session with no tmux session: not_running, or
// session_retired when the Control Plane's auto-run stopped it, so the Console can say "start the
// session first" instead of a bare not-running.
func writeStoppedInput(w http.ResponseWriter, m session.Meta, ok bool) {
	if ok && m.DriverKind() != session.DriverManaged && isRetired(m) {
		httpx.WriteErr(w, http.StatusConflict, "session_retired", errSessionRetired.Error())
		return
	}
	httpx.WriteErr(w, http.StatusConflict, "not_running", "session is not running; start it first")
}

// writePeerErr maps a peer rejection (session_peer.go) onto its HTTP status. 4xx across
// the board: every one of them is "the caller may not send this", not a server fault.
// The rate/duplicate pair gets 429 so a sender can tell "slow down" from "malformed".
func writePeerErr(w http.ResponseWriter, err error) {
	rej, ok := err.(*peerRejection)
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "peer_rejected", err.Error())
		return
	}
	status := http.StatusBadRequest
	switch rej.Code {
	case "peer_rate_limited", "peer_duplicate", "peer_queue_full", "peek_rate_limited":
		status = http.StatusTooManyRequests
	case "peer_from_forbidden", "peer_target_forbidden", "peek_disabled", "peek_from_forbidden", "peek_target_forbidden":
		status = http.StatusForbidden
	case "peer_from_unknown", "peer_target_unknown", "peek_from_unknown", "peek_target_unknown":
		status = http.StatusNotFound
	case "peek_target_auth":
		status = http.StatusConflict
	}
	httpx.WriteErr(w, status, rej.Code, rej.Msg)
}

// handleManagedInputPrompt is /input's {prompt} counterpart to handleManagedTurn's
// start op (session_turn.go) — same ThreadHandle.Send delivery, but keeps /input's
// report_to contract (addInstruction / recordOperatorInjection) that /turn doesn't
// carry, so send_to_session's docs/log/30 auto-report keeps working for managed sessions.
func handleManagedInputPrompt(lease *lifegate.Lease, w http.ResponseWriter, meta session.Meta, prompt string, attachments []string, clientMessageID, reportTo, source, peerFrom string, sched agents.ScheduleRef, delivery *chatx.ScheduleDelivery, deliberate bool) {
	if err := lease.Check(meta.Name); err != nil {
		writeGateErr(w, err)
		return
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" && len(attachments) == 0 {
		httpx.WriteErr(w, http.StatusBadRequest, "empty_prompt", "prompt, keys or seq is required")
		return
	}
	if st := promptBlocker(meta.Name); st != "" {
		writeBlockedErr(w, st, meta.Kind)
		return
	}
	d, ok := driverOf(meta)
	if !ok {
		httpx.WriteErr(w, http.StatusNotImplemented, "driver_unavailable",
			msgDriverUnavailable)
		return
	}
	// A deliberate origin starts a retired session (resumeManagedAs); an automatic one is refused.
	h, err := resumeManagedAs(d, meta, true, deliberate)
	if err != nil {
		writeRuntimeErr(w, err)
		return
	}
	// Same reason as the TUI path: record the origin before sending (see recordInjection).
	// For managed, the user turn is already in the store when Send returns, so recording
	// afterwards opens the same gap as the tmux path — merely a shorter one.
	if src := badgeOriginOf(peerFrom, reportTo, source); src != "" {
		recordInjection(meta.Name, prompt, src)
		if peerFrom == "" { // peer was already recorded in the {prompt} handler above
			recordFleetGraphInstruct(meta.Name, src, reportTo, "", prompt)
		}
	}
	// The origin is what the stop rules read (ADR 0105): only member input ends a stop episode,
	// and a discard lists the rest by origin rather than putting it back in the input box.
	in := agents.TurnInput{Prompt: prompt, Attachments: attachments, ClientMessageID: clientMessageID,
		Origin: turnOrigin(badgeOriginOf(peerFrom, reportTo, source), peerFrom), Schedule: sched}
	// The ledger row is raised BEFORE the send, marked sending, and the prompt carries its id
	// (#1257): the queue may hold the prompt behind a turn and drop it, during the send or
	// long after, and the drop names the row. The send's outcome settles the sending mark.
	if peerFrom == "" && (reportTo != "" || delivery != nil) {
		in.Instr = chatx.AddScheduledInstruction(meta.Name, reportTo, injectionSource(source), delivery, true)
	}
	queued := false
	if qs, ok := h.(agents.QueueingSender); ok {
		queued, err = qs.SendQueued(in)
	} else {
		err = h.Send(in)
	}
	if err != nil {
		chatx.WithdrawInstruction(meta.Name, in.Instr)
		if errors.Is(err, agents.ErrQuestionPending) {
			httpx.WriteErr(w, http.StatusConflict, "question_pending",
				"a question is awaiting an answer; answer it via the question card, not free text")
			return
		}
		writeRuntimeErr(w, err)
		return
	}
	chatx.MarkInstrSent(meta.Name, in.Instr)
	acceptedTurns.Add(meta.Name, clientMessageID)
	markSessionWorking(meta.Name)
	cancelStopArmOnNewPrompt(meta.Name) // new work supersedes a stop-after-turn arm (docs/log/85)
	// The usage-limit auto-resume's "resumed" notice, same as the TUI path above: Send having
	// returned means the app-server took the turn, which is this driver's delivery proof (the
	// user turn is already in the store). Without this the codex resume would land silently
	// and only the TUI kinds would report one (docs/log/47 §4-12).
	notifyRateLimitResumeDelivered(meta.Name, prompt, source, sched.ID, time.Now())
	// Peer (ADR 0041 decision 4), report_to / schedule (ledger raised above) and MCP input
	// are not the member's own typing: no Discord mirror, no "user" arrow.
	if typedByMember(peerFrom, reportTo, source, delivery != nil) && prompt != "" {
		mirrorUserInputAsync(meta.Name, prompt) // docs/log/37 Fix ②: Console-input mirror
		fleetgraph.RecordInstruct("user", meta.Name, "", prompt)
	}
	// held: the prompt waits behind the running turn and nobody has read it yet. The managed
	// path has no delivery confirmation to block on, so this is the only way a caller that is
	// not watching (send_to_peer_session) can tell "started a turn" from "held". Not named
	// "queued": this endpoint's when_ready answer already uses that key, for a session name.
	resp := map[string]any{"sent": meta.Name}
	if queued {
		resp["held"] = true
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// typedSend is what an optimistic send left behind: the revision of its "working" write, so
// /input can withdraw it, and the turn mark taken before the keys went in, so a confirm send can
// look for this input. Both are empty for a slash command and for claude's observed submit.
type typedSend struct {
	workingRev string
	turn       turnMarkBaseline
	// prompt is what was pasted and at the clock just before it, for confirmSourceSubmit. Set
	// only for a prompt that starts a turn: a slash command leaves nothing to confirm.
	prompt string
	at     time.Time
	// plan is the plan presentation the send's dialog check passed (pendingPlanOf), for the look
	// of a retype (confirmPromptDelivery).
	plan string
}

// submitPromptTUI shares the Terminal guards between /input and /turn. byMember: the member typed
// the prompt, so it may go in as the answer to a question that waits without a dialog.
func submitPromptTUI(ctx context.Context, lease *lifegate.Lease, w http.ResponseWriter, name, pane, prompt string, confirmSubmit, byMember bool) (sent typedSend, ok bool) {
	if err := lease.Check(name); err != nil {
		writeGateErr(w, err)
		return typedSend{}, false
	}
	// The boot wait comes first, outside the composer lock and before every guard: a stop and
	// other sends must not queue behind it, and what it outlasts has to be read again.
	meta, metaOK := session.ReadMeta(name)
	stops := stopCount(name)
	gated := metaOK && gatesOnBoot(meta.Kind)
	boot := &bootWatch{name: name, pane: pane, kind: meta.Kind}
	if gated {
		boot.wait(ctx)
		if err := boot.refusal(ctx, stops); err != nil {
			writeSendRefusal(w, err, meta.Kind)
			return typedSend{}, false
		}
		if err := lease.Check(name); err != nil {
			writeGateErr(w, err)
			return typedSend{}, false
		}
	}
	unlock, err := lockComposer(name, pane, true)
	switch {
	case errors.Is(err, errInjectStopInProgress):
		httpx.WriteErr(w, http.StatusConflict, "stop_in_progress",
			"停止をまだ送っている途中です。少し待ってから送り直してください / "+
				"a stop is still being delivered to this session; send again in a moment")
		return typedSend{}, false
	case errors.Is(err, errInjectPromptInBox):
		httpx.WriteErr(w, http.StatusConflict, "stopped_prompt_in_box",
			"止めたメッセージが端末の入力欄に残っています。端末で消してから送り直してください / "+
				"the stopped message is still in the terminal's input box; clear it there and send again")
		return typedSend{}, false
	}
	defer unlock()
	// While ANY interaction is pending (question / plan approval / permission), the TUI
	// is showing a modal that swallows typed text and lets the trailing Enter confirm
	// its highlighted row — a wrong answer, a silent plan approval, or a silent allow.
	// Reject it for every prompt sender (Console composer, SendSelectionModal, memo /
	// scheduler injections, MCP drive tools); decisions must go through {keys}/{seq}
	// (tui), /plan-respond (plan) or /respond (managed). See promptBlocker.
	// A send that waited reads it in lastLook instead, bounded: unbounded here, under the lock, it
	// would keep a stop out.
	// The plan pending as the look starts, and again after it when there was none: a /messages
	// poll can sweep the plan this look passes before a read after it (dialogBeforeEnter).
	plan := pendingPlanOf(name)
	st := ""
	if !boot.waited {
		st = guardBlocker(name)
	}
	if st == "" && connectorSignInOnPane(meta.Kind, pane) {
		st = claude.ConnectorSignInState
	}
	if plan == "" {
		plan = pendingPlanOf(name)
	}
	if st != "" {
		blockedKind := ""
		if bm, ok := session.ReadMeta(name); ok {
			blockedKind = bm.Kind
		}
		writeBlockedErr(w, st, blockedKind)
		return typedSend{}, false
	}
	if !byMember && holdsAutomaticText(name) {
		writeSendRefusal(w, errPaneAsksMember, meta.Kind)
		return typedSend{}, false
	}
	marks := &promptMarks{name: name, prompt: prompt}
	defer marks.release() // after the working mark is written
	if confirmSubmit {
		meta, ok := session.ReadMeta(name)
		if !ok {
			httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session")
			return typedSend{}, false
		}
		if observe := normalizedTerminalTraits(meta.Kind).ObserveSubmit; observe != nil {
			marks.take()
			return typedSend{}, submitObservedClaudePrompt(ctx, w, meta, pane, prompt, plan, observe)
		}
	}
	// Use the same type-and-submit primitive as server-side initial prompts. In
	// particular, Codex/OpenCode need bracketed paste so a long prompt's trailing Enter
	// is not swallowed while their input widget is still consuming the paste.
	// The turn identity's baseline is taken BEFORE the input reaches the CLI: a turn that ends
	// before markSessionWorking runs would otherwise end before the mark and read as stale.
	pre := captureSenderTurnMark(name)
	at := time.Now()
	var guard func() error
	if gated {
		// The last look, at the pane the keys go to. A boot that outlasted the wait is refused
		// here: typed into, it would lose the prompt and leave the session "working". It reads the
		// pending dialog again, so it takes the plan again as the look above does.
		guard = func() error {
			p := pendingPlanOf(name)
			if err := boot.lastLook(ctx, stops); err != nil {
				return err
			}
			if p == "" {
				p = pendingPlanOf(name)
			}
			plan = p
			return nil
		}
	}
	bootGuard := guard
	guard = func() error { // the question can open during any wait above
		if bootGuard != nil {
			if err := bootGuard(); err != nil {
				return err
			}
		}
		if !byMember && holdsAutomaticText(name) {
			return errPaneAsksMember
		}
		return nil
	}
	teamsx.CloseRun(name)
	if err := typeLineAndSubmitGuarded(marks, pane, lastLookThen(guard, marks.take), func() error { return beforeEnter(name, pane, plan, byMember) }); err != nil {
		var refused *sendRefused
		if errors.As(err, &refused) {
			writeSendRefusal(w, refused, meta.Kind)
			return typedSend{}, false
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", err.Error())
		return typedSend{}, false
	}
	// A slash command (/plan, /model, …) isn't a turn — don't optimistically mark the
	// session working, or codex sticks on "in progress" (no Stop hook fires to clear it).
	// Real prompts still mark working so the chip reacts before the agent's own hook.
	if marks.startsTurn() {
		sent = typedSend{workingRev: markSessionWorkingFrom(name, pre), turn: pre, prompt: shapedPrompt(name, prompt), at: at, plan: plan}
		// The same predicate decides that a stop-after-turn arm is superseded (docs/log/85):
		// what releases the arm is new WORK arriving, and a slash command starts none.
		cancelStopArmOnNewPrompt(name)
	}
	marks.submitted()
	return sent, true
}

// lockComposer takes the Terminal pane for a send and runs the composer guards every typed send
// shares (/input, /turn and injectSessionPrompt). A stop still taking a restored prompt back out
// of the input box (reclaimInterruptedPrompt) would get the text typed in after it, and a box a
// stop left holding text would take it as a suffix: the two would run as one prompt (issue
// #3290). The lock is held through the typing, so a stop cannot start between the guards and the
// Enter either. On success the caller must call unlock; on an error nothing was typed. erase is
// lateRestoredBlocks': true only for a send the member typed at the Console. The wait can outlast
// any state the caller read before it, so the caller reads it again once this returns.
func lockComposer(name, pane string, erase bool) (unlock func(), err error) {
	unlock, err = lockSend(name)
	if err != nil {
		return nil, err
	}
	if composerBlocks(name, pane, erase) {
		unlock()
		return nil, errInjectPromptInBox
	}
	return unlock, nil
}

// lockSend is lockComposer's lock alone, for a send that reads the box later (injectSessionPrompt).
func lockSend(name string) (unlock func(), err error) {
	unlock, locked := lockTerminal(name, sendLockWait)
	if !locked {
		return nil, errInjectStopInProgress
	}
	return unlock, nil
}

// composerBlocks reports that the input box holds text a stop left there (lockComposer's guards).
// A look that reads the box empty lifts the marks at once; a send that cannot erase uses
// composerCheck instead.
func composerBlocks(name, pane string, erase bool) bool {
	return strandedPromptBlocks(name, pane) || lateRestoredBlocks(name, pane, erase) || unprovenBoxBlocks(name, pane)
}

// composerCheck is composerBlocks for a send that cannot erase, with the marks an empty look would
// lift handed back as lift (never nil) instead of lifted. Such a send reads the box once, right
// before its text goes out, still under the lock: a stopped prompt can come back into the box
// while the paste buffer loads. A send that is then refused for another reason (a dialog, a
// stop-after-turn arm) or fails with nothing typed must leave the marks in place, since the
// prompt can still come back after this look and the next send has to see it. A refused look
// lifts nothing.
func composerCheck(name, pane string) (blocks bool, lift func()) {
	blocks, liftStranded := strandedPromptCheck(name, pane)
	if blocks || lateRestoredBlocks(name, pane, false) {
		return true, noLift
	}
	blocks, liftUnproven := unprovenBoxCheck(name, pane)
	if blocks {
		return true, noLift
	}
	return false, func() { liftStranded(); liftUnproven() }
}

// sendWaitsForComposer reports that kind's boot screen eats a Terminal send
// (agents.PaneModeReader.SendWaitsForComposer).
func sendWaitsForComposer(kind string) bool {
	r, ok := paneModeReader(kind)
	return ok && r.SendWaitsForComposer()
}

// slashCmdRe matches a single-token slash command like "/plan" or "/model foo" (but not a
// path such as /home/dev/x, which has a second slash).
var slashCmdRe = regexp.MustCompile(`^/[A-Za-z][\w-]*(\s|$)`)

// rememberCodexTUIMode persists mirror-driven TUI mode changes. Codex 0.145.0
// removed the "Plan mode" label from the composer footer, so pane scraping can
// still prove readiness but cannot distinguish Default from Plan. The mirror owns
// these two inputs (/plan to enter, BTab to leave/toggle), making meta the reliable
// desired-next-turn state. A user toggling directly in the terminal remains
// invisible on 0.145+ because the upstream TUI exposes no textual state signal.
func rememberCodexTUIMode(name, prompt string, keys []string) {
	enter := strings.TrimSpace(prompt) == "/plan"
	toggle := len(keys) == 1 && keys[0] == "BTab"
	if !enter && !toggle {
		return
	}
	// The toggle reads the mode it flips under the lock, and the write sets only Mode: a meta
	// read before it and written back whole would roll back a lock set meanwhile (issue #950).
	UpdateSessionMeta(name, func(meta *session.Meta) bool {
		if !terminalTraits(meta.Kind).RemembersMode || meta.DriverKind() == session.DriverManaged {
			return false
		}
		mode := "plan"
		if !enter && meta.Mode == "plan" { // a BTab toggles; /plan always enters
			mode = "normal"
		}
		if meta.Mode == mode {
			return false
		}
		meta.Mode = mode
		return true
	})
}

// typeLineAndSubmit types a literal line into the session's pane and submits it —
// the same type-then-Enter primitive as HandleSessionInput's {prompt} path, but
// as a plain Go call (no HTTP round trip) for server-side orchestration (e.g.
// disconnectRemoteControl's /remote-control, deliverInitialPrompt's launch task).
func typeLineAndSubmit(name, pane, text string) error {
	return typeLineAndSubmitGuarded(&promptMarks{name: name, prompt: text}, pane, nil, nil)
}

// submitPause is typeLineAndSubmitGuarded's wait between the text and the Enter. A test seam: a
// dialog can be opened inside it.
var submitPause = time.Sleep

// typeLineAndSubmitGuarded is typeLineAndSubmit with typePromptText's guard: the last look before
// the text goes out, after every wait on the way there. marks names the send and its text, and is
// told whether that text goes in behind a draft (promptMarks.startsTurn). A kind with an
// agents.SubmitGate is asked here too, and a prompt its CLI kept in the composer comes back as
// errPromptNotTyped: nothing was submitted, and a retry cannot duplicate the text, which the next
// look refuses on (sign-in) or which was erased (errSubmitHeld, errSubmitStopped). errSubmitLeft
// comes without errPromptNotTyped: the text goes out with the next Enter.
//
// beforeEnter, when set, runs after the text went in and immediately before the Enter (a send
// whose guard refuses on a pending dialog passes dialogBeforeEnter). Its error skips the Enter and
// is returned as it is, without errPromptNotTyped: the text may be in the composer.
func typeLineAndSubmitGuarded(marks *promptMarks, pane string, guard, beforeEnter func() error) error {
	name, text := marks.name, marks.prompt
	kind := promptKind(name)
	gate, gated := submitGate(kind)
	var look submitLook
	var mark uint64
	looks := func() error {
		// Ahead of the caller's guard, whose own checks have to stay the last ones.
		if gated {
			mark = stopMark(name) // before any read of the pane, which a stop can come in on
		}
		marks.lookAtBox(pane)
		if gated {
			var err error
			if look, err = lookBeforeSubmit(gate, pane, marks.startsTurn()); err != nil {
				return err
			}
		}
		if guard == nil {
			return nil
		}
		return guard()
	}
	if err := typePromptText(name, pane, text, looks); err != nil {
		return err
	}
	delay := inputSubmitDelay(name)
	if m, ok := session.ReadMeta(name); ok && pasteNeeded(m.Kind, text) && os.Getenv("AGENT_INPUT_SUBMIT_DELAY_MS") == "" {
		// The paste path waits the 200 ms the other paste kinds get, not claude's 20 ms
		// (a guess at what the composer needs; unverified live).
		delay = 200 * time.Millisecond
	}
	submitPause(delay)
	// After the wait, which is where a dialog has the most time to open unseen.
	if beforeEnter != nil {
		if err := beforeEnter(); err != nil {
			return err
		}
	} else if connectorSignInOnPane(kind, pane) {
		return enterBehindDialog(name, claude.ConnectorSignInState)
	}
	// A stop asked since before the text went in is meant for whatever this send would start: the
	// Enter is held back, and the text taken out of the box when that is certain.
	if gated && stopAsked(name, mark) {
		return holdEnterForStop(gate, name, pane, shapedPrompt(name, text), look)
	}
	// Remembered before the Enter, not after: a stop that lands right after the Enter (the
	// initial prompt and retries do not hold the terminal lock) must find the entry to consume,
	// or it reclaims nothing and the entry stored afterwards would outlive the stop. A stop that
	// lands before the Enter sees a draft in the box and takes nothing. A slash command starts no
	// turn and must not replace the prompt a stop could interrupt (issue #3345).
	var mine *submittedPrompt
	if marks.startsTurn() {
		if m, ok := session.ReadMeta(name); ok && restoresInterruptedPrompt(m.Kind) {
			// The stopped prompt comes back into the box as it was typed, so remember that form.
			sp := rememberSubmitted(name, pane, shapedPrompt(name, text))
			mine = &sp
		}
	}
	if out, err := tmuxx.CombinedOutput("send-keys", "-t", pane, "Enter"); err != nil {
		if mine != nil {
			forgetSubmitted(name, *mine)
		}
		return enterErr(err, out)
	}
	// A slash command is copilot's own and starts no turn: nothing to watch.
	if !gated || !marks.startsTurn() {
		return nil
	}
	typed := shapedPrompt(name, text)
	entered := time.Now()
	result, held := watchSubmit(gate, name, pane, typed, look, mark)
	if result == submitWent {
		return nil
	}
	err := unsubmitted(gate, name, pane, typed, entered, result, held)
	if err != nil && mine != nil {
		forgetSubmitted(name, *mine)
	}
	return err
}

// heldInBox is errSubmitLeft for a prompt the CLI is still holding while it starts up, which no
// single key press can erase (several lines): draft is what the composer shows. Its text is still
// there, and only the launch prompt, which nobody sends again, presses Enter on it later
// (resubmitHeld).
type heldInBox struct{ draft string }

func (*heldInBox) Error() string { return errSubmitLeft.Error() }
func (*heldInBox) Unwrap() error { return errSubmitLeft }

// unsubmitted is how a send ends whose watch did not see the prompt taken (result is not
// submitWent): nil when erasing it showed a turn running after all.
func unsubmitted(gate agents.SubmitGate, name, pane, typed string, entered time.Time, result submitResult, held string) error {
	erased := false
	if result == submitHeld || result == submitAbandoned {
		var taken bool
		if erased, taken = eraseComposer(gate, pane, typed, held, eraseBy(entered)); taken {
			return nil
		}
	}
	switch {
	case result == submitStuck:
		return fmt.Errorf("%w: %w", errPromptNotTyped, gateRefusal(gate))
	case result == submitStuckHeld:
		log.Printf("send to %s: the held prompt stays in the composer: the model load failed", name)
		return fmt.Errorf("%w: %w", errSubmitLeftModelFailed, errSubmitLeft)
	case !erased:
		log.Printf("send to %s: the unsubmitted prompt may still be in the composer", name)
		if result == submitHeld && gate.EraseKeys(typed, held) == nil {
			return &heldInBox{draft: held}
		}
		return errSubmitLeft
	case result == submitAbandoned:
		return fmt.Errorf("%w: %w", errPromptNotTyped, errSubmitStopped)
	}
	return fmt.Errorf("%w: %w", errPromptNotTyped, errSubmitHeld)
}

// holdEnterForStop ends a gated send whose stop was asked between its paste and its Enter. Nothing
// was submitted: the text is erased when it is certainly this send's alone (the box was empty
// before, and it shows the text unchanged), and then a retry cannot run it twice
// (errPromptNotTyped, errSubmitStopped); otherwise it stays in the box, as errSubmitLeft says.
func holdEnterForStop(g agents.SubmitGate, name, pane, typed string, look submitLook) error {
	if look.emptyBox && eraseUnsent(g, pane, typed, time.Now().Add(eraseBudget)) {
		return fmt.Errorf("%w: %w", errPromptNotTyped, errSubmitStopped)
	}
	log.Printf("send to %s: stopped before its Enter; the prompt may still be in the composer", name)
	return errSubmitLeft
}

// pasteNeeded reports whether kind's composer takes this prompt as a bracketed paste
// (agents.PromptPaste). The lookup is exact: an unregistered kind or an alternate spelling gets
// literal keys.
func pasteNeeded(kind, text string) bool {
	a, _ := RegisteredAgent(kind)
	p, ok := a.(agents.PromptPaste)
	return ok && p.PasteNeeded(text)
}

// promptKind is the kind typePromptText types for: the session's, claude when its meta is
// unreadable.
func promptKind(name string) string {
	if meta, ok := session.ReadMeta(name); ok {
		return meta.Kind
	}
	return session.KindClaude
}

// shapedPrompt is the text typePromptText actually types into name's pane (the kind's
// ShapePrompt: for claude, held bidi controls removed and image paths quoted, so its paste
// handler neither holds the submit nor turns the paths into [Image #N]). Whatever is later
// compared with the composer or the transcript has to be this form.
func shapedPrompt(name, text string) string {
	if shape := terminalTraits(promptKind(name)).ShapePrompt; shape != nil {
		return shape(text)
	}
	return text
}

// typePromptText puts text in an agent's composer. Codex and OpenCode treat a fast
// stream of literal key events as an in-progress paste and may consume a following
// Enter as part of that paste. tmux paste-buffer -p uses the terminal's bracketed-paste
// protocol, which gives the TUI an explicit end-of-paste marker before Enter arrives.
// Which kinds paste, and for which texts, is agents.PromptPaste; the rest get literal keys.
// errPromptNotTyped marks a typeLineAndSubmit failure after which nothing reached the session: the
// paste buffer did not load, the guard refused (the guard's error is wrapped too), tmux never ran
// or answered that the pane is gone for the text, or the pane was gone for the Enter. A caller may
// retry it without risking a second copy.
var errPromptNotTyped = errors.New("the prompt was not typed")

// tmuxNeverRan reports that the tmux client was not started at all (tmuxx.ErrNotStarted): the
// binary was not found, fork/exec failed, or its pipes could not be made.
func tmuxNeverRan(err error) bool {
	return errors.Is(err, tmuxx.ErrNotStarted)
}

// tmuxPaneGone reports that tmux answered that the pane, its session or its server is not there.
// A timeout may have run the call, so it never counts, whatever the output says.
func tmuxPaneGone(err error, out []byte) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	msg := string(out)
	return strings.Contains(msg, "can't find pane") || tmuxx.SaysAbsent(msg)
}

// textErr wraps a failed tmux call that would have typed the text: errPromptNotTyped when it ran
// nothing (never started, or no pane to type into), the plain failure otherwise.
func textErr(err error, out []byte) error {
	if tmuxNeverRan(err) || tmuxPaneGone(err, out) {
		return fmt.Errorf("%w: %w: %s", errPromptNotTyped, err, out)
	}
	return fmt.Errorf("%w: %s", err, out)
}

// enterErr wraps a failed Enter. Only a pane that is gone took the typed text with it; an Enter
// that never started leaves the text in a live box, and a retry would type a second copy after it.
func enterErr(err error, out []byte) error {
	if !tmuxNeverRan(err) && tmuxPaneGone(err, out) {
		return fmt.Errorf("%w: %w: %s", errPromptNotTyped, err, out)
	}
	return fmt.Errorf("%w: %s", err, out)
}

// guard, when set, runs immediately before the text reaches the pane (after the paste buffer
// loaded): an error from it refuses the send with nothing typed, wrapped in errPromptNotTyped.
func typePromptText(name, pane, text string, guard func() error) error {
	kind := promptKind(name)
	t := terminalTraits(kind)
	text = shapedPrompt(name, text)
	runGuard := func() error {
		if guard == nil {
			return nil
		}
		if err := guard(); err != nil {
			return fmt.Errorf("%w: %w", errPromptNotTyped, err)
		}
		return nil
	}
	if !pasteNeeded(kind, text) {
		if err := runGuard(); err != nil {
			return err
		}
		if out, err := tmuxx.CombinedOutput("send-keys", "-t", pane, "-l", "--", text); err != nil {
			return textErr(err, out)
		}
		return nil
	}

	if t.PasteLF {
		// tmux turns each LF of a paste into CR, so a CRLF arrives as CR CR and claude reads two
		// line breaks (measured on a raw tty: "a\r\nb" → ESC[200~a\r\rb). Send one LF per break.
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	buffer := fmt.Sprintf("af-prompt-%s-%d", name, time.Now().UnixNano())
	if out, err := tmuxx.CombinedOutputStdin(text, "load-buffer", "-b", buffer, "-"); err != nil {
		// A load that timed out may still have created the buffer.
		_ = tmuxx.Run("delete-buffer", "-b", buffer)
		return fmt.Errorf("%w: %w: %s", errPromptNotTyped, err, out)
	}
	if err := runGuard(); err != nil {
		_ = tmuxx.Run("delete-buffer", "-b", buffer)
		return err
	}
	// -p enables bracketed paste when the target TUI requested it; -d removes the
	// one-shot buffer even after a successful paste.
	if out, err := tmuxx.CombinedOutput("paste-buffer", "-p", "-d", "-b", buffer, "-t", pane); err != nil {
		_ = tmuxx.Run("delete-buffer", "-b", buffer)
		return textErr(err, out)
	}
	return nil
}

// initialNudgePause is the wait between typeInitialPrompt's Enter and its nudge. A var so a test
// can have a hook report inside it.
var initialNudgePause = func() { time.Sleep(900 * time.Millisecond) }

// initialPaneTries is how many half-second polls typeInitialPrompt gives the pane to appear. A
// var for the tests.
var initialPaneTries = 60

// deliverInitialPrompt types a launch task into a freshly created session once its
// agent CLI has booted, then submits it. It is the SERVER-SIDE counterpart of the
// Console's sendPromptWhenAlive (open.ts): HandleCreateSession fires it in a goroutine
// when a create carries initial_prompt, so an orchestrator (the fleet operator / the
// create_session MCP tool) can spawn a session AND hand it the first task in a single
// call, without a live Console mirror to auto-send.
//
// Best-effort: if the session never becomes typable within the window we give up (the
// session still exists; the user can paste the task manually) — a failed hand-off must never
// wedge the created session. The give-up is logged and settles InitialPromptState failed.
func deliverInitialPrompt(name, prompt string, raised initialRaise) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return
	}
	state, observe := typeInitialPromptStage(name, prompt, raised)
	if observe == nil {
		settleInitialPrompt(name, raised, state)
		return
	}
	if raised == 0 {
		return // nothing to settle, so nothing to wait for
	}
	// The keys are in: the input order is free for the next delivery, and only the state waits for
	// the kind's source. It stays pending until then, and this delivery alone settles it, however
	// the later ones end.
	initialDeliveries.Add(1)
	go func() {
		defer initialDeliveries.Done()
		settleInitialPrompt(name, raised, observe())
	}()
}

// typeInitialPromptInPlace is typeInitialPromptStage with the source read run in place, for the
// move's delivery.
func typeInitialPromptInPlace(name, prompt string, raised initialRaise) string {
	state, observe := typeInitialPromptStage(name, prompt, raised)
	if observe != nil {
		return observe()
	}
	return state
}

// typeInitialPromptStage is deliverInitialPrompt's work, answering how it ended as an
// InitialPromptState: failed when nothing could be typed, delivered when a turn was seen to
// start, unknown when it was typed and no evidence came either way. observe is non-nil when the
// answer is still open because the kind's own source can show the prompt (initialPromptReader):
// it blocks for up to initialSourceWindow and returns the final state, and runs after the
// lifecycle lease is released so the caller can free its input order meanwhile.
func typeInitialPromptStage(name, prompt string, raised initialRaise) (state string, observe func() string) {
	state = typeInitialPromptKeys(name, prompt, raised, &observe)
	return state, observe
}

func typeInitialPromptKeys(name, prompt string, raised initialRaise, observe *func() string) string {
	// A closed session fails at once rather than after the boot waits below; the lease taken
	// before typing is what actually keeps the prompt out (ADR 0115 decision 11.1).
	if lifegate.Closed(name) {
		log.Printf("initial prompt NOT typed for %s: its input is closed by a move", name)
		return session.InitialPromptFailed
	}
	// An expired claude login makes the TUI accept the characters and start no turn, so the
	// task would be eaten and the member would learn why only from their next, refused send.
	// Settling failed instead keeps the loss visible (the same refusal promptBlocker gives).
	// An unreadable meta reads as claude, as an empty kind does (normalizedTerminalTraits); a
	// meta that failed to decode may hold a partial kind, so it is not consulted.
	authMeta, ok := session.ReadMeta(name)
	if !ok {
		authMeta = session.Meta{}
	}
	if authExpiredFor(authMeta) {
		if _, rec := authRecovererOf(authMeta.Kind); rec {
			log.Printf("initial prompt NOT typed for %s: the %s login has expired", name, authMeta.Kind)
		} else {
			log.Printf("initial prompt NOT typed for %s: the claude login has expired", name)
		}
		noteInitialPromptReason(name, raised, session.InitialPromptReasonAuthExpired, "")
		return session.InitialPromptFailed
	}
	tn := session.TmuxName(name)
	// Read before any wait, so that a stop during any of them counts (bootWatch.abandoned).
	stops := stopCount(name)
	mark := stopMark(name)
	// Wait for tmux + a resolvable pane id (the agent process is up). Cap ~30s to match
	// the Console's give-up budget, polling on the same cadence.
	var pane string
	for i := 0; i < initialPaneTries; i++ {
		if tmuxx.HasSession(tn) {
			if pane = tmuxx.SessionPaneID(tn); pane != "" {
				break
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	if pane == "" {
		log.Printf("initial prompt NOT typed for %s: no tmux pane appeared in 30s", name)
		noteInitialPromptReason(name, raised, session.InitialPromptReasonNoPane, "")
		return session.InitialPromptFailed
	}
	// Alive ≠ ready to type: text sent into the boot screen is simply eaten (verified
	// live with a cold opencode — a fixed 2.5s beat lost the prompt). Wait until the CLI
	// has actually drawn its composer, using the same readiness signal the Console's
	// launch seed uses: PaneMode reads the status/footer line that claude/codex/opencode
	// draw only once ready. Cap the wait, then fall back to the old fixed beat.
	meta, metaOK := session.ReadMeta(name)
	kind := session.KindClaude
	if metaOK {
		kind = meta.Kind
	}
	boot := &bootWatch{name: name, pane: pane, kind: kind}
	boot.launch, _, _ = tmuxx.PaneLaunch(tn)
	// A shell has no composer to wait for, and PaneMode has no case for it — so the
	// wait would spend its full 30 s finding nothing and only then type. A
	// shell also cannot eat the input the way a booting CLI does: bash has a
	// line-disciplined tty from the moment it execs, and anything typed before the
	// prompt is drawn is buffered by the terminal driver rather than dropped. So
	// wait only for the pane, which the caller already did.
	ready := kind == session.KindShell
	if !ready {
		var err error
		if ready, err = boot.awaitComposer(stops); err != nil {
			log.Printf("initial prompt NOT typed for %s: %v", name, err)
			return session.InitialPromptFailed
		}
	}
	if !ready {
		time.Sleep(2500 * time.Millisecond) // composer never detected — best-effort send anyway
	}
	// Only from here: the waits above can take minutes (a CLI install), and a move must not wait
	// behind a boot. This runs detached from whatever request started it, so it takes its own lease
	// rather than borrowing one (ADR 0115 decision 11.1).
	lease, err := lifegate.Enter(context.Background(), name)
	if err != nil {
		log.Printf("initial prompt NOT typed for %s: %v", name, err)
		return session.InitialPromptFailed
	}
	defer func() { lease.Release() }()
	var base deliverySnapshot
	if metaOK {
		base = deliveryBaseline(meta)
	}
	guard := func() error {
		if err := boot.abandoned(stops); err != nil {
			return err
		}
		if paneInstalling(kind, pane) {
			return errStillBooting
		}
		look, cancel := context.WithTimeout(context.Background(), finalLookTimeout)
		defer cancel()
		return boot.screenRefusal(look)
	}
	var sid string
	if metaOK {
		sid = session.UUID(meta.Dir, name)
	}
	var pre turnMarkBaseline
	var typedAt time.Time
	var sourceMark string // where the kind's source ended before the keys, "" for none
	var before status.SendBaseline
	// A kind with a submit gate is typed into under the terminal lock: its watch presses Enter
	// again, and another send's text must not be in the composer when it does.
	gate, gated := submitGate(kind)
	// retype is the last look of a further attempt: the launch may have ended, a dialog opened or
	// somebody started typing while it waited.
	retype := func(until time.Time) error {
		// The terminal lock and the lease are held: each read is short, and no longer than the
		// budget has left.
		within := min(lockedRead, time.Until(until))
		ctx, cancel := context.WithTimeout(context.Background(), within)
		defer cancel()
		if id, _, ok := paneLaunch(ctx, tn); !ok || id != boot.launch {
			if ctx.Err() != nil {
				return errSubmitHeld // out of time, which says nothing about the launch
			}
			return errLaunchGone
		}
		if st, read := boot.blocker(ctx); !read || st != "" {
			return errSubmitHeld
		}
		// On the same context as the two checks above: a read of its own would start a new timer
		// (at least minLook) under the terminal lock and the lifecycle lease.
		s, err := captureBootPane(ctx, pane)
		if err != nil || s == "" {
			return errSubmitHeld
		}
		if draft, read := gate.ComposerDraft(s); !read || draft != "" {
			return errSubmitHeld
		}
		// Last, after the reads above, which can take seconds.
		switch {
		case stopAsked(name, mark):
			return errSubmitStopped
		case !time.Now().Before(until):
			return errSubmitHeld
		}
		return nil
	}
	var plan string // the plan pending when the keys last went in, for the delivery retry's look
	// The marks go on with the keys and off with the working mark (beginSubmit). Not from the boot
	// waits above, and not after a try that typed nothing.
	marks := &promptMarks{name: name, prompt: prompt}
	defer marks.release()
	submit := func(again bool, until time.Time) error {
		if gated {
			unlock, err := lockSend(name)
			if err != nil {
				return fmt.Errorf("%w: %w", errPromptNotTyped, err)
			}
			defer unlock()
		}
		pre = captureInitialTurnMark(name, raised) // before delivery, see submitPromptTUI
		typedAt = time.Now()                       // before the keys, for a source read that has no mark
		sourceMark = ""
		if read := liveStateTraits(kind).InitialPromptMark; read != nil && metaOK {
			sourceMark, _ = read(meta)
		}
		// A slash command starts no turn and writes nothing to judge it by (/new just empties the
		// screen), so where the mark only serves the delivery check it is not taken: the check
		// would call a command that ran "not delivered".
		if !liveStateTraits(kind).PolledTurnEnd && slashCmdRe.MatchString(prompt) {
			pre = turnMarkBaseline{}
		}
		// Only now, after every boot wait and immediately before the keys go in: a queue
		// delivery's first-turn ledger counts the turn this prompt starts, and a turn a person
		// started during the waits above is somebody else's and voids it.
		ledger := session.UUID(authMeta.Dir, name)
		status.MarkFirstTurnDelivering(ledger, "")
		// Read before the keys go in: what follows the Enter comes long enough after it for the
		// CLI's hooks to have reported a dialog, or the turn's end.
		if metaOK {
			before = status.ReadSendBaseline(sid)
		}
		last := guard
		if again {
			last = func() error {
				if err := guard(); err != nil {
					return err
				}
				return retype(until)
			}
		}
		// Skip the stored dialog check here: a freshly booted or resumed CLI can still have a plan
		// in the store that was just rejected. The connector check reads the live pane.
		// The plan pending as the keys start is kept for the retype's look (confirmPromptDelivery).
		plan = pendingPlanOf(name)
		err := typeLineAndSubmitGuarded(marks, pane, lastLookThen(last, marks.take), nil)
		if errors.Is(err, errPromptNotTyped) {
			marks.release()
		}
		if gated && errors.Is(err, errPromptNotTyped) {
			status.UnmarkFirstTurnDelivering(ledger) // before the lock goes
		}
		return err
	}
	// resubmitHeld is the retry of a launch prompt of several lines that the CLI kept in its
	// composer past the watch. No key erases it, so it is neither typed again nor left to the
	// member: the Enter is pressed on it again, by the watch, once the same screen still shows the
	// same held prompt. Any other look leaves the text where it is and ends the retries.
	resubmitHeld := func(draft string, until time.Time) error {
		unlock, err := lockSend(name)
		if err != nil {
			return &heldInBox{draft: draft}
		}
		defer unlock()
		ctx, cancel := context.WithTimeout(context.Background(), min(lockedRead, time.Until(until)))
		defer cancel()
		if id, _, ok := paneLaunch(ctx, tn); !ok || id != boot.launch {
			if ctx.Err() != nil {
				return &heldInBox{draft: draft}
			}
			return errLaunchGone
		}
		if st, read := boot.blocker(ctx); !read || st != "" {
			return &heldInBox{draft: draft}
		}
		s, err := captureBootPane(ctx, pane)
		if err != nil || s == "" {
			return &heldInBox{draft: draft}
		}
		typed := shapedPrompt(name, prompt)
		if gate.TurnRunning(s) {
			return nil
		}
		now, read := gate.ComposerDraft(s)
		if !read || now != draft || !gate.OwnDraft(typed, now) {
			return errSubmitLeft
		}
		if gate.PromptStuck(s) {
			return errSubmitLeftModelFailed
		}
		if !gate.SubmitHeld(s) {
			return errSubmitLeft
		}
		switch {
		case stopAsked(name, mark):
			return errSubmitLeft
		case !time.Now().Before(until):
			return &heldInBox{draft: draft}
		}
		// The Enter goes now, on the draft just read, and the watch starts from that sight.
		if pressKeys(pane, keyTimeout, "Enter") != nil {
			return errSubmitLeft
		}
		entered := time.Now()
		result, now := watchSubmitFrom(gate, name, pane, typed, submitLook{emptyBox: true, refused: true}, mark, draft)
		if result == submitWent {
			return nil
		}
		return unsubmitted(gate, name, pane, typed, entered, result, now)
	}
	err = submit(false, time.Time{})
	// A CLI still starting up held the prompt and it was erased again: wait it out, as nobody is
	// there to send it a second time. The lifecycle lease is let go meanwhile (a move must not
	// wait behind a boot).
	held := func(err error) bool { return errors.Is(err, errSubmitHeld) && errors.Is(err, errPromptNotTyped) }
	until := time.Now().Add(initialHeldBudget)
	waiting, cancel := context.WithDeadline(context.Background(), until)
	defer cancel()
	heldBox := func(err error) *heldInBox {
		var b *heldInBox
		errors.As(err, &b)
		return b
	}
	for (held(err) || heldBox(err) != nil) && time.Now().Before(until) {
		lease.Release()
		bootPause(waiting, initialHeldPause)
		if stopAsked(name, mark) {
			if heldBox(err) != nil {
				// The text is still in the box: say so, as a stop a moment later does.
				err = errSubmitLeft
				break
			}
			log.Printf("initial prompt NOT typed for %s: the session was stopped while it waited", name)
			return session.InitialPromptFailed
		}
		next, gone := lifegate.Enter(waiting, name)
		if gone != nil {
			if waiting.Err() != nil {
				break // the budget, not a refusal: err still says why nothing was typed
			}
			log.Printf("initial prompt NOT typed for %s: %v", name, gone)
			return session.InitialPromptFailed
		}
		lease = next
		if !time.Now().Before(until) {
			break
		}
		if b := heldBox(err); b != nil {
			err = resubmitHeld(b.draft, until)
		} else {
			err = submit(true, until)
		}
	}
	if err != nil {
		log.Printf("initial prompt NOT delivered for %s: %v", name, err)
		var refused *sendRefused
		if errors.As(err, &refused) && refused.gate {
			detail := ""
			if errors.Is(err, errSubmitLeftModelFailed) {
				detail = session.InitialPromptDetailModelLoadFailed
			}
			noteInitialPromptReason(name, raised, refused.code, detail)
		}
		return session.InitialPromptFailed
	}
	// A freshly booted CLI can coalesce the paste and swallow the Enter that arrives
	// inside the paste window (the Console's seedSubmit nudges for the same reason).
	// A second Enter after the window closes is a no-op if the first already submitted.
	initialNudgePause()
	if gated {
		// Such a CLI's dialogs reach no status record, so the composer itself is read.
		shaped := shapedPrompt(name, prompt)
		nudgeDraft(gate, name, pane, shaped, boot.launch, mark, initialPromptTaken(meta, metaOK, typedAt, sourceMark, shaped))
	} else if st, ok := status.Read(sid); !ok || st.Rev == before.Rev || !status.ModalState(st.State) {
		// A dialog recorded since proves the first Enter submitted, and a second one would answer it.
		if !connectorSignInOnPane(kind, pane) {
			_ = tmuxx.Run("send-keys", "-t", pane, "Enter")
		}
	}
	// A real task starts a turn — mark working so the chip reacts before the agent's hook,
	// unless a hook has already said more than that.
	markSessionWorkingSince(name, before, initialTurnMark(name, raised, pre), marks.startsTurn())
	marks.submitted()
	marks.release()
	// Delivery confirmation (docs/log/38): after typing and the nudge, check for evidence
	// that a turn actually started and run one self-heal pass if there is none. This path
	// is a goroutine detached from the create response, so failure cannot be returned over
	// HTTP — log it if it stays unconfirmed. Unlike the reuse sender's confirm, this stays
	// best-effort.
	if metaOK && base.logs != nil {
		// A queued initial prompt (held) still counts: the CLI has it and runs it next.
		if _, err := confirmPromptDelivery(meta, pane, prompt, base, plan); err != nil {
			log.Printf("initial prompt delivery UNCONFIRMED for %s: %v", name, err)
			return session.InitialPromptUnknown
		}
		return session.InitialPromptDelivered
	}
	// No conversation log to diff: the kind's own source may still say whether a turn started.
	// The keys are in and the turn state is recorded: a move or a stop need not wait behind the
	// read below, which can run for the whole window when the source never shows the prompt.
	lease.Release()
	if metaOK {
		if read := initialPromptReader(meta, pre, typedAt, sourceMark, shapedPrompt(name, prompt)); read != nil {
			*observe = func() string {
				if read() {
					return session.InitialPromptDelivered
				}
				return session.InitialPromptUnknown
			}
		}
	}
	// Typed, and nothing to say whether it landed.
	return session.InitialPromptUnknown
}

// disconnectRemoteControl best-effort disconnects an active claude.ai Remote
// Control bridge right before HandleHaltSession kills the tmux pane.
//
// Why: claude.ai's shown session name is fixed at RC-connect time; it is not
// re-read from --name on a later relaunch. Verified by hand: stopping a session
// while RC is still connected and resuming it later keeps showing the stale
// name — but disconnecting RC BEFORE stopping means the next resume's
// remote-control-at-startup autoconnect performs a genuinely fresh connection,
// which picks up whatever title is current at THAT time. So this only needs to
// run once, right before a halt, not after every title change or after resume.
//
// There is no non-interactive "off" — verified by hand, `/remote-control` with
// an argument is only accepted while disconnected (it reconnects under that
// name); while connected it always opens a 3-item menu (Disconnect this
// session / Show QR code / Continue) with the cursor defaulting to "Continue".
// One Down wraps to "Disconnect this session" — confirmed by hand.
//
// Best-effort and silent: a stop the user explicitly asked for must never be
// blocked or delayed by a failure here, and this only ever runs immediately
// before that kill — never while the session might still be in active use.
func disconnectRemoteControl(name string, m session.Meta) {
	rc := terminalTraits(m.Kind).RemoteControlURL
	if rc == nil || rc(session.UUID(m.Dir, m.Name)) == "" {
		return // not a claude session, or RC has never been used here
	}
	pane := tmuxx.SessionPaneID(session.TmuxName(name))
	if pane == "" {
		return
	}
	if typeLineAndSubmit(name, pane, "/remote-control") != nil {
		return
	}
	time.Sleep(300 * time.Millisecond) // let the menu render
	_ = tmuxx.Run("send-keys", "-t", pane, "Down")
	time.Sleep(90 * time.Millisecond)
	_ = tmuxx.Run("send-keys", "-t", pane, "Enter")
	time.Sleep(300 * time.Millisecond) // let the disconnect actually land before the pane is killed
}

// inputSubmitDelay is how long to wait between typing a prompt and sending Enter, per
// kind. codex/opencode need a beat so their input widget doesn't drop the Enter mid-
// paste (a prompt left un-submitted in the composer); claude submits reliably back-to-
// back so it gets a token pause. Tunable via AGENT_INPUT_SUBMIT_DELAY_MS.
func inputSubmitDelay(name string) time.Duration {
	ms := 200
	if meta, ok := session.ReadMeta(name); ok {
		if d := terminalTraits(meta.Kind).SubmitDelay; d > 0 {
			ms = int(d / time.Millisecond)
		}
	}
	if v := os.Getenv("AGENT_INPUT_SUBMIT_DELAY_MS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 5000 {
			ms = n
		}
	}
	return time.Duration(ms) * time.Millisecond
}

// sendNamedKeys sends named tmux keys to pane one at a time, with a small gap so
// the TUI can re-render between keys (e.g. after Enter advances to the next
// question page). Shared by the /input {keys} path and /turn's tui interrupt.
func sendNamedKeys(pane string, keys []string) error {
	return sendNamedKeysGap(pane, keys, namedKeyGap)
}

// namedKeyGap is the pause between two keys of a batch, keyGapPause how it is waited.
const namedKeyGap = 90 * time.Millisecond

var keyGapPause = time.Sleep

// sendNamedKeysGap is sendNamedKeys with an explicit pause between keys.
func sendNamedKeysGap(pane string, keys []string, gap time.Duration) error {
	return sendNamedKeysBefore(pane, keys, gap, nil, nil)
}

// sendNamedKeysBefore is sendNamedKeysGap telling before each key, and once tmux took it, when set.
func sendNamedKeysBefore(pane string, keys []string, gap time.Duration, before, sent func(key string)) error {
	for i, k := range keys {
		if before != nil {
			before(k)
		}
		if out, err := tmuxx.CombinedOutput("send-keys", "-t", pane, k); err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		if sent != nil {
			sent(k)
		}
		if i < len(keys)-1 {
			keyGapPause(gap)
		}
	}
	return nil
}

// opencodeInSubagentView reports whether the pane is currently showing opencode's
// subagent DETAIL view, identified by its navigation footer ("Parent … Prev … Next").
// In that view Escape only navigates, so the stop button must step out (Up) first.
// Best-effort: a capture failure returns false (treat as the normal view → plain Escape).
func opencodeInSubagentView(tn string) bool {
	s := tmuxx.CapturePane(tn)
	return strings.Contains(s, "Parent") && strings.Contains(s, "Next")
}

// promptFreeStates are the ONLY states in which a session may be handed free text:
// idle (the composer owns the keystrokes — a new turn) and working (steering the
// running turn, which every sender from the Console composer to the scheduler relies
// on). Everything else is a MODAL the TUI drives by row selection.
var promptFreeStates = map[string]bool{"idle": true, "working": true}

// promptBlocker returns the interactive state that must be decided before free text
// may be delivered, or "" when the composer is free. Unknown sessions and an
// unreadable state read as free (delivery then fails on its own terms).
//
// WHITELIST, not a denylist. In every non-free state the TUI is showing a menu whose
// highlighted row a typed line + Enter CONFIRMS — the text is swallowed and the Enter
// decides for the user:
//   - question:   the modal ignores typed text and Enter picks the FIRST option
//     (measured on v2.1.204, docs/build/92) — a silent wrong answer.
//   - plan:       Enter confirms the first row of the ExitPlanMode dialog, which is
//     always an approval — a prompt sent here SILENTLY APPROVES the plan. Decide it
//     from the plan card / plan-respond instead.
//   - permission: Enter confirms "allow" — a silent tool approval (the same shape was
//     measured for agy, docs/log/32 §agy).
//
// A denylist (the previous `state == "question"` check) let plan and permission
// through for claude even though the same accident applies, and any state added
// upstream would silently join them. Anything not on the whitelist therefore blocks.
func promptBlocker(name string) string {
	blocked := storedPromptBlocker(name)
	if blocked == "plan" && planDialogDismissed(name) {
		return ""
	}
	return blocked
}

// storedPromptBlocker reads the underlying interaction state. The before-Enter
// check examines pane-only dialogs on the actual destination pane.
func storedPromptBlocker(name string) string {
	meta, ok := session.ReadMeta(name)
	if !ok {
		return ""
	}
	// A turn that died on a recoverer kind's login (codex): refuse on that ground before any
	// modal, as claude's expiry below does. Nothing but a re-authentication clears it.
	if authBlockedFor(meta) {
		return agents.StateAuth
	}
	// A kind whose modals never reach the status store reads them where they live
	// (agents.ModalProbe), by exact registry key.
	if a, _ := RegisteredAgent(meta.Kind); a != nil {
		if p, ok := a.(agents.ModalProbe); ok {
			return blockingState(p.PromptModal(meta))
		}
	}
	// claude: when the credentials have expired, refuse on that ground before any modal
	// (docs/log/47 §4-8). The TUI accepts the characters and the Enter goes through, yet
	// not a single turn starts — so the sender sees success while the mirror leaves the
	// prompt stuck as pending (user report, 2026-08-14). Refusing is the only way to say
	// "the login has expired". Key input ({keys}/{seq}) is NOT blocked: running /login in
	// the pane is a legitimate recovery.
	if traitsAuthExpired(normalizedTerminalTraits(meta.Kind), meta) {
		return agents.StateAuth
	}
	sid := session.UUID(meta.Dir, name)
	st, ok := status.Read(sid)
	if !ok {
		return ""
	}
	// effectiveModal: a captured question/plan payload wins over the "permission" the
	// tool's own permission_prompt wrote, so the refusal names the modal that is really
	// on screen (plan_pending, not permission_pending) and the operator is pointed at
	// the surface that can actually decide it.
	return blockingState(effectiveModal(sid, st.State))
}

// planDialogSettle is how long a plan's decision must have stood before the screen is believed:
// claude draws a dialog queued behind the plan's as the plan's closes, and a capture in between
// would show the composer.
const planDialogSettle = time.Second

// planDialogDismissed reports that the pending plan's dialog is closed although its state is still
// stored. A rejection (Escape) fires no PostToolUse, so nothing rewrites the state until a Console
// polls /messages or the pane self-heal has seen idleSettleWindow pass, while claude records the
// decision as the dialog closes (measured on 2.1.351: within 0.2 s).
//
// Read-only: the state and payloads stay for their own retirers (the reply's UserPromptSubmit hook
// among them), so a hook writing at the same moment loses nothing and every later send is judged
// again against the screen. Any doubt answers false, since typing into an open dialog approves it.
func planDialogDismissed(name string) bool {
	meta, ok := planDecisionStands(name)
	if !ok {
		return false
	}
	// The screen is read last, so that whatever claude drew on closing the dialog is on it: a
	// queued permission prompt, older than the decision, or a rail bound to a background agent.
	return tmuxx.ClaudeMainComposer(tmuxx.CapturePane(session.TmuxName(meta.Name)))
}

// planDecisionStands is planDialogDismissed without its screen: the pending plan's own call has a
// result that has stood for planDialogSettle, and no permission prompt or modal state was written
// after it. The session's meta comes with it.
func planDecisionStands(name string) (session.Meta, bool) {
	meta, ok := session.ReadMeta(name)
	if !ok {
		return meta, false
	}
	return meta, planDecidedFor(meta, status.PendingPlanID(session.UUID(meta.Dir, name)))
}

// planDecidedFor is planDecisionStands for the plan presentation id, pending or not any more: its
// call has a result that has stood for planDialogSettle, and no permission prompt or modal state
// was written after it.
//
// A state that is not there (never written, or removed since a caller read it: a /messages poll
// finishing its sweep of this very plan) claims no dialog; one that cannot be read answers false.
func planDecidedFor(meta session.Meta, id string) bool {
	sid := session.UUID(meta.Dir, meta.Name)
	if !transcriptTraitsOf(NormalizeKind(meta.Kind)).ownMessagesPath {
		return false
	}
	// The result of this very call, not of an earlier plan: the state is written before claude
	// draws the dialog, so a screen showing the composer proves nothing by itself.
	call, ok := strings.CutPrefix(id, "call:")
	if !ok {
		return false
	}
	decided, _, found := claude.ToolResultWindow(claude.TranscriptLines(sid), call)
	if !found || decided.IsZero() || time.Since(decided) < planDialogSettle {
		return false
	}
	// A permission prompt or a modal state written after that decision is another dialog's.
	if at, ok := status.PendingPermissionAt(sid); ok && !at.Before(decided) {
		return false
	}
	// The state and its time are two reads, and a write between them (a Stop hook's idle) would
	// date the old state with the new file's time. They are taken again until both come from one
	// record; a few tries that never agree are doubt.
	for range 3 {
		st, present, err := status.Load(sid)
		if err != nil {
			return false
		}
		if !present || !status.ModalState(st.State) {
			return true
		}
		at, ok := planStateAt(sid)
		again, still, err := status.Load(sid)
		if err != nil {
			return false
		}
		if still && again.State == st.State && again.TS == st.TS {
			return ok && at.Before(decided)
		}
	}
	return false
}

// planStateAt is planDecidedFor's read of the state's time. A test seam: a write can land right
// before it.
var planStateAt = status.StateAt

// blockingState maps a live state to "" (free) or the state itself (blocking). An
// empty state is "no opinion" from a kind probe that couldn't tell — free, matching
// DriveState's own fallthrough.
func blockingState(state string) string {
	if state == "" || promptFreeStates[state] {
		return ""
	}
	return state
}

// blockedErrCode / blockedErrMessage give each blocking state its own wire code and
// hint. "question_pending" keeps its exact spelling — the Console (err.<code> i18n),
// the CP scheduler and the MCP drive tools all classify on it. New codes need their
// own err.<code> entry in both locale catalogs (docs/log/28 / ADR0016).
func blockedErrCode(state string) string {
	switch state {
	case "question":
		return "question_pending"
	case "plan":
		return "plan_pending"
	case "permission":
		return "permission_pending"
	case claude.ConnectorSignInState:
		return "connector_sign_in_pending"
	case agy.SetupScreenState:
		return "agy_setup_pending"
	case agents.StateAuth:
		return "auth_expired"
	}
	return "interaction_pending"
}

func blockedErrMessage(state string) string {
	switch state {
	case "question":
		return "a question is awaiting an answer; answer it via the question card, not free text"
	case "plan":
		return "a plan is awaiting approval; decide it from the plan card, or in the terminal when there is none (typed text would be swallowed by the dialog and the Enter would approve it)"
	case "permission":
		return "a permission prompt is awaiting a decision; review and answer it in the terminal before sending"
	case claude.ConnectorSignInState:
		return "Claude Code is waiting for a connector sign-in choice; answer it in the terminal before sending"
	case agy.SetupScreenState:
		return "Antigravity CLI is showing its first-run setup screens (color scheme, terms of service); answer them in the terminal before sending (typed text is lost there, and Enter can turn the data-collection box on)"
	case "update":
		return "codex is showing its update menu; choose Skip from the Console's notice or in the terminal (typed text would be taken by the menu, whose first row, Update now, exits the session)"
	case "locked":
		return "codex cannot open this conversation because another app holds it; close it there, then press r in the terminal (typed keys act on the lock screen: f forks the conversation, q exits)"
	case "model_switch":
		return "codex is offering to switch to a smaller model near the usage limit; answer it in the terminal (typed text would be taken by the menu and the Enter would switch the model)"
	case agents.StateAuth:
		return "the claude login for this workspace has expired; re-authenticate in the Console (account menu > Settings > Connections > Agents, Claude card) (a prompt sent now would be accepted by the TUI but never start a turn)"
	}
	return "the session is showing an interactive prompt (" + state + "); answer it from the Console, not free text"
}

// blockedErrMessageFor is blockedErrMessage naming the session's own agent where the refusal is
// about its login: claude keeps its text, a recoverer kind gets its own card.
func blockedErrMessageFor(kind, state string) string {
	if state == agents.StateAuth {
		if _, rec := authRecovererOf(kind); rec {
			k := NormalizeKind(kind)
			return "the " + k + " login has expired or was revoked; re-authenticate in the Console (account menu > Settings > Connections > Agents, " + k + " card) (a prompt sent now would not start a turn)"
		}
	}
	return blockedErrMessage(state)
}

// writeBlockedErr answers a free-text send that a pending interaction refuses; kind is the
// refused session's.
func writeBlockedErr(w http.ResponseWriter, state, kind string) {
	httpx.WriteErr(w, http.StatusConflict, blockedErrCode(state), blockedErrMessageFor(kind, state))
}

// markSessionWorking optimistically marks the session working so a poll immediately
// after a send doesn't read a stale idle before claude's UserPromptSubmit hook fires.
//
// It records no turn mark: the prompt-delivery sites, which can take the baseline before the
// input is delivered, use markSessionWorkingFrom (submitPromptTUI and injectSessionPrompt).
// Any other caller's turn keeps the settle window.
func markSessionWorking(name string) (rev string) {
	meta, ok := session.ReadMeta(name)
	if !ok {
		return ""
	}
	return status.PersistRev(session.UUID(meta.Dir, name), "working")
}

// markSessionWorkingFrom is markSessionWorking for a prompt that was sent (status.PersistInput). It
// ties pre, the source position taken before the input was delivered, to the working write it makes.
func markSessionWorkingFrom(name string, pre turnMarkBaseline) (rev string) {
	meta, ok := session.ReadMeta(name)
	if !ok {
		return ""
	}
	sid := session.UUID(meta.Dir, name)
	rev = status.PersistInput(sid)
	if pre.ok {
		status.RecordTurnMark(sid, rev, pre.mark)
	}
	return rev
}

// markSessionWorkingSince is markSessionWorkingFrom for typeInitialPrompt, which writes only
// after its Enter nudge: before was read before the keys went in, so a turn end or a dialog the
// CLI's hooks recorded meanwhile is kept (status.PersistWorkingSince).
func markSessionWorkingSince(name string, before status.SendBaseline, pre turnMarkBaseline, input bool) {
	meta, ok := session.ReadMeta(name)
	if !ok {
		return
	}
	sid := session.UUID(meta.Dir, name)
	rev := status.PersistWorkingSince(sid, before, input)
	if pre.ok {
		status.RecordTurnMark(sid, rev, pre.mark)
	}
}

// viewNavKeys are the keys claude's TUI reads as VIEW navigation when no dialog is up:
// ← leaves the conversation for the agents home screen (measured on claude 2.1.220 — the
// footer advertises it as "← for agents"), whose composer reads "describe a task for a
// new session" and CREATES A NEW SESSION when submitted. Neither that screen nor the
// rail-bound agent view delivers to the session, so a stray ← turns every later injection
// into a misdelivery — the 2026-07-30 shape. Inside a dialog the same key is ordinary
// navigation, so the guard only refuses when there is no dialog to drive.
var viewNavKeys = map[string]bool{"Left": true}

// allowViewNavKeys reports whether this key batch may be sent as-is. It only touches tmux
// when the batch actually contains a view-navigation key, so the common answer path
// (Down/Space/Enter) costs nothing.
func allowViewNavKeys(name string, keys []string) bool {
	nav := false
	for _, k := range keys {
		if viewNavKeys[k] {
			nav = true
			break
		}
	}
	if !nav {
		return true
	}
	m, ok := session.ReadMeta(name)
	modal := normalizedTerminalTraits(m.Kind).ModalActive
	if !ok || modal == nil {
		return true // ← means nothing to a kind without the trap (claude's TUI has it)
	}
	return modal(name) // with a dialog up, it is legitimate navigation
}

func writeViewNavErr(w http.ResponseWriter) {
	httpx.WriteErr(w, http.StatusConflict, "view_nav_key",
		"a bare Left arrow leaves a claude pane's conversation for its agents screen "+
			"(footer: ← for agents), where later input creates a new session or steers an agent "+
			"instead of reaching this one; it is only accepted while a dialog is open")
}

// allowedKey is the whitelist of tmux key names the Console may send to drive a TUI
// (the AskUserQuestion modal): navigation + confirm, nothing that could run a command.
func allowedKey(k string) bool {
	switch k {
	case "Up", "Down", "Left", "Right", "Enter", "Space", "Escape", "Tab", "BTab", "BSpace", "Home", "End":
		return true
	}
	return false
}

// HandleSessionStatus (GET /sessions/{name}/status) returns the session's live
// state for the drive poll loop: working | idle | question, plus alive.
func HandleSessionStatus(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	alive := SessionAlive(meta)
	state := DriveState(meta, alive, true)
	resp := map[string]any{
		"name": name, "kind": meta.Kind, "alive": alive, "status": state,
		"ready": sessionInputReady(meta, alive),
	}
	// A typed send under way, and the start of the latest turn as GET /sessions lists it. The
	// Control Plane's answer read asks here when answer-turns did not carry them, and keeps no
	// answer while a send is under way, as that input's turn is not recorded yet.
	start, sending := latestTurnStart(meta)
	if sending {
		resp["sending"] = true
	}
	if start != "" {
		resp["lastTurnStartAt"] = start
	}
	if r.URL.Query().Get("limit_resume") == "1" {
		if id := pendingLimitResumeID(meta, time.Now()); id != "" {
			resp["pendingLimitResumeId"] = id
		}
	}
	// A pending AskUserQuestion / ExitPlanMode plan rides along (claude: the
	// hook-captured payloads) so the operator can relay them to the user and act via
	// /answer-question // /plan-respond without scraping the terminal.
	if terminalTraits(meta.Kind).HookPending {
		sid := session.UUID(meta.Dir, name)
		if raw, ok := status.ReadPendingQuestion(sid); ok && len(raw) > 0 {
			resp["questions"] = json.RawMessage(raw)
		}
		if plan, ok := status.ReadPendingPlan(sid); ok && plan != "" {
			resp["plan"] = plan
		}
	}
	// Peer messages queued behind the user's answer (#1031), so a sender can see its message
	// still waits.
	if n := len(agents.PendingPeers(name)); n > 0 {
		resp["pendingPeerMessages"] = n
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// sessionInputReady is stricter than liveness: a newly resumed terminal session can
// have a pane while its CLI is still drawing the boot screen, where typed prompts are
// lost. Managed sessions can accept Send as soon as their handle is alive; raw shells
// are immediately typable. Agent TUIs must expose their composer footer and must not
// be blocked on a startup menu.
func sessionInputReady(meta session.Meta, alive bool) bool {
	if !alive {
		return false
	}
	if meta.DriverKind() == session.DriverManaged || meta.Kind == session.KindShell {
		return true
	}
	if meta.Kind == session.KindSSM {
		pane := tmuxx.SessionPaneID(session.TmuxName(meta.Name))
		if pane == "" {
			return false
		}
		out, err := tmuxx.Output("capture-pane", "-p", "-S", "-", "-t", pane)
		return err == nil && strings.Contains(string(out), "Starting session with SessionId:")
	}
	if terminalScreen(meta.Kind, meta.Name) != "" {
		return false // a startup menu, compaction or an update prompt takes the keystrokes
	}
	return PaneMode(meta.Kind, session.TmuxName(meta.Name)) != ""
}

// outputTurnCursor is the /output cursor for a kind read through generic transcript turns: a
// count of turns that never passes the earliest one that can still grow. A turn that grows keeps
// its position, so a cursor that counted it would make the next continue-read skip the rest; one
// that is not counted is re-sent whole, with every turn after it.
//
// Two things can still grow. The turn the session is writing (writingTurn), held back while the
// state is "working"; only "working" does, because a session parked on a question, approval or
// limit would have that turn re-sent on every poll indefinitely. And any turn the reader marked
// Open, held back in every state.
//
// The state is read before the transcript, so a turn that starts between an idle verdict and the
// transcript read is seen as finished. While it has no text yet it is not counted either way
// (nothing is re-sent; a --standalone opencode pane stores a text part empty until it completes);
// once it has some, its rest is skipped (narrow), while working-then-finished only repeats a
// finished turn once (harmless). Do not swap the read order; that would make the harmless
// direction the lossy one.
func outputTurnCursor(turns []transcript.Turn, state string) int {
	n := writingTurn(turns)
	if state != "working" && slices.ContainsFunc(turns[n:], hasOutput) {
		// Something from there on is sent, so it counts, up to trailing turns with nothing yet.
		for n = len(turns); turns[n-1].Role == "assistant" && !hasOutput(turns[n-1]); n-- {
		}
	}
	if open := slices.IndexFunc(turns[:n], func(t transcript.Turn) bool { return t.Open }); open >= 0 {
		return open
	}
	return n
}

// writingTurn is the position of the turn a working session is writing, len(turns) when there is
// none: the newest main-chain turn when it is the assistant's. Subagent turns are skipped on the
// way, because they can follow that turn while it is still being written. When the newest
// main-chain turn is a prompt, it is the first assistant turn after it.
func writingTurn(turns []transcript.Turn) int {
	i := len(turns) - 1
	for i >= 0 && turns[i].Sidechain {
		i--
	}
	if i >= 0 && turns[i].Role == "assistant" {
		return i
	}
	for i++; i < len(turns); i++ {
		if turns[i].Role == "assistant" {
			return i
		}
	}
	return len(turns)
}

// hasOutput reports whether /output sends anything for t.
func hasOutput(t transcript.Turn) bool { return t.Role == "assistant" && t.Text != "" }

// stepCursorBase tags an /output cursor as a source index (Turn.Idx) instead of a turn count.
// The MCP client keeps the cursor on disk across Agent upgrades, so a bare integer from before
// this format would be read as an index and replay finished turns; below the base a cursor keeps
// its count meaning. 2^40 stays exact as a JSON number.
const stepCursorBase = 1 << 40

// stepOutputCursor is outputTurnCursor in source coordinates, for a transcript whose turns can
// materialize between already-read ones (TranscriptData.StepIndexed): a count would shift under
// such an insertion and re-send a finished turn. The cursor is stepCursorBase plus the next
// Turn.Idx to read.
//
// While the session is working the growing assistant turn is held back, and the cursor is the
// index after the turn BEFORE it, not the growing turn's own Idx: agy can anchor that turn
// provisionally (its database read failed) and later re-anchor it lower, which would leave a
// cursor at the provisional index above the finished answer. Turns before the previous one are
// never re-sent; only that user prompt or gap is, and it has no output.
func stepOutputCursor(turns []transcript.Turn, state string) int {
	n := len(turns)
	if n == 0 {
		return stepCursorBase
	}
	if turns[n-1].Role == "assistant" && state == "working" {
		if n == 1 {
			return stepCursorBase
		}
		return stepCursorBase + turns[n-2].Idx + 1
	}
	return stepCursorBase + turns[n-1].Idx + 1
}

// stepOutputFirst is the position of the first turn a step-indexed read at since has not sent.
func stepOutputFirst(turns []transcript.Turn, since int) int {
	if since < stepCursorBase {
		return since // a count cursor saved before the index format
	}
	idx := since - stepCursorBase
	// A cursor is at most one past the newest turn it was taken from. Beyond that the transcript
	// is not the one the cursor came from (a managed resume that adopted a new conversation, or a
	// re-anchored turn), so read it whole rather than skip unread output.
	if n := len(turns); n > 0 && idx > turns[n-1].Idx+1 {
		return 0
	}
	return sort.Search(len(turns), func(i int) bool { return turns[i].Idx >= idx })
}

// HandleSessionOutput (GET /sessions/{name}/output?since=<cursor>) returns the
// session's assistant text appended since the cursor, plus a new cursor and the
// current status. cursor is a line index into claude's jsonl transcript, or a count of
// completed turns for the other transcript-capable kinds (see outputTurnCursor), or
// stepCursorBase plus a Turn.Idx for a step-indexed kind (see stepOutputCursor).
//
// peek_from=<session> makes it a peer peek (session_peek.go): the policy, the caps, the
// rate limit and the audit record are all applied here, not by the caller.
func HandleSessionOutput(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	peekFrom := r.URL.Query().Get("peek_from")
	if peekFrom != "" {
		if err := peekPolicy(peekFrom, name); err != nil {
			writePeerErr(w, err)
			return
		}
	}
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	if peekFrom != "" {
		if err := peekAuthAllowed(meta); err != nil {
			writePeerErr(w, err)
			return
		}
	}
	alive := SessionAlive(meta)
	// /output opts out of the idle-heal (heal=false) to preserve its historical behavior.
	state := DriveState(meta, alive, false)
	if !AgentOf(meta.Kind).Caps().CanTranscript {
		httpx.WriteErr(w, http.StatusBadRequest, "unsupported_kind", "output is available for transcript-capable sessions only")
		return
	}
	since := 0
	if v := r.URL.Query().Get("since"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			since = n
		}
	}
	// tail=<bytes>: return only the TAIL of the output (when clipped, an elision marker is
	// prepended and clipped=true). The caller is an LLM (the MCP get_session_output tool)
	// and tool results accumulate in the conversation context, so an unbounded full dump
	// makes every later turn more expensive. lines=<n> clips to the last n lines first.
	tail := 0
	if v := r.URL.Query().Get("tail"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			tail = n
		}
	}
	lines := 0
	if v := r.URL.Query().Get("lines"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			lines = n
		}
	}
	if peekFrom != "" {
		if err := peekRate.allow(peekFrom, time.Now()); err != nil {
			writePeerErr(w, err)
			return
		}
		tail, lines = peekCaps(tail, lines)
	}
	var raw string
	var cursor int
	// codex/opencode: their stores aren't claude's jsonl — build the flattened assistant
	// output from the generic Transcript() turns instead (cursor = completed-turn count), so the
	// drive tools (MCP get_session_output) work for every transcript-capable kind.
	if !terminalTraits(meta.Kind).TranscriptLines {
		td, _ := AgentOf(meta.Kind).Transcript(meta)
		var gb strings.Builder
		// A step-indexed transcript reads from the first turn whose Idx reaches since;
		// the others read from the since-th turn.
		first := since
		if td.StepIndexed {
			first = stepOutputFirst(td.Turns, since)
		}
		for i := first; i < len(td.Turns); i++ {
			t := td.Turns[i]
			if hasOutput(t) {
				if gb.Len() > 0 {
					gb.WriteString("\n\n")
				}
				gb.WriteString(t.Text)
			}
		}
		raw, cursor = gb.String(), outputTurnCursor(td.Turns, state)
		if td.StepIndexed {
			cursor = stepOutputCursor(td.Turns, state)
			if len(td.Turns) == 0 && since > 0 {
				cursor = since // an empty read must not rewind a cursor the caller holds
			}
		}
	} else {
		sid := session.UUID(meta.Dir, name)
		tlines := claude.TranscriptLines(sid)
		var sb strings.Builder
		cursor = len(tlines)
		for i := since; i < len(tlines); i++ {
			t := claude.AssistantText(tlines[i])
			if t == "" {
				t = claude.CLIWarningText(tlines[i])
			}
			if t != "" {
				if sb.Len() > 0 {
					sb.WriteString("\n")
				}
				sb.WriteString(t)
			}
			// With tail set, do not paginate: making the caller walk 1 MiB forward pages when
			// it asked for the tail defeats the point. TranscriptLines already holds every
			// line in memory, so building the whole thing does not change the memory order.
			if tail <= 0 && sb.Len() > 1<<20 { // cap at 1 MiB — the next poll resumes at i+1
				cursor = i + 1
				break
			}
		}
		raw = sb.String()
	}
	out, clipped := clipOutput(raw, tail, lines)
	if peekFrom != "" {
		recordPeek(peekFrom, name, since, len(out))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"name": name, "output": out, "cursor": cursor,
		"status": state, "alive": alive, "clipped": clipped,
	})
}

// sessionOutputClipNote is prepended to a tail-clipped output. The reader is the operator
// (an LLM), so the body itself has to say that it was clipped and where the full text is.
const sessionOutputClipNote = "【先頭を省略】出力が長いため末尾のみを表示しています（全文は Console のミラーで確認できます）。\n\n"

// clipOutput keeps the last `lines` lines of s, then the last `tail` bytes of that, with
// sessionOutputClipNote prepended once when either cut anything. Zero disables a cut.
func clipOutput(s string, tail, lines int) (string, bool) {
	lineClipped := false
	if lines > 0 {
		if s, lineClipped = clipOutputLines(s, lines); lineClipped && tail <= 0 {
			return sessionOutputClipNote + s, true
		}
	}
	out, byteClipped := clipOutputTail(s, tail)
	if lineClipped && !byteClipped {
		return sessionOutputClipNote + out, true
	}
	return out, lineClipped || byteClipped
}

// clipOutputLines keeps the last n lines of s (no note; clipOutput adds it). Trailing
// newlines are dropped first so they do not count as empty last lines.
func clipOutputLines(s string, n int) (string, bool) {
	s = strings.TrimRight(s, "\n")
	at := len(s)
	for i := 0; i < n; i++ {
		j := strings.LastIndexByte(s[:at], '\n')
		if j < 0 {
			return s, false
		}
		at = j
	}
	return s[at+1:], true
}

// clipOutputTail keeps the LAST max bytes of s (rune-safe: the cut point is advanced to
// the next rune boundary), prepending sessionOutputClipNote when it actually clipped.
// max <= 0 means no clipping.
func clipOutputTail(s string, max int) (string, bool) {
	if max <= 0 || len(s) <= max {
		return s, false
	}
	cut := len(s) - max
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	return sessionOutputClipNote + s[cut:], true
}
