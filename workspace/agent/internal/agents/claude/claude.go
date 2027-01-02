// Package claude holds everything specific to the claude CLI kind: the Agent
// implementation, building the launch command, parsing the jsonl transcript, the
// Connections/Console handlers for auth/settings/usage, the status-hook wiring, the context
// fill and background-work detection. The entry point of the session-status subcommand
// (decoding the hook stdin and applying the pending payload) stays in main.
package claude

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// New returns the claude Agent implementation for the kind registry.
func New() agents.Agent { return agentImpl{} }

// agentImpl is the Agent implementation for the claude kind.
type agentImpl struct{ agents.NoGenericTranscript }

func (agentImpl) Kind() string { return session.KindClaude }

// CanCoordinate implements agents.Coordinating.
func (agentImpl) CanCoordinate(driver string) bool { return driver != session.DriverManaged }

// Caps: claude is the only kind with no official API for branching at a past message
// (docs/log/55), so CanForkAt is served by truncating the transcript jsonl (forkat.go). It
// launches as a TUI only, so unlike the other kinds the capability carries no managed
// condition — whether a launch route can carry a fork point is answered per kind by
// ResolveForkAt.
func (agentImpl) Caps() agents.Caps {
	return agents.Caps{CanFork: true, CanForkAt: true, CanTranscript: true, UsesLabel: true, PermissionChoice: true,
		MCPClient: agents.TriYes}
}

// ForkSource resolves this session's conversation id as the fork source, refusing when
// the jsonl holds no real conversation yet — `claude --resume` would die with "No
// conversation found". The id must be the one claude actually writes under (LiveSID),
// not our slot sid: the fork command resumes it verbatim (sid.go).
func (agentImpl) ForkSource(m session.Meta) (string, error) {
	sid := LiveSID(session.UUID(m.Dir, m.Name))
	if !JSONLResumable(sid) {
		return "", agents.ErrNoConversationToFork
	}
	return sid, nil
}

// ResolveForkAt validates the anchor against this session's own transcript. The value
// travels unchanged: unlike codex, claude's cut is expressed as "the line to stop before",
// which is exactly what the mirror handed out. The work here is refusing the anchors that
// would produce a transcript claude launches but cannot answer in (a tool_use whose
// tool_result fell on the other side of the cut) — see forkat.go for why that matters.
//
// Validating here, at request time, rather than only at launch is deliberate: a refusal
// must reach the user as "this fork point cannot be used" (err.fork_bad_anchor), not as a
// session that starts and dies.
func (agentImpl) ResolveForkAt(m session.Meta, at agents.ForkPoint) (string, error) {
	sid := session.UUID(m.Dir, m.Name)
	lines, path, _ := TranscriptRead(sid)
	if len(lines) == 0 || path == "" {
		return "", agents.ErrNoConversationToFork
	}
	anchor := at.Anchor
	if at.Include {
		// "continue from this message" = cut just before the NEXT user prompt. The meaning
		// of ForkAt (keep everything up to, not including, this uuid) is unchanged, so both
		// the materialization and the launch pass through as they are.
		next, err := nextPromptUUID(lines, anchor)
		if err != nil {
			return "", err
		}
		if next == "" {
			// The last exchange = keep everything. An empty ForkAt falls to the
			// whole-conversation fork route (--fork-session), which produces the same
			// everything-included result, so it is the right answer here.
			return "", nil
		}
		anchor = next
	}
	// Dry run of the real surgery (destination sid is irrelevant to the checks), so the
	// answer here and the behaviour at launch can never disagree.
	if _, err := buildForkLines(lines, anchor, sid); err != nil {
		return "", err
	}
	return anchor, nil
}

func (agentImpl) BuildLaunch(m session.Meta, _ agents.LaunchOpts) (agents.LaunchPlan, error) {
	// A claude session must launch in its real working dir: if the dir is gone (its
	// repo was deleted) we refuse rather than resume the conversation in an unrelated
	// cwd. wireSession reports this as non-resumable.
	if !session.DirExists(m.Dir) {
		return agents.LaunchPlan{}, agents.DirGoneErr(m.Dir)
	}
	// Pre-trust the launch dir so claude doesn't stall on the folder-trust dialog
	// (not skippable via --dangerously-skip-permissions).
	ensureFolderTrusted(m.Dir)
	sid := session.UUID(m.Dir, m.Name)
	// A jsonl can exist yet hold no real conversation — e.g. only a Remote Control
	// "bridge-session" line when RC connected but nothing was said. claude --resume
	// then dies with "No conversation found". Drop such a stub so buildProgram
	// starts fresh (--session-id) instead of resuming.
	// The slot held a conversation and its log is gone: never fall through to a blank
	// `--session-id` start under the old session (see ErrTranscriptLost). Checked before
	// anything else so an older slot log cannot stand in for a deleted live one.
	var notices []string
	SaveUnsaved(sid)
	if err := settleDisputed(sid); err != nil {
		return agents.LaunchPlan{}, err
	}
	if lostTranscript(sid) {
		// The Agent's own copy of the log (backup.go) stands in for the deleted one. A restore
		// that fails on I/O is returned as such: it is not evidence that there is no backup.
		restored, err := RestoreTranscript(sid, m.CWD())
		if err != nil {
			return agents.LaunchPlan{}, fmt.Errorf("%w: %w", ErrTranscriptRestore, err)
		}
		if !restored || lostTranscript(sid) {
			return agents.LaunchPlan{}, ErrTranscriptLost
		}
		notices = append(notices, agents.NoticeTranscriptRestored)
	}
	if JSONLResumable(sid) {
		// Covers slots that talked before the marker existed.
		NoteTalked(sid)
	} else {
		for _, p := range jsonlPaths(sid) {
			_ = os.Remove(p)
		}
	}
	// First launch of a POINT fork (docs/log/55): write our own truncated transcript before
	// the pane starts. buildProgram then finds a jsonl for sid and resumes it — the fork
	// is invisible from there on, exactly like the whole-conversation fork becomes a
	// plain resume after its first launch. A failure must not fall through to
	// `--fork-session`, which would copy the WHOLE conversation the user asked to cut.
	// A marker outlives a failed launch: once the transcript exists the existence test alone would
	// call a retry an ordinary resume and drop the manual-mode start. It is cleared only when the
	// launch plan is complete.
	pointFork := m.ForkAt != "" && m.ForkFrom != "" && (!SessionJSONLExists(sid) || pointForkPending.Read(sid) != "")
	if pointFork {
		pointForkPending.Write(sid, "1")
		if !SessionJSONLExists(sid) {
			if err := MaterializeForkAt(m.ForkFrom, sid, m.ForkAt); err != nil {
				return agents.LaunchPlan{}, fmt.Errorf("発言時点からの分岐を作成できませんでした / could not create the fork at that message: %w", err)
			}
		}
	}
	// No env token is injected: the interactive TUI authenticates from claude's own
	// .credentials.json, written by `claude auth login` via the Connections flow
	// (auth.go). CLAUDE_CODE_OAUTH_TOKEN is headless-only.
	// An explicit route (ADR 0128): its credential rides this pane's environment only, and what
	// would override it is removed from the process. No selection: the launch is exactly what it
	// was, with no environment added and none removed.
	var env, pin, unset []string
	if m.Route != nil {
		rp, err := agentImpl{}.ApplyRoute(m, *m.Route)
		if err != nil {
			return agents.LaunchPlan{}, err
		}
		// The CLI's own settings files can override the route after it starts (route.go).
		if ref := settingsConflict(m.Route.Route, append(userSettingFiles(), projectSettingFiles(m)...)); ref != nil {
			return agents.LaunchPlan{}, ref
		}
		// The CLI asks before it uses an ANTHROPIC_API_KEY from the environment, with No
		// preselected; answer it for this session's own key (settings.go).
		if m.Route.Route == RouteAPI {
			for _, kv := range rp.Env {
				if key, ok := strings.CutPrefix(kv, "ANTHROPIC_API_KEY="); ok {
					if err := approveAPIKey(key); err != nil {
						return agents.LaunchPlan{}, &agents.RouteRefusal{Status: http.StatusConflict, Code: routes.CodeRouteUnavailable,
							Message: "could not pre-approve the Anthropic API key for the CLI (" + err.Error() + "); the session is not started rather than left on the CLI's key prompt, which could run it on the claude.ai login"}
					}
					break
				}
			}
		}
		env = rp.Env
		// What `env -u` removes is also pinned empty in the flag layer, so a settings edit made
		// while the pane runs cannot put it back (pinnedSettings), and the route's own non-secret
		// values are pinned to themselves.
		unset = rp.Unset
		pin = append(append([]string(nil), rp.Unset...), rp.Settings...)
	}
	var limitMode []string
	if m.Route == nil || m.Route.Route == RouteSubscription {
		if LimitResumeMode != nil {
			limitMode = []string{LimitResumeMode()}
			env = append(env, "AF_CLAUDE_LIMIT_RESUME_MODE="+limitMode[0])
		}
	}
	coordinator := ""
	if m.CoordinatorKey != "" {
		coordinator = m.Name
	}
	noteResetLaunch(sid, coordinator != "")
	program := buildProgramPinned(pin, sid, m.Model, m.Effort, m.Mode, m.Label, m.ForkFrom, agents.BypassPermissions(m), pointFork, coordinator, m.RepositorySessionOf != "", limitMode...)
	if m.Route != nil {
		program = routeLaunchProgram(program, unset)
	}
	var onStarted func() error
	if pointFork {
		onStarted = func() error { return clearPointForkMarker(sid) }
	}
	return agents.LaunchPlan{
		Program: program,
		Cwd:     m.CWD(),
		Env:     env,
		Notices: notices,
		// The marker outlives every failure before the pane exists, so a retry is still a
		// first launch; a leftover marker would make a later resume override a mode the user
		// switched to.
		OnStarted: onStarted,
	}, nil
}

// readPane is tmuxx.ReadPane, replaceable in tests.
var readPane = tmuxx.ReadPane

func (agentImpl) WireLive(m session.Meta, alive bool) agents.LiveInfo {
	li := agents.LiveInfo{Resumable: true}
	sid := session.UUID(m.Dir, m.Name)
	// All three are card facts and all three are empty without a transcript, so one possibly
	// remembered miss stands in for three sweeps (display_miss.go).
	if displayHasTranscript(sid, alive) {
		li.RemoteURL = RemoteSessionURL(sid)
		li.Context = withGaugeWindow(latestContext(sid))
		// Read for a stopped session too: on a card the last thing it said is the only clue
		// to what it was doing, and that is most needed for the ones nobody has reopened.
		// Both facts come out of one memoized read of the transcript's tail.
		li.LastSay, li.TokenSpends = TailFacts(sid)
	}
	if alive {
		// Default a live claude with no recorded event yet to idle (it sits at the
		// prompt waiting for input). Hook events refine it.
		//
		// EffectiveModal: AskUserQuestion / ExitPlanMode raise a permission_prompt of their
		// own that overwrites the state with "permission", so the captured payload is taken
		// as the truth. With the bare state, a session showing a question card is the one
		// whose chip claims "waiting for permission" — badge and body disagreeing.
		li.State = status.EffectiveModal(sid, status.LiveState(sid))
		// Every pane-derived verdict is taken from ONE frame, read once (tmuxx.ReadPane).
		// A capture-pane per predicate would cost sessions × poll interval.
		pane := readPane(m.Name)
		// The session is pinned on the usage-limit menu waiting for a human
		// (tmuxx.AtRateLimitModal). The turn is already over, yet that menu carries
		// "Esc to cancel" and replaces the composer together with the mode footer, so the
		// AtIdlePrompt self-heal below misses it permanently. Not catching it here leaves the
		// session stuck at "running" forever (measured 2026-07-31: about 16 hours).
		//
		// HealIdle is called only when the state is not idle — the same guard as the self-heal
		// below. MarkTurnEndErr persists idle, so it does not run on later polls (the menu
		// stays up until a human clears it, so without this every poll would fire another
		// notification and completion report).
		//
		// Expired authentication (docs/log/47 §4-8) is checked BEFORE the limit menu because,
		// of the two conditions that can hold at once, it is the one WAITING DOES NOT FIX: a
		// limit lifts when its time comes, an expired credential moves nothing until the user
		// re-authenticates. The menu's automatic release reads the pane directly
		// (rate_limit_resume.go), so answering auth here does not block that recovery path.
		// Folding the turn that is still recorded as running through HealIdle before saying so
		// is the same shape as the limit case: a turn cut off by a 401 fires no Stop hook, and
		// a session stuck at "running" makes the list lie before the badge ever appears.
		if AuthExpiredFor(m) {
			if li.State != "idle" {
				HealIdle(sid)
			}
			li.State = agents.StateAuth
			return li
		}
		if pane.RateLimitMenu {
			if li.State != "idle" {
				HealIdle(sid)
			}
			li.State = agents.StateBlocked
			return li
		}
		if pane.UsageLimitWait {
			li.UsageLimitWait = true
			li.State = "working"
			return li
		}
		// Self-heal a stale cache: a non-idle state that no longer matches the terminal
		// (killed+resumed, rejected permission, abandoned question) — if the pane is
		// back at the ready prompt, it's idle. HealIdle additionally recognises the one
		// case that IS a real turn end — an API error cut the turn off, so no Stop hook
		// ever fired — and routes it through the notifier instead of silently dropping
		// the completion (docs/log/47).
		//
		// IdleSettled, not Idle: while claude renders an answer it hides the spinner and
		// draws a frame indistinguishable from the ready prompt (measured: 21s per block
		// boundary, byte-identical for up to 11.4s). Healing on that frame badged a
		// session as waiting for input mid-answer — and took the stop button away, fired the
		// completion notification early, and let the idle rules count it as done. The
		// settle window (idlesettle.go) is what tells the two apart.
		if li.State != "idle" && pane.IdleSettled {
			li.State = "idle"
			HealIdle(sid)
		}
		// Idle by hook, but the pane may actually be mid-turn: the "working" status file
		// can go missing (never written, or removed by the self-heal above during a
		// transient prompt frame) and no mid-turn hook rewrites it in bypass mode, so a
		// busy session would wrongly read idle. IsBusy trusts the live TUI (interrupt
		// affordance shown) and persists working — self-limiting to one capture per turn,
		// since the next poll then reads "working" from the file.
		//
		// Not when the Stop hook closed this turn: see PaneMayReopen.
		if li.State == "idle" && pane.Busy && ReopenFromPane(sid) {
			li.State = "working"
		}
		// Still idle: background work may yet be running — surface it so "waiting for input"
		// isn't mistaken for "done".
		if li.State == "idle" {
			li.BackgroundBusy, li.BackgroundBusyReason = BackgroundWork(m.Name, sid)
		}
	} else {
		// Keep the Agent's copy of a stopped session's log current (backup.go).
		backupStopped(m)
		if !session.DirExists(m.Dir) {
			// A stopped claude whose working dir was removed (its repo deleted) can't be
			// resumed there; the Console marks it non-resumable (archive only).
			li.Resumable = false
		}
	}
	return li
}

func (agentImpl) ClearResume(sid string) { _ = StartFresh(sid) }

// UsageTurns implements agents.UsageReader: every turn, usage fields only.
func (agentImpl) UsageTurns(m session.Meta) []transcript.Turn {
	slot := session.UUID(m.Dir, m.Name)
	lines, _, _ := TranscriptRead(slot)
	return stampRoute(m, CollectUsageTurns(withLeftLines(ConversationLogs(slot), lines)))
}

// TextTurns implements agents.TextReader: the chat view's capped parse (newest 1 MiB of text).
func (agentImpl) TextTurns(m session.Meta) []transcript.Turn {
	slot := session.UUID(m.Dir, m.Name)
	_, _, _, history := ReadHistory(slot, false)
	h := wholeHistory(history)
	// The left conversations are read whole, the current one under the cap; the numbers are the
	// mirror's, so that a search hit can be paged to.
	var turns []transcript.Turn
	if h.Base > 0 {
		turns = collectTurns(h.Lines, 0, h.Base, true, false, false, h.Rewound(nil, h.Load(0, h.Base)))
	}
	return append(turns, CollectTurns(h.Lines, h.Base, len(h.Lines))...)
}

// LegacyCappedUsage implements agents.LegacyCappedUsage.
func (agentImpl) LegacyCappedUsage() {}

// SubagentLogs implements agents.SubagentUsageReader.
func (agentImpl) SubagentLogs(m session.Meta) [][]string {
	slot := session.UUID(m.Dir, m.Name)
	logs := SubagentLogs(slot)
	// Claude files an agent under the id of the conversation that started it.
	if chain, ok := readChain(slot); ok {
		ids := []string{LiveSID(slot)}
		for _, c := range chain.Left {
			ids = append(ids, c.ID)
		}
		for _, id := range ids {
			if id == slot || !ownsConversation(slot, id) {
				continue
			}
			for _, p := range SubagentLogs(id) {
				if !slices.Contains(logs, p) {
					logs = append(logs, p)
				}
			}
		}
	}
	return groupByAgent(logs)
}

// SubagentID implements agents.SubagentUsageReader.
func (agentImpl) SubagentID(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	return subagentRel(paths[0])
}

// SubagentTurns implements agents.SubagentUsageReader.
func (agentImpl) SubagentTurns(paths []string) ([]transcript.Turn, error) {
	return SubagentTurns(paths)
}

var (
	_ agents.SubagentUsageReader = agentImpl{}
	_ agents.UsageReader         = agentImpl{}
	_ agents.ForkDiscarder       = agentImpl{}
	_ agents.TextReader          = agentImpl{}
	_ agents.LegacyCappedUsage   = agentImpl{}
)
