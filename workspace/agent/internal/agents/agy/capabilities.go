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

// PromptModal is agents.ModalProbe: the conversation DB's last step (pending.go). It reports
// ONLY the blocking states ("question" / "permission"), so "" means nothing is pending.
func (agentImpl) PromptModal(m session.Meta) string {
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
	return agents.LiveStateTraits{State: LiveState, PolledTurnEnd: true, StaleWorkingIdle: true, TurnMark: TurnMark, EndedAfter: EndedAfter, InputSeen: InputSeen, InputWindow: 45 * time.Second, TurnFailure: turnFailure, QueueTurnFailure: true}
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
	return agents.UsageLimitTraits{AtLimit: atQuotaLimit, ResetAt: quotaResetAt, RanTurnSince: ranTurnSince,
		RecordedSince: recordedSince, ListProbe: true}
}

// recordedSince is agents.UsageLimitTraits.RecordedSince: the conversation DB was written after at.
// A prompt typed into the pane lands there even when its PreInvocation hook was lost. A write that
// is not a turn (the refusal's own step landing late, a checkpoint) reads as one, which only books
// the stop again, as the sweep did before it could tell a stop apart.
func recordedSince(m session.Meta, at time.Time) bool {
	conv := sids.Read(session.UUID(m.Dir, m.Name))
	if conv == "" {
		return false
	}
	mt, ok := dbModTime(conv)
	return ok && mt.After(at)
}
