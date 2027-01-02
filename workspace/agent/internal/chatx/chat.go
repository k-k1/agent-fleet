package chatx

// Assistant chat — a headless-CLI LLM chat/translation assistant, distinct from
// the tmux coding sessions. See docs/log/19-assistant-chat.md.
//
// Why a parallel subsystem (not a SessionKind): the Agent interface in agent.go
// is PTY-shaped (buildLaunch returns a tmux program). A real chat has no TUI, so
// forcing it through that contract would break the session machinery (listing,
// archive, idle detection). Instead a chat "conversation" is a stored JSON record
// tagged with an agent kind, and chatProviders[agent] drives the right CLI in
// non-interactive mode — reusing the container's existing per-user subscription
// auth (no new credentials, ToS-clean). One PaneKind renders any conversation;
// the agent kind only selects the backend + presentation.
//
// This file holds only the conversation model and the persona / language / tool policy.
// Persistence lives in chat_store.go, the provider implementations in chat_providers.go and
// the HTTP handlers in chat_handlers.go.

import (
	"os"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistants"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// chatStep is one "working step" item of an assistant turn (docs/log/19): the narration the
// model emitted right before it called a tool. On a tool-using answer claude produces several
// assistant messages — each ending in a tool call (stop_reason=tool_use) is a working step,
// and only the last (stop_reason=end_turn) is the final answer. We keep the steps so the UI
// can show the process separately from — but alongside — the final reply.
type chatStep struct {
	Text  string   `json:"text,omitempty"`  // narration before the tool call(s)
	Tools []string `json:"tools,omitempty"` // tool name(s) invoked in this step
}

// ChatMessage is one turn in a conversation.
type ChatMessage struct {
	Role    string `json:"role"` // "user" | "assistant" | "report" (docs/log/30 session report) | "notice" (system notice)
	Content string `json:"content"`
	TS      int64  `json:"ts"` // unix millis
	// Agent is the backend that actually generated this assistant turn. It may differ
	// from chatConversation.Agent when auth loss makes the chat fall back to another
	// connected CLI. Empty on legacy messages whose executing backend was not recorded.
	Agent string `json:"agent,omitempty"`
	// Model is the model that drove THIS assistant turn — the value the CLI itself
	// reported (claude/opencode) or, for the CLIs that report none, the exact value we
	// passed on the command line for this turn. Never the conversation's current
	// setting: a model change (or a fallback to another backend) must not rewrite what
	// past turns were answered with. Empty when nothing was passed and nothing was
	// reported (e.g. cursor's "auto") — the UI then shows no model rather than a guess.
	Model string `json:"model,omitempty"`
	// Steps is the assistant turn's working process (narration before each tool call),
	// separated from Content (the final answer). Empty for user turns and tool-less replies.
	Steps []chatStep `json:"steps,omitempty"`
	// Session names the reporting session for role=="report" (docs/log/30) — the Console
	// renders these as a session-origin card, not a user/assistant bubble.
	Session string `json:"session,omitempty"`
	// Instr lists the instruction-ledger row ids this completion report covers
	// (docs/log/51 Phase 2). It is the DELIVERY IDEMPOTENCY key: a retry after a crash
	// between "append succeeded" and "ledger updated" finds its own ids here and appends
	// nothing.
	// Empty for interim reports (question / plan-approval), which are non-consuming
	// and may legitimately repeat within one instruction.
	Instr []string `json:"instr,omitempty"`
	// Delivered marks a report that has been fed into the provider's context (either
	// by its own auto turn or injected into a later prompt). An undelivered report
	// exists in the stored thread but the LLM hasn't seen it yet.
	Delivered bool `json:"delivered,omitempty"`
	// NoticeKey / NoticeArgs localize the bodies WE generate — role=="notice" (ADR 0033)
	// and, since docs/log/28 P6, role=="report" as well: the Console renders the catalog
	// entry for the user's locale and only falls back to Content (source language) for
	// records written before the key existed. See chat_notice.go / chat_report_text.go.
	NoticeKey  string            `json:"notice_key,omitempty"`
	NoticeArgs map[string]string `json:"notice_args,omitempty"`
	// ReportKind / ReportReason are the EVENT a role=="report" card stands for
	// (answer-ready / question / plan-approval / exit …, qualified by turn-failed,
	// turn-aborted, oom …). docs/log/28 P6 separated the two readers of a report: the card
	// the user reads comes from NoticeKey (display), and the operator's marching orders
	// are re-rendered from these fields at injection time (reportPromptFor) in the
	// display language — storing the instruction text would freeze its language and
	// make translating the card change what the operator is told to do.
	// Empty on reports written before P6: those fall back to Content on both sides.
	ReportKind   string `json:"report_kind,omitempty"`
	ReportReason string `json:"report_reason,omitempty"`
	// Source attributes a role=="user" message that nobody typed in the Console composer:
	// "discord" / "slack" (a reply in the bridge's operator thread) or "schedule" (a
	// scheduled assistant fire, docs/log/38). "handoff" is no longer written, but stored
	// conversations carry it. "" = typed in the composer. The Console keeps every
	// non-empty value out of the composer's ↑ history. The send endpoint takes no source
	// from the client.
	Source string `json:"source,omitempty"`
}

// ChatConversation is the persisted record (one JSON file per conversation).
type ChatConversation struct {
	ID string `json:"id"`
	// Slug is the conversation's short addressable identity ("a"+6 base32 — the
	// assistant twin of session slugs "s…"), used wherever a human or an automation
	// (schedules, operator tools) references a conversation without a UUID. Assigned at
	// creation; conversations from before the field are backfilled at agent start
	// (backfillConvSlugs). Immutable once set.
	Slug  string `json:"slug,omitempty"`
	Agent string `json:"agent"` // preferred provider snapshotted at creation
	// ActiveAgent is the backend that generated the latest successful assistant turn.
	// Keeping it separate preserves the user's preferred provider while letting the UI
	// truthfully show a live fallback to codex/opencode/agy.
	ActiveAgent string        `json:"active_agent,omitempty"`
	Title       string        `json:"title"`
	Model       string        `json:"model,omitempty"`
	CreatedAt   int64         `json:"created_at"`
	UpdatedAt   int64         `json:"updated_at"`
	Messages    []ChatMessage `json:"messages"`
	// Provider-native resume handles so each turn continues the CLI's own
	// conversation (context + caching) instead of re-feeding the whole history.
	ClaudeSessionID   string `json:"claude_session_id,omitempty"`
	CodexSessionID    string `json:"codex_session_id,omitempty"`
	OpencodeSessionID string `json:"opencode_session_id,omitempty"`
	// AgyConversationID is agy's native conversation UUID (`--conversation`), captured
	// from cache/last_conversations.json after the first `-p` turn (agy has no
	// session-id flag nor structured output to hand it over — see agyChat).
	AgyConversationID string `json:"agy_conversation_id,omitempty"`
	// CursorSessionID is cursor's chat UUID (`--resume <uuid>`), self-minted on the
	// first turn (cursor CREATEs a chat under a fresh valid v4) and echoed back in the
	// -p result's session_id — see cursorChat.
	CursorSessionID string `json:"cursor_session_id,omitempty"`
	// MuseSessionID is the muse session UUID, extracted from the first --json event's
	// stream.id on the first turn and passed via --session-id on subsequent turns so the
	// host's own conversation history carries context (ADR 0095 P2-20).
	MuseSessionID string `json:"muse_session_id,omitempty"`
	// Provider cursors are the number of canonical Messages already represented in
	// each native provider session. A provider that returns after fallback receives
	// the intervening user/assistant turns before the new prompt, instead of resuming
	// a stale private history and mistaking an old action for the current request.
	ClaudeMessageCursor   int `json:"claude_message_cursor,omitempty"`
	CodexMessageCursor    int `json:"codex_message_cursor,omitempty"`
	OpencodeMessageCursor int `json:"opencode_message_cursor,omitempty"`
	AgyMessageCursor      int `json:"agy_message_cursor,omitempty"`
	CursorMessageCursor   int `json:"cursor_message_cursor,omitempty"`
	MuseMessageCursor     int `json:"muse_message_cursor,omitempty"`
	// AFTools attaches the local Agent Fleet MCP tools (read-only) to this chat's
	// claude so it can inspect the user's workspace (docs/log/19 Q1). Legacy field kept for
	// conversations created before assistants (Q2); new conversations drive tools via the
	// snapshot Tools grant below and afToolsEnabled() reconciles the two.
	AFTools bool `json:"af_tools,omitempty"`
	// Assistant snapshot (docs/log/19 Q2): the conversation copies its assistant's settings at
	// creation, so later edits to the assistant don't rewrite existing threads. AssistantID
	// is kept for display/reference; Persona/Tools/Knowledge drive the provider.
	AssistantID string   `json:"assistant_id,omitempty"`
	Persona     string   `json:"persona,omitempty"`   // --append-system-prompt (falls back to chatPersona)
	Tools       string   `json:"tools,omitempty"`     // "none" | "af_read" | "af_write"
	Knowledge   []string `json:"knowledge,omitempty"` // dirs passed to --add-dir
	// Integrations snapshots the assistant's ops MCP servers (docs/log/25 Phase 1), e.g.
	// ["pagerduty"]. mcpConfigArgs attaches each read-only via mcp-run when the user
	// has the matching connection configured.
	Integrations []string `json:"integrations,omitempty"`
	// Locked pins the conversation against deletion (docs/log/45): while true,
	// DELETE /chat/conversations/{id} is refused with 403 locked. Toggled by
	// POST /chat/conversations/{id}/lock; nothing else writes it, so a turn that
	// rewrites the conversation preserves it like any other field.
	Locked bool `json:"locked,omitempty"`
	// Seed is a transient first-turn prompt returned by create (Files attach, docs/log/19
	// Phase C) for the Console to prefill the composer. It is set AFTER saveConv, so it is
	// never persisted — the composer owns it thereafter.
	Seed string `json:"seed,omitempty"`
	// SeedVerb records the ad-hoc Files verb that created this thread ("translate" |
	// "summarize"), when the chat was opened without a standing assistant (docs/log/30 ②).
	// It drives the persona-embedded verb behaviour — notably the translate language
	// exemption below — so deleting the old translate/generic builtins costs no capability.
	SeedVerb string `json:"seed_verb,omitempty"`
	// InProgress is a transient flag set only by handleChatGet when an assistant turn is
	// still running for this conversation (chat_live.go). It lets a client that reloaded
	// mid-answer know the reply is still coming and poll for it. Never persisted (set only
	// on the GET response, after load and never before saveConv).
	InProgress bool `json:"in_progress,omitempty"`
	// AutoTurns counts the operator turns run automatically off session reports since
	// the user's last message (docs/log/30). Capped at maxAutoTurns; reset on every user
	// send — the structural stop for an unattended follow-up loop.
	AutoTurns int `json:"auto_turns,omitempty"`
	// AutoPausedNotified marks that the "auto-reply limit reached" pause notice has
	// already been appended for the CURRENT cap-reach, so the user is told exactly once
	// per unattended run instead of on every further report while capped. Reset with
	// AutoTurns on every user send.
	AutoPausedNotified bool `json:"auto_paused_notified,omitempty"`
	// Context is the conversation's current context-window fill, captured from the
	// provider's own usage events after each successful turn (chat_usage.go) — the
	// chat analog of get_session_usage's context (same wire shape as the mirror's
	// ContextBar). Nil until the first turn or when the provider reported no usage.
	Context *usagex.ContextUsage `json:"context,omitempty"`
	// CtxWarned marks that the context-pressure notice (chatCtxWarnPct) has been
	// appended for the CURRENT crossing; reset when usage falls back under the
	// threshold (e.g. the provider compacted) so a later re-crossing warns again.
	CtxWarned bool `json:"ctx_warned,omitempty"`
	// PendingHandoff is the compaction summary (docs/log/33 stage 2) waiting to ride the
	// next prompt as a preamble — the new provider session's seed context. Cleared
	// only after that turn succeeds (injectHandoff / chat_compact.go).
	PendingHandoff string `json:"pending_handoff,omitempty"`
	// Plan is the conversation's standing work plan (docs/log/33 stage 5), carried into every
	// fresh provider session **verbatim** — unlike PendingHandoff it is never summarized
	// and never consumed, so repeated compaction cannot erode it. Written by compaction
	// (incremental update), by the Update plan button and by hand editing; see chat_plan.go.
	Plan          string `json:"plan,omitempty"`
	PlanUpdatedAt int64  `json:"plan_updated_at,omitempty"`
	// turnModel carries the model of the turn currently running, from the provider
	// (which alone knows what it passed / what the CLI reported) to the caller that
	// appends the assistant message. Unexported = never persisted and never sent to the
	// Console: it is scratch for one turn, while ChatMessage.Model is the record.
	// Every provider clears it on entry and sets it only on success, so a failed or
	// non-answering call can never lend its model to the next appended message.
	TurnModel string `json:"-"` // exported, so it must be kept out of persistence explicitly
	// modelOverride swaps the model for the NEXT provider call only (unexported =
	// never persisted). Used by the auto-turn model (Settings > Assistant): only the
	// boilerplate turns that process a report run on a lightweight model, while user turns
	// and compaction summary turns keep the conversation's own model. The caller
	// (runReportAutoTurn) raises it around the send and the routing decisions for that send,
	// and clears it before anything else. claude only: chatModelFor ignores it for any other
	// kind, so it may stay raised while the turn moves to another backend.
	// Note: the prompt cache is per model, so an overridden turn does not ride the
	// conversation model's cache — auto turns are sporadic and cold anyway (measured), so
	// the unit-price gain dominates.
	modelOverride string
	// turnStart is when the current provider call began (StartTurn). Never persisted. A
	// success reported for this call does not lift a park set after it (routehealth).
	turnStart time.Time
}

// StartTurn resets the per-turn scratch state. Called at the top of every provider
// send/sendStream — including the ones that end up not reporting a model at all, so a
// previous call in the same request (an auto-compaction turn, a retry after recovery)
// cannot leak its model into this turn's message.
func (c *ChatConversation) StartTurn() { c.TurnModel, c.turnStart = "", routeNow() }

// NoteTurnModel records the model that actually drove this turn. Providers call it at
// their success point only.
func (c *ChatConversation) NoteTurnModel(model string) { c.TurnModel = strings.TrimSpace(model) }

// afToolsEnabled reports whether the fleet MCP tools attach to this chat at all (read
// or write grant). New conversations set Tools; pre-assistant conversations only have
// AFTools.
func (c *ChatConversation) afToolsEnabled() bool {
	switch c.Tools {
	case assistants.ToolsAFRead, assistants.ToolsAFWrite:
		return true
	case assistants.ToolsNone:
		return false
	default: // legacy conversations created before assistants had no Tools field
		return c.AFTools
	}
}

// AFWriteEnabled reports whether the write tools (send_to_session …) are exposed to this
// chat — only when the assistant granted af_write (docs/log/19 Q2 opt-in).
func (c *ChatConversation) AFWriteEnabled() bool { return c.Tools == assistants.ToolsAFWrite }

// chatOutputRule is appended to every chat's system prompt. A chat has no tool that writes a
// file or runs a command (chatToolLimits), so an attempt just fails — this steers the model away
// from even trying (it otherwise tends to "save the result to a file" at the end of a big
// task, then fail) and to always return the full result as chat text.
//
// Locale-branched like the other prompts that steer the reply language (docs/log/28 §4):
// this rule sits in EVERY system prompt, so a Japanese-only version quietly biases every
// answer toward Japanese even for a user whose Console is English.
const chatOutputRule = "【出力ルール（厳守）】ファイルの作成・編集・保存やコマンド実行はできません（ツールは無効化されています）。" +
	"翻訳・要約・回答などの成果物は、長い場合でも省略・分割保存をせず、必ずこの返信の本文にテキストとして全文出力してください。" +
	"ファイルへ保存しようとしないでください。"

const chatOutputRuleEN = "[Output rules (strict)] You cannot create, edit or save files, or run commands (the tools are disabled). " +
	"Always return the whole result — translation, summary, answer — as text in the body of this reply, " +
	"however long it is; never abbreviate it or split it into saved files. Do not try to write to a file."

func chatOutputRuleFor(locale string) string {
	if locale == "en" {
		return chatOutputRuleEN
	}
	return chatOutputRule
}

// langRuleJA / langRuleEN force the reply language when the user pins one in ui-prefs
// (DisplayTab). Each is written in its own target language so it also steers the model
// (a Japanese rule after an English persona would give mixed signals). No rule = follow
// the input language, the persona-driven default.
const (
	langRuleJA = "【言語】特に指示がない限り、必ず日本語で回答してください（渡された文章が他言語でも回答は日本語で）。"
	langRuleEN = "[Language] Unless explicitly instructed otherwise, always respond in English (even if the given text is in another language)."
)

// languageRule returns the forced-output-language directive for this conversation, or ""
// to leave language to the input/persona. Translation is exempt: its whole job is
// auto-detecting direction (JA↔EN), which a forced language would break. That is now the
// ad-hoc "translate" verb (docs/log/30 item 2); the AssistantID check keeps threads created
// by the old translate builtin exempt too.
//
// "auto" is symmetric again (docs/log/28 P6). It used to fall back to the display language
// for "en" only: the personas and the output rule were written in Japanese, so with no
// rule at all an English Console still got Japanese answers, and that one-sided patch
// corrected it. P6 localized the actual prompts — persona (builtin and ad-hoc), output
// rule, carry-over preambles — so a display language now steers the reply on its own and
// auto can go back to meaning the same thing in both locales: follow the input.
//
// That is also the better behaviour for the case the patch got wrong: on an English
// Console, "translate this into Japanese" or "summarize this Japanese article in
// Japanese" no longer fights a forced-English directive. Whoever wants the reply pinned
// regardless of input still has Settings > reply language (ja / en), which wins over
// everything here.
func (c *ChatConversation) languageRule() string {
	if c.SeedVerb == "translate" || c.AssistantID == "translate" {
		return ""
	}
	switch uiprefs.ChatOutputLanguage() {
	case "ja":
		return langRuleJA
	case "en":
		return langRuleEN
	}
	return ""
}

// personaOf is the system prompt for this conversation: the assistant snapshot's persona
// (or the generic chat persona), followed by the global output rule and, when the user
// pinned an output language, a language directive.
func (c *ChatConversation) personaOf() string {
	lang := uiprefs.Locale()
	base := ChatPersonaFor(lang)
	if strings.TrimSpace(c.Persona) != "" {
		base = c.Persona
	}
	s := base + "\n\n" + chatOutputRuleFor(lang)
	if rule := c.languageRule(); rule != "" {
		s += "\n\n" + rule
	}
	return s
}

// knowledgeArgs returns --add-dir flags for each knowledge dir that currently exists.
// Builtin knowledge is re-materialized first so a container rebuild self-heals.
func (c *ChatConversation) knowledgeArgs() []string {
	var args []string
	for _, d := range c.knowledgeDirs() {
		args = append(args, "--add-dir", d)
	}
	return args
}

// knowledgeDirs returns the existing knowledge dirs (re-materializing builtin
// knowledge first). claude passes them as --add-dir; codex/opencode get them listed
// in the prompt preamble (their read tools can open the paths directly).
func (c *ChatConversation) knowledgeDirs() []string {
	if len(c.Knowledge) == 0 {
		return nil
	}
	_ = ensureBuiltinKnowledge()
	var dirs []string
	for _, d := range c.Knowledge {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// chatMeta is the light shape returned by the list endpoint (no message bodies).
type chatMeta struct {
	ID           string               `json:"id"`
	Slug         string               `json:"slug,omitempty"` // short addressable id ("a…", see ChatConversation.Slug)
	Agent        string               `json:"agent"`
	ActiveAgent  string               `json:"active_agent,omitempty"`
	AssistantID  string               `json:"assistant_id,omitempty"` // which assistant backs this thread (Q2)
	Title        string               `json:"title"`
	Model        string               `json:"model,omitempty"`
	CreatedAt    int64                `json:"created_at"`
	UpdatedAt    int64                `json:"updated_at"`
	MessageCount int                  `json:"message_count"`
	Context      *usagex.ContextUsage `json:"context,omitempty"` // current context fill (chat_usage.go)
	Locked       bool                 `json:"locked,omitempty"`  // deletion lock (docs/log/45): DELETE is refused while true
}

// ChatPersonaFor keeps the headless agent in plain conversational mode (translate,
// summarize, answer) rather than reaching for file edits or bash on its own. It is written
// in the display language (docs/log/28 P6): this is the only persona for a conversation
// that picks no assistant, so a Japanese-only text would tip answers toward Japanese even
// on an English Console.
func ChatPersonaFor(lang string) string {
	if lang == "en" {
		return "You assist an Agent Fleet user with their work. " +
			"Handle what you are asked — translating or summarizing Markdown documents, answering questions — concisely. " +
			"Unless you are told otherwise, do not create or edit files and do not run commands; answer directly in the chat."
	}
	return "あなたは Agent Fleet 利用者の作業を補助するアシスタントです。" +
		"Markdown 文書の翻訳や要約、質問への回答など、頼まれた作業に簡潔に応じてください。" +
		"特に指示がない限り、ファイルの作成・編集やコマンド実行はせず、チャットで直接回答してください。"
}

// defaultChatModel is the model the assistant chat's claude runs on when the assistant
// (or conversation) doesn't pin one — Sonnet keeps assistant chats fast/cheap. Override
// deployment-wide with AF_CHAT_MODEL. An explicit per-assistant model still wins.
const defaultChatModel = modelfallback.ChatClaude

// defaultCodexChatModel favors the high-volume Luna tier for conversational
// assistants. Assistants that need deeper coding/reasoning can still pin a Sol model
// explicitly in their template. Only the fallback for when the live catalog cannot be read:
// recommendedAssistantModel follows the newest "-luna" the catalog lists (Issue #972).
const defaultCodexChatModel = modelfallback.ChatCodex

// defaultOpencodeChatModel favors the capable general-purpose model in the
// currently connected OpenCode catalog. An assistant can still pin a different
// provider/model explicitly in its template.
const defaultOpencodeChatModel = modelfallback.ChatOpencode

// defaultAgyChatModel favors the fast Gemini Flash tier for conversational
// assistants: chat is latency-sensitive, agy's distinctive value here is Gemini
// (its Claude models duplicate the claude backend and are Thinking-only), and
// Flash is the quota-cheapest choice on the scarce Starter/free plan (docs/log/32
// Track D). The value is a catalog id (`agy models` first column); an id the live
// catalog no longer lists is dropped at send time (agyChatModel) so a rename
// upstream degrades to agy's own default instead of a hard error.
const defaultAgyChatModel = modelfallback.ChatAgy

const AssistantRecommendedModel = "recommended"

func recommendedCatalogModel(ids []string, target, fallback string) string {
	if slices.Contains(ids, target) {
		return target
	}
	return fallback
}

// recommendedAssistantModel resolves the safe product recommendation against the
// live catalog. OpenCode Go ids are selected only when this account actually lists
// them; a non-Go account keeps the universally available Nemotron fallback.
// A candidate excluded by "Models to exclude" (model_deny.go) is not recommended
// either — return empty and leave it to the CLI's own default. Catalog-derived candidates
// are re-picked from the filtered catalog.
func recommendedAssistantModel(agent string) string {
	return recommendedAssistantModelV(prefsVisibility, agent)
}

func recommendedAssistantModelV(v visibility, agent string) string {
	if rule, ok := assistantModelRules[agent]; ok {
		return rule(v)
	}
	return "" // cursor: Auto is the only entitlement-safe recommendation
}

// assistantModelRules is each kind's chat recommendation, by exact kind (an alias or an
// unregistered kind has none and answers ""). A package-local table rather than an agents
// capability: every rule reads a visibility, which is built on this package's deps and cannot
// be named from an agent package (an agent package cannot import chatx).
var assistantModelRules = map[string]func(v visibility) string{
	session.KindClaude: func(v visibility) string { return claudeFirstVisible(v, claudeChatTiers) },
	session.KindCodex:  codexNewestLuna,
	session.KindOpencode: func(v visibility) string {
		return recommendedCatalogModel(v.ids(session.KindOpencode, opencode.Models()), modelfallback.ChatOpencodeGo,
			v.model(session.KindOpencode, defaultOpencodeChatModel))
	},
	session.KindAgy: agyChatDefault,
}

// agyChatDefault is agy's chat recommendation: defaultAgyChatModel or its family's newest row
// (agyNamedModel). When agy has retired the whole family — 1.5.21 dropped Gemini 3.8 Flash
// (#5655) — it is the cheapest priced listed model at the default's effort, the property the
// pin was chosen for (quota-cheapest), rather than agy's own default, which may be an expensive
// or quota-exhausted model. Without prices it stays "" (the CLI default), as before.
func agyChatDefault(v visibility) string {
	all := agyModels()
	if m := agyNamedModelIn(v, all, defaultAgyChatModel); m != "" {
		return m
	}
	effort := effortRank(defaultAgyChatModel)
	var ids []string
	for _, c := range v.list(session.KindAgy, all) {
		if agyEffortRank(c) == effort {
			ids = append(ids, c.ID)
		}
	}
	return cheapestListedModel(session.KindAgy, ids)
}

// ResolveChatModel applies an agent-specific default only when the assistant did not
// pin a model. The resolved value is snapshotted onto a new conversation, so an
// existing thread keeps its prior model selection.
func ResolveChatModel(agent, model string) string {
	if model = strings.TrimSpace(model); model != "" {
		return model
	}
	if model, ok := assistantChatModelPref(agent); ok {
		model = strings.TrimSpace(model)
		if model != AssistantRecommendedModel {
			return model
		}
	}
	return recommendedAssistantModel(agent)
}

// chatModel resolves the --model for a conversation: a per-call override first (the
// auto-turn model — see the modelOverride comment), then its own model if set, else the
// deployment default (AF_CHAT_MODEL or defaultChatModel).
func chatModel(c *ChatConversation) string {
	if c.modelOverride != "" {
		return c.modelOverride
	}
	if c.Model != "" {
		return c.Model
	}
	// A conversation with no model of its own (created before models were snapshotted) runs the
	// deployment default — unless the member hid it, in which case the same recommendation a
	// new conversation gets. claude's chat always passes --model, so without this check hiding
	// "sonnet" still ran claude-sonnet-5 (#972 review, round 4).
	if m := envOr("AF_CHAT_MODEL", defaultChatModel); visibleModel(session.KindClaude, m) != "" {
		return m
	}
	return claudeFirstVisible(prefsVisibility, claudeChatTiers)
}

// chatModelFor resolves the --model for the backend that is ACTUALLY driving this turn.
// A conversation's Model is a single value pinned against one agent, so passing it as is to
// a turn another backend runs — after an auth fallback (chatProviderFor) or a switch by the
// user — would feed one CLI another CLI's model id ("sonnet" to codex, say). For a turn on
// another backend, resolve again from that CLI's row in Settings > Assistant models: the
// contract implemented here is what the settings screen promises ("If priority falls back to
// another CLI, that CLI uses its row's model"). A provider only has to pass its own kind.
func chatModelFor(c *ChatConversation, kind string) string {
	if c.modelOverride != "" && usesDeploymentChatModel(kind) {
		return c.modelOverride // the auto-turn model is claude's alone
	}
	if c.Agent != "" && kind != c.Agent {
		return ResolveChatModel(kind, "")
	}
	if usesDeploymentChatModel(kind) {
		return chatModel(c) // keep the historical AF_CHAT_MODEL default
	}
	return c.Model // empty = leave it to that CLI's own default (pass no --model)
}

// usesDeploymentChatModel reports whether kind runs the assistant chat on the deployment-wide
// chat model (claude): its auto turns may override the model and its default is AF_CHAT_MODEL.
func usesDeploymentChatModel(kind string) bool {
	if a, ok := agentreg.Lookup(kind); ok {
		if d, ok := a.(agents.ChatModelDefaulter); ok {
			return d.UsesDeploymentChatModel()
		}
	}
	return false
}

// chatTimeout bounds a single CLI turn so a hung process can't wedge the request.
const chatTimeout = 240 * time.Second
