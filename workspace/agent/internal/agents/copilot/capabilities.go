package copilot

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
	"time"
)

// Optional agents capabilities of the copilot kind, each delegating to this package's own function.

// ListModels is agents.ModelLister: Models(), unshaped — a PTY scrape of the TUI /model picker
// (live, so it reflects the plan — docs/log/36 addendum; Free offers only Auto, i.e. an empty
// list). Unspecified means auto routing.
func (agentImpl) ListModels(agents.ModelQuery) agents.ModelListing {
	return agents.ModelListing{Models: Models(), Enumerated: -1}
}

// PaneMode is agents.PaneModeReader: this package's PaneMode.
func (agentImpl) PaneMode(pane string) string { return PaneMode(pane) }

// SendWaitsForComposer is agents.PaneModeReader: even with trust pre-written there is no
// composer until the tab UI is drawn, and text sent to the boot screen disappears silently.
func (agentImpl) SendWaitsForComposer() bool { return true }

// PromptModal is agents.ModalProbe: an unfinished permission.requested in events.jsonl
// (LiveState) — the Terminal permission menu and managed's Interaction in the same shape.
func (agentImpl) PromptModal(m session.Meta) string { return LiveState(m) }

// SkillsLayout is agents.SkillsLayouter: no user-invocable mechanism confirmed yet (docs/log/50
// §7), so the other conventions' SKILL.md trees are offered as foreign entries only.
func (agentImpl) SkillsLayout() agents.SkillsLayout {
	return agents.SkillsLayout{Native: agents.SkillsForeignOnly}
}

// ManagedLifecycle is agents.ManagedLifecycler: this package's ReconcileManaged, AbortManaged
// and Shutdown.
func (agentImpl) ManagedLifecycle() agents.ManagedLifecycle {
	return agents.ManagedLifecycle{Reconcile: ReconcileManaged, Abort: AbortManaged, Shutdown: Shutdown}
}

// ConnectionStatus is agents.ConnectionStatuser: this package's Status(in.GithubConnected).
func (agentImpl) ConnectionStatus(in agents.StatusInputs) map[string]any {
	return Status(in.GithubConnected)
}

// LiveStateTraits is agents.LiveStater: the classification of events.jsonl (LiveState); no hooks,
// so that poll is where a Terminal turn ends.
//
// QueueTurnFailure stays off on purpose: it makes a failed turn retire an auto-run as failed, and
// that is only safe where a failure read off the source was verified to be final for the turn.
// That was done for agy's typed executor-error step; a copilot session.error has not been shown
// to end the turn (the CLI can go on after one), so it is reported as a turn failure only, never
// as a reason to close the run. Opt in together with a live check of that.
func (agentImpl) LiveStateTraits() agents.LiveStateTraits {
	return agents.LiveStateTraits{State: LiveState, PolledTurnEnd: true, TurnMark: TurnMark, EndedAfter: EndedAfter, InputSeen: InputSeen, InputSeenFirstPrompt: true, InitialPromptSeen: initialPromptSeen, InputWindow: 30 * time.Second, TurnFailure: polledTurnFailure}
}

// initialPromptSeen is PromptSeenSince as the trait takes it: events.jsonl is read by time, not
// from a mark.
func initialPromptSeen(m session.Meta, since time.Time, _, prompt string) (seen, known bool) {
	return PromptSeenSince(m, since, prompt)
}

// UsageMeasured is agents.UsageMeasurer: usagex.MeasuredPartial: the transcript only carries output tokens.
func (agentImpl) UsageMeasured() string { return usagex.MeasuredPartial }

// NoHeadlessChat is agents.NoHeadlessChat: chatx has no provider for this kind.
func (agentImpl) NoHeadlessChat() {}

// TUIInterrupt is agents.TUIInterrupter: Esc is not a stop here, Ctrl+C is, and only on a
// running turn (docs/log/133 §1).
func (agentImpl) TUIInterrupt(func() bool) agents.TUIInterruptTraits {
	return agents.TUIInterruptCtrlC()
}

// ProgressSignals is agents.ProgressSignaler: ProgressPaneOnly; its Terminal sessions have no status hook.
func (agentImpl) ProgressSignals() agents.ProgressTraits {
	return agents.ProgressTraits{Signal: agents.ProgressPaneOnly, HooklessStatus: true}
}

// NativeDialect is agents.PlaceholderDialectWriter: ${VAR} (mcpproj.DialectDollarBrace).
func (agentImpl) NativeDialect() string { return "dollar_brace" }
