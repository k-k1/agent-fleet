package cursor

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
	"time"
)

// Optional agents capabilities of the cursor kind, each delegating to this package's own function.

// ListModels is agents.ModelLister: Models(), unshaped — line-parsed from `cursor-agent models`
// (id - display name, tied to the account — docs/log/40).
func (agentImpl) ListModels(agents.ModelQuery) agents.ModelListing {
	return agents.ModelListing{Models: Models(), Enumerated: -1}
}

// PaneMode is agents.PaneModeReader: this package's PaneMode.
func (agentImpl) PaneMode(pane string) string { return PaneMode(pane) }

// SendWaitsForComposer is agents.PaneModeReader: right after boot there is no composer yet,
// and text typed into the empty pane is lost.
func (agentImpl) SendWaitsForComposer() bool { return true }

// PromptModal is agents.ModalProbe: the approval and build menus read off the pane
// (TerminalModal). Terminal route only: the managed driver refuses free text itself
// (ErrQuestionPending).
func (agentImpl) PromptModal(m session.Meta) string { return TerminalModal(m) }

// SkillsLayout is agents.SkillsLayouter: the ACP advertised list is authoritative (builtin skills,
// global and the project's, measured 2026-07-28); until it arrives, the working copy's
// .cursor/commands and .cursor/skills, invoked as "/name".
func (agentImpl) SkillsLayout() agents.SkillsLayout {
	return agents.SkillsLayout{
		Native:  agents.SkillsAdvertised,
		Invoke:  "/",
		Project: []agents.SkillRoot{{Rel: ".cursor/commands", Form: "commands"}, {Rel: ".cursor/skills", Form: "skills"}},
	}
}

// ManagedLifecycle is agents.ManagedLifecycler: this package's ReconcileManaged, AbortManaged
// and Shutdown.
func (agentImpl) ManagedLifecycle() agents.ManagedLifecycle {
	return agents.ManagedLifecycle{Reconcile: ReconcileManaged, Abort: AbortManaged, Shutdown: Shutdown}
}

// ConnectionStatus is agents.ConnectionStatuser: this package's Status().
func (agentImpl) ConnectionStatus(agents.StatusInputs) map[string]any { return Status() }

// LiveStateTraits is agents.LiveStater: the classification of the JSONL transcript's tail
// (LiveState); no hooks, so that poll is where a Terminal turn ends.
func (agentImpl) LiveStateTraits() agents.LiveStateTraits {
	return agents.LiveStateTraits{State: LiveState, PolledTurnEnd: true, TurnMark: TurnMark, PollMark: pollMark, EndedAfter: EndedAfter, InputSeen: InputSeen, InitialPromptSeen: PromptSeenSince, InitialPromptMark: PromptMark, InputWindow: 30 * time.Second}
}

// UsageMeasured is agents.UsageMeasurer: usagex.MeasuredNone: no tokens in the transcript.
func (agentImpl) UsageMeasured() string { return usagex.MeasuredNone }

// TUIInterrupt is agents.TUIInterrupter: Esc is not a stop here, Ctrl+C is, and only on a
// running turn (docs/log/133 §1).
func (agentImpl) TUIInterrupt(func() bool) agents.TUIInterruptTraits {
	return agents.TUIInterruptCtrlC()
}

// WarmStatus is agents.StatusWarmer: this package's WarmStatus().
func (agentImpl) WarmStatus() { WarmStatus() }

// ProgressSignals is agents.ProgressSignaler: ProgressPaneOnly; its Terminal sessions have no status hook.
func (agentImpl) ProgressSignals() agents.ProgressTraits {
	return agents.ProgressTraits{Signal: agents.ProgressPaneOnly, HooklessStatus: true}
}

// NativeDialect is agents.PlaceholderDialectWriter: ${VAR} (mcpproj.DialectDollarBrace).
func (agentImpl) NativeDialect() string { return "dollar_brace" }

// ConfirmsTerminalSubmit is agents.SubmitRejectionConfirmer.
func (agentImpl) ConfirmsTerminalSubmit() bool { return true }

// ManagedMoveIsMirror is agents.ManagedMoveMirrorer: a Managed cursor session mirrors its CLI run.
func (agentImpl) ManagedMoveIsMirror() bool { return true }
