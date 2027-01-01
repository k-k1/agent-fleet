package sessionx

// Chat-bridge inbound (docs/log/37 P2a): the receive half's landing point in package main.
// The Gateway supervisor lives in internal/bridge, but the session-injection primitives
// live here — so bridge takes an Inject callback (avoids an import cycle) and this file
// supplies it. A reply the bound user posts in a session's Discord thread arrives here as
// injectSessionPrompt(name, text); the session's answer rides the existing answer-ready
// notification back to the same thread (P1 send path) — no extra wiring.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/teamsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

var (
	ErrInjectEmpty           = errors.New("empty prompt")
	errInjectNotRunning      = errors.New("session is not running")
	errInjectQuestionPending = errors.New("a question is awaiting an answer; it can't be free-texted")
	// A plan approval / permission prompt is a DECISION menu: free text would be
	// swallowed and its Enter would confirm the highlighted row (= approve / allow).
	errInjectDecisionPending = errors.New("a decision is awaiting an answer; it can't be free-texted")
	// A chat reply is typed input. For a shell / ssm session that is command execution outside
	// the tenant's connection-source restriction, so those kinds (and unknown ones) are refused
	// here exactly as peer messages and /mcp-input refuse them (peerTargetAllowed).
	errInjectTargetForbidden = errors.New("this session kind cannot receive chat replies")
	// errInjectTyped wraps a failure once the line or its Enter was being typed: unlike every
	// refusal here, the text may already have reached the session, so a caller that retries
	// would deliver it twice. A failure before anything was sent (errPromptNotTyped) is not one.
	// An Agent notice never sees it: injectSessionPrompt counts that case as sent.
	errInjectTyped = errors.New("typing into the pane failed")
	// The composer guards injectSessionPrompt shares with /input (lockComposer): a stop holds the pane, or a stop left
	// text in the input box that this prompt would be appended to. Nothing was typed.
	errInjectStopInProgress = errors.New("a stop is still being delivered to this session")
	errInjectPromptInBox    = errors.New("the stopped message is still in the terminal's input box")
	// An Agent notice is not work the member sent, so it neither starts a turn under a live
	// stop-after-turn arm nor releases it (cancelStopArmOnNewPrompt). Nothing was sent.
	errInjectStopArmed = errors.New("the session is armed to stop after its turn")
	// A stop was delivered while the send waited for the CLI to start. Nothing was typed.
	errInjectStopped = errors.New("the session was stopped while this message was waiting")
)

// agentNotice reports that origin is an Agent notice (a watch, background-wake, stalled-tree or
// shared-copy notice): text the Agent types on its own, which a person did not send.
func agentNotice(origin agents.Origin) bool {
	return origin.Kind == agents.OriginNotice
}

// injectSessionPrompt delivers a free-text prompt into a running session with no HTTP layer —
// the in-process entry point behind chat-bridge inbound (docs/log/37 P2a). It mirrors
// HandleSessionInput's {prompt} branch (session_input.go) but returns errors instead of writing
// an HTTP response, and reuses the same primitives (typeLineAndSubmit / driver Send /
// markSessionWorking) so behavior can't drift. It refuses to free-text a session with a
// pending interaction — typed text mis-answers an AUQ, and in the plan / permission
// dialogs it is swallowed while the Enter confirms approve / allow (same guard as
// submitPromptTUI); P2b will map such answers to buttons instead. A Terminal send takes the same
// composer guards as /input (lockSend, composerCheck), and like /input first waits, up to
// bootWaitBudget, for a CLI that is still starting (bootWatch).
//
// An Agent notice (agentNotice) differs in two ways, so that no notice caller has to repeat them:
// it is refused while a stop-after-turn arm is live and never releases one (it only re-arms a
// session over its spend cap), and a failure after its text may have gone out returns nil, since
// each caller retries an error and would type it twice. The Terminal guards never erase text from
// the input box here: nobody at the Console would see what they took (lateRestoredBlocks).
func injectSessionPrompt(name, prompt string, origin agents.Origin) error {
	return injectPrompt(name, prompt, origin, false, nil, arrivalOf(origin))
}

// injectWaiting is injectSessionPrompt for a text that has waited since then.
func injectWaiting(name, prompt string, origin agents.Origin, since time.Time) error {
	return injectPrompt(name, prompt, origin, false, nil, arrival{Time: since})
}

// injectArmedNotice is injectWaiting for a notice whose turn is allowed something: arm runs as
// the last step before the text goes out, so that no other input can have started the turn. A Managed
// session is never armed.
func injectArmedNotice(name, prompt string, arm func(), since time.Time) error {
	return injectPrompt(name, prompt, agents.Origin{Kind: agents.OriginNotice}, false, arm, arrival{Time: since})
}

// injectLiveSessionPrompt is injectSessionPrompt for a session that must already be running: a
// Managed one is reached through its live handle only and is never resumed for this, so a stop
// that lands after the caller looked is not undone by the delivery (errInjectNotRunning).
func injectLiveSessionPrompt(name, prompt string, origin agents.Origin) error {
	return injectPrompt(name, prompt, origin, true, nil, arrivalOf(origin))
}

func injectPrompt(name, prompt string, origin agents.Origin, liveOnly bool, arm func(), arrived arrival) error {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return ErrInjectEmpty
	}
	if queueEnvelopeForged(prompt) {
		return errors.New(queueForgedMessage)
	}
	if !session.ValidName(name) {
		return fmt.Errorf("invalid session name %q", name)
	}
	// Held from the checks below through the send (ADR 0115 decision 11.1). A moved session
	// refuses with a *lifegate.MovedError, which the chat bridge and the auto-resume watches
	// report like any other refusal.
	lease, err := lifegate.Enter(context.Background(), name)
	if err != nil {
		return err
	}
	defer lease.Release()
	meta, metaOK := session.ReadMeta(name)
	if !metaOK || !peerTargetAllowed(meta.Kind) {
		return errInjectTargetForbidden
	}
	if origin.IsMember() { // the chat bridge's replies; every automatic caller has its own origin
		notePersonAct(name)
		memberWrote(name)
	}
	if err := injectRefusal(name, origin, arrived); err != nil {
		return err
	}
	// Read before any wait: a stop delivered from here on must not be undone by this send.
	stops := stopCount(name)
	if meta.DriverKind() == session.DriverManaged {
		return injectManagedPrompt(lease, meta, prompt, origin, liveOnly, arrived)
	}
	tn := session.TmuxName(name)
	if !tmuxx.HasSession(tn) {
		return errInjectNotRunning
	}
	pane := tmuxx.SessionPaneID(tn)
	if pane == "" {
		return fmt.Errorf("could not resolve session pane for %q", name)
	}
	// The wait for a CLI that is still starting, where submitPromptTUI does it: outside the composer
	// lock, so a stop does not queue behind it, and before the guard, which reads again whatever the
	// wait outlasted. ctx carries no deadline; wait and lastLook bound themselves.
	ctx := context.Background()
	gated := gatesOnBoot(meta.Kind)
	boot := &bootWatch{name: name, pane: pane, kind: meta.Kind}
	// The launch can end during a wait, and a new tmux server hands its pane id out again: the
	// keys go only into the launch this send started with.
	sameLaunch := func() error { return nil }
	if gated {
		sameLaunch = launchCheck(ctx, tn, pane)
		if err := sameLaunch(); err != nil {
			return err
		}
		boot.wait(ctx)
		if err := boot.refusal(ctx, stops); err != nil {
			return injectBootRefusal(err)
		}
		if err := lease.Check(name); err != nil {
			return err
		}
		if err := sameLaunch(); err != nil {
			return err
		}
	}
	// Only the lock here: the box is read once, in the guard right before the text. A first read
	// would lift a stranded or unproven mark on an empty look, and a prompt restored after it
	// (while the paste buffer loads) would then go unseen by the second.
	unlock, err := lockSend(name)
	if err != nil {
		return err
	}
	defer unlock()
	// The baseline is taken before the input lands, as submitPromptTUI does: without it a poll
	// within the settle window could read the previous turn's end off a hook-less kind's source
	// and stamp it as this turn's.
	pre := captureSenderTurnMark(name)
	// The last step before the text goes out, after every wait on the way (the terminal lock, the
	// turn mark's source, the paste buffer): the box first, since its capture can itself wait, and
	// then the state, so that a dialog a held send started or an arm set during any of those waits
	// is still seen. The marks an empty box lifts come off only once the text may have gone out: a
	// send refused or failed with nothing typed leaves them, so a stopped prompt restored after
	// this look still stops the next send. The lock is held until then, so no stop runs between.
	lift := noLift
	plan := ""
	marks := &promptMarks{name: name, prompt: prompt, arrived: arrived, within: agentNotice(origin)} // from the text going out until the working mark is written
	defer marks.release()
	guard := func() error {
		// The plan pending as the looks start, and again after them when there was none: a
		// /messages poll can sweep the plan they pass before a read after them (dialogBeforeEnter).
		p := pendingPlanOf(name)
		blocks, l := composerCheck(name, pane)
		if blocks {
			return errInjectPromptInBox
		}
		// A send that waited has lastLook read the pending dialog, bounded: unbounded here, under the
		// lock, it would keep a stop out.
		if !boot.waited {
			if err := blockedRefusal(guardBlocker(name)); err != nil {
				return err
			}
		}
		if connectorSignInOnPane(meta.Kind, pane) {
			return errInjectDecisionPending
		}
		// A boot that outlasted the wait, or a launch still installing the CLI: the text would be
		// lost and counted as sent.
		if gated {
			err := boot.lastLook(ctx, stops)
			// After every check that can wait, the terminal lock and the paste buffer included.
			if gone := sameLaunch(); gone != nil {
				return gone
			}
			if err != nil {
				return injectBootRefusal(err)
			}
		}
		if err := askRefusal(name, origin, arrived); err != nil {
			return err
		}
		if err := armRefusal(name, origin); err != nil {
			return err
		}
		lift = l
		if p == "" {
			p = pendingPlanOf(name)
		}
		plan = p
		if arm != nil {
			arm()
		}
		marks.take()
		return nil
	}
	teamsx.CloseRun(name)
	err = typeLineAndSubmitGuarded(marks, pane, guard, func() error { return beforeEnter(name, pane, plan, origin.IsMember()) })
	if err == nil || !errors.Is(err, errPromptNotTyped) {
		lift()
	}
	if err != nil {
		if arm != nil {
			teamsx.CloseRun(name) // whatever turn comes next is not known to be this notice's
		}
		if !origin.IsMember() && stoppedByPause(err) {
			return errInjectPaused // not submitted; a text left in the box ends with the pane
		}
		if errors.Is(err, errPromptNotTyped) {
			return unwrapRefusal(err)
		}
		if agentNotice(origin) {
			// The text may have reached the session. Every notice caller retries an error, and a
			// second copy is worse than none (the pending-peer delivery's rule for tmux_failed),
			// so a notice counts as sent. No working mark: the Enter may not have landed.
			log.Printf("inject: %s: notice typing failed after the text went out; counted as sent: %v", name, err)
			rearmAfterNotice(name)
			return nil
		}
		return fmt.Errorf("%w: %w", errInjectTyped, err)
	}
	// A slash command isn't a turn — don't optimistically mark working (mirrors submitPromptTUI),
	// and for the same reason it does not supersede a stop-after-turn arm (docs/log/85).
	if marks.startsTurn() {
		markSessionWorkingFrom(name, pre)
		if agentNotice(origin) {
			rearmAfterNotice(name)
		} else {
			cancelStopArmOnNewPrompt(name)
		}
	}
	marks.submitted()
	return nil
}

// launchCheck returns a check that pane is still the selected pane of tmux session tn, running
// the launch the first call found there. Bounded by finalLookTimeout, since it
// also runs under the terminal lock; a tmux that does not answer refuses the send as starting.
func launchCheck(ctx context.Context, tn, pane string) func() error {
	launch := ""
	return func() error {
		look, cancel := context.WithTimeout(ctx, finalLookTimeout)
		defer cancel()
		now, live, err := tmuxx.PaneOwner(look, tn, pane)
		switch {
		case err != nil:
			return errStillBooting
		case !live:
			return errInjectNotRunning
		case now == "" || (launch != "" && now != launch):
			return errStillBooting
		}
		launch = now
		return nil
	}
}

// unwrapRefusal returns the guard's own refusal out of typeLineAndSubmitGuarded's wrapping, so a
// caller sees errInjectStopArmed or a pending dialog exactly as from the first look; any other
// failure is returned as it is.
func unwrapRefusal(err error) error {
	switch { // a held prompt that was erased again reads like the refusals ahead of the keys
	case errors.Is(err, errSubmitHeld):
		return errStillBooting
	case errors.Is(err, errSubmitStopped):
		return errInjectStopped
	}
	for _, r := range []error{errInjectQuestionPending, errInjectDecisionPending, errInjectStopArmed, errInjectPromptInBox, errStillBooting, errInjectStopped, errInjectNotRunning, errInjectPaused} {
		if errors.Is(err, r) {
			return r
		}
	}
	return err
}

// injectRefusal is the state injectSessionPrompt refuses on: a pending interaction (typed text
// mis-answers it), for an automatic text also a question that waits without a dialog, and for an
// Agent notice a live stop-after-turn arm. It is read once before the
// pane is resolved, and its parts again immediately before the send, because a wait in between
// (the boot, the terminal lock and the turn mark, a Managed resume) can outlast the first reading.
func injectRefusal(name string, origin agents.Origin, arrived arrival) error {
	if err := blockedRefusal(promptBlocker(name)); err != nil {
		return err
	}
	if err := askRefusal(name, origin, arrived); err != nil {
		return err
	}
	return armRefusal(name, origin)
}

// askRefusal keeps an automatic text out of a pane that would take it as the member's answer, and out
// of a session whose project is paused.
func askRefusal(name string, origin agents.Origin, arrived arrival) error {
	if err := errOfArrival(arrivalRefusal(name, arrived)); err != nil {
		return err
	}
	if !origin.IsMember() && holdsAutomaticText(name) {
		return errInjectQuestionPending
	}
	return nil
}

// blockedRefusal is the refusal for promptBlocker's state st, nil when nothing is pending.
func blockedRefusal(st string) error {
	switch st {
	case "":
		return nil
	case "question":
		return errInjectQuestionPending
	}
	return errInjectDecisionPending
}

func armRefusal(name string, origin agents.Origin) error {
	if agentNotice(origin) && stopArmLive(name) {
		return errInjectStopArmed
	}
	return nil
}

// injectBootRefusal puts a boot wait's refusal in the errors injectSessionPrompt's callers know.
// errStillBooting is already one of them; errNotRunning is errInjectNotRunning.
func injectBootRefusal(err error) error {
	var r *sendRefused
	switch {
	case !errors.As(err, &r):
		return err
	case r.blocked != "":
		return blockedRefusal(r.blocked)
	case r.code == "send_stopped":
		return errInjectStopped
	case r == errNotRunning:
		return errInjectNotRunning
	}
	return err
}

// stopArmLive reports a live stop-after-turn arm on name (an expired or unreadable one is none).
func stopArmLive(name string) bool {
	m, ok := session.ReadMeta(name)
	if !ok {
		return false
	}
	_, armed := session.StopArmedAt(m, time.Now())
	return armed
}

// rearmAfterNotice is what an Agent notice does to the arm once it went out: never release one
// (an arm set after the last look survives, whoever set it), but arm a session over its spend
// cap that has none, as any new turn does (rearmOverSpendCap).
func rearmAfterNotice(name string) {
	if m, ok := session.ReadMeta(name); ok {
		rearmOverSpendCap(m, true)
	}
}

// injectManagedPrompt is the managed-session (no tmux pane) counterpart — the non-HTTP core
// of handleManagedInputPrompt (session_io.go).
func injectManagedPrompt(lease *lifegate.Lease, meta session.Meta, prompt string, origin agents.Origin, liveOnly bool, arrived arrival) error {
	if err := lease.Check(meta.Name); err != nil {
		return err
	}
	d, ok := driverOf(meta)
	if !ok {
		return fmt.Errorf("managed driver unavailable for kind %s", meta.Kind)
	}
	var h agents.ThreadHandle
	var err error
	if liveOnly {
		release, rerr := reserveLiveInput(meta)
		if rerr != nil {
			return rerr
		}
		defer release()
		h, err = liveManagedHandle(d, meta)
	} else if deliberateOrigin(origin) {
		h, err = resumeManagedDeliberate(d, meta)
	} else {
		h, err = resumeManaged(d, meta)
	}
	if err != nil {
		return err
	}
	// The resume can take a while; an arm set meanwhile still holds the notice back.
	if agentNotice(origin) && stopArmLive(meta.Name) {
		return errInjectStopArmed
	}
	if err := errOfArrival(arrivalRefusal(meta.Name, arrived)); err != nil {
		return err
	}
	if err := h.Send(agents.TurnInput{Prompt: prompt, Origin: origin}); err != nil {
		return err
	}
	markSessionWorking(meta.Name)
	if agentNotice(origin) {
		rearmAfterNotice(meta.Name)
	} else {
		cancelStopArmOnNewPrompt(meta.Name) // new work supersedes a stop-after-turn arm (docs/log/85)
	}
	return nil
}

// StartBridgeReceiver wires chat-bridge inbound to the injection primitive and starts the
// Gateway supervisor. Each injected message is recorded with its origin so the mirror badges
// the resulting user turn distinctly from self-typed input (docs/log/37 additional requirements, docs/log/30 ②).
func StartBridgeReceiver() {
	bridge.StartReceiver(bridge.ReceiverDeps{
		Inject: func(sessionName, text, source string) (string, error) {
			if err := injectSessionPrompt(sessionName, text, turnOrigin(source, "")); err != nil {
				return injectFailureReason(err), err
			}
			recordInjection(sessionName, text, source)
			recordFleetGraphInstruct(sessionName, source, "", "", text)
			return "", nil
		},
		// P2b: a button click (AskUserQuestion pick / permission / plan decision) is
		// applied structurally (bridge_answer.go), never as free text (contract 6).
		Answer: answerInteraction,
		// P3, brought forward: a reply in the dedicated operator thread runs a turn on the built-in
		// operator assistant conversation (bridge_operator.go); the reply is posted back.
		Operator: runOperatorTurn,
		// "!attach" / "!start" (ADR 0020, note of 2026-11-10; bridge_commands.go).
		CheckAttach: checkChatAttach,
		Start:       startFromChat,
		Localize:    func(ja, en string) string { return Fb(BridgeAnswerEN(), ja, en) },
	})
}

// injectFailureReason maps an injectSessionPrompt error to a short, localized line the
// receiver posts back into the thread so the user knows why their reply was dropped.
// Known cases get a specific hint; anything else is wrapped generically so no dev-facing
// error text leaks to chat. Locale follows the connection's notification language.
func injectFailureReason(err error) string {
	en := BridgeAnswerEN()
	var moved *lifegate.MovedError
	switch {
	case errors.As(err, &moved):
		return Fb(en, "⚠️ このセッションは "+moved.Target+" に移動しました。返信は移動先のセッションへ送ってください",
			"⚠️ This session moved to "+moved.Target+" — reply in that session instead")
	case errors.Is(err, errInjectQuestionPending):
		return Fb(en, "⚠️ 質問への回答待ちです。テキストではなくボタン（または Console）で回答してください",
			"⚠️ A question is awaiting an answer — reply with the buttons (or the Console), not free text")
	case errors.Is(err, errInjectDecisionPending):
		return Fb(en, "⚠️ 承認または許可の判断待ちです。Console を開き、プランはカードで、ツールの許可はターミナルで回答してください",
			"⚠️ A decision is pending. Open the Console to answer a plan from its card or a tool permission request in the terminal.")
	case errors.Is(err, errInjectTargetForbidden):
		return Fb(en, "⚠️ このセッションの種類にはチャットから返信できません（シェル / SSM セッションは対象外です）。Console から操作してください",
			"⚠️ This kind of session can't take chat replies (shell / SSM sessions are excluded) — use the Console")
	case errors.Is(err, errInjectStopInProgress):
		return Fb(en, "⚠️ このセッションへの停止を送っている途中です。少し待ってから返信し直してください",
			"⚠️ A stop is still being delivered to this session — reply again in a moment")
	case errors.Is(err, errInjectPromptInBox):
		return Fb(en, "⚠️ 止めたメッセージが端末の入力欄に残っています。Console の端末で消してから返信し直してください",
			"⚠️ The stopped message is still in the terminal's input box — clear it in the Console's terminal, then reply again")
	case errors.Is(err, errInjectStopped):
		return Fb(en, "⚠️ 返信を送る前にこのセッションが停止されたため、送っていません。必要なら返信し直してください",
			"⚠️ The session was stopped while your reply was waiting, so it wasn't sent — reply again if you still want to")
	case errors.Is(err, errStillBooting):
		return Fb(en, "⚠️ セッションの CLI がまだ起動中です。少し待ってから返信し直してください",
			"⚠️ The session's CLI is still starting — reply again in a moment")
	case errors.Is(err, errSubmitLeft):
		return Fb(en, "⚠️ CLI が返信を受け付けず、文面が端末の入力欄に残っている可能性があります。Console の端末で確認して、送信するか消してください",
			"⚠️ The CLI did not take your reply and it may still be in the terminal's input box — check it in the Console's terminal and submit or clear it there")
	case isGateRefusal(err):
		return Fb(en, "⚠️ セッションの CLI がサインインできていないため、返信を送っていません。Console で接続を確認してください",
			"⚠️ The session's CLI is not signed in, so your reply was not sent — check the connection in the Console")
	case errors.Is(err, errInjectNotRunning):
		return Fb(en, "⚠️ セッションが停止しています。開始してから返信してください",
			"⚠️ The session isn't running — start it, then reply")
	case errors.Is(err, ErrInjectEmpty):
		return "" // nothing typed — no need to explain
	}
	return Fb(en, "⚠️ 返信をセッションに届けられませんでした", "⚠️ Couldn't deliver your reply to the session")
}
