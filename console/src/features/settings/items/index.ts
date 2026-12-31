// The one list of what a member can set in Settings (ADR 0160 decision 1). Links, the search, the
// Assistant's proposals and the backup all read it; none keeps a list of its own. A control on a
// page of the settings needs an entry here and an element naming it with `data-settings-item`;
// settingsItems.test.ts fails without them.
import { AGENT_ITEMS, AGENT_SECTIONS } from "./agents.ts";
import { CHAT, CREDENTIALS, GCP, GIT, MCP, OPS, SSH, SSM, TOKENS, TRACKER } from "./connections.ts";
import {
  ABOUT, ACCOUNT, AIASSIST, ASSISTANT, DISPLAY, IMAGEGEN, INSTRUCTIONS, KEYS, LIMITS, MEMORY, MEMORY_SNAPSHOTS, NOTIFICATIONS, SESSIONS, SKILLS, TTS,
} from "./personal.ts";
import type { SettingsItem, SettingsSection } from "./types.ts";
import { BACKUP, DANGER, DATABASE, ENV, INTERNAL_REPOS, MACHINE, PREVIEW, REPORTS, SUBSCRIPTION } from "./workspace.ts";

export type { SettingsItem, SettingsSection } from "./types.ts";

/** The pages, in the order of the rail. */
export const SETTINGS_SECTIONS: readonly SettingsSection[] = [
  { key: "display", label: "set.tab_display", words: "setw.page_display" },
  { key: "account", label: "set.tab_account", words: "setw.page_account" },
  { key: "keys", label: "set.tab_keys", words: "setw.page_keys" },
  { key: "tts", label: "set.tab_tts", words: "setw.page_tts" },
  { key: "notifications", label: "set.tab_notifications", words: "setw.page_notifications" },
  { key: "limits", label: "limits.tab", words: "setw.page_limits" },
  { key: "sessions", label: "set.tab_sessions", words: "setw.page_sessions" },
  { key: "assistant", label: "set.tab_assistant", words: "setw.page_assistant" },
  { key: "aiassist", label: "set.tab_aiassist", words: "setw.page_aiassist" },
  { key: "imagegen", label: "set.tab_imagegen", words: "setw.page_imagegen" },
  { key: "instructions", label: "set.tab_instructions", words: "setw.page_instructions" },
  { key: "skills", label: "set.tab_skills", words: "setw.page_skills" },
  { key: "memory", label: "set.tab_memory", words: "setw.page_memory" },
  { key: "memorysnapshots", label: "set.tab_memory_snapshots", words: "setw.page_memorysnapshots" },
  { key: "about", label: "set.tab_about", words: "setw.page_about" },
  { key: "agents", label: "set.tab_agents", words: "setw.page_agents" },
  ...AGENT_SECTIONS,
  { key: "credentials", label: "set.tab_credentials", words: "setw.page_credentials" },
  { key: "git", label: "set.tab_git", words: "setw.page_git" },
  { key: "ops", label: "set.tab_ops", words: "setw.page_ops" },
  { key: "tracker", label: "set.tab_tracker", words: "setw.page_tracker" },
  { key: "chat", label: "set.tab_chat", words: "setw.page_chat" },
  { key: "mcp", label: "set.tab_mcp", words: "setw.page_mcp" },
  { key: "ssm", label: "set.tab_ssm", words: "setw.page_ssm" },
  { key: "gcp", label: "set.tab_gcp", words: "setw.page_gcp" },
  { key: "tokens", label: "set.tab_tokens", words: "setw.page_tokens" },
  { key: "ssh", label: "set.tab_ssh", words: "setw.page_ssh" },
  { key: "machine", label: "set.tab_machine", words: "setw.page_machine" },
  { key: "env", label: "set.tab_env", words: "setw.page_env" },
  { key: "database", label: "set.tab_database", words: "setw.page_database" },
  { key: "preview", label: "set.tab_preview", words: "setw.page_preview" },
  { key: "internalrepos", label: "set.tab_internalrepos", words: "setw.page_internalrepos" },
  { key: "backup", label: "set.tab_backup", words: "setw.page_backup" },
  { key: "danger", label: "set.tab_danger", words: "setw.page_danger" },
  { key: "usage", label: "set.tab_usage", words: "setw.page_usage" },
  { key: "subscription", label: "set.tab_subscription", words: "setw.page_subscription" },
  { key: "cost", label: "set.tab_cost", words: "setw.page_cost" },
  { key: "uptime", label: "set.tab_uptime", words: "setw.page_uptime" },
  { key: "mcpcalls", label: "set.tab_mcp_calls", words: "setw.page_mcpcalls" },
];

export const SETTINGS_ITEMS: readonly SettingsItem[] = [
  ...DISPLAY, ...ACCOUNT, ...KEYS, ...TTS, ...NOTIFICATIONS, ...LIMITS, ...SESSIONS, ...ASSISTANT, ...AIASSIST, ...IMAGEGEN, ...INSTRUCTIONS,
  ...SKILLS, ...MEMORY, ...MEMORY_SNAPSHOTS, ...ABOUT,
  ...CREDENTIALS, ...AGENT_ITEMS, ...GIT, ...OPS, ...TRACKER, ...CHAT, ...MCP, ...SSM, ...GCP, ...TOKENS, ...SSH,
  ...REPORTS, ...SUBSCRIPTION, ...MACHINE, ...ENV, ...DATABASE, ...PREVIEW, ...INTERNAL_REPOS, ...BACKUP, ...DANGER,
];
