package claude

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// Optional agents capabilities of the claude kind, each delegating to this package's own
// functions.

// ListModels is agents.ModelLister: the fixed tier aliases (Models) followed by the member's
// registered models the aliases do not already name, compared case-insensitively.
func (agentImpl) ListModels(q agents.ModelQuery) agents.ModelListing {
	list := Models()
	seen := make(map[string]bool, len(list))
	for _, model := range list {
		seen[strings.ToLower(model.ID)] = true
	}
	for _, id := range q.CustomModels {
		if key := strings.ToLower(id); !seen[key] {
			list = append(list, agents.ModelChoice{ID: id, Label: id, Efforts: EffortsFor(id)})
			seen[key] = true
		}
	}
	return agents.ModelListing{Models: list, Enumerated: -1}
}

// PaneMode is agents.PaneModeReader: this package's PaneMode.
func (agentImpl) PaneMode(pane string) string { return PaneMode(pane) }

// SendWaitsForComposer is agents.PaneModeReader: false, a Terminal send is typed without
// waiting for the composer.
func (agentImpl) SendWaitsForComposer() bool { return false }

// SkillsLayout is agents.SkillsLayouter. claude reads <d>/.claude/skills and <d>/.claude/commands
// for the CWD and every ancestor below $HOME, then the personal root (CLAUDE_CONFIG_DIR, where
// AF redirects $HOME/.claude), skills before commands, invoked as "/name"; the CLI's bundled
// skills come from its init frame (measured 2026-07-28 and 2026-09-12, docs/log/50 §7, §9, §10).
func (agentImpl) SkillsLayout() agents.SkillsLayout {
	return agents.SkillsLayout{
		Native:      agents.SkillsScan,
		Invoke:      "/",
		Project:     []agents.SkillRoot{{Rel: ".claude/skills", Form: "skills"}, {Rel: ".claude/commands", Form: "commands"}},
		ProjectDirs: agents.SkillDirsCWDToHome,
		User: []agents.UserSkillRoot{
			{Dir: func() string { return filepath.Join(ConfigDir(), "skills") }, Source: "user", Form: "skills"},
			{Dir: func() string { return filepath.Join(ConfigDir(), "commands") }, Source: "user", Form: "commands"},
		},
		Bundled:     true,
		NativeConvs: []string{".claude/skills"},
		Shared:      &agents.SharedSkillRoot{Origin: ".claude", Dir: func() string { return filepath.Join(ConfigDir(), "skills") }},
	}
}

// TerminalTraits is agents.TerminalTraiter: claude's TUI traps and live-state verdicts, each
// delegating to this package or to tmuxx's claude pane probes.
func (agentImpl) TerminalTraits() agents.TerminalTraits {
	return agents.TerminalTraits{
		AuthExpired:       AuthExpired,
		AuthExpiredFor:    AuthExpiredFor,
		OwnCredential:     OwnsCredential,
		UsageLimitMenu:    tmuxx.AtRateLimitModal,
		AgentsViewActive:  tmuxx.AgentsViewActive,
		LeaveAgentsView:   tmuxx.LeaveAgentsView,
		ModalActive:       tmuxx.ModalActive,
		ShapePrompt:       ShapePrompt,
		PasteLF:           true,
		SubmitDelay:       20 * time.Millisecond,
		ObserveSubmit:     observeSubmit,
		RemoteControlURL:  RemoteSessionURL,
		HookPending:       true,
		TranscriptLines:   true,
		TerminalScreen:    func(pane string) string { st, _ := ClassifyPane(pane); return st },
		HealIdle:          HealIdle,
		InterruptedPrompt: LastUserPrompt,
	}
}

// ConnectionStatus is agents.ConnectionStatuser: this package's Status().
func (agentImpl) ConnectionStatus(agents.StatusInputs) map[string]any { return Status() }

// UsageLimitTraits is agents.UsageLimiter: the pane's /rate-limit-options menu, the transcript
// tail's usage-limit abort (UsageLimitAbort) and its reset instant (ResetAt).
func (agentImpl) UsageLimitTraits() agents.UsageLimitTraits {
	return agents.UsageLimitTraits{
		NativeResume: true,
		PaneMenu:     func(name string) bool { return tmuxx.ReadPane(name).RateLimitMenu },
		AtLimit: func(m session.Meta) (agents.LimitKind, bool) {
			sid := session.UUID(m.Dir, m.Name)
			a, kind, atLimit := UsageLimitAbort(sid)
			if atLimit && apiAccountCredit(m, a.Msg) {
				return "", false
			}
			if !atLimit {
				// A turn claude wrapped up itself at the limit ends without an API error, so the
				// abort above cannot see it (wrapup.go). It is the account's 5-hour / weekly
				// window, which waiting clears.
				if w, ok := WrapUpStop(sid); ok {
					a, kind, atLimit = Abort{At: w.At}, LimitWindow, true
				}
			}
			// A limit recorded before the session switched routes belongs to the route it left;
			// until a turn on the new one ends, the transcript tail still shows it, and reading it
			// as a limit of the new route would open an episode and book a resume against it.
			if atLimit {
				if since := m.RouteSince(); !since.IsZero() && (a.At.IsZero() || a.At.Before(since)) {
					return "", false
				}
			}
			return kind, atLimit
		},
		ResetAt: func(m session.Meta, menu bool, now time.Time) (time.Time, string, bool) {
			sid := session.UUID(m.Dir, m.Name)
			if _, _, aborted := UsageLimitAbort(sid); !aborted {
				// The wrap-up shape has no banner; its instant comes from the captured windows,
				// which is the right material here because the grace window is the account's.
				if w, ok := WrapUpStop(sid); ok {
					return WrapUpResetAt(w, now)
				}
			}
			at, source, ok := ResetAt(sid, now)
			return at, source, bannerGated(source, ok, menu)
		},
		LiftedEarly: LiftedEarly,
		RanTurnSince: func(m session.Meta, at time.Time) bool {
			return RanTurnSince(session.UUID(m.Dir, m.Name), at)
		},
	}
}

// UsageMeasured is agents.UsageMeasurer: usagex.MeasuredExact.
func (agentImpl) UsageMeasured() string { return usagex.MeasuredExact }

// TUIInterrupt is agents.TUIInterrupter: Esc interrupts a running turn (docs/log/133 §1).
func (agentImpl) TUIInterrupt(func() bool) agents.TUIInterruptTraits {
	return agents.TUIInterruptEscape()
}

// StopContinued is agents.StopContinuer: the transcript shows the turn went on after the Stop.
func (agentImpl) StopContinued(_ session.Meta, sid string, marker time.Time) bool {
	return StopContinued(sid, marker)
}

// WarmStatus is agents.StatusWarmer: the first probe runs off the caller's path.
func (agentImpl) WarmStatus() { go Status() }

// ProgressSignals is agents.ProgressSignaler: ProgressHooks.
func (agentImpl) ProgressSignals() agents.ProgressTraits {
	return agents.ProgressTraits{Signal: agents.ProgressHooks}
}

// StopBackgroundBusy is agents.StopBackgroundBusyer: a Terminal session's process tree (a
// run_in_background worker or a background shell loop); a Managed one has no pane to read.
func (agentImpl) StopBackgroundBusy(m session.Meta) bool {
	if m.DriverKind() == session.DriverManaged {
		return false
	}
	return BackgroundBusy(m.Name) || BackgroundShellBusy(m.Name)
}

// KeepsLocalTranscript is agents.LocalTranscriptKeeper: the conversation is a jsonl file the
// Agent holds, so the trash bundles it and removes it.
func (agentImpl) KeepsLocalTranscript() bool { return true }

// PrepareLaunch is agents.LaunchPreparer: re-assert the status hooks and the statusLine that
// captures rate_limits in the shared settings.json.
func (agentImpl) PrepareLaunch() {
	EnsureStatusHooks()
	EnsureStatusLine()
}

// PaneStartMarker is agents.PaneStartMarker.
func (agentImpl) PaneStartMarker() string { return "claude" }

// AnswersPendingQuestion is agents.PendingQuestionAnswerer: the hooks record the pending
// question payload.
func (agentImpl) AnswersPendingQuestion() bool { return true }

// RespondsToPlan is agents.PlanResponder: plan mode and its ExitPlanMode approval are claude's.
func (agentImpl) RespondsToPlan() bool { return true }

// claudeTierAliases are the fixed picker entries; which model an alias runs depends on the
// installed CLI, so pricing "the newest model of that family" would be a guess.
var claudeTierAliases = map[string]bool{"fable": true, "opus": true, "sonnet": true, "haiku": true}

// SuppressesModelInfo is agents.ModelInfoSuppressor: the tier aliases.
func (agentImpl) SuppressesModelInfo(id string) bool { return claudeTierAliases[id] }

// NativeDialect is agents.PlaceholderDialectWriter: ${VAR} (mcpproj.DialectDollarBrace).
func (agentImpl) NativeDialect() string { return "dollar_brace" }

// UsesDeploymentChatModel is agents.ChatModelDefaulter: the historical AF_CHAT_MODEL default.
func (agentImpl) UsesDeploymentChatModel() bool { return true }

// LimitInMessage is agents.MessageLimitReader: this package's LimitInMessage.
func (agentImpl) LimitInMessage(msg string, now time.Time) (agents.MessageLimit, bool) {
	lk, at, ok := LimitInMessage(msg, now)
	if !ok {
		return agents.MessageLimit{}, false
	}
	return agents.MessageLimit{Kind: lk, PerModel: lk != LimitSpend && IsPerModelLimit(msg), ResetAt: at}, true
}

// DeliveryBaseline is agents.DeliveryBaseliner: the conversation and subagent log sizes.
func (agentImpl) DeliveryBaseline(sid string) (logs, subagents map[string]int64) {
	return TranscriptSnapshot(sid), SubagentSnapshot(sid)
}

// ReportsTranscriptBusy is agents.TranscriptBusyReporter.
func (agentImpl) ReportsTranscriptBusy() bool { return true }

// AttentionViaHooks is agents.AttentionHooker.
func (agentImpl) AttentionViaHooks() bool { return true }

// FullTurns is agents.FullTranscriptReader: the whole jsonl, as the export reads it.
func (agentImpl) FullTurns(m session.Meta) []transcript.Turn {
	lines, _, _ := TranscriptRead(session.UUID(m.Dir, m.Name))
	return CollectAllTurns(lines)
}

// FullMoveSource is agents.FullTranscriptReader.
func (agentImpl) FullMoveSource(m session.Meta) ([]transcript.Turn, []string, []transcript.FileEdit) {
	lines, _, _ := TranscriptRead(session.UUID(m.Dir, m.Name))
	return CollectAllTurns(lines), CollectQueued(lines), CollectFileEdits(lines, 0)
}
