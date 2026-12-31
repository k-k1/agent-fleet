package sessionx

// Chat-bridge P2b inbound (docs/log/37): apply a Discord button click to a session's
// pending AskUserQuestion / plan / permission — structurally, never via free text
// (ADR0020 contract 6). The Gateway supervisor decodes the click and hands it here as a
// bridge.ParsedInteraction; this is the package-main half (session mutation) wired
// into bridge via ReceiverDeps.Answer, the same import-cycle dodge as Inject.
//
// Scope (v1): the claude/TUI interactive states — the ones the claude hooks record
// with a pending payload (session_status.go). Questions and plans use the same key sequences
// as the Console mirror. Permission notifications direct members to the terminal.
// A managed session's answer needs the live driver interaction id and is deferred
// to the Console (feedback below). Multi-question single-select forms accumulate one
// pick per question (bridge-answers store) and submit once every question is picked.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// bridgeAnswerState accumulates one pick per question for a multi-question
// single-select form (a button click answers a single question; the claude modal
// submits all at once). Keyed by session name; reset when the fingerprint changes
// (a new question form) and cleared on submit / staleness.
type bridgeAnswerState struct {
	Fp    string      `json:"fp"`
	Picks map[int]int `json:"picks"` // question index → chosen option index
}

var bridgeAnswers = fstore.JSON[bridgeAnswerState](paths.AgentStateDir, "bridge-answers", ".json")

// bridgeAnswerMu serializes the pick accumulate→submit read-modify-write: two
// near-simultaneous button clicks would otherwise drop a pick (the form never
// submits) or double-submit on the final pick. One mutex suffices — clicks are
// rare and the critical section is short.
var bridgeAnswerMu sync.Mutex

func clearBridgeAnswer(name string) { bridgeAnswers.Remove(name) }

// answerInteraction is bridge.ReceiverDeps.Answer: apply a decoded button click and
// return a short outcome line the receiver shows on the (now button-less) message.
// Errors are returned for logging; a user-visible outcome always comes back as text.
func answerInteraction(pi bridge.ParsedInteraction) (string, error) {
	en := BridgeAnswerEN()
	// P3: an operator destructive-action approval — not a session answer. It records the
	// decision into the bridge-approvals handshake the gating subprocess is polling.
	if pi.Kind == "op" {
		return bridgeApprovalDecision(pi.Approval, pi.Choice, en)
	}
	if !session.ValidName(pi.Session) {
		return "", fmt.Errorf("invalid session name %q", pi.Session)
	}
	// An answer resumes the turn, and on Managed it Resumes the runtime (ADR 0115 decision 11.1).
	lease, err := lifegate.Enter(context.Background(), pi.Session)
	if err != nil {
		return injectFailureReason(err), nil
	}
	defer lease.Release()
	meta, ok := session.ReadMeta(pi.Session)
	if !ok {
		return Fb(en, "セッションが見つかりません", "Session not found"), nil
	}
	if pi.Kind != "p" {
		notePersonAct(pi.Session) // a member's button click in the chat
	}
	// Managed (codex/opencode/copilot): the answer is a structured Interaction reply
	// to the live driver, not a tmux modal — resolve the driver and Respond by the
	// CURRENT interaction id (managed only ever buttons single-select questions;
	// permission/plan aren't rendered for managed, so a p/pl click there just steers
	// to the Console).
	if meta.DriverKind() == session.DriverManaged {
		if pi.Kind != "q" {
			return Fb(en, "このセッションは Console で回答してください", "Answer this session from the Console"), nil
		}
		return answerManagedQuestion(meta, pi, en)
	}
	switch pi.Kind {
	case "q":
		return answerClaudeQuestion(meta, pi, en)
	case "p":
		return answerClaudePermission(meta, pi.Token, en), nil
	case "pl":
		return answerClaudePlan(meta, pi, en)
	}
	return "", nil
}

// answerClaudeQuestion records a button's option pick and, once every question of
// the form is answered, drives the claude AskUserQuestion modal with the same
// single-select key sequence the Console builds (buildClaudeSeq). Staleness (the
// pending question is gone or changed) is rejected so a late click can't mis-answer.
func answerClaudeQuestion(meta session.Meta, pi bridge.ParsedInteraction, en bool) (string, error) {
	sid := session.UUID(meta.Dir, meta.Name)
	raw, ok := status.ReadPendingQuestion(sid)
	if !ok || len(raw) == 0 {
		clearBridgeAnswer(meta.Name)
		return Fb(en, "この質問はもう回答済みです", "This question was already answered"), nil
	}
	if bridge.QuestionFingerprint(raw) != pi.Fp {
		clearBridgeAnswer(meta.Name)
		return Fb(en, "質問の内容が変わりました", "The question changed — re-check in the Console"), nil
	}
	var qs []transcript.Question
	if err := json.Unmarshal(raw, &qs); err != nil || len(qs) == 0 {
		return "", fmt.Errorf("parse pending questions for %s: %w", meta.Name, err)
	}
	if pi.QI < 0 || pi.QI >= len(qs) || pi.OI < 0 || pi.OI >= len(qs[pi.QI].Options) {
		return Fb(en, "選択肢が範囲外です", "Option out of range"), nil
	}
	picked := qs[pi.QI].Options[pi.OI].Label

	bridgeAnswerMu.Lock()
	defer bridgeAnswerMu.Unlock()
	st, _ := bridgeAnswers.Read(meta.Name)
	if st.Fp != pi.Fp || st.Picks == nil {
		st = bridgeAnswerState{Fp: pi.Fp, Picks: map[int]int{}}
	}
	st.Picks[pi.QI] = pi.OI
	if len(st.Picks) < len(qs) {
		_ = bridgeAnswers.Write(meta.Name, st)
		return questionWaitFeedback(pi.QI, len(qs), picked, en), nil
	}
	// Every question answered — build and send the full single-select sequence.
	pane, err := claudePane(meta.Name)
	if err != nil {
		return "", err
	}
	if err := pressUnlessPausedFor(meta.Name, false, time.Time{}, func() error {
		return sendNamedKeys(pane, buildClaudeSingleSelectKeys(len(qs), st.Picks))
	}); err != nil {
		return pausedAnswerFeedback(err, en)
	}
	markSessionWorking(meta.Name)
	clearBridgeAnswer(meta.Name)
	return questionDoneFeedback(pi.QI, len(qs), picked, en), nil
}

// answerManagedQuestion applies a button pick to a managed session's pending
// AskUserQuestion. Unlike claude (which the hooks record a pending payload for, then
// gets driven with tmux keys), a managed answer is a structured Interaction reply: it
// re-reads the LIVE interaction off the driver (Resume→Snapshot — the same path
// /respond uses), which sidesteps the identifier mismatch between the notification's
// rollout call_id and the driver's live interaction id. Staleness is caught by the
// fingerprint (the questions changed) and by Respond itself (the interaction id moved),
// so a late click can't mis-answer. Multi-question forms accumulate one pick per
// question in the shared bridge-answers store and submit once every question is picked.
func answerManagedQuestion(meta session.Meta, pi bridge.ParsedInteraction, en bool) (string, error) {
	d, ok := driverOf(meta)
	if !ok {
		return Fb(en, "このセッションは Console で回答してください", "Answer this session from the Console"), nil
	}
	h, err := resumeManaged(d, meta)
	if err != nil {
		return "", err
	}
	return applyManagedQuestion(h, meta.Name, pi, en)
}

// applyManagedQuestion is the driver-agnostic core (testable with a fake ThreadHandle):
// snapshot the live interaction, guard staleness by fingerprint, accumulate the pick,
// and Respond once every question is answered.
func applyManagedQuestion(h agents.ThreadHandle, name string, pi bridge.ParsedInteraction, en bool) (string, error) {
	snap, err := h.Snapshot()
	if err != nil {
		return "", err
	}
	inter := snap.Interaction
	// The bridge's buttons are built from a question's options, so an approval has nothing for
	// them to click. Telling the operator which modal is actually open beats "already
	// answered", which would send them looking for a question that was never there.
	if inter != nil && inter.Kind == agents.InteractionApproval {
		clearBridgeAnswer(name)
		return Fb(en, "ツールの承認待ちです。Console で許可／拒否を選んでください",
			"A tool approval is waiting — allow or deny it in the Console"), nil
	}
	if inter == nil || inter.Kind != agents.InteractionQuestion || len(inter.Questions) == 0 {
		clearBridgeAnswer(name)
		return Fb(en, "この質問はもう回答済みです", "This question was already answered"), nil
	}
	raw, err := json.Marshal(inter.Questions)
	if err != nil {
		return "", err
	}
	if bridge.QuestionFingerprint(raw) != pi.Fp {
		clearBridgeAnswer(name)
		return Fb(en, "質問の内容が変わりました", "The question changed — re-check in the Console"), nil
	}
	qs := inter.Questions
	if pi.QI < 0 || pi.QI >= len(qs) || pi.OI < 0 || pi.OI >= len(qs[pi.QI].Options) {
		return Fb(en, "選択肢が範囲外です", "Option out of range"), nil
	}
	picked := qs[pi.QI].Options[pi.OI].Label

	bridgeAnswerMu.Lock()
	defer bridgeAnswerMu.Unlock()
	st, _ := bridgeAnswers.Read(name)
	if st.Fp != pi.Fp || st.Picks == nil {
		st = bridgeAnswerState{Fp: pi.Fp, Picks: map[int]int{}}
	}
	st.Picks[pi.QI] = pi.OI
	if len(st.Picks) < len(qs) {
		_ = bridgeAnswers.Write(name, st)
		return questionWaitFeedback(pi.QI, len(qs), picked, en), nil
	}
	reply := agents.InteractionReply{
		ID: inter.ID, Decision: agents.DecisionAnswer, Answers: buildInteractionAnswers(st.Picks, len(qs)),
	}
	if err := giveAnswer(name, time.Time{}, func() error { return h.Respond(reply) }); err != nil {
		return pausedAnswerFeedback(err, en)
	}
	markSessionWorking(name)
	clearBridgeAnswer(name)
	return questionDoneFeedback(pi.QI, len(qs), picked, en), nil
}

// buildInteractionAnswers maps the accumulated single-select picks to one
// InteractionAnswer per question, in question order (each a single option index —
// multi-select forms never reach here, they stay plain text in the Console).
func buildInteractionAnswers(picks map[int]int, n int) []agents.InteractionAnswer {
	out := make([]agents.InteractionAnswer, n)
	for qi := 0; qi < n; qi++ {
		out[qi] = agents.InteractionAnswer{Options: []int{picks[qi]}}
	}
	return out
}

// planButtonToken is the short form of a status.PendingPlanID that a chat button's id carries
// (Discord caps a custom_id at 100 characters), "" for none.
func planButtonToken(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])[:12]
}

// answerClaudePlan drives claude's plan approval dialog for one button click. The click decides
// only the presentation its button was posted for (pi.Token): a button stays in the chat after
// its plan was handled elsewhere, and by then the session can be waiting on another plan.
//
// It takes the lock and honours the planDecided record of HandleSessionPlanRespond and the Console's
// planKeys, so a plan the Console answered takes no second decision here. In the state "plan" it does not add to that record:
// the state is set before claude draws the dialog, so a quick click can type into nothing, and the
// Console must then still be able to answer. planClicked refuses a second chat click instead.
//
// The dialog's own permission prompt, or a background subagent's tool, overwrites that state while the
// plan waits. The pending plan alone does not prove that the dialog is still up: one rejected in the
// terminal stays pending, and a key would then interrupt the turn that went on or answer another
// tool's prompt. So there the click types only into a dialog it reads on screen (typePlanKey).
func answerClaudePlan(meta session.Meta, pi bridge.ParsedInteraction, en bool) (string, error) {
	defer planRespondLock(meta.Name)()
	sid := session.UUID(meta.Dir, meta.Name)
	// The pane is resolved before the checks, so that nothing slow stands between them and the keys.
	var (
		pane    string
		paneErr error
		dialog  planDialog
	)
	ctx, cancel := context.WithTimeout(context.Background(), planKeyTimeout)
	defer cancel()
	before, _ := status.Read(sid)
	// Until the key is out: a stop or a Console key typed in between would change what it decides,
	// or decide the same plan a second time.
	held := false
	if unlock, ok := lockTerminal(meta.Name, planLockWait); ok {
		defer unlock()
		if gate := planKeyGate(meta.Name); gate.TryLock() {
			defer gate.Unlock()
			held = true
			if before.State != "plan" {
				dialog = readPlanDialog(ctx, meta.Name)
			}
		}
	}
	if before.State == "plan" && held {
		pane, paneErr = claudePane(meta.Name)
	}
	type onFile struct{ state, modal, id string }
	read := func() onFile {
		st, _ := status.Read(sid)
		return onFile{st.State, effectiveModal(sid, st.State), status.PendingPlanID(sid)}
	}
	var now onFile
	if before.State == "plan" {
		now = read()
	} else if f, ok := planIO(ctx, sid, read); ok {
		now = f
	} else {
		return planNothingTyped(en), nil
	}
	id := now.id
	done, _ := planDecided.Load(meta.Name)
	clicked, _ := planClicked.Load(meta.Name)
	if now.modal != "plan" || id == "" || done == id || clicked == id {
		return Fb(en, "この確認はもう完了しています", "This prompt is no longer active"), nil
	}
	if pi.Token != planButtonToken(id) {
		return Fb(en, "このボタンは、いま承認待ちの計画のものではありません。Console で計画を確認してください",
			"This button is not for the plan that is waiting now. Review the plan in the Console."), nil
	}
	if before.State != "plan" || now.state != "plan" {
		return typePlanKey(ctx, meta.Name, sid, id, pi.Choice, dialog, en)
	}
	if !held {
		return planNothingTyped(en), nil
	}
	// A key the Console or /plan-respond typed for this plan: the dialog may still be on screen only
	// because claude has not read it yet.
	if k, known := loadPlanKeys(ctx, sid); !known {
		return planNothingTyped(en), nil
	} else if samePlan(k.Console, id) {
		return Fb(en, "この計画への回答は、Console からすでに送信されています。計画がまだ承認待ちのときは、Console のターミナルで回答してください",
			"A decision for this plan was already sent from the Console. If the plan is still waiting, answer it in the Console terminal."), nil
	}
	if paneErr != nil {
		return "", paneErr
	}
	if err := pressUnlessPausedFor(meta.Name, false, time.Time{}, func() error {
		return sendPlanDecision(meta.Name, pane, pi.Choice)
	}); err != nil {
		return pausedAnswerFeedback(err, en)
	}
	planClicked.Store(meta.Name, id)
	return decisionFeedback(pi.Choice, en), nil
}

// planKeyTimeout bounds the tmux calls and the file accesses of a click outside the state "plan"
// together: it holds planRespondLock and the terminal lock meanwhile, and a decision or a stop from
// elsewhere waits.
var planKeyTimeout = 3 * time.Second

// planLockWait bounds the wait for a stop or a send that has the terminal.
const planLockWait = time.Second

// planDialog is the plan approval dialog as the pane a session was launched in shows it. The zero
// value, also used when the pane could not be read, is no dialog.
type planDialog struct {
	claude.PlanScreen
	pane tmuxx.LaunchPane
}

// readPlanDialog reads the launched pane, not the active one: a member can split the window, and a
// claude of their own there can show a plan of its own.
func readPlanDialog(ctx context.Context, name string) planDialog {
	pane, ok := tmuxx.FindLaunchPane(ctx, name)
	if !ok || pane.InMode {
		return planDialog{}
	}
	screen, err := tmuxx.CapturePaneIDContext(ctx, pane.ID)
	if err != nil {
		return planDialog{}
	}
	return planDialog{PlanScreen: claude.ReadPlanDialog(screen), pane: pane}
}

func planNothingTyped(en bool) string {
	return Fb(en, "何も送信していません。計画はまだ承認待ちの可能性があります。Console で計画を確認してください",
		"Nothing was sent. The plan may still be waiting for approval. Review it in the Console.")
}

// typePlanKey types the decision for the presentation id into the dialog on screen, once the
// hook and transcript, read after the screen, identify the open call (planCallState).
// Whether claude took the key is not known when it returns (planKeys), so the message claims no more
// than the sending, and the session is not marked working: the hook of an approval that took effect
// does that.
func typePlanKey(ctx context.Context, name, sid, id, choice string, dialog planDialog, en bool) (string, error) {
	nothing := planNothingTyped(en)
	if !dialog.Up {
		return nothing, nil
	}
	if open, _ := planCallState(ctx, sid, id); !open || ctx.Err() != nil {
		return nothing, nil
	}
	if choice == "approve" && !dialog.Approves {
		return Fb(en, "端末で承認以外の選択肢が選ばれているため、何も送信していません。Console で計画を確認してください",
			"Nothing was sent: another option is selected in the terminal. Review the plan in the Console."), nil
	}
	if ok, sent := claimChatPlanKey(ctx, sid, id); sent {
		return Fb(en, "この計画への回答は、チャットからすでに送信されています。計画がまだ承認待ちのときは、Console のターミナルで回答してください",
			"A decision for this plan was already sent from the chat. If the plan is still waiting, answer it in the Console terminal."), nil
	} else if !ok {
		return nothing, nil
	}
	went := tmuxx.KeyNotSent
	if err := giveAnswer(name, time.Time{}, func() error {
		went = dialog.pane.SendKey(ctx, planDecisionKey(choice))
		return nil
	}); err != nil {
		releaseChatPlanKey(sid)
		return pausedAnswerFeedback(err, en)
	}
	switch went {
	case tmuxx.KeyNotSent:
		releaseChatPlanKey(sid)
		return nothing, nil
	case tmuxx.KeyUnknown:
		return Fb(en, "回答が送信されたか確認できませんでした。Console のターミナルで計画を確認してください",
			"It could not be confirmed that the decision was sent. Check the plan in the Console terminal."), nil
	}
	if choice == "approve" {
		return Fb(en, "✓ 承認を送信しました。計画がまだ承認待ちのときは、Console のターミナルで回答してください",
			"✓ Approval sent. If the plan is still waiting, answer it in the Console terminal."), nil
	}
	return Fb(en, "✓ 却下を送信しました。計画がまだ承認待ちのときは、Console のターミナルで回答してください",
		"✓ Rejection sent. If the plan is still waiting, answer it in the Console terminal."), nil
}

// buildClaudeSingleSelectKeys reproduces console questionKeys.ts buildClaudeSeq for
// the single-select (no free-text) path: per question, Down×index then Enter (Enter
// selects and auto-advances the tab), then a trailing Enter for the review page's
// "Submit answers". Named keys only — no typed text — so sendNamedKeys suffices.
func buildClaudeSingleSelectKeys(n int, picks map[int]int) []string {
	var keys []string
	for qi := 0; qi < n; qi++ {
		for i := 0; i < picks[qi]; i++ {
			keys = append(keys, "Down")
		}
		keys = append(keys, "Enter")
	}
	return append(keys, "Enter")
}

// answerClaudePermission handles previously posted permission buttons.
func answerClaudePermission(meta session.Meta, expect string, en bool) string {
	switch terminalPermissionResponse(meta, expect) {
	case "no_permission":
		return Fb(en, "この確認はもう完了しています", "This prompt is no longer active")
	case "permission_changed":
		return Fb(en, "別の確認に変わりました。Console のターミナルで内容を確認してください", "The prompt changed. Review it in the Console terminal.")
	default:
		return Fb(en, "Console のターミナルで許可リクエストの内容を確認して回答してください", "Review and answer the permission request in the Console terminal.")
	}
}

// claudePane resolves the running session's tmux pane, erroring like injectSessionPrompt.
func claudePane(name string) (string, error) {
	tn := session.TmuxName(name)
	if !tmuxx.HasSession(tn) {
		return "", errInjectNotRunning
	}
	pane := tmuxx.SessionPaneID(tn)
	if pane == "" {
		return "", fmt.Errorf("could not resolve session pane for %q", name)
	}
	return pane, nil
}

// BridgeAnswerEN reports whether the chat connection's notification language is English
// (feedback lines follow the same locale as the notifications). A button click doesn't
// carry which provider it came from, so with both connected we prefer whichever is set to
// English — the bound user is the same person, so the two locales normally match anyway.
func BridgeAnswerEN() bool {
	s, err := secrets.Load()
	if err != nil {
		return false
	}
	if s.Discord != nil && s.Discord.Lang == "en" {
		return true
	}
	if s.Slack != nil && s.Slack.Lang == "en" {
		return true
	}
	return false
}

func Fb(en bool, ja, ens string) string {
	if en {
		return ens
	}
	return ja
}

// decisionFeedback is the outcome line for an allow/deny/approve/reject click.
func decisionFeedback(choice string, en bool) string {
	switch choice {
	case "allow":
		return Fb(en, "✓ 許可しました", "✓ Allowed")
	case "deny":
		return Fb(en, "✓ 拒否しました", "✓ Denied")
	case "approve":
		return Fb(en, "✓ 承認しました", "✓ Approved")
	case "reject":
		return Fb(en, "✓ 却下しました（修正指示待ち）", "✓ Rejected (awaiting revision)")
	}
	return Fb(en, "✓ 送信しました", "✓ Submitted")
}

func questionWaitFeedback(qi, total int, label string, en bool) string {
	pos := fmt.Sprintf("[%d/%d] ", qi+1, total)
	return pos + Fb(en, "✓ 選択: "+label+"（他の質問の回答待ち）",
		"✓ Chose: "+label+" (waiting for the other questions)")
}

func questionDoneFeedback(qi, total int, label string, en bool) string {
	pos := ""
	if total > 1 {
		pos = fmt.Sprintf("[%d/%d] ", qi+1, total)
	}
	return pos + Fb(en, "✓ 選択: "+label+" — 回答を送信しました",
		"✓ Chose: "+label+" — answers submitted")
}
