package sessionx

import (
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// Session liveness via claude hooks. claude fires UserPromptSubmit when work
// starts and Stop when it finishes a response; we wire those to
// `workspace-agent session-status <state>`, which records {state, ts} keyed by our
// deterministic slot sid (claude's hook session_id, normalized — see below).
// wireSession surfaces the state so
// the Console can badge working / answer-ready and notify on arrival. Robust and cheap:
// driven by claude's own events, no TUI parsing or transcript polling. With
// --dangerously-skip-permissions there is no tool-approval QA state, so the two
// meaningful states are working and idle(=response ready / awaiting input).
//
// The store for the state and the pending payloads is internal/status (docs/log/23 remaining
// item 1, Wave A), and the hook wiring into claude's settings (EnsureStatusHooks) is
// internal/agents/claude (same, Wave F); this file holds only the entry point of the
// session-status subcommand.

// EnsureClaudeSettingsWiring re-asserts what claude's settings.json must carry for us
// — the status hooks and the statusLine that captures rate_limits — right before a
// claude session launches. Both are also wired at agent startup, but settings.json is
// shared and can go stale while the agent keeps running: another build of the agent (a
// dev build under /tmp, an e2e or smoke copy) writes ITS path in, and once that file is
// deleted claude's hooks and statusLine silently stop running — session state freezes
// and the usage capture dies (measured: 6 hours of a fabricated 0% in the usage chip,
// unrecoverable until a workspace restart). Two small JSON reads per launch, writing
// only when something actually changed, repairs it without one.
func EnsureClaudeSettingsWiring(kind string) {
	if a, ok := agentreg.Lookup(kind); ok {
		if p, ok := a.(agents.LaunchPreparer); ok {
			p.PrepareLaunch()
		}
	}
}

// RunSessionStatusHook is `workspace-agent session-status <state> [sid] [codex]`.
// Three callers key the status differently:
//   - claude:   `session-status <state>` — session_id comes from claude's hook JSON
//     on stdin. It is our deterministic sid while claude honours the --session-id we
//     launched with, and an id of claude's own once it has restarted itself;
//     claude.NormalizeHookSID maps it back onto the slot (claude/sid.go).
//   - opencode: `session-status <state> <sid>` — the bundled plugin passes OUR sid
//     directly (no stdin JSON).
//   - codex:    `session-status <state> <sid> codex` — codex generates its OWN
//     session id, so we bake our slot sid into the hook command (-c injection) to
//     key the status, AND read codex's session_id from its hook JSON on stdin to
//     record the slot→codex-id mapping used for `codex resume <id>`.
func RunSessionStatusHook(args []string) {
	state, sid, codexMarker := parseStatusHookArgs(args)
	// Read stdin when claude needs the sid from it, or when codex wants to capture its
	// own session id for resume (status itself is keyed by the baked-in slot sid).
	var h hookInput
	// codexTurn is the turn a codex prompt hook opens, recorded where claude's prompt_id goes
	// (SessionStatus.PromptID). Without it a prompt whose working lands on a working an Esc left
	// behind (no Stop fires) reads as the same turn, records no turn start, and the new turn's
	// end is then taken for the old one's (status.PersistWorkingSince). Stop records none: the
	// pane reverse-heal reads an end's prompt id as claude's (claude.PaneMayReopen).
	var codexTurn string
	if sid == "" || codexMarker {
		in := decodeHookStdin()
		if codexMarker && in.agentID != "" && state == "idle" {
			return // a subagent stopped: the session's own turn goes on
		}
		if codexMarker {
			// codex: status stays keyed by the baked-in slot sid; only capture codex's
			// own session id for `codex resume`. The question/plan/permission payloads
			// are claude-only, so they are intentionally NOT carried over here.
			if in.sessionID != "" {
				codex.RememberSid(sid, in.sessionID)
			}
			codexTurn = codexHookTurn(in)
			// PreCompact / PostCompact: an overlay the reading side lays over the stored
			// state, so the status itself (and the answer-ready notification) is left alone.
			switch state {
			case "compacting", "compacted":
				codex.MarkCompacting(sid, in.turnID, state == "compacting")
				return
			case "working", "idle":
				// A new prompt or a finished turn means no compaction is running; this also
				// closes the mark an interrupted compaction left behind.
				codex.MarkCompacting(sid, "", false)
			}
		} else {
			h = in // claude: sid + pending payloads come from stdin
			// claude's session_id is normally our deterministic sid (we launch with
			// --session-id), but claude drops that flag whenever it restarts itself and
			// then announces an id of its own (internal/agents/claude/sid.go). Keying the
			// status by that id makes the session vanish from the Console mid-run — the
			// state, the pending question/plan and the report matching below are all read
			// by slot sid. Pull it back onto the slot (and remember the drift).
			sid = claude.NormalizeHookStartSID(in.sessionID, in.source)
		}
	}
	if sid == "" {
		return
	}
	// boot: the SessionStart hook. Reset a fresh or resumed session to idle so a stale
	// "working" status file (killed mid-turn, then resumed — no Stop ever fired) doesn't
	// badge working forever. Two guards: (1) skip source=="compact", which resumes the SAME
	// in-flight turn after an auto-compaction — idling it there would false-idle live work;
	// (2) never RecordSessionNotification, since a stale working→idle reset here is not a
	// real answer-ready and must not fire the answer-ready notification.
	if state == "boot" {
		if h.source == "compact" {
			return
		}
		// Carry it over before it is erased (docs/log/75 §75.6.3, trigger 3). This is the
		// moment a session that was folded with a modal open resumes, and the
		// applyPendingPayloads just below erases pending-question/plan/perm — the last
		// catch for paths that went through neither the listing nor halt (a resume right
		// after SIGKILL, say). An already-promoted entry is not overwritten.
		status.PromoteCarried(sid, "stopped")
		status.Persist(sid, "idle")
		status.ResetCalls(sid)
		applyPendingPayloads(sid, "idle", h)
		return
	}
	// message: the MessageDisplay hook fires as the assistant's text streams (before
	// the turn's tool_use — verified: the prose reaches the pending card). We accumulate
	// the chunks so a pending AskUserQuestion can show the prose that preceded it, which
	// isn't in the transcript until the question is answered. Never touches the status.
	if state == "message" {
		status.AppendPendingText(sid, h.delta)
		// The mirror's in-progress reply (#1250) is the session's own text only: a flush fired
		// inside a subagent carries agent_id, and its prose is not this session's reply.
		if h.agentID == "" {
			status.AppendLiveText(sid, status.LiveFlush{
				Prompt: h.promptID, Turn: h.turnID, Msg: h.messageID, Index: h.index, Final: h.final, Delta: h.delta,
			})
		}
		return
	}
	// permtool: a PreToolUse hook for edit/command tools that just records what is
	// about to run (for the permission block's detail) — it fires in EVERY mode, so
	// it must not change the session status.
	if state == "permtool" {
		status.NoteCallStart(sid, h.toolUseID)
		status.WriteLastToolCall(sid, h.toolDetail, h.toolCommand, h.toolUseID)
		// The same hook is how we learn WHERE this session's plan lives: claude writes the
		// plan through its own Write tool, so the path passes through here while the plan is
		// still pending. Nothing else carries it in time — the tool_result that spells the
		// path out arrives only after approval.
		if p := planFileOf(h.filePath); p != "" {
			status.WritePlanFile(sid, p)
		}
		return
	}
	// PostToolUse(*) ends the call in the calls log, a subagent's included: its start was
	// recorded above too, and the subagent guard below may return before the status is touched.
	if state == "working" && h.toolName != "" {
		status.NoteCallEnd(sid, h.toolUseID)
	}
	// The Notification hook fires for several reasons (idle, permission, …); only
	// "permission_prompt" means the session is blocked awaiting a tool-permission
	// decision. Ignore the others so they don't clobber the real state.
	if state == "permission" && h.ntype != "permission_prompt" {
		return
	}
	// A hook carrying agent_id fired INSIDE a subagent, not on the session's own thread
	// (measured on 2.1.252: a subagent's Bash PostToolUse carries agent_id/agent_type and
	// arrives with the SAME session_id as the parent, while the main thread has neither).
	// The working heartbeat on PostToolUse(*) does not tell them apart, so a session that
	// merely has a subagent running in the background claims its own turn is in flight —
	// measured 2026-09-01: sf2ykxk sat at the ready prompt while working was re-stamped
	// every 7-12 seconds, showing as in-progress with a stop button, and the background-work
	// detection (claude.BackgroundWork), which only runs on idle, was never evaluated at all.
	//
	// Re-stamping an EXISTING working is let through: during a foreground subagent's long
	// turn that tool is the only heartbeat, and dropping it brings false-idle back. What is
	// blocked is only a revival from idle — a session working in the background has to stay
	// idle to reach the badge that names what is running (awaiting input · subagent running).
	// Recovering a turn whose working was lost entirely is the job of the pane-reading
	// reverse-heal (agent.go).
	if h.agentID != "" && state == "working" {
		if cur, _ := status.Read(sid); cur.State != "working" {
			return
		}
	}
	previous, _ := status.Read(sid)
	afterPreviousRead()
	// Capture the turn's streamed text BEFORE applyPendingPayloads clears it on idle:
	// it becomes the full-text bridge body (docs/log/37). The operator report itself
	// carries no excerpt (docs/log/30: fact-only, uniform with managed).
	turnText, _ := status.ReadPendingText(sid)
	notifyState, notifyText := state, turnText
	if state == "idle" {
		// turnEndLabel is resolved BEFORE the write, not after: the qualifier it returns
		// (why the turn ended, StateFailed/StateAborted) has to land in the SAME persisted
		// record as the fact that it ended (status.PersistTurnEndReason). RecordSessionNotification
		// below still gets told too — that is what drives the notification and the fast-path
		// wakeup — but the report reconciler (a separate process on this route) no longer
		// needs that call to arrive before its next tick to learn why.
		notifyState, notifyText = turnEndLabel(sid, state, turnText)
		if h.agentID == "" {
			status.ResetCalls(sid)
		}
		end := status.EndedTurn{Reason: turnEndReasonFor(notifyState), PromptID: turnPromptID(sid, h)}
		if codexTurn != "" { // "" for a subagent's hook
			end.Turn = codexTurn
			if end.Reason == "" && status.FirstWorkOpen(sid) {
				end.Question = openQuestionOf(sid)
			}
		}
		status.PersistEndedTurn(sid, state, end)
		if !codexMarker {
			// A finished turn means the transcript has real content; a later missing jsonl is
			// then a deletion, not a session that never talked (claude.ErrTranscriptLost).
			claude.NoteTalked(sid)
		}
	} else if state == "working" {
		// A heartbeat without its own prompt_id (a subagent's, or a hook that carries none)
		// keeps the turn the record already names.
		open := previous.PromptID
		if h.promptID != "" && h.agentID == "" {
			open = h.promptID
		}
		if codexMarker {
			// None (a subagent's hook) is filled in under the lock from the record the write
			// replaces: the record read above may be older than a prompt hook that ran since.
			open = codexTurn
		}
		if h.toolName != "" || h.agentID != "" {
			status.PersistHeartbeat(sid, state, open)
		} else {
			status.PersistOpen(sid, state, open)
		}
	} else {
		h.rev = status.PersistRev(sid, state)
	}
	applyPendingPayloads(sid, state, h)
	RecordSessionNotification(sid, previous.State, notifyState, notifyText)
}

// afterPreviousRead runs right after RunSessionStatusHook reads the record it decides from; tests
// write another hook's record there.
var afterPreviousRead = func() {}

// codexHookTurn is the turn_id of a codex hook on the session's own thread. UserPromptSubmit
// requires it in codex 0.179.0's hook schema, which describes it as the active turn's id; input
// steered into a running turn keeps that turn's. A hook carrying agent_id fired inside a
// subagent, whose turn is not the session's.
func codexHookTurn(in hookInput) string {
	if in.agentID != "" {
		return ""
	}
	return in.turnID
}

// turnPromptID names the turn a Stop hook closes: its own prompt_id, else the one the turn's
// opening hooks recorded. A Stop with neither leaves the ledger empty, which reads as "pane
// decides" — the pre-ledger behaviour. A hook from inside a subagent closes nothing.
func turnPromptID(sid string, h hookInput) string {
	if h.agentID != "" {
		return ""
	}
	if h.promptID != "" {
		return h.promptID
	}
	return status.ReadLivePrompt(sid)
}

// claudeAbortInfo is the transcript-tail verdict (docs/log/47), replaceable in tests.
var claudeAbortInfo = claude.AbortInfo

// turnEndLabel refines the Stop hook's "idle" into what actually ENDED the turn.
//
// Stop's idle says no more than "the turn ended". HOW it ended is in the transcript tail, and
// docs/log/47 already has the implementation that reads it (claude.HealIdle) — but that was
// called only from the pane-driven self-heal path, i.e. when Stop never fired. The premise was
// "claude does not fire Stop when an API error kills a turn", which held for a dropped
// connection.
//
// On a usage-limit 429, though, claude folds the turn up AS COMPLETE (writes turn_duration,
// prints "Brewed for …", fires Stop). Measured 2026-08-05, s6no6jv (a per-model limit). The
// marker reaches idle first, the self-heal's `state != "idle"` guard lets HealIdle sail past,
// and a turn killed by the limit is notified as a completed response. The very hole
// agents.StateFailed was created for (an exhausted balance being indistinguishable from a
// completion) was still open on the TUI path alone.
//
// Other kinds pass straight through: the evidence is specific to claude's jsonl format, and
// AbortInfo looks for sid.jsonl under claude's ConfigDir, so an opencode / codex sid finds
// nothing and it returns ok=false.
func turnEndLabel(sid, state, turnText string) (string, string) {
	if state != "idle" {
		return state, turnText
	}
	a, ok := claudeAbortInfo(sid)
	if !ok {
		return state, turnText
	}
	// Putting the reason in the excerpt is the same contract as managed's MarkTurnEndErr: the
	// report (reason) and the full-text bridge (body) read the failure's reason from here.
	// Pass the reason, not the turn's body.
	if a.Retryable {
		return agents.StateAborted, a.Msg
	}
	return agents.StateFailed, a.Msg
}

// turnEndReasonFor maps the notifier label turnEndLabel resolved (agents.StateFailed /
// StateAborted / a clean "idle") onto the qualifier persisted alongside TurnEnd
// (status.TurnEndReasonFailed / TurnEndReasonAborted). A clean idle carries no reason.
func turnEndReasonFor(notifyState string) string {
	switch notifyState {
	case agents.StateFailed:
		return status.TurnEndReasonFailed
	case agents.StateAborted:
		return status.TurnEndReasonAborted
	}
	return ""
}

// RecordTurnOutcome is the agents.TurnEndRecorder: a Managed turn's end recorded for the
// scheduled run it ended (#1560) — by the input the driver started the turn with when it had
// one, else by the instant the driver saw the end.
func RecordTurnOutcome(sid string, endedAt time.Time, reason string, run agents.TurnRun) {
	for _, m := range session.ListMetas() {
		if session.UUID(m.Dir, m.Name) == sid {
			if run.Known {
				chatx.NoteRunOutcomeFor(m.Name, run.Instr, reason)
			} else {
				chatx.NoteRunOutcome(m.Name, reason, endedAt)
			}
			return
		}
	}
}

func RecordSessionNotification(sid, previous, state, turnText string) {
	RecordSessionNotificationWithTurnEnd(sid, previous, state, turnText, agents.TurnEnd{})
}

func RecordSessionNotificationWithTurnEnd(sid, previous, state, turnText string, end agents.TurnEnd) {
	endedAt := end.At
	kind := ""
	reason := ""
	switch {
	// A turn that ENDED: the marker said "working", or it is GONE. The pane-based idle
	// heal (WireLive / liveStateOf) does status.Remove(sid) whenever the TUI *looks* like
	// it is back at the ready prompt, which a footer-string drift makes fire mid-turn. Its
	// reverse-heal only restores "working" if a poll happens to catch IsBusy, so the
	// marker can simply stay gone — and keying answer-ready on previous=="working" alone
	// then dropped the real Stop on the floor: no answer-ready notification and no operator
	// report (docs/log/30), while the session still read idle (LiveState defaults to idle with
	// no file). A completion must not hinge on a tmux-string heuristic never misfiring, so
	// an absent marker counts as a turn that ended. Interim states (question/plan/
	// permission) stay excluded — they are not completions and must not consume the arm.
	case state == "idle" && (previous == "working" || previous == ""):
		kind = chatx.ReportKindAnswerReady
	// A managed turn that ended in a provider-side error (agents.StateFailed). As an
	// EVENT it is the same terminal completion as answer-ready — the session is back to
	// awaiting input and the instruction's one report must fire and consume the arm — but
	// the report has to say it errored: a silent "the response completed" is exactly how an
	// exhausted opencode Zen balance passed for a finished turn. turnText holds the driver's
	// one-line reason, so it also rides the full-text bridge body below.
	case state == agents.StateFailed && (previous == "working" || previous == ""):
		kind, reason = chatx.ReportKindAnswerReady, chatx.ReportReasonTurnFailed
	// A turn CUT OFF before it answered, by something that clears on its own (a dropped
	// connection, a temporary rate limit). Same terminal event as above — the session is
	// awaiting input and the instruction's one report must fire — but here re-running the turn
	// is the right next move, so the report says so instead of "do not resend until the cause
	// is fixed" (docs/log/47).
	case state == agents.StateAborted && (previous == "working" || previous == ""):
		kind, reason = chatx.ReportKindAnswerReady, chatx.ReportReasonTurnAborted
	case state == "question" && previous != "question":
		kind = "question"
	case state == "plan" && previous != "plan":
		kind = "plan-approval"
	case state == "permission" && previous != "permission":
		// AskUserQuestion/ExitPlanMode may emit an intermediate permission hook.
		if _, ok := status.ReadPendingQuestion(sid); ok {
			return
		}
		if _, ok := status.ReadPendingPlan(sid); ok {
			return
		}
		kind = "permission-request"
	}
	if kind == "" {
		return
	}
	for _, m := range session.ListMetas() {
		if session.UUID(m.Dir, m.Name) != sid {
			continue
		}
		// A plan review loop may be waiting for this plan (#2810). This runs in the status hook's
		// process, so the daemon is asked to take the step.
		if kind == "plan-approval" && planRespondSupported(m.Kind) && len(m.PlanReviewers) > 0 {
			kickPlanAuto(m.Name)
		}
		holdReport := false
		if m.DriverKind() == session.DriverManaged && managedAbortSignalKind(m.Kind) {
			switch state {
			case agents.StateAborted:
				sig, ok := managedAbortSignals.Read(m.Name)
				if !ok {
					sig.At = time.Now().Format(time.RFC3339)
				}
				sig.Msg = turnText
				_ = managedAbortSignals.Write(m.Name, sig)
				a, _ := abortInfoFor(m)
				holdReport = AbortResumeHolds(m.Name, a, time.Now())
			case "idle", agents.StateFailed:
				managedAbortSignals.Remove(m.Name)
				abortResumeStates.Remove(m.Name)
				chatx.ResetAutoResume(m.Name)
			}
		}
		// A turn that finishes scheduled runs with their own delivery raises no answer-ready
		// (#1560): that event goes to the notification center and every chat connection, which is
		// what a silent run asks not to happen and what a run with named targets must not do
		// behind them. The kick below still runs, so the sink delivers the result (failures
		// included) where the schedule asked, or records the run as silent.
		var verdict chatx.TurnVerdict
		if kind == chatx.ReportKindAnswerReady {
			// How the run this turn ended went, kept with the run: the reconciler may settle it
			// together with a later run's end, whose reason is not this run's. A Managed driver
			// records it itself, with the instant it saw the end (RecordTurnOutcome): this call
			// runs later, off its own goroutine.
			if m.DriverKind() != session.DriverManaged {
				chatx.NoteRunOutcome(m.Name, reason, time.Now())
			}
			key := endedAt
			if key == "" {
				key, _ = status.ReadCompletionKey(sid)
			}
			verdict = chatx.TurnVerdictFor(m.Name, reason != "", key)
		}
		ev := notice.New(kind, m.Name, m.Kind, session.Display(m))
		// A turn a usage limit refused does not end its run: the queue waits for the limit, and tells
		// a turn-failed of its own if it closes the run after all (refusedRunWaits).
		if reason == chatx.ReportReasonTurnFailed && endedAt != "" && queueTurnFailureCounts(m) && !status.TurnEndAtLimit(sid, endedAt) {
			// The same turn can reach the Control Plane through the queue close
			// and the outbox. The id agrees with memoCloseFailed in both orders.
			ev.Kind = "turn-failed"
			ev.ID = "turn-failed:" + m.Name + ":" + endedAt
			// Fixed here, not left to Put's metadata re-read: a failed read there reads as own.
			ev.OriginRoot, ev.OriginChild = notice.OriginRootAutorun, false
		}
		// Full-text bridge (docs/log/37, the future direction): carry the turn's final
		// prose on the answer-ready event so a full-text-mode provider can post it. Only
		// answer-ready — interim attention events (question/plan/permission) have
		// no completed turn body. Capped like the operator report excerpt; the
		// provider scrubs secrets and chunks before any wire.
		if kind == chatx.ReportKindAnswerReady {
			// Head-first and generously capped (docs/log/37 Fix 3): the full-text bridge
			// stands in for the Console, so the WHOLE answer rides along (chunkMessage
			// splits it), not a 2000-rune tail like the operator report excerpt.
			if body := chatx.HeadRunes(turnText, chatx.BridgeBodyCap); body != "" {
				ev.Payload["body"] = body
			}
		}
		// P2b (docs/log/37): carry the pending AskUserQuestion payload on the question
		// event so an interact-capable provider can render option buttons.
		if kind == "question" {
			if q, ok := status.ReadPendingQuestion(sid); ok && len(q) > 0 {
				ev.Payload["questions"] = q
			}
		}
		// The plan's buttons carry which presentation they were posted for. The hook writes the
		// payload before it calls this, so the token describes the plan being announced.
		if kind == "plan-approval" {
			ev.PlanToken = planButtonToken(status.PendingPlanID(sid))
		}
		// answer-ready is a terminal event that fires exactly once per turn-end.
		// notice.Put fires for every call, so a spurious second idle hook (heal wipe
		// → status.Remove → another Stop arriving before UserPromptSubmit) would
		// enqueue a duplicate bridge message with the same body. PutOnce with the
		// completion key absorbs duplicates: the key is written once by
		// PersistTurnEndReason (idempotent) and is stored in a separate file that
		// status.Remove does NOT clear, so it survives pane-heal wipes even when the
		// second idle hook fires in a different RFC3339 second. The key is cleared
		// when the next working state is persisted (Persist("working")), so the next
		// turn-end gets a fresh key. Interim events (question / plan-approval /
		// permission) use plain Put — they have their own "previous != state" guards
		// and do not carry turn bodies.
		switch {
		case verdict.Silent, verdict.Routed:
		case kind == chatx.ReportKindAnswerReady:
			key := endedAt
			if key == "" {
				key, _ = status.ReadCompletionKey(sid)
				if key == "" {
					key = ev.CreatedAt
				}
			}
			key = "answer-ready:" + m.Name + ":" + key
			// A turn that failed or was cut off closes the questions it asked.
			if reason == "" && notifyTurnEndOnQuestion(m, end, key, ev) {
				break
			}
			_ = notice.PutOnce(key, ev)
		default:
			_ = notice.Put(ev)
		}
		// One-shot session report to the operator conversation that armed this
		// session (docs/log/30). Only TERMINAL events CONSUME the arm: an instruction's
		// one report must be its COMPLETION, so an interim attention event must not
		// disarm — otherwise the eventual completion never reaches the operator
		// (that was the observed bug). A pending QUESTION / PLAN is additionally
		// reported WITHOUT consuming the arm (handleChatReport keeps it armed for
		// interim kinds), so the operator can relay/answer (answer_session_question)
		// or drive the plan review loop (respond_session_plan); permission stays
		// notification-center only.
		// docs/log/51 Phase 1: on a terminal event this kick is not DELIVERY but a
		// wake-up hint. Whether the arm may be consumed is decided by the reconciler
		// reading the state by level (this function only says what happened, never
		// whether it is time to report).
		if !holdReport && (kind == chatx.ReportKindAnswerReady || kind == "question" || kind == "plan-approval") && chatx.SessionReportPending(m.Name) {
			chatx.KickSessionReport(m.Name, kind, reason)
		}
		return
	}
}

// parseStatusHookArgs decodes the `session-status <state> [sid] [codex]` positional
// args into the state, the (possibly empty) sid, and whether the codex marker is set.
func parseStatusHookArgs(args []string) (state, sid string, codexMarker bool) {
	state = "idle"
	if len(args) > 0 {
		state = args[0]
	}
	if len(args) > 2 && args[2] == codex.StatusHookMarker {
		return state, args[1], true // codex: slot sid baked into the hook command
	}
	if len(args) > 1 {
		return state, args[1], false // opencode plugin path
	}
	return state, "", false // claude: sid comes from stdin
}

// hookInput is the subset of a claude/codex hook's stdin JSON we consume. For the
// AskUserQuestion PreToolUse hook (state=question) the stdin carries the pending
// tool_input.questions — captured so the Console can show/answer the question before
// it lands in the transcript (the tool_use is written only after it's answered).
type hookInput struct {
	rev        string // the status record this hook wrote, not part of its input
	sessionID  string
	questions  json.RawMessage
	plan       string
	message    string
	ntype      string
	toolDetail string
	// toolCommand is a Bash call's whole command (toolDetail keeps only its first line).
	toolCommand string
	delta       string // MessageDisplay: a streaming chunk of the assistant's text
	source      string // SessionStart: startup | resume | clear | compact
	toolName    string // PreToolUse/PostToolUse: which tool fired this hook ("" = not a tool event)
	// MessageDisplay's position of delta: which turn and assistant message it belongs to, and
	// its flush counter within that message. message_id is a display id of claude's own; it
	// cannot be joined to the transcript's message ids. prompt_id names the turn, and
	// UserPromptSubmit / PostToolUse carry it too.
	promptID  string
	turnID    string
	messageID string
	index     int
	final     bool // the message's last flush
	// agentID is claude's agent_id: set only when the hook fired from within a subagent
	// (its own docs: "Use this field (not agent_type) to distinguish subagent calls from
	// main-thread calls"), and empty on the session's own thread — including --agent
	// sessions, where agent_type IS set. So agent_type must not be used in its place.
	agentID string
	// filePath is Write/Edit's target. Kept apart from toolDetail (which is prose for the
	// permission card) because planFileOf has to compare it as a path.
	filePath string
	// PostToolUse(PushNotification): the message the tool raised, whether it went out
	// (tool_response.disabledReason) and the call it came from.
	pushMessage        string
	pushDisabledReason string
	toolUseID          string
}

func decodeHookStdin() hookInput {
	var in struct {
		SessionID        string `json:"session_id"`
		Message          string `json:"message"`           // Notification
		NotificationType string `json:"notification_type"` // Notification
		Delta            string `json:"delta"`             // MessageDisplay (streaming text chunk)
		PromptID         string `json:"prompt_id"`         // MessageDisplay, UserPromptSubmit, PostToolUse
		TurnID           string `json:"turn_id"`           // MessageDisplay
		MessageID        string `json:"message_id"`        // MessageDisplay
		Index            int    `json:"index"`             // MessageDisplay
		Final            bool   `json:"final"`             // MessageDisplay
		ToolName         string `json:"tool_name"`         // PreToolUse
		AgentID          string `json:"agent_id"`          // set only inside a subagent
		Source           string `json:"source"`            // SessionStart (startup/resume/clear/compact)
		ToolInput        struct {
			Questions    json.RawMessage `json:"questions"` // AskUserQuestion
			Plan         string          `json:"plan"`      // ExitPlanMode
			FilePath     string          `json:"file_path"` // Write/Edit
			NotebookPath string          `json:"notebook_path"`
			Path         string          `json:"path"`
			Command      string          `json:"command"` // Bash
			Message      string          `json:"message"` // PushNotification
		} `json:"tool_input"`
		ToolResponse struct {
			DisabledReason string `json:"disabledReason"` // PushNotification
		} `json:"tool_response"`
		ToolUseID string `json:"tool_use_id"` // PreToolUse, PostToolUse
	}
	_ = json.NewDecoder(os.Stdin).Decode(&in)
	return hookInput{
		sessionID:   in.SessionID,
		questions:   in.ToolInput.Questions,
		plan:        in.ToolInput.Plan,
		message:     in.Message,
		ntype:       in.NotificationType,
		delta:       in.Delta,
		promptID:    in.PromptID,
		turnID:      in.TurnID,
		messageID:   in.MessageID,
		index:       in.Index,
		final:       in.Final,
		source:      in.Source,
		toolName:    in.ToolName,
		agentID:     in.AgentID,
		filePath:    in.ToolInput.FilePath,
		toolCommand: bashCommand(in.ToolName, in.ToolInput.Command),
		toolDetail:  permToolDetail(in.ToolName, in.ToolInput.FilePath, in.ToolInput.NotebookPath, in.ToolInput.Path, in.ToolInput.Command),

		pushMessage:        in.ToolInput.Message,
		pushDisabledReason: in.ToolResponse.DisabledReason,
		toolUseID:          in.ToolUseID,
	}
}

// applyPendingPayloads persists/clears the pending AskUserQuestion / ExitPlanMode /
// permission payloads alongside the status (each cleared whenever the session isn't
// in that state) — except that a permission prompt must NOT clear a pending
// question/plan. When AskUserQuestion (or ExitPlanMode) needs approval, its
// permission_prompt fires between that tool's PreToolUse (which captured the question)
// and its PostToolUse, overwriting state to "permission" with an empty questions
// payload. Clearing here would destroy the captured question, so the Console loses the
// options. The question/plan is instead cleared by its own lifecycle
// (PostToolUse→working, idle) — see clearsInteraction for WHICH working counts.
func applyPendingPayloads(sid, state string, h hookInput) {
	if state == "question" && len(h.questions) > 0 {
		status.WritePendingQuestionCall(sid, h.questions, h.toolUseID)
	} else if state != "permission" && clearsInteraction(h.toolName, "AskUserQuestion") {
		status.RemovePendingQuestion(sid)
	}
	if state == "plan" && h.plan != "" {
		status.WritePendingPlanCall(sid, h.plan, h.toolUseID)
	} else if state != "permission" && clearsInteraction(h.toolName, "ExitPlanMode") {
		status.RemovePendingPlan(sid)
	}
	if state == "permission" {
		// Prefer the specific tool detail captured just before the prompt.
		status.PublishPermissionPrompt(sid, h.message, h.rev)
	} else {
		status.RemovePendingPermission(sid)
	}
	// The MessageDisplay text buffer belongs to the in-flight turn: reset it at turn
	// start (UserPromptSubmit→working) and drop it once the turn moves past the question
	// (answered→working, Stop→idle). Kept during "question"/"permission" so a pending
	// question can still surface the prose that preceded it.
	if state == "working" || state == "idle" {
		status.RemovePendingText(sid)
	}
	// Which turn is running, for the streamed reply: UserPromptSubmit and every PostToolUse carry
	// the turn's prompt_id. A message streamed under another id is from an earlier turn — one that
	// ended without Stop, or a flush that landed after it. A subagent's hooks are not this turn.
	//
	// The streamed reply is dropped here, when a turn with a new prompt_id starts, and not at
	// Stop: claude runs Stop before it appends the turn's final assistant row, so removing it
	// at Stop left a poll with neither the streamed text nor the row (measured: 0.4-0.5 s apart).
	// A queued prompt fires UserPromptSubmit mid-turn with the SAME prompt_id, so comparing ids
	// is what keeps that from wiping the reply being written.
	if state == "working" && h.promptID != "" && h.agentID == "" {
		// No recorded prompt says nothing about which turn the file belongs to; keep it.
		if cur := status.ReadLivePrompt(sid); cur != "" && cur != h.promptID {
			status.RemoveLiveText(sid)
		}
		status.WriteLivePrompt(sid, h.promptID)
	}
}

// clearsInteraction reports whether the hook event that carried toolName may clear the
// captured payload of the interaction tool `own` (AskUserQuestion / ExitPlanMode).
//
// PostToolUse(*) is the heartbeat that re-stamps working for every completed tool
// (claude/hooks.go), and since the modal was folded by that same tool's PostToolUse, clearing
// it is fine — as long as the turn runs on a single track. A background subagent or Workflow
// breaks that premise: measured (2026-08-24, claude 2.1.241), a subagent's tools fire
// PreToolUse/PostToolUse with the SAME session_id as the parent.
//
//	{"ev":"pre", tool:"Agent"} → {"ev":"pre", tool:"Bash"} → {"ev":"post", tool:"Bash"} → …
//
// So even with the question modal still up, working arrived every time a background tool
// finished and erased the pending question payload. The payload is written exactly once, at
// AskUserQuestion's PreToolUse (the only call to WritePendingQuestion), so once erased it never
// comes back and the Console is left with nothing but the INERT transcript-derived card — "I
// cannot answer it" (reported by a user).
//
// Clearing is allowed only from that modal's own PostToolUse, or from a state transition that
// carries no tool (UserPromptSubmit's working / Stop's idle / SessionStart's boot).
func clearsInteraction(toolName, own string) bool {
	return toolName == "" || toolName == own
}

// effectiveModal is an alias for status.EffectiveModal (priority question > plan >
// permission). The decision itself belongs to the status package: the display side (claude's
// WireLive / DriveState) has to go through the same resolution and cannot import package main.
func effectiveModal(sid, state string) string { return status.EffectiveModal(sid, state) }

// bashCommand is the command of a Bash call, "" for any other tool.
func bashCommand(tool, command string) string {
	if tool != "Bash" {
		return ""
	}
	return command
}

// permToolDetail renders "Tool · target" for the permission block (target = the file
// or the first line of the command); just the tool name when no recognizable arg.
func permToolDetail(name, file, notebook, path, command string) string {
	if name == "" {
		return ""
	}
	arg := firstNonEmpty(file, notebook, path, command)
	arg = strings.TrimSpace(arg)
	if i := strings.IndexByte(arg, '\n'); i >= 0 {
		arg = arg[:i]
	}
	if r := []rune(arg); len(r) > 100 {
		arg = string(r[:100]) + "…"
	}
	if arg == "" {
		return name
	}
	return name + " · " + arg
}

// managedAbortSignalKind reports whether a Managed session of the kind records abort signals
// from the status hook.
func managedAbortSignalKind(kind string) bool {
	if a, ok := agentreg.Lookup(kind); ok {
		if c, ok := a.(agents.ManagedAbortSignaler); ok {
			return c.ManagedAbortSignals()
		}
	}
	return false
}
