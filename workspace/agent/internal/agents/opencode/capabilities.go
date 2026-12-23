package opencode

import (
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// Optional agents capabilities of the opencode kind, each delegating to this package's own
// functions.

// ListModels is agents.ModelLister: Models() shaped by the billing route (CatalogWithRoute).
// One key can open both the Zen (pay-as-you-go) and Go (subscription) providers, so the same
// model name appears under both; whether Zen is shown follows q.CatalogPref. An explicit model
// is never swallowed here: session create validates it against the full, unshaped catalog.
// The route is reported because the empty-menu rescue may have re-shaped with Zen, and the
// Console has to be able to say so (docs/log/103).
//
// The bedrock route's models (BedrockRouteModels) follow the shaped menu while that route is
// offered; they are usable only on it, so the billing preference does not apply to them and the
// Console shows them only with the route chosen.
func (agentImpl) ListModels(q agents.ModelQuery) agents.ModelListing {
	ids := Models()
	list, route := CatalogWithRoute(ids, q.CatalogPref)
	listed := ids
	if extra := BedrockRouteModels(); len(extra) > 0 {
		have := make(map[string]bool, len(list))
		for _, m := range list {
			have[m.ID] = true
		}
		listed = append(append([]string(nil), ids...), extra...)
		for _, id := range extra {
			if !have[id] {
				list = append(list, agents.ModelChoice{ID: id, Label: id})
			}
		}
	}
	return agents.ModelListing{Models: list, Enumerated: len(ids), Listed: listed, Route: route}
}

// PaneMode is agents.PaneModeReader: this package's PaneMode.
func (agentImpl) PaneMode(pane string) string { return PaneMode(pane) }

// SendWaitsForComposer is agents.PaneModeReader: false, because PaneMode is also empty on a
// running TUI that takes keys. A send waits on PaneBooting instead.
func (agentImpl) SendWaitsForComposer() bool { return false }

// PaneBooting is agents.SendBootProbe: this package's PaneBooting.
func (agentImpl) PaneBooting(pane string) bool { return PaneBooting(pane) }

// ScreenModal is agents.SendBootProbe: the permission prompt, which exists only on the pane.
func (agentImpl) ScreenModal(pane string) string {
	if panePermission(pane) {
		return "permission"
	}
	return ""
}

// PromptModal is agents.ModalProbe: a form the shared serve holds for the pane's session
// (TerminalModal); its plugin reports working/idle at most. Terminal route only: the managed driver refuses free text itself
// (ErrQuestionPending).
func (agentImpl) PromptModal(m session.Meta) string { return TerminalModal(m) }

// SkillsLayout is agents.SkillsLayouter: command md files in the working copy's .opencode/command
// and .opencode/commands (both spellings exist in the 1.18.8 binary), then the same two under the
// config dir, invoked as "/name". The working copy root only: discovery under a Subdir has not
// been measured (docs/log/50 §10). Its user root is not shared: it holds nothing but the fleet
// skills, and opencode itself already reads ~/.claude/skills.
func (agentImpl) SkillsLayout() agents.SkillsLayout {
	return agents.SkillsLayout{
		Native:  agents.SkillsScan,
		Invoke:  "/",
		Project: []agents.SkillRoot{{Rel: ".opencode/command", Form: "commands"}, {Rel: ".opencode/commands", Form: "commands"}},
		User: []agents.UserSkillRoot{
			{Dir: func() string { return filepath.Join(paths.OpencodeConfigDir(), "command") }, Source: "user", Form: "commands"},
			{Dir: func() string { return filepath.Join(paths.OpencodeConfigDir(), "commands") }, Source: "user", Form: "commands"},
		},
	}
}

// ManagedLifecycle is agents.ManagedLifecycler: this package's ReconcileManaged, AbortManaged
// and Shutdown.
func (agentImpl) ManagedLifecycle() agents.ManagedLifecycle {
	return agents.ManagedLifecycle{Reconcile: ReconcileManaged, Abort: AbortManaged, Shutdown: Shutdown}
}

// ConnectionStatus is agents.ConnectionStatuser: this package's Status(in.Secrets).
func (agentImpl) ConnectionStatus(in agents.StatusInputs) map[string]any { return Status(in.Secrets) }

// LiveStateTraits is agents.LiveStater: opencode's own store (LiveState), since its status plugin
// is unreliable. Turn ends are the plugin's and the driver's to report (no PolledTurnEnd); the
// turn mark, InputSeen and PromptSeen are only for telling a lost Terminal prompt (delivery.go).
func (agentImpl) LiveStateTraits() agents.LiveStateTraits {
	return agents.LiveStateTraits{State: LiveState, TurnMark: TurnMark, InputSeen: InputSeen, InputWindow: inputWindow, PromptSeen: PromptSeen, InitialPromptSeen: InitialPromptSeen}
}

// UsageMeasured is agents.UsageMeasurer: usagex.MeasuredExact.
func (agentImpl) UsageMeasured() string { return usagex.MeasuredExact }

// DoubleEscGap sits inside opencode 2.x's window: the first Esc only arms "esc again to
// interrupt" and the arm lapses after a few seconds (measured: two Esc 0.5 s apart interrupt,
// one Esc does nothing). The gap is the time /turn holds the request.
const DoubleEscGap = 600 * time.Millisecond

// TUIInterrupt is agents.TUIInterrupter: two Esc within ~1 s. In the subagent detail view
// Escape only navigates, so Up goes first (as /input does); the double Esc after it is not
// measured there, nor is Up itself in docs/log/133.
func (agentImpl) TUIInterrupt(inSubagentView func() bool) agents.TUIInterruptTraits {
	if inSubagentView() {
		return agents.TUIInterruptTraits{Keys: []string{"Up", "Escape", "Escape"}, Gap: DoubleEscGap}
	}
	return agents.TUIInterruptTraits{Keys: []string{"Escape", "Escape"}, Gap: DoubleEscGap, Measured: true}
}

// ProgressSignals is agents.ProgressSignaler: ProgressPaneOnly.
func (agentImpl) ProgressSignals() agents.ProgressTraits {
	return agents.ProgressTraits{Signal: agents.ProgressPaneOnly}
}

// ManagedAbortSignals is agents.ManagedAbortSignaler.
func (agentImpl) ManagedAbortSignals() bool { return true }

// PaneStartMarker is agents.PaneStartMarker.
func (agentImpl) PaneStartMarker() string { return "opencode" }

// SlotSessionID is agents.SlotSessionIDer.
func (agentImpl) SlotSessionID(m session.Meta) string { return SlotSessionID(m) }

// NativeDialect is agents.PlaceholderDialectWriter: {env:VAR} (mcpproj.DialectEnvBrace).
func (agentImpl) NativeDialect() string { return "env_brace" }

// ChatFallbackModel is agents.ChatFallbackModeler.
func (agentImpl) ChatFallbackModel() string { return modelfallback.ChatOpencode }

// AttentionViaHooks is agents.AttentionHooker.
func (agentImpl) AttentionViaHooks() bool { return true }
