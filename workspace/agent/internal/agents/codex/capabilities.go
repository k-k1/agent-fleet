package codex

import (
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// Optional agents capabilities of the codex kind, each delegating to this package's own function.

// ListModels is agents.ModelLister: Models(), unshaped.
func (agentImpl) ListModels(agents.ModelQuery) agents.ModelListing {
	return agents.ModelListing{Models: Models(), Enumerated: -1}
}

// PaneMode is agents.PaneModeReader: this package's PaneMode.
func (agentImpl) PaneMode(pane string) string { return PaneMode(pane) }

// SendWaitsForComposer is agents.PaneModeReader: false, a Terminal send is typed without
// waiting for the composer.
func (agentImpl) SendWaitsForComposer() bool { return false }

// PromptModal is agents.ModalProbe: the rollout's question (TerminalModal), else the screens the
// Terminal pane draws outside the conversation — the update menu, the lock screen, the
// model-switch nudge — which take a typed line's keys just the same (TerminalScreen). Those stay
// out of TerminalModal, which the chat chip reads as "question". Its hooks report working/idle
// at most; the managed driver refuses free text itself (ErrQuestionPending).
func (agentImpl) PromptModal(m session.Meta) string {
	if q := TerminalModal(m); q != "" {
		return q
	}
	return TerminalScreen(m)
}

// SkillsLayout is agents.SkillsLayouter. codex resolves project skills from the CWD up to the
// git root (.codex/skills and .agents/skills), then $CODEX_HOME/skills, with the bundled .system
// as a root of its own marked "cli"; invocation is a "$name" mention (measured on 0.145 and
// 0.154, docs/log/50 §7, §10).
func (agentImpl) SkillsLayout() agents.SkillsLayout {
	return agents.SkillsLayout{
		Native:      agents.SkillsScan,
		Invoke:      "$",
		Project:     []agents.SkillRoot{{Rel: ".codex/skills", Form: "skills"}, {Rel: ".agents/skills", Form: "skills"}},
		ProjectDirs: agents.SkillDirsCWDToGitRoot,
		User: []agents.UserSkillRoot{
			{Dir: func() string { return filepath.Join(paths.CodexHome(), "skills") }, Source: "user", Form: "skills"},
			{Dir: func() string { return filepath.Join(paths.CodexHome(), "skills", ".system") }, Source: "cli", Form: "skills"},
		},
		NativeConvs: []string{".codex/skills", ".agents/skills"},
		Shared:      &agents.SharedSkillRoot{Origin: ".codex", Dir: func() string { return filepath.Join(paths.CodexHome(), "skills") }},
	}
}

// TerminalTraits is agents.TerminalTraiter: codex 0.145+ shows no mode in its footer (so the
// mirror's mode changes are remembered), its startup update menu takes keystrokes ("Update now"
// exits the process), and its hooks miss an Esc interrupt's turn end and the
// questions, all read off the rollout instead.
func (agentImpl) TerminalTraits() agents.TerminalTraits {
	return agents.TerminalTraits{
		RemembersMode: true,
		TerminalScreen: func(pane string) string {
			if PaneScreen(pane) == "update" {
				return "update"
			}
			return ""
		},
		MissedTurnEnd:    MissedTurnEnd,
		TerminalQuestion: TerminalModal,
		OpenQuestion:     OpenQuestion,
	}
}

// ManagedLifecycle is agents.ManagedLifecycler: this package's ReconcileManaged, AbortManaged
// and Shutdown.
func (agentImpl) ManagedLifecycle() agents.ManagedLifecycle {
	return agents.ManagedLifecycle{Reconcile: ReconcileManaged, Abort: AbortManaged, Shutdown: Shutdown}
}

// ConnectionStatus is agents.ConnectionStatuser: this package's Status().
func (agentImpl) ConnectionStatus(agents.StatusInputs) map[string]any { return Status() }

// LiveStateTraits is agents.LiveStater: a question a Managed session waits on, a Managed turn that
// failed with usageLimitExceeded (IsRateLimited), and the rollout read that settles a Terminal
// create's initial prompt (PromptSeenSince).
func (agentImpl) LiveStateTraits() agents.LiveStateTraits {
	return agents.LiveStateTraits{State: ManagedQuestionState, RateLimited: IsRateLimited, RateLimitedManagedOnly: true, InitialPromptSeen: PromptSeenSince, InitialPromptMark: PromptMark}
}

// UsageLimitTraits is agents.UsageLimiter: Managed only, since a TUI codex leaves nothing that
// says this session's turn died on the limit. codex names one usage limit (usageLimitExceeded),
// the kind waiting clears; its error vocabulary has no spend counterpart, so nothing here is
// agents.LimitSpend. The evidence is the managed handle's last turn error (in memory), else the
// rollout's last task_complete once the handle is gone (IsRateLimitedMeta), and
// the reset instant is the account's own windows (ResetAt).
func (agentImpl) UsageLimitTraits() agents.UsageLimitTraits {
	return agents.UsageLimitTraits{
		ManagedOnly: true,
		AtLimit: func(m session.Meta) (agents.LimitKind, bool) {
			return agents.LimitWindow, IsRateLimitedMeta(m)
		},
		ResetAt: func(_ session.Meta, _ bool, now time.Time) (time.Time, string, bool) {
			return ResetAt(now)
		},
		RefreshEvidence: RefreshAccountUsage,
		LiftedEarly:     LiftedEarly,
		RanTurnSince:    RanTurnSince,
	}
}

// UsageMeasured is agents.UsageMeasurer: usagex.MeasuredExact.
func (agentImpl) UsageMeasured() string { return usagex.MeasuredExact }

// TUIInterrupt is agents.TUIInterrupter: Esc interrupts a running turn (docs/log/133 §1).
func (agentImpl) TUIInterrupt(func() bool) agents.TUIInterruptTraits {
	return agents.TUIInterruptEscape()
}

// StopContinued is agents.StopContinuer. A managed codex ends on turn/completed, which the
// app-server sends after every Stop hook has decided, so only a Terminal session can be fooled.
func (agentImpl) StopContinued(m session.Meta, _ string, marker time.Time) bool {
	return m.DriverKind() != session.DriverManaged && StopContinued(m, marker)
}

// ProgressSignals is agents.ProgressSignaler: ProgressPaneOnly.
func (agentImpl) ProgressSignals() agents.ProgressTraits {
	return agents.ProgressTraits{Signal: agents.ProgressPaneOnly}
}

// StopBackgroundBusy is agents.StopBackgroundBusyer: a Managed codex answers from its thread;
// a Terminal one has no process tree that is read.
func (agentImpl) StopBackgroundBusy(m session.Meta) bool {
	if m.DriverKind() != session.DriverManaged {
		return false
	}
	busy, _ := BackgroundWork(m.Name)
	return busy
}

// ManagedAbortSignals is agents.ManagedAbortSignaler.
func (agentImpl) ManagedAbortSignals() bool { return true }

// PaneStartMarker is agents.PaneStartMarker.
func (agentImpl) PaneStartMarker() string { return "codex" }

// SwitchNeedsStopped is agents.TerminalSwitchGuard: the TUI cannot open a thread the shared
// app-server still has loaded (see release.go), so the switch needs a stopped session.
func (agentImpl) SwitchNeedsStopped() bool { return true }

// DropForTerminalSwitch is agents.TerminalSwitchGuard: codex has no lock to wait on.
func (agentImpl) DropForTerminalSwitch(string) bool { return false }

// ModelRetirement is agents.ModelRetirer: this package's Retirement.
func (agentImpl) ModelRetirement(id string) (agents.ModelRetiring, bool) { return Retirement(id) }

// ChatFallbackModel is agents.ChatFallbackModeler.
func (agentImpl) ChatFallbackModel() string { return modelfallback.ChatCodex }

// AttentionViaHooks is agents.AttentionHooker.
func (agentImpl) AttentionViaHooks() bool { return true }
