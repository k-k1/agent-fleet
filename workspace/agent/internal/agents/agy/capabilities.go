package agy

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
	"time"
)

// Optional agents capabilities of the agy kind, each delegating to this package's own function.

// ListModels is agents.ModelLister: Models(), unshaped.
func (agentImpl) ListModels(agents.ModelQuery) agents.ModelListing {
	return agents.ModelListing{Models: Models(), Enumerated: -1}
}

// PaneMode is agents.PaneModeReader: this package's PaneMode.
func (agentImpl) PaneMode(pane string) string { return PaneMode(pane) }

// SendWaitsForComposer is agents.PaneModeReader: the "Signing in..." boot screen eats typed
// text entirely (docs/log/32); the composer footer is persistent once drawn.
func (agentImpl) SendWaitsForComposer() bool { return true }

// PaneBootScreen is agents.BootScreenProbe: this package's PaneBootScreen.
func (agentImpl) PaneBootScreen(pane string) bool { return PaneBootScreen(pane) }

// PromptModal is agents.ModalProbe: the first-run screens on the pane (setup_screen.go), else
// the conversation DB's last step (pending.go). It reports ONLY the blocking states
// (SetupScreenState / "question" / "permission"), so "" means nothing is pending.
func (agentImpl) PromptModal(m session.Meta) string {
	// Ahead of the DB: a resumed conversation's last step says nothing about these screens.
	if onSetupScreen(m) {
		return SetupScreenState
	}
	st, _ := Probe(m)
	return st
}

// SkillsLayout is agents.SkillsLayouter: no user-invocable mechanism confirmed yet (docs/log/50
// §7), so the other conventions' SKILL.md trees are offered as foreign entries only.
func (agentImpl) SkillsLayout() agents.SkillsLayout {
	return agents.SkillsLayout{Native: agents.SkillsForeignOnly}
}

// ConnectionStatus is agents.ConnectionStatuser: this package's Status().
func (agentImpl) ConnectionStatus(agents.StatusInputs) map[string]any { return Status() }

// LiveStateTraits reads the lifecycle hooks and conversation DB. The status
// store's working marker is settled by a poll of those sources.
func (agentImpl) LiveStateTraits() agents.LiveStateTraits {
	return agents.LiveStateTraits{State: LiveState, PolledTurnEnd: true, StaleWorkingIdle: true, TurnMark: TurnMark, EndedAfter: EndedAfter, InputSeen: InputSeen, InitialPromptSeen: PromptSeenSince, InitialPromptMark: PromptMark, InputWindow: 45 * time.Second, TurnFailure: turnFailure, QueueTurnFailure: true}
}

// UsageMeasured is agents.UsageMeasurer: usagex.MeasuredNone: no tokens in the transcript.
func (agentImpl) UsageMeasured() string { return usagex.MeasuredNone }

// ProgressSignals is agents.ProgressSignaler: ProgressHooks; its Terminal sessions have no status hook.
func (agentImpl) ProgressSignals() agents.ProgressTraits {
	return agents.ProgressTraits{Signal: agents.ProgressHooks, HooklessStatus: true}
}

// UsageLimitTraits is agents.UsageLimiter: the quota refusal the TUI draws as the last line of a
// refused turn (quota_pane.go). A quota is a window that waiting clears.
func (agentImpl) UsageLimitTraits() agents.UsageLimitTraits {
	return agents.UsageLimitTraits{
		AtLimit: atQuotaLimit, StoppedAtLimit: stoppedAtQuotaLimit, ResetAt: quotaResetAt, RanTurnSince: ranTurnSince,
		CompletedAfterMark: completedAfterMark, RefusalID: refusalID, ListProbe: true,
	}
}
