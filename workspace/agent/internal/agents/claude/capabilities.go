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
		ConnectorSignIn:   ConnectorSignIn,
		HealIdle:          HealIdle,
		InterruptedPrompt: LastUserPrompt,
	}
}

// ConnectionStatus is agents.ConnectionStatuser: this package's Status().
func (agentImpl) ConnectionStatus(agents.StatusInputs) map[string]any { return Status() }

// UsageLimitTraits is agents.UsageLimiter: the pane's /rate-limit-options menu, the transcript
// tail's usage-limit abort or a turn claude wrapped up at the limit (readLimitTail), and the
// reset instant of either.
//
// ListProbe is on because AtLimit is one read of the transcript's tail window: a queue run whose
// turn claude wrapped up ends with an ordinary Stop, and without the probe it reads idle, and can
// be closed as finished, until the sweep opens the episode up to a minute later.
func (agentImpl) UsageLimitTraits() agents.UsageLimitTraits {
	return agents.UsageLimitTraits{
		NativeResume: true,
		ListProbe:    true,
		PaneMenu:     func(name string) bool { return tmuxx.ReadPane(name).RateLimitMenu },
		AtLimit: func(m session.Meta) (agents.LimitKind, bool) {
			lt := readLimitTail(session.UUID(m.Dir, m.Name))
			a, kind, atLimit := lt.abort, lt.kind, lt.atLimit
			if atLimit && apiAccountCredit(m, a.Msg) {
				return "", false
			}
			if lt.wrapped {
				// The account's 5-hour or weekly window, which waiting clears.
				a, kind, atLimit = Abort{At: lt.wrap.At}, LimitWindow, true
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
			lt := readLimitTail(sid)
			if lt.wrapped {
				// No banner in this shape; the captured windows decide, which is the right material
				// because the grace window is the account's, not a model's.
				return WrapUpResetAt(lt.wrap, now)
			}
			at, source, ok := resetAtFrom(lt.abort, now)
			return at, source, bannerGated(source, ok, menu)
		},
		LiftedEarly: LiftedEarly,
		RanTurnSince: func(m session.Meta, at time.Time) bool {
			// One snapshot: the end_turn of a wrapped-up turn is the stop itself, not work done
			// after it. An episode opened in the same second as that record would otherwise read it
			// as a turn run since, cancel its booking and refuse the resume.
			lt := readLimitTail(session.UUID(m.Dir, m.Name))
			return !lt.wrapped && lt.cleanEnd.After(at)
		},
		RecordedSince: func(m session.Meta, at time.Time) bool {
			// A subagent can keep writing after the main turn has hit its limit.
			newest, ok := transcriptTouched(session.UUID(m.Dir, m.Name), false)
			return ok && newest.After(at)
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
	slot := session.UUID(m.Dir, m.Name)
	_, _, _, history := ReadHistory(slot, false)
	return CollectAllTurns(wholeHistory(history).Lines)
}

// FullMoveSource is agents.FullTranscriptReader.
func (agentImpl) FullMoveSource(m session.Meta) ([]transcript.Turn, []string, []transcript.FileEdit) {
	lines, _, _ := TranscriptRead(session.UUID(m.Dir, m.Name))
	return CollectAllTurns(lines), CollectQueued(lines), CollectFileEdits(lines, 0)
}

// AttributesFirstTurn (agents.FirstTurnAttributer): in the Terminal the af MCP server is a process of
// the session itself, and the Stop hook reports the turn's end.
func (agentImpl) AttributesFirstTurn(driver string) bool { return driver != session.DriverManaged }

// AttachmentInstruction is agents.AttachmentInstructor: claude opens an image only when it is told
// to use its Read tool.
func (agentImpl) AttachmentInstruction() string { return readToolInstructions[0] }
