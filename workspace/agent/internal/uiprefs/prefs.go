package uiprefs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/imagegen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Per-user UI preferences (theme / icon set / fonts / viewer options). The Console
// stores its display settings here so they follow the user across browsers/devices,
// instead of living only in each browser's localStorage. The payload is an opaque
// JSON object owned by the Console; the Agent just persists it verbatim. Stored under
// the denylisted .config/agent-fleet (hidden from the file browser) in the home
// volume, so it survives Stop→Start.
//
// This package holds only the prefs read/write plus the accessors that depend on nothing in
// main. Accessors that reach for feature-side constants and functions (chatProviders,
// defaultAutoTurns, modelHidden, materializeMCPAll, …) and the HTTP handlers stay in
// ui_prefs.go (package main).

const MaxBytes = 64 << 10 // 64 KiB cap on the prefs blob

func Path() string {
	return filepath.Join(paths.HomeDir(), ".config", "agent-fleet", "ui-prefs.json")
}

// BackupPath is where the previous version is parked. A PUT replaces the body wholesale, so
// a blob that accidentally arrives thinner would leave the earlier contents nowhere — the
// reply suggestions' learned data really was lost on every device that way.
func BackupPath() string {
	return Path() + ".prev"
}

// accumulatedPrefKeys are the keys holding accumulated data — settings that build up over
// time and cannot be recreated once lost. Kept to the same membership as the Console's
// ACCUMULATED (console/src/lib/settings.ts).
var accumulatedPrefKeys = []string{
	"quickReplies",
	"quickRepliesPinned",
	"quickRepliesHidden",
	"ssmHostUsage",
	"ssmHostColors",
	"keybindings",
	"hiddenModels",
	"expandThinking",
	"claudeCustomModels",
	"workingSets",
	"ttsVoicePool",
	"ttsUserDict",
	"launchTemplates",
	"launchHistory",
}

// emptyPref reports "there is nothing in it": missing, null, empty string, empty array or
// empty object. Numbers and booleans are excluded — 0 and false are chosen values, not the
// mark of something erased.
func emptyPref(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case []any:
		return len(t) == 0
	case map[string]any:
		return len(t) == 0
	default:
		return false
	}
}

// ShrunkKeys returns the accumulated keys that held content before and become empty (or
// missing) with this PUT. The user may be clearing them deliberately (Settings > Keys, "erase
// every learned suggestion"), so the write is not rejected — rejecting would break a
// legitimate operation. Instead the previous version is parked in .prev and what shrank is
// logged; without that trace, finding the cause took cross-checking transcripts against
// mtimes.
func ShrunkKeys(before, after map[string]any) []string {
	var out []string
	for _, k := range accumulatedPrefKeys {
		old, had := before[k]
		if !had || emptyPref(old) {
			continue
		}
		if now, ok := after[k]; !ok || emptyPref(now) {
			out = append(out, k)
		}
	}
	return out
}

// Read loads the raw prefs blob from disk — the same file handleGetUIPrefs
// serves over HTTP — for same-process feature gates that don't need (and shouldn't
// pay for) an HTTP round trip. Any read/parse failure returns an empty map, same
// fallback as the handler, so a corrupt/missing file just means "nothing set".
func Read() map[string]any {
	b, err := os.ReadFile(Path())
	if err != nil || len(b) == 0 {
		return map[string]any{}
	}
	var obj map[string]any
	if json.Unmarshal(b, &obj) != nil {
		return map[string]any{}
	}
	return obj
}

// AutoTitleSuggest is the ON/OFF for SESSION title suggestion — the automatic banner
// plus the manual title-suggest endpoint (Settings > AI assistance). The chat side gates on
// AssistantTitleSuggest and branch names on BranchSuggest: one AI-assistance feature, one key.
// Branch names used to ride on THIS key, which no label or note ever mentioned
// (docs/log/84). Missing/invalid key ⇒ true, matching the frontend's
// DEFAULTS.autoTitleSuggest (settings.ts) so pre-feature clients get it without an
// explicit opt-in.
func AutoTitleSuggest() bool {
	v, ok := Read()["autoTitleSuggest"].(bool)
	return !ok || v
}

// BranchSuggest is the ON/OFF for the branch-name AI suggestion (Settings > AI assistance).
// Falls back to AutoTitleSuggest when the key is absent — that is where this gate
// used to live, so a client that explicitly turned title suggestions off keeps
// branch names off too until it writes the new key.
func BranchSuggest() bool {
	if v, ok := Read()["branchSuggestEnabled"].(bool); ok {
		return v
	}
	return AutoTitleSuggest()
}

// EditSuggest is the ON/OFF for the File pane's AI edit suggestion (Settings > AI assistance).
// Missing/invalid ⇒ true: the feature shipped before it had a setting at all, so the
// absent key means "the historical behaviour", not "off".
func EditSuggest() bool {
	v, ok := Read()["editSuggestEnabled"].(bool)
	return !ok || v
}

// MirrorTranslate is the ON/OFF for the mirror's per-answer translation button (Settings > AI
// assistance, docs/log/97). Missing/invalid ⇒ true, matching the frontend's
// DEFAULTS.mirrorTranslateEnabled: the button costs nothing until someone presses it, so the
// default is "offered", and a deployment that does not want the spend turns it off.
func MirrorTranslate() bool {
	v, ok := Read()["mirrorTranslateEnabled"].(bool)
	return !ok || v
}

// PlanUpdate is the ON/OFF for the chat plan's explicit "refresh" button (Settings > AI
// assistance, docs/log/103 §103.3-2). Missing/invalid ⇒ true: before this key existed the
// feature had no gate at all — HandleChatPlanRefresh ran unconditionally — so a missing key
// means "the historical behaviour", the same reasoning as EditSuggest.
func PlanUpdate() bool {
	v, ok := Read()["planUpdateEnabled"].(bool)
	return !ok || v
}

// ChatReplySuggest is the ON/OFF for the CHAT's own ✨ reply suggestion (Settings > AI
// assistance, docs/log/103 §103.3-3/§103.9). Before docs/log/103 the chat read
// `sessionx.ReplySuggestEnabled` — the MIRROR's gate — through a ui-prefs key
// (`replySuggest`) nothing ever wrote (docs/log/103-review §0.2), so the chat toggle silently
// did nothing since the feature shipped. `assistantReplySuggestEnabled` is a real, own key now.
//
// Missing ⇒ fall back to the mirror's `replySuggestEnabled` (same shape as BranchSuggest falling
// back to AutoTitleSuggest above): an explicit legacy OFF there must keep the chat's ✨ off too,
// until the Console's own migration (settings.ts migrateAiAssistPrefs) writes the split key back
// — that migration is in-memory and only reaches ui-prefs.json on the user's NEXT save, so
// without this fallback the server enforces nothing in between (103-impl-review 重大5: the
// exact failure §103.3-3 fixed on the mirror side, reappearing on the chat side). The read is
// inlined rather than calling sessionx.ReplySuggestEnabled: sessionx imports uiprefs, not the
// other way around.
func ChatReplySuggest() bool {
	if v, ok := Read()["assistantReplySuggestEnabled"].(bool); ok {
		return v
	}
	v, ok := Read()["replySuggestEnabled"].(bool)
	return !ok || v
}

// OpencodeCatalog is how the opencode launch-model list is shaped (Settings >
// Agents > opencode, ui-prefs opencodeCatalog). One key serves both opencode.ai
// billing routes, so the same model can appear as opencode/… (Zen, metered) and
// opencode-go/… (the Go subscription); a Go subscriber rarely wants the metered twins
// in the list at all. Read live per request — the Console picker and the MCP
// list_models both go through handleAgentModels, so one preference shapes both.
func OpencodeCatalog() string {
	v, _ := Read()["opencodeCatalog"].(string)
	return opencode.CatalogPref(v)
}

// LcppEnabled is the user's own display setting for the lcpp kind (Settings > Agents >
// llama.cpp, ui-prefs lcppEnabled, docs/log/105 §106.2). Missing/invalid ⇒ true: an opt-out
// default, so upgrading a deployment that already launches lcpp today does not silently
// start refusing it. handleConnectionsGet mirrors this into GET /connections as the
// signpost registry.ts's available() hides the launch menus behind; HandleCreateSession is
// the actual gate (session_handlers.go), enforced regardless of how the create arrived
// (Console, af's MCP, or a direct POST /sessions).
func LcppEnabled() bool {
	v, ok := Read()["lcppEnabled"].(bool)
	return !ok || v
}

// AgentEnabled is the member's own on/off switch for a harness (ADR 0138 D16, D10a: the member
// layer), ui-prefs agentEnabled[<kind>]. Missing or not a boolean ⇒ on: absent means allowed, so
// an upgrade switches nothing off. Only an explicit false switches the kind off. lcpp's older
// switch (LcppEnabled) is read beside it, not folded into it.
func AgentEnabled(kind string) bool {
	m, _ := Read()["agentEnabled"].(map[string]any)
	v, ok := m[kind].(bool)
	return !ok || v
}

// PeerMessaging is the ON/OFF for session-to-session messaging (docs/log/58 / ADR 0041,
// ui-prefs peerMessaging). Missing/invalid ⇒ **false**: this one is opt-in, unlike
// AutoTitleSuggest. Letting sessions type into each other widens the injection surface
// (a session that read a poisoned repo can now reach every other session), so it has to
// be a deliberate choice rather than something a fleet inherits by upgrading.
func PeerMessaging() bool {
	v, _ := Read()["peerMessaging"].(bool)
	return v
}

// PRFeedback is the ON/OFF for the PR feedback watch (#3129, ui-prefs prFeedback): a failed CI
// run or new review feedback on a session's PR is injected into that session, which may start it
// when it is stopped. Missing/invalid ⇒ **false**: it spends turns, and starts sessions, without
// anyone asking, so a fleet turns it on knowingly rather than finding it on after an upgrade.
func PRFeedback() bool {
	v, _ := Read()["prFeedback"].(bool)
	return v
}

// ImageGeneration is the ON/OFF for the image generation tool (ADR 0069, ui-prefs
// imageGeneration). Missing/invalid ⇒ **false**, like PeerMessaging and for a comparable
// reason: every generated image spends the user's ChatGPT plan quota (3-5x faster than a text
// turn), from sessions that are not Codex sessions and would otherwise never touch it. A
// fleet must not inherit that by upgrading.
func ImageGeneration() bool {
	v, _ := Read()["imageGeneration"].(bool)
	return v
}

// FleetSpawn is the ON/OFF for session steering (ADR 0073, ui-prefs sessionFleetSpawn):
// starting sessions and driving the ones started that way. Missing/invalid ⇒ **false**, and for
// the strongest reason of the remaining switches — this is the one that spends real resources on
// the shared host without a person in the loop.
//
// It used to require fleet observation, which is how a caller watches what it started. That
// conjunction is gone because observation is no longer optional: every session has
// get_session_status.
func FleetSpawn() bool {
	v, _ := Read()["sessionFleetSpawn"].(bool)
	return v
}

// SessionSearch is the ON/OFF for the af MCP's search_sessions (ADR 0110 decision 6, ui-prefs
// sessionSearch). Missing/invalid ⇒ **true**, unlike the switches above: it only reads, and what
// it reads — this user's own transcripts — a session's shell can already open as the same uid.
// The switches that default off guard writing into other sessions or spending quota and host
// resources, which this does not. The Console's own search ignores it.
func SessionSearch() bool {
	v, ok := Read()["sessionSearch"].(bool)
	return !ok || v
}

// AgentMemory is the ON/OFF for the af MCP's memory_* tools (ADR 0108, ui-prefs agentMemory).
// Missing/invalid ⇒ **false**: a memory one session saves is read by every kind in later
// sessions, so a member turns that on knowingly rather than finding it on after an upgrade.
func AgentMemory() bool {
	v, _ := Read()["agentMemory"].(bool)
	return v
}

// ExternalMemory is the member's setting for agents outside Agent Fleet reaching AF memory through
// the Control Plane's /mcp (#1988, ui-prefs externalMemory): "off", "read" or "write". Missing or
// anything else ⇒ "off". It is separate from AgentMemory: that one governs the sessions in this
// workspace, this one a client on another machine, and text that leaves the workspace's egress
// controls is why the default is off.
func ExternalMemory() string {
	switch v, _ := Read()["externalMemory"].(string); v {
	case memoryx.ExternalMemoryRead, memoryx.ExternalMemoryWrite:
		return v
	}
	return memoryx.ExternalMemoryOff
}

// MemoryConsolidation is the member's switch for the autonomous consolidator (ADR 0130 decisions
// 6 and 7, ui-prefs memoryConsolidation). Only a boolean true is on; missing or malformed reads as
// off, because a run sends memory text to a model and spends tokens while nobody is looking.
func MemoryConsolidation() bool {
	v, _ := Read()["memoryConsolidation"].(bool)
	return v
}

// MemoryConsolidationEnabled is whether the consolidator may run at all: AF memory is on AND the
// member turned consolidation on. Every caller that starts a run or a model call asks this, never
// MemoryConsolidation alone: a consolidator reading a store the member switched off would be a
// path the switch does not govern. It only ever produces proposals; nothing it does writes memory.
func MemoryConsolidationEnabled() bool {
	return AgentMemory() && MemoryConsolidation()
}

// GoCacheAutoTrim is the member's switch for trimming the Go build cache by last use when home
// runs low (ui-prefs goCacheAutoTrim, #4560). Missing or malformed reads as ON: the trim only
// deletes entries Go would rebuild, and a home that fills up stops every session's builds.
func GoCacheAutoTrim() bool {
	v, ok := Read()["goCacheAutoTrim"].(bool)
	return !ok || v
}

// MemoryLintSchedule is the member's switch for the scheduled `lint --apply` (ADR 0130 decision 5,
// ui-prefs memoryLintSchedule). It is separate from MemoryConsolidation on purpose: lint calls no
// model, so the consolidator's switch (which means "memory text goes to a model") says nothing
// about it. Only a boolean true is on; missing or malformed reads as off, because a run publishes
// commits into the store while nobody is looking.
func MemoryLintSchedule() bool {
	v, _ := Read()["memoryLintSchedule"].(bool)
	return v
}

// MemoryLintScheduleEnabled is whether the scheduled lint may run: AF memory is on AND the member
// turned the schedule on. A manual `lint --apply` answers to the memory switch alone.
func MemoryLintScheduleEnabled() bool {
	return AgentMemory() && MemoryLintSchedule()
}

// AgentSkillCuration is the member's switch for the skill curator (#1562, ui-prefs
// agentSkillCuration): while the workspace is idle it marks unused agent-authored skills stale and
// moves old ones to an archive directory. Only a boolean true is on; missing or malformed reads as
// off, because a pass moves files nobody is watching.
func AgentSkillCuration() bool {
	v, _ := Read()["agentSkillCuration"].(bool)
	return v
}

// MuseContributorMode is the member's choice to run Muse Code in contributor mode (ui-prefs
// museContributorMode, #2535), under which the vendor may use the conversation to improve its
// product. Only a boolean true is on; missing or malformed reads as off, so nobody is opted in
// by a prefs file that predates the switch or was written by hand.
func MuseContributorMode() bool {
	v, _ := Read()["museContributorMode"].(bool)
	return v
}

// SpawnChildLimit is how many children the user lets one session have at a time (ADR 0073
// decision 6, ui-prefs sessionSpawnChildLimit). It returns the stored number RAW — 0 for missing
// or malformed — because the range and the fallback belong to session.NormalizeSpawnChildLimit,
// where the Agent's enforcement and the MCP layer's wording both read them.
//
// Unlike FleetSpawn this is not a capability switch: with steering off the number is never
// consulted, and with it on the value only moves a ceiling that already exists.
func SpawnChildLimit() int {
	v, ok := Read()["sessionSpawnChildLimit"].(float64)
	if !ok {
		return 0
	}
	return int(v)
}

// StoppedArchiveDays is the user's stopped-session archive period (ADR 0097, ui-prefs
// sessionStoppedArchiveDays): days, StoppedArchiveNever for "off", or 0 for missing or malformed.
// RAW for the same reason as SpawnChildLimit — the choices and the fallback to the deployment
// default belong to session.StoppedTTL.
func StoppedArchiveDays() int {
	v, ok := Read()["sessionStoppedArchiveDays"].(float64)
	if !ok {
		return 0
	}
	return int(v)
}

// SessionSpendCapUSD is the user's default spend budget for new sessions, in US dollars
// (#1054, ui-prefs sessionSpendCapUsd). RAW, 0 for missing or malformed — the range belongs to
// session.NormalizeSpendCap. Read in-process so a session started over MCP or by a schedule
// gets the same default as one started from the Console.
func SessionSpendCapUSD() float64 {
	v, _ := Read()["sessionSpendCapUsd"].(float64)
	return v
}

// mcpreg builds the session-side af server's launch args and must not read main's
// config files itself, so it takes the answer as a hook (same shape as opencode.UsagePref).
//
// session takes the child limit the same way, and for the reason that forces the shape here:
// this package depends on session, so session cannot read the prefs itself. Both processes that
// need the answer get it — the Agent and the short-lived mcp-stdio are the same binary, and this
// init runs in each.
func init() {
	mcpreg.PeerMessagingEnabled = PeerMessaging
	mcpreg.FleetSpawnEnabled = FleetSpawn
	mcpreg.SessionSearchEnabled = SessionSearch
	session.SpawnChildLimitPref = SpawnChildLimit
	session.StoppedArchiveDaysPref = StoppedArchiveDays
	session.SpendCapDefaultPref = SessionSpendCapUSD
}

// imagegen needs the same answer twice over: mcpreg to decide the af server's launch args,
// and imagegen itself to refuse the REST route. The second one is not redundant — the Agent
// REST is reachable by anything holding AGENT_TOKEN, which every session's own MCP server
// does, so gating only the advertised tool set would leave the preference one curl away from
// being bypassed.
func init() {
	mcpreg.ImageGenEnabled = ImageGeneration
	imagegen.Enabled = ImageGeneration
	// AF memory (ADR 0108) takes the same double gate: the tool set and the Agent routes.
	mcpreg.AgentMemoryEnabled = AgentMemory
	memoryx.AgentMemoryEnabled = AgentMemory
	memoryx.ExternalMemoryMode = ExternalMemory
	memoryx.AutoSyncWant = AgentMemory
	imagegen.ProviderOrderPref = ImageProviderOrder
}

// ImageProviderOrder is the user's preferred order for image providers (ui-prefs
// imageProviderOrder). Missing means "the built-in order"; imagegen normalizes whatever comes
// back into a total order, so a stale list written before a provider existed still ranks every
// provider rather than hiding the new one.
func ImageProviderOrder() []string {
	raw, ok := Read()["imageProviderOrder"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// The opencode package needs the same preference to decide whether to inject
// OPENCODE_API_KEY at all (never for the free tier) and what to report to /connections.
// It lives under internal/agents, which must not read main's config files itself.
func init() { opencode.UsagePref = OpencodeCatalog }

// ClaudeCustomModels is the user's durable extension to Claude's fixed tier
// aliases. Claude Code OAuth has no account-aware catalog endpoint, so only explicitly
// registered full ids are advertised by Console and MCP; malformed/duplicate values
// from older or corrupt prefs are ignored.
func ClaudeCustomModels() []string {
	raw, ok := Read()["claudeCustomModels"].([]any)
	if !ok {
		return nil
	}
	return NormalizeClaudeCustomModels(raw)
}

// NormalizeClaudeCustomModels applies ClaudeCustomModels' rule to a list from elsewhere — the
// Console's current, possibly unsaved list (GET /agents/claude/models?custom=…). Never nil.
func NormalizeClaudeCustomModels(raw []any) []string {
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, value := range raw {
		id, ok := value.(string)
		id = strings.TrimSpace(id)
		key := strings.ToLower(id)
		if !ok || !validClaudeCustomModel(id) || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, id)
	}
	return out
}

// validClaudeCustomModel is the Console's normalizeClaudeCustomModels rule
// (/^claude-[a-z0-9][a-z0-9._\-[\]]*$/i): an id one side accepts and the other drops shows in
// the picker but not in the Agent's list or MCP list_models, and the all-hidden fail-safe then
// counts it on one side only. Brackets carry Claude Code's context suffix (`[1m]`); the id is
// shell-quoted at launch and passed as a single argv entry to chat turns, so they never glob.
func validClaudeCustomModel(id string) bool {
	id = strings.TrimSpace(id)
	if !strings.HasPrefix(strings.ToLower(id), "claude-") || len(id) == len("claude-") {
		return false
	}
	for i, r := range id[len("claude-"):] {
		alnum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if alnum || (i > 0 && (r == '-' || r == '_' || r == '.' || r == '[' || r == ']')) {
			continue
		}
		return false
	}
	return true
}

// AssistantTitleSuggest is the ON/OFF for the assistant-chat title suggestion
// (the rename dialog's AI-suggest button, chat_title.go; Console AssistantTab). Split
// out of autoTitleSuggest so sessions and chats gate independently — prefs written
// before the split lack the key, so fall back to the combined flag to preserve an
// explicit OFF.
func AssistantTitleSuggest() bool {
	if v, ok := Read()["assistantTitleSuggest"].(bool); ok {
		return v
	}
	return AutoTitleSuggest()
}

// ChatAutoTurn is the global ON/OFF for the operator's automatic turn on a
// session report (docs/log/30, Settings > Assistant, "auto-respond to session reports").
// Missing/invalid key ⇒ true, matching the frontend default — the feature ships ON, with the
// per-conversation maxAutoTurns cap as the safety stop.
func ChatAutoTurn() bool {
	v, ok := Read()["assistantAutoTurn"].(bool)
	return !ok || v
}

// ChatQuietCompletion is the global ON/OFF for quiet completion reports (Settings > Assistant).
// When ON, a normal completion report runs no automatic turn: it only produces the report card and
// the delivery to the notification centre (the report stays undelivered and rides along with
// the next turn — injectPendingReports). Missing/invalid key ⇒ FALSE: the follow-up and
// summary on completion stay the default experience, and only a user who wants to hold costs
// down goes quiet explicitly.
func ChatQuietCompletion() bool {
	v, ok := Read()["assistantQuietCompletion"].(bool)
	return ok && v
}

// ChatAutoPilot is the global ON/OFF for auto-pilot (docs/log/30, Settings >
// Assistant, "auto-pilot"): the operator autonomously answers a session's
// AskUserQuestion with the session's own recommendation, and drives a presented plan
// through review-by-another-session → feedback → approval. Missing/invalid key ⇒
// FALSE — acting in the user's stead is consequential, so unlike auto-turn this mode
// is a deliberate opt-in. The mode gates only the INSTRUCTION text carried on the
// interim reports (reportHeadFor); the guardrails (share every decision, never
// auto-handle destructive or unclear cases) ride in that text and in the persona.
func ChatAutoPilot() bool {
	v, ok := Read()["assistantAutoPilot"].(bool)
	return ok && v
}

// ChatAutoResume is the global ON/OFF for auto-resuming interrupted turns (docs/log/47,
// Settings > Assistant): on an aborted turn (a dropped connection or a transient rate limit — an
// abort whose cause clears by itself) the operator is told to nudge the session to continue
// instead of only relaying to the user. Missing/invalid key ⇒ TRUE, unlike ChatAutoPilot:
// the nudge carries no decision of the user's — it re-runs work the user already asked for,
// and its blast radius is bounded by the retryable/blocked split (a failure whose cause
// won't clear is never auto-resumed) and by maxAutoResumeAttempts.
func ChatAutoResume() bool {
	v, ok := Read()["assistantAutoResume"].(bool)
	return !ok || v
}

// RateLimitAutoResume is the ON/OFF for auto-resume after a usage limit resets (docs/log/47
// §4-4, Settings > Agents > Claude / Codex > Behavior): when a session is cut off by
// its usage limit, book a one-shot schedule at the reset instant that tells the session
// to continue. Missing/invalid key ⇒ TRUE, like ChatAutoResume and for the same
// reason — the nudge re-runs work the user already asked for and carries no decision of theirs.
//
// One key for every watched kind (claude, and codex managed since §4-12), the same standing as
// AbortAutoResume below: what it governs is one behaviour of the workspace, and a per-kind copy
// would ask the user to make the same decision again for a difference they do not have.
//
// This toggle governs the resume booking only. The usage-limit menu is still dismissed
// automatically while it is OFF (a pane stopped waiting for a keypress is returned to the
// ready prompt through the default "wait for the reset"): with the menu up the session can
// accept no notification, report or injection, and the waiting option carries no billing
// decision (tmuxx.DismissRateLimitModal).
func RateLimitAutoResume() bool {
	v, ok := Read()["rateLimitAutoResume"].(bool)
	return !ok || v
}

// ClaudeLimitResumeMode preserves the old shared preference until Claude has an explicit choice.
func ClaudeLimitResumeMode() string {
	prefs := Read()
	switch mode, _ := prefs["claudeLimitResumeMode"].(string); mode {
	case "af", "native", "off":
		return mode
	}
	if on, ok := prefs["rateLimitAutoResume"].(bool); ok && !on {
		return "off"
	}
	return "af"
}

// AbortAutoResume is the ON/OFF for auto-resuming a cut-off turn (docs/log/47 §4-6, Settings >
// Agents > Claude > Behavior): when a claude turn is cut off by something that
// clears on its own (a dropped connection, a transient rate limit, the stream watchdog), the
// Agent re-sends the resume prompt ("続けて") itself instead of routing the resume through the
// operator assistant.
// Missing/invalid key ⇒ TRUE, for the same reason as the two toggles above — a resume only
// re-runs work the user already asked for and carries no new decision.
//
// It sits apart from ChatAutoResume (Settings > Assistant) because its reach differs: this one
// applies to every claude TUI session, whether or not it has an assistant conversation (the
// same standing as rateLimitAutoResume). Turned OFF, an abort is reported immediately as
// before and only a session that has a conversation is resumed under the operator's lead
// (docs/log/47 §3-4).
func AbortAutoResume() bool {
	v, ok := Read()["claudeAbortAutoResume"].(bool)
	return !ok || v
}

// ChatAutoCompact is the global ON/OFF for the assistant chat's preventive
// auto-compaction at the context threshold (docs/log/33 stage 4, Settings > Assistant,
// "auto-compact chat context"). Missing/invalid key ⇒ true, matching the frontend
// default — the 80% notice gives the user a manual window first, and the summary
// handoff keeps the stored thread intact, so ON is the safe default.
func ChatAutoCompact() bool {
	v, ok := Read()["assistantAutoCompact"].(bool)
	return !ok || v
}

// ChatOutputLanguage returns the user's forced chat output language ("ja" | "en"),
// or "" when unset/"auto"/invalid — meaning "follow the input" (no language rule is
// injected, preserving the persona-driven default). Read live per turn from ui-prefs
// so a change takes effect on the next message of every conversation (not snapshotted).
func ChatOutputLanguage() string {
	switch v, _ := Read()["outputLanguage"].(string); v {
	case "ja", "en":
		return v
	default:
		return ""
	}
}

// Locale returns the Console display language the user picked (Settings > Display language,
// ADR 0016). The frontend keeps `locale` server-synced precisely because language is a
// per-person setting rather than a per-device one, so the Agent can read it for text it
// generates FOR that person — currently the title suggestion. Unknown/missing ⇒ "ja",
// matching the frontend's DEFAULT_LOCALE.
func Locale() string {
	if v, _ := Read()["locale"].(string); v == "en" {
		return "en"
	}
	return "ja"
}

// TimeZone returns the IANA zone the member picked (Settings > Display > Time zone, #2185), or ""
// for "follow the browser" and for anything that is not a string. The Agent cannot see the browser,
// so "" means the caller must have been handed a zone with the request or must say it fell back;
// it never means "use the container's clock". The name is returned unvalidated: the caller owns
// the time.LoadLocation fallback.
func TimeZone() string {
	v, _ := Read()["timeZone"].(string)
	if v == "auto" {
		return ""
	}
	return v
}

// maxZoneNameLen bounds a zone name before it reaches time.LoadLocation. IANA names are well
// under this; the cap keeps a garbage value in the prefs blob from becoming a file lookup.
const maxZoneNameLen = 64

// loadableZone reports whether name is a bounded, loadable IANA zone. "Local" is refused: it
// would load the container's zone and pass it off as the member's.
func loadableZone(name string) bool {
	if name == "" || name == "Local" || len(name) > maxZoneNameLen {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

// ZoneName picks the member's time zone out of one read of the prefs, as an IANA name that
// loads, or "" when the caller should fall back to time.Local. The order: the explicit
// timeZone setting (not "auto"), then browserTimeZone, the zone the Console publishes from the
// browser (console/src/lib/browserTimeZone.ts) because the Agent cannot see the browser. An
// explicit zone always wins over the published one. A name that does not load (a zone this
// image's tzdata lacks, an empty or oversized string, a non-string) is skipped, never an error;
// the Console treats an unknown explicit zone as "auto" at use time, and this matches it.
// browserTimeZone is shared by every device of the member and the last writer wins, so it can
// briefly be another device's zone.
func ZoneName(p map[string]any) string {
	for _, key := range []string{"timeZone", "browserTimeZone"} {
		v, _ := p[key].(string)
		if v != "auto" && loadableZone(v) {
			return v
		}
	}
	return ""
}

// EffectiveTimeZone is ZoneName over the current prefs.
func EffectiveTimeZone() string { return ZoneName(Read()) }

// WriteAtomic replaces the prefs file with body so that a concurrent Read sees either the old
// or the new complete JSON. os.WriteFile truncates first, and a launch-time gate (AgentMemory
// read by a session spawn) that lands in that window sees an empty file, answers "off", and
// pins the wrong environment on a long-lived host. The temp file is created beside the target
// (same filesystem, so the rename is atomic); a symlinked prefs file is written through to its
// target rather than replaced.
func WriteAtomic(body []byte) error {
	path, err := resolveLink(Path())
	if err != nil {
		return err
	}
	tmp, err := writeTemp(filepath.Dir(path), body)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, path)
}

// writeTemp writes body to a new file in dir and returns its path. It leaves none when it fails.
func writeTemp(dir string, body []byte) (string, error) {
	f, err := os.CreateTemp(dir, ".ui-prefs-*.tmp")
	if err != nil {
		return "", err
	}
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(body)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// resolveLink returns the file to write for path: the end of its linkChain, which may not exist yet
// (a dangling link is the first save after a restore).
func resolveLink(path string) (string, error) {
	chain, err := linkChain(path)
	if err != nil {
		return "", err
	}
	return chain[len(chain)-1], nil
}

// linkChain follows the symlinks on the final path component and returns every name on the way,
// path first and the file itself last, their parent directories resolved to physical paths. Relative
// targets are taken from the link's directory. A loop fails rather than replacing the link.
func linkChain(path string) ([]string, error) {
	var chain []string
	for i := 0; i < 40; i++ {
		// Physical parent first: a relative target with ".." is resolved by the kernel from the
		// link's real directory, which a lexical Join over a symlinked parent gets wrong.
		// Split, not Dir: Dir would clean "link/.." away before EvalSymlinks sees the link.
		parent, name := filepath.Split(path)
		dir, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return nil, err
		}
		path = filepath.Join(dir, name)
		chain = append(chain, path)
		fi, err := os.Lstat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			return chain, nil
		}
		dest, err := os.Readlink(path)
		if err != nil {
			return nil, err
		}
		if !filepath.IsAbs(dest) {
			dest = dir + string(filepath.Separator) + dest
		}
		path = dest
	}
	return nil, fmt.Errorf("ui-prefs: too many symlinks at %s", Path())
}

// RegionFormat returns the BCP 47 tag the member picked (Settings > Display > Region format,
// #2185), or "" for "follow the display language" and for anything that is not a string. The
// value is not validated here: regionfmt owns the table of tags it can write.
func RegionFormat() string {
	v, _ := Read()["regionFormat"].(string)
	if v == "auto" {
		return ""
	}
	return v
}
