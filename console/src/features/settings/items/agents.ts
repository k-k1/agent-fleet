// Settings of one agent, made from what its page can show (agents/registry.ts caps), so a new kind
// gets its entries with its page. They are one item each, not one with an agent as a parameter: an
// explanation links to "Codex's default model", and each agent has a page of its own (ADR 0162).
import { AGENTS } from "../../../agents/registry.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import type { Settings } from "../../../lib/settings/prefs.ts";
import { ASSISTANT_AGENT_KINDS } from "../../../lib/settings/options.ts";
import { CARD_KINDS, type CardKind } from "../agents/agentPages.ts";
import { LIST, LIVE, NONE, SWITCH, held, oneOf, pref } from "./define.ts";
import type { ItemClass, ItemValues, SettingsItem, SettingsSection } from "./types.ts";

const THINKING: readonly CardKind[] = ["claude", "codex", "opencode"];
const RTK: readonly CardKind[] = ["claude", "codex", "grok", "copilot", "agy", "opencode"];
const INSTALLED_ON_DEMAND: readonly CardKind[] = ["grok", "kiro", "muse"];

/** Agents with no launch defaults and no behaviour but the default route. */
const HEAD_ONLY: readonly CardKind[] = ["pi"];
/** Agents with an on/off of their own instead of the shared one. */
const OWN_SWITCH: Partial<Record<CardKind, readonly [MsgKey, keyof Settings]>> = { lcpp: ["agents.lcpp_enabled", "lcppEnabled"] };
/** Further items that name a model of this agent, so hiding the model moves them too. */
const MORE_MODELS: Partial<Record<CardKind, readonly string[]>> = { claude: ["assistant.auto-reply-model"] };

export const agentName = (k: CardKind) => ({ name: AGENTS[k].displayName ?? AGENTS[k].label });

function itemsOf(kind: CardKind): SettingsItem[] {
  const caps = AGENTS[kind].caps;
  const id = (name: string) => `agents.${kind}.${name}`;
  const under = agentName(kind);
  const vendor: MsgKey = `setw.vendor_${kind}`;
  const launch = (name: string, label: MsgKey, cls: ItemClass, values: ItemValues, words: MsgKey, resets?: string[]) =>
    pref(id(name), label, cls, values, [words, vendor], "agentLaunchDefaults", { under, effect: "new-session", ...(resets && { resets }) });
  const out: SettingsItem[] = [];

  const [enabledLabel, enabledKey] = OWN_SWITCH[kind] ?? (["agents.enabled", "agentEnabled"] as const);
  out.push(pref(id("enabled"), enabledLabel, "member", SWITCH, ["setw.agent_enabled", vendor], enabledKey, { under }));
  out.push(launch("route", "agents.default_route", "careful", LIVE, "setw.route"));
  if (INSTALLED_ON_DEMAND.includes(kind)) out.push(held("agent", id("install"), "seti.cli_install", "member", NONE, ["setw.install", vendor], { under }));
  if (HEAD_ONLY.includes(kind)) return out;

  const effort = caps.effort ? [id("effort")] : [];
  out.push(launch("model", "agents.default_model", "careful", LIVE, "setw.default_model", effort));
  if (caps.effort) out.push(launch("effort", "agents.default_effort", "careful", LIVE, "setw.effort"));
  if (caps.planMode || caps.tuiStartMode) out.push(launch("start-mode", "agents.start_mode", "ordinary", oneOf(["normal", "plan"]), "setw.plan_mode"));
  if (caps.permissionChoice) out.push(launch("permission-prompts", "agents.skip_permissions", "member", SWITCH, "setw.permissions"));
  // Hiding a model also moves every saved choice of it to another one.
  const chats = (ASSISTANT_AGENT_KINDS as readonly string[]).includes(kind)
    ? [`assistant.model.${kind}`, `aiassist.short-model.${kind}`, `aiassist.prose-model.${kind}`]
    : [];
  out.push(
    pref(id("hidden-models"), "agents.hidden_models", "careful", LIST, ["setw.hidden_models", vendor], "hiddenModels", {
      under,
      resets: [id("model"), ...effort, ...chats, ...(MORE_MODELS[kind] ?? [])],
    }),
  );
  if (THINKING.includes(kind)) out.push(pref(id("thinking"), "agents.expand_thinking", "ordinary", SWITCH, ["setw.thinking", vendor], "expandThinking", { under }));
  if (RTK.includes(kind)) out.push(held("cli", id("rtk"), "agents.rtk_row", "ordinary", SWITCH, ["setw.rtk", vendor], { under, effect: "new-session" }));

  return [...out, ...(OWN_ITEMS[kind] ?? [])];
}

const cli = (id: string, label: MsgKey, cls: ItemClass, words: readonly MsgKey[], kind: CardKind) =>
  held("cli", id, label, cls, SWITCH, words, { under: agentName(kind), effect: "new-session" });
const claude = { under: agentName("claude") };
const codex = { under: agentName("codex") };

/** What only one agent's card has. */
const OWN_ITEMS: Partial<Record<CardKind, readonly SettingsItem[]>> = {
  claude: [
    pref("agents.claude.custom-models", "agents.claude_custom_models", "careful", LIST, ["setw.custom_models", "setw.vendor_claude"], "claudeCustomModels", claude),
    pref("agents.claude.stream", "agents.stream_replies", "ordinary", oneOf(["off", "lines", "typewriter"]), ["setw.stream", "setw.vendor_claude"], "streamReplies", claude),
    pref("agents.claude.resume-cut-off", "agents.claude_abort_resume", "careful", SWITCH, ["setw.resume", "setw.vendor_claude"], "claudeAbortAutoResume", claude),
    pref("agents.claude.resume-after-limit", "agents.rate_limit_resume", "careful", oneOf(["af", "native", "off"]), ["setw.resume_limit", "setw.vendor_claude"], "claudeLimitResumeMode", claude),
    cli("agents.claude.remote-control", "agents.remote_control", "member", ["setw.remote_control", "setw.vendor_claude"], "claude"),
    cli("agents.claude.notifications", "agents.notifications", "careful", ["setw.push", "setw.vendor_claude"], "claude"),
    cli("agents.claude.idle-compaction", "agents.idle_compaction", "careful", ["setw.compact", "setw.vendor_claude"], "claude"),
    cli("agents.claude.compact-window", "agents.auto_compact_window", "careful", ["setw.compact", "setw.vendor_claude"], "claude"),
  ],
  codex: [
    pref("agents.codex.remember-defaults", "agents.codex_remember_defaults", "careful", SWITCH, ["setw.default_model", "setw.vendor_codex"], "codexRememberDefaults", codex),
    pref("agents.codex.resume-after-limit", "agents.rate_limit_resume", "careful", SWITCH, ["setw.resume_limit", "setw.vendor_codex"], "rateLimitAutoResume", codex),
    cli("agents.codex.model-nudge", "agents.codex_nudge", "careful", ["setw.limit", "setw.vendor_codex"], "codex"),
  ],
  muse: [
    pref("agents.muse.contributor", "agents.muse_contributor", "member", SWITCH, ["setw.training", "setw.vendor_muse"], "museContributorMode", {
      under: agentName("muse"),
      effect: "new-session",
    }),
  ],
};

export const AGENT_ITEMS: SettingsItem[] = CARD_KINDS.flatMap((kind) => itemsOf(kind).map((i) => ({ ...i, section: kind })));

/** Their pages, in the order of the rail. */
export const AGENT_SECTIONS: SettingsSection[] = CARD_KINDS.map((kind) => ({ key: kind, label: agentName(kind), words: `setw.vendor_${kind}` }));
