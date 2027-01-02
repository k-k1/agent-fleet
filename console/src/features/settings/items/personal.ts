import { IMAGE_PROVIDERS } from "../../../lib/settings/imageProviders.ts";
import {
  APPEARANCE_SHUFFLE_MODES, ASSISTANT_AGENT_KINDS, CHAT_FONTS, CJK_FONTS, CODE_FONTS, ICON_SETS, LOCALES, MIRROR_SEND_MODES, OUTPUT_LANGUAGES,
  PANE_LAYOUTS, READER_FONTS, REGION_FORMATS, REGION_THEMES, SPAWN_CHILD_LIMITS, STOPPED_ARCHIVE_DAYS, STOPPED_ARCHIVE_NEVER, SURFACE_COLORS,
  SURFACE_TARGETS, SWIPE_SWITCH_MODES, TEXT_CONTRASTS, THEMES, TTS_BACKGROUND_PLAYBACK_MODES, TTS_CACHE_SIZES, TTS_LANGS, TTS_POLLY_VOICES, TTS_PROVIDERS,
  TTS_SPEEDS, TTS_WORK_READ_MODES, VOICEVOX_ZUNDAMON,
} from "../../../lib/settings/options.ts";
import { FONT_MAX, FONT_MIN } from "../../../lib/viewFont.ts";
import { SPEND_CAP_DEFAULTS } from "../../sessions/spendBudget.ts";
import { TTS_RESET, type Settings } from "../../../lib/settings/prefs.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { agentOf } from "../../../agents/registry.ts";
import { cellKey, NOTIFY_ROWS, PROJECT_ROWS, type NotifyEffect } from "../../notifications/prefs.ts";
import { AI_ASSIST_FEATURES } from "../personal/aiAssistFeatures.ts";
import { LIST, LIVE, NONE, SWITCH, TEXT, held, oneOf, pref, range } from "./define.ts";
import type { ItemText, SettingsItem } from "./types.ts";

const ids = (xs: readonly { id: string }[]) => oneOf(xs.map((x) => x.id));
const firsts = (xs: readonly (readonly [string | number, unknown])[]) => oneOf(xs.map(([v]) => v));
const FONT_SIZE = range(FONT_MIN, FONT_MAX, 1);
const VOLUME = range(0, 1, 0.05);

// The display language is "member": with the speech service on automatic it selects the service, and
// with it whether text leaves for a cloud voice.
export const DISPLAY: SettingsItem[] = [
  pref("display.language", "settings.language", "member", ids(LOCALES), ["setw.language"], "locale"),
  pref("display.region-format", "settings.region_format", "ordinary", oneOf(["auto", ...REGION_FORMATS.map((r) => r.id)]), ["setw.region"], "regionFormat"),
  pref("display.time-zone", "settings.time_zone", "ordinary", TEXT, ["setw.time_zone"], "timeZone"),
  pref("display.pane-layout", "display.pane_layout", "ordinary", ids(PANE_LAYOUTS), ["setw.panes"], "paneLayout"),
  pref("display.swipe-switch", "display.swipe_switch", "ordinary", ids(SWIPE_SWITCH_MODES), ["setw.swipe"], "swipeSwitch"),
  pref("display.theme", "display.theme", "ordinary", ids(THEMES), ["setw.theme"], "theme"),
  pref("display.text-contrast", "display.text_contrast", "ordinary", ids(TEXT_CONTRASTS), ["setw.contrast"], "textContrast"),
  pref("display.session-theme", "display.session_theme", "ordinary", ids(REGION_THEMES), ["setw.theme", "setw.session_view"], "mirrorTheme"),
  pref("display.shared-theme", "display.shared_theme", "ordinary", ids(REGION_THEMES), ["setw.theme", "setw.shared_session"], "sharedTheme"),
  pref("display.per-tenant", "display.per_tenant", "ordinary", SWITCH, ["setw.theme", "setw.per_tenant"], "appearancePerTenant"),
  pref("display.shuffle", "display.shuffle", "ordinary", ids(APPEARANCE_SHUFFLE_MODES), ["setw.color", "setw.shuffle"], "appearanceShuffle"),
  // The Assistant's own colour is on its page.
  ...SURFACE_TARGETS.filter((t) => t.key !== "assistantColor").map((t) =>
    pref(`display.color.${t.key}`, t.longKey, "ordinary", ids(SURFACE_COLORS), ["setw.color"], t.key),
  ),
  pref("display.cjk-font", "display.cjk_font", "ordinary", oneOf(CJK_FONTS), ["setw.font", "setw.cjk"], "cjkFont"),
  pref("display.terminal-font", "display.font", "ordinary", oneOf(CODE_FONTS), ["setw.font", "setw.terminal"], "termFont", { under: "display.terminal" }),
  pref("display.terminal-font-size", "display.font_size", "ordinary", FONT_SIZE, ["setw.font_size", "setw.terminal"], "termSize", { under: "display.terminal" }),
  pref("display.terminal-copy-paste", "display.term_ctrl_cv", "ordinary", SWITCH, ["setw.copy_paste", "setw.terminal"], "termCtrlCV", { under: "display.terminal" }),
  pref("display.viewer-font", "display.font", "ordinary", oneOf(CODE_FONTS), ["setw.font", "setw.viewer"], "viewerFont", { under: "display.file_viewer" }),
  pref("display.viewer-font-size", "display.font_size", "ordinary", FONT_SIZE, ["setw.font_size", "setw.viewer"], "viewerSize", { under: "display.file_viewer" }),
  pref("display.tab-width", "display.tab_width", "ordinary", oneOf([2, 4, 8]), ["setw.tab_width", "setw.viewer"], "tabSize", { under: "display.file_viewer" }),
  pref("display.line-numbers", "display.line_numbers", "ordinary", SWITCH, ["setw.line_numbers", "setw.viewer"], "lineNumbers", { under: "display.file_viewer" }),
  pref("display.wrap", "display.wrap", "ordinary", SWITCH, ["setw.wrap", "setw.viewer"], "wrap", { under: "display.file_viewer" }),
  pref("display.minimap", "display.minimap", "ordinary", SWITCH, ["setw.minimap", "setw.viewer"], "minimap", { under: "display.file_viewer" }),
  pref("display.markdown-wrap", "display.markdown_wrap", "ordinary", SWITCH, ["setw.wrap", "setw.markdown"], "markdownCodeWrap", { under: "display.markdown" }),
  pref("display.session-font", "display.font", "ordinary", oneOf(CHAT_FONTS), ["setw.font", "setw.session_view"], "chatFont", { under: "display.session_mirror" }),
  pref("display.session-font-size", "display.font_size", "ordinary", FONT_SIZE, ["setw.font_size", "setw.session_view"], "chatSize", { under: "display.session_mirror" }),
  pref("display.nyan-spinner", "display.nyan_spinner", "ordinary", SWITCH, ["setw.spinner"], "nyanSpinner", { under: "display.progress" }),
  pref("display.reader-font", "display.font", "ordinary", oneOf(READER_FONTS), ["setw.font", "setw.reader"], "readerFont", { under: "display.reader_view" }),
  pref("display.reader-font-size", "display.font_size", "ordinary", FONT_SIZE, ["setw.font_size", "setw.reader"], "readerSize", { under: "display.reader_view" }),
  pref("display.icon-set", "display.icon_set", "ordinary", ids(ICON_SETS), ["setw.icons"], "iconSet", { under: "display.file_icons" }),
];

export const ACCOUNT: SettingsItem[] = [
  held("control-plane", "account.sign-in", "account.th_method", "member", NONE, ["setw.sign_in"]),
];

export const KEYS: SettingsItem[] = [
  pref("keys.terminal-priority", "keys.kt.termPrioLabel", "ordinary", SWITCH, ["setw.shortcuts", "setw.terminal"], "terminalPriority"),
  pref("keys.shell-passthrough", "keys.kt.shellPassLabel", "ordinary", SWITCH, ["setw.shortcuts", "setw.terminal"], "shellTermPassthrough"),
  pref("keys.send-key", "display.send_key", "ordinary", ids(MIRROR_SEND_MODES), ["setw.send_key"], "mirrorSend"),
  pref("keys.reply-suggestions", "keys.kt.quickRepliesLabel", "ordinary", SWITCH, ["setw.quick_replies"], "quickRepliesEnabled"),
  pref("keys.learned-replies", "seti.learned_replies", "member", LIST, ["setw.quick_replies"], ["quickReplies", "quickRepliesHidden", "quickRepliesPinned"], { file: "apart", needs: "keys.reply-suggestions" }),
  pref("keys.shortcuts", "keys.kt.assignTitle", "ordinary", LIST, ["setw.shortcuts"], "keybindings"),
];

// "member" here is which service reads aloud and what it is given to read.
const TTS_VALUES: SettingsItem[] = [
  pref("tts.enabled", "tts.tts", "member", SWITCH, ["setw.speech"], "ttsEnabled"),
  pref("tts.background", "tts.bg_playback", "ordinary", firsts(TTS_BACKGROUND_PLAYBACK_MODES), ["setw.volume"], "ttsBackgroundPlayback"),
  pref("tts.background-volume", "tts.bg_volume", "ordinary", VOLUME, ["setw.volume"], "ttsBackgroundVolume", { needs: "tts.background" }),
  pref("tts.stereo", "tts.stereo", "ordinary", SWITCH, ["setw.stereo"], "ttsStereoByPane"),
  pref("tts.engine", "tts.engine", "member", firsts(TTS_PROVIDERS), ["setw.speech_service"], "ttsProvider", { needs: "tts.enabled" }),
  pref("tts.language", "tts.lang", "member", firsts(TTS_LANGS), ["setw.language", "setw.speech_service"], "ttsLang", { needs: "tts.enabled" }),
  pref("tts.voicevox-voice", "tts.speaker_voicevox", "ordinary", firsts(VOICEVOX_ZUNDAMON), ["setw.voice"], "ttsVoiceVoicevox", { needs: "tts.engine", requires: "VOICEVOX" }),
  pref("tts.zundamon-volume", "tts.zundamon_volume", "ordinary", VOLUME, ["setw.volume"], "ttsZundamonVolume", { needs: "tts.engine", requires: "VOICEVOX" }),
  pref("tts.polly-voice", "tts.speaker_polly", "ordinary", firsts(TTS_POLLY_VOICES), ["setw.voice"], "ttsVoicePolly", { needs: "tts.engine" }),
  pref("tts.voice-per-session", "tts.voice_per_session", "ordinary", SWITCH, ["setw.voice"], "ttsVoicePerSession", { needs: "tts.enabled" }),
  pref("tts.voice-pool", "tts.characters", "ordinary", LIST, ["setw.voice"], "ttsVoicePool", { needs: "tts.engine", requires: "VOICEVOX" }),
  pref("tts.emotion", "tts.emotion", "ordinary", SWITCH, ["setw.voice"], "ttsEmotion", { needs: "tts.enabled", requires: "VOICEVOX" }),
  pref("tts.speed", "tts.speed", "ordinary", firsts(TTS_SPEEDS), ["setw.speed"], "ttsSpeed", { needs: "tts.enabled" }),
  pref("tts.read-replies", "tts.autoread_mirror", "member", SWITCH, ["setw.auto_read"], "ttsAutoReadMirror", { needs: "tts.enabled" }),
  pref("tts.read-work", "tts.workread", "member", firsts(TTS_WORK_READ_MODES), ["setw.auto_read"], "ttsWorkRead", { needs: "tts.read-replies" }),
  pref("tts.work-volume", "tts.work_volume", "ordinary", VOLUME, ["setw.volume"], "ttsWorkVolume", { needs: "tts.read-work" }),
  pref("tts.read-all-panes", "tts.autoread_all", "member", SWITCH, ["setw.auto_read"], "ttsAutoReadAllPanes", { needs: "tts.read-replies" }),
  pref("tts.summarize", "tts.summary_read", "member", SWITCH, ["setw.auto_read", "setw.summary"], "ttsSummaryRead", { needs: "tts.read-replies" }),
  pref("tts.read-questions", "tts.read_pending", "member", SWITCH, ["setw.auto_read"], "ttsReadPending", { needs: "tts.enabled" }),
  pref("tts.shorten-code", "tts.abbrev_code", "member", SWITCH, ["setw.pronunciation"], "ttsAbbrevCode", { needs: "tts.enabled" }),
  pref("tts.particle-pause", "tts.particle_pause", "ordinary", SWITCH, ["setw.pronunciation"], "ttsParticlePause", { needs: "tts.enabled", requires: "VOICEVOX" }),
  pref("tts.english-kana", "tts.english_kana", "ordinary", SWITCH, ["setw.pronunciation"], "ttsEnglishKana", { needs: "tts.enabled", requires: "VOICEVOX" }),
  pref("tts.dictionary", "tts.userdict", "ordinary", TEXT, ["setw.pronunciation"], "ttsUserDict", { needs: "tts.enabled" }),
  pref("tts.cache", "tts.cache", "ordinary", firsts(TTS_CACHE_SIZES), ["setw.cache"], "ttsCacheSec", { needs: "tts.enabled" }),
];
const TTS_RESET_KEYS = Object.keys(TTS_RESET) as (keyof Settings)[];
export const TTS: SettingsItem[] = [
  ...TTS_VALUES,
  pref("tts.reset", "tts.reset_btn", "member", NONE, ["setw.reset"], TTS_RESET_KEYS, {
    file: "no",
    resets: [...TTS_VALUES.filter((i) => i.keys!.every((k) => TTS_RESET_KEYS.includes(k))).map((i) => i.id), "notifications.voice"],
  }),
];

const EFFECT_LABEL: Record<NotifyEffect, MsgKey> = { unread: "noti.col_unread", os: "noti.col_os", voice: "noti.col_voice" };
const NOTIFY_EFFECTS: NotifyEffect[] = ["unread", "os", "voice"];

const PROJECT_EFFECT_LABEL: Record<NotifyEffect, MsgKey> = {
  unread: "noti.project_col_unread", os: "noti.project_col_os", voice: "noti.project_col_voice",
};

export const NOTIFICATIONS: SettingsItem[] = [
  held("browser", "notifications.os-permission", "noti.col_os", "member", NONE, ["setw.notify_os"]),
  pref("notifications.voice", "tts.session_notify", "member", SWITCH, ["setw.notify_voice"], "ttsSessionNotify"),
  // A cell that cannot be turned off is no setting. A voice cell is "what is read aloud".
  ...NOTIFY_ROWS.flatMap((r) =>
    NOTIFY_EFFECTS.filter((e) => !(e === "unread" && r.unreadFixed)).map((e) =>
      pref(
        `notifications.${r.row}.${e}`,
        r.label,
        e === "voice" ? "member" : "careful",
        SWITCH,
        [e === "unread" ? "setw.notify_unread" : e === "os" ? "setw.notify_os" : "setw.notify_voice"],
        e !== "unread" ? "notifyDevice" : r.row === "turn-child" ? "childIdleNotify" : "notifyUnread",
        { under: EFFECT_LABEL[e] },
      ),
    ),
  ),
  ...PROJECT_ROWS.flatMap((r) =>
    NOTIFY_EFFECTS.filter((e) => !(e === "unread" && r.unreadFixed)).map((e) =>
      pref(
        `notifications.${cellKey(r.row, "project")}.${e}`,
        r.label,
        e === "voice" ? "member" : "careful",
        SWITCH,
        [e === "unread" ? "setw.notify_unread" : e === "os" ? "setw.notify_os" : "setw.notify_voice"],
        e === "unread" ? "notifyUnread" : "notifyDevice",
        { under: PROJECT_EFFECT_LABEL[e] },
      ),
    ),
  ),
  held("control-plane", "notifications.push.device", "push.this_device", "member", SWITCH, ["setw.push"], { under: "push.title" }),
  ...(
    [
      ["question", "push.kind_question"],
      ["plan-approval", "push.kind_plan"],
      ["permission-request", "push.kind_permission"],
      ["answer-ready", "push.kind_answer"],
      ["turn-failed", "push.kind_turn_failed"],
    ] as const
  ).map(([k, label]) => held("control-plane", `notifications.push.kind.${k}`, label, "careful", SWITCH, ["setw.push"], { under: "push.kinds", file: "yes" })),
  // A row of the table names who started the session, its two switches the session itself and the
  // ones it starts.
  ...(
    [
      ["own", "push.origin_own"],
      ["autorun", "push.origin_autorun"],
      ["schedule", "push.origin_schedule"],
    ] as const
  ).flatMap(([origin, row]) =>
    ([["", "push.origin_self", "setw.own_sessions"], ["-child", "push.origin_children", "setw.child_sessions"]] as const).map(([suffix, label, words]) =>
      held("control-plane", `notifications.push.origin.${origin}${suffix}`, label, "careful", SWITCH, ["setw.push", "setw.push_origin", words], {
        under: row,
        file: "yes",
      }),
    ),
  ),
  ...(
    [
      ["project", "push.origin_coordinator", "push.origin_project"],
      ["project-child", "push.origin_below", "push.origin_project"],
      ["project-child-turns", "push.origin_below_turns", "push.origin_project"],
      ["assistant", "push.origin_messages", "push.origin_assistant"],
    ] as const
  ).map(([origin, label, row]) =>
    held("control-plane", `notifications.push.origin.${origin}`, label, "careful", SWITCH, ["setw.push", "setw.push_origin"], { under: row, file: "yes" }),
  ),
  held("control-plane", "notifications.push.devices", "push.devices", "member", NONE, ["setw.push"], { under: "push.title" }),
  ...["Discord", "Slack"].map((name) =>
    held("agent", `notifications.service.${name.toLowerCase()}`, { name }, "member", SWITCH, ["setw.chat_notify"], { under: "noti.svc_title" }),
  ),
];

export const LIMITS: SettingsItem[] = [
  held("control-plane", "limits.audience", "limits.audience", "member", oneOf(["none", "tenant", "members"]), ["setw.limit_board"]),
  held("control-plane", "limits.members", "limits.audience.members", "member", LIST, ["setw.limit_board"], { under: "limits.audience", needs: "limits.audience" }),
  held("control-plane", "limits.level", "limits.level", "member", oneOf(["state", "band", "exact"]), ["setw.limit_board"]),
];

export const SESSIONS: SettingsItem[] = [
  pref("sessions.archive-stopped", "agents.stopped_archive", "careful", oneOf([0, ...STOPPED_ARCHIVE_DAYS, STOPPED_ARCHIVE_NEVER]), ["setw.archive"], "sessionStoppedArchiveDays"),
  pref("sessions.budget", "agents.spend_cap_default", "careful", oneOf(SPEND_CAP_DEFAULTS), ["setw.budget"], "sessionSpendCapUsd", { effect: "new-session" }),
  pref("sessions.messages", "agents.peer_messaging", "member", SWITCH, ["setw.peer"], "peerMessaging", { effect: "new-session" }),
  pref("sessions.start-sessions", "agents.fleet_spawn", "member", SWITCH, ["setw.child_sessions"], "sessionFleetSpawn", { effect: "new-session" }),
  pref("sessions.pr-feedback", "agents.pr_feedback", "member", SWITCH, ["setw.pull_request"], "prFeedback"),
  pref("sessions.child-limit", "agents.spawn_child_limit", "careful", oneOf(SPAWN_CHILD_LIMITS), ["setw.child_sessions"], "sessionSpawnChildLimit", { needs: "sessions.start-sessions" }),
  pref("sessions.search", "agents.session_search", "member", SWITCH, ["setw.session_search"], "sessionSearch", { effect: "new-session" }),
];

const SOURCES = ["sessions", "working_copies", "pull_requests", "agent_sign_ins", "mcp_sign_ins", "cloud_sign_ins", "work_items", "schedules", "queues"] as const;
const assistantName = (k: (typeof ASSISTANT_AGENT_KINDS)[number]): ItemText => ({ name: agentOf(k).assistantName });
const ASSISTANT_ORDER = { type: "order", of: ASSISTANT_AGENT_KINDS } as const;

export const ASSISTANT: SettingsItem[] = [
  pref("assistant.reply-language", "assistant.output_language", "ordinary", firsts(OUTPUT_LANGUAGES), ["setw.language"], "outputLanguage"),
  pref("assistant.agent-order", "assistant.agent_order", "careful", ASSISTANT_ORDER, ["setw.agent_order"], "assistantAgentOrder"),
  ...ASSISTANT_AGENT_KINDS.map((k) => pref(`assistant.model.${k}`, assistantName(k), "careful", LIVE, ["setw.model"], "assistantModels", { under: "assistant.models" })),
  pref("assistant.auto-reply", "assistant.auto_turn", "member", SWITCH, ["setw.auto_reply"], "assistantAutoTurn"),
  pref("assistant.auto-reply-limit", "assistant.auto_turn_limit", "member", range(1, 50, 1), ["setw.auto_reply"], "assistantAutoTurnLimit"),
  pref("assistant.auto-reply-model", "assistant.auto_turn_model", "careful", LIVE, ["setw.auto_reply", "setw.model"], "assistantAutoTurnModel"),
  pref("assistant.auto-reply-delay", "assistant.auto_turn_delay", "careful", range(0, 300, 15), ["setw.auto_reply"], "assistantAutoTurnDelay"),
  pref("assistant.quiet-reports", "assistant.quiet_completion", "ordinary", SWITCH, ["setw.auto_reply"], "assistantQuietCompletion"),
  pref("assistant.auto-pilot", "assistant.auto_pilot", "member", SWITCH, ["setw.approvals"], "assistantAutoPilot"),
  pref("assistant.auto-resume", "assistant.auto_resume", "careful", SWITCH, ["setw.resume"], "assistantAutoResume"),
  pref("assistant.compact", "assistant.auto_compact", "careful", SWITCH, ["setw.compact"], "assistantAutoCompact"),
  pref("assistant.compact-at", "assistant.auto_compact_tokens", "careful", range(50000, 500000, 10000), ["setw.compact"], "assistantAutoCompactTokens"),
  pref("assistant.output-limit", "assistant.output_tail", "careful", range(8, 256, 8), ["setw.output_limit"], "assistantOutputTailKiB"),
  pref("assistant.theme", "display.assistant_theme", "ordinary", ids(REGION_THEMES), ["setw.theme"], "assistantTheme"),
  pref("assistant.color", "surface.assistant.long", "ordinary", ids(SURFACE_COLORS), ["setw.color"], "assistantColor"),
  held("agent", "assistant.writes", "asst.main.voice.writes", "member", SWITCH, ["setw.unasked"], { under: "asst.main.voice.title" }),
  held("agent", "assistant.summary-hour", "asst.main.voice.hour", "member", range(0, 23, 1), ["setw.unasked"], { under: "asst.main.voice.title" }),
  held("control-plane", "assistant.wake", "asst.main.voice.wake", "member", SWITCH, ["setw.unasked"], { under: "asst.main.voice.title" }),
  held("agent", "assistant.mcp-sources", "asst.src.title", "member", LIST, ["setw.assistant_sources", "setw.mcp"]),
  held("agent", "assistant.day-limit", "asst.main.voice.limit", "member", oneOf([0, 1, 3, 5, 10, 20]), ["setw.unasked"], { under: "asst.main.voice.title" }),
  held("agent", "assistant.quiet-from", "asst.main.voice.quiet_from", "member", range(0, 23, 1), ["setw.unasked"], { under: "asst.main.voice.title" }),
  held("agent", "assistant.quiet-to", "asst.main.voice.quiet_to", "member", range(0, 23, 1), ["setw.unasked"], { under: "asst.main.voice.title" }),
  held("agent", "assistant.extracts", "asst.main.voice.extracts", "member", SWITCH, ["setw.sources"], { under: "asst.main.voice.title" }),
  ...SOURCES.map((s) => held("agent", `assistant.source.${s}`, `asst.main.source.${s}`, "member", SWITCH, ["setw.sources"], { under: "asst.main.sources.title" })),
];

const needsFeature = (f: (typeof AI_ASSIST_FEATURES)[number]) => (f.enabledKey ? { needs: `aiassist.${f.id}.enabled` } : {});

export const AIASSIST: SettingsItem[] = [
  pref("aiassist.agent-order", "aiassist.agent_order", "careful", ASSISTANT_ORDER, ["setw.agent_order"], "aiAssistOrder"),
  ...ASSISTANT_AGENT_KINDS.map((k) => pref(`aiassist.short-model.${k}`, assistantName(k), "careful", LIVE, ["setw.model"], "aiShortModels", { under: "aiassist.short_models" })),
  ...ASSISTANT_AGENT_KINDS.map((k) => pref(`aiassist.prose-model.${k}`, assistantName(k), "careful", LIVE, ["setw.model"], "aiProseModels", { under: "aiassist.prose_models" })),
  // A feature without a key of its own is switched on another page.
  ...AI_ASSIST_FEATURES.flatMap((f) => [
    ...(f.enabledKey ? [pref(`aiassist.${f.id}.enabled`, f.labelKey, "careful", SWITCH, ["setw.suggest"], f.enabledKey)] : []),
    pref(`aiassist.${f.id}.agent`, "aiassist.feature_agent", "careful", oneOf(["", ...ASSISTANT_AGENT_KINDS]), ["setw.agent_order"], "aiFeatureAgents", { under: f.labelKey, ...needsFeature(f) }),
    pref(`aiassist.${f.id}.model`, "aiassist.feature_model", "careful", LIVE, ["setw.model"], "aiFeatureModels", { under: f.labelKey, ...needsFeature(f) }),
  ]),
  pref("aiassist.auto-translate", "aiassist.mirror_auto_translate", "careful", SWITCH, ["setw.translate"], "mirrorAutoTranslate", { needs: "aiassist.translate.mirror.enabled" }),
];

export const IMAGEGEN: SettingsItem[] = [
  pref("imagegen.enabled", "agents.image_generation", "careful", SWITCH, ["setw.image"], "imageGeneration", { effect: "new-session" }),
  pref("imagegen.provider-order", "agents.image_provider_order", "careful", { type: "order", of: IMAGE_PROVIDERS }, ["setw.image"], "imageProviderOrder", { needs: "imagegen.enabled" }),
];

export const INSTRUCTIONS: SettingsItem[] = [
  held("agent", "instructions.enabled", "instr.enabled", "member", SWITCH, ["setw.instructions"], { file: "yes", effect: "new-session" }),
  held("agent", "instructions.text", "instr.body_label", "member", TEXT, ["setw.instructions"], { file: "yes", effect: "new-session" }),
  held("agent", "instructions.targets", "instr.targets_head", "member", LIST, ["setw.instructions"], { file: "yes", effect: "new-session" }),
  held("agent", "instructions.fleet", "instr.fleet_head", "member", NONE, ["setw.instructions_fleet"]),
];

export const SKILLS: SettingsItem[] = [held("agent", "skills.list", "set.tab_skills", "member", NONE, ["setw.skills"])];

export const MEMORY: SettingsItem[] = [
  pref("memory.enabled", "mem.af_switch", "member", SWITCH, ["setw.memory"], "agentMemory", { effect: "new-session", view: "settings" }),
  held("agent", "memory.claude-sync", "seti.claude_sync", "member", NONE, ["setw.memory"], { view: "settings" }),
  pref("memory.outside", "mem.ext_switch", "member", oneOf(["off", "read", "write"]), ["setw.memory_outside"], "externalMemory", { view: "settings" }),
  pref("memory.tidy-up", "mem.cs_switch", "member", SWITCH, ["setw.memory_tidy"], "memoryConsolidation", { view: "settings" }),
  held("agent", "memory.tidy-up-run", "mem.cs_status_title", "member", NONE, ["setw.memory_tidy"], { view: "settings" }),
  pref("memory.lint", "mem.ls_switch", "member", SWITCH, ["setw.memory_lint"], "memoryLintSchedule", { view: "settings" }),
  ...(
    [
      ["claude", "mem.ci_title", "setw.import"],
      ["muse", "mem.mi_title", "setw.import"],
      ["bundle", "mem.bi_title", "setw.import"],
      ["writeback", "mem.ce_title", "setw.export"],
      ["move", "mem.pm_title", "setw.memory"],
      ["lint", "mem.lint_title", "setw.memory_lint"],
      ["promote", "mem.promo_title", "setw.memory"],
    ] as const
  ).map(([source, label, words]) => held("agent", `memory.task.${source}`, label, "member", NONE, [words], { under: "mem.view_importexport", view: "importexport" })),
];

export const MEMORY_SNAPSHOTS: SettingsItem[] = [
  held("cli", "memorysnapshots.codex", "seti.codex_memories", "member", SWITCH, ["setw.memory"], { effect: "new-session", view: "targets" }),
  held("agent", "memorysnapshots.auto", "mem.auto_label", "careful", SWITCH, ["setw.snapshot"], { view: "targets" }),
  held("agent", "memorysnapshots.now", "mem.snapshot_now", "member", NONE, ["setw.snapshot"]),
  held("agent", "memorysnapshots.history", "mem.view_history", "member", NONE, ["setw.snapshot", "setw.restore"], { view: "history" }),
  held("agent", "memorysnapshots.transfer", "mem.view_transfer", "member", NONE, ["setw.import", "setw.export"], { view: "transfer" }),
];

export const ABOUT: SettingsItem[] = [held("browser", "about.page", "set.tab_about", "ordinary", NONE, ["setw.version"], { page: true })];
