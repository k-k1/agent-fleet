// Settings of one agent, made from what its card can show (agents/registry.ts caps), so a new kind
// gets its entries with its card. They are one item each, not one with an agent as a parameter: an
// explanation links to "Codex's default model", and each agent may get a page of its own (ADR 0162).
import { AGENTS } from "../../../agents/registry.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { ASSISTANT_AGENT_KINDS } from "../../../lib/settings/options.ts";
import { LIST, LIVE, NONE, SWITCH, held, oneOf, pref } from "./define.ts";
import type { ItemClass, ItemValues, SettingsItem } from "./types.ts";

/** The kinds with a card, in its order on the page. */
export const CARD_KINDS = ["claude", "codex", "cursor", "grok", "copilot", "kiro", "agy", "opencode", "lcpp", "muse", "pi"] as const;
type CardKind = (typeof CARD_KINDS)[number];

const THINKING: readonly CardKind[] = ["claude", "codex", "opencode"];
const RTK: readonly CardKind[] = ["claude", "codex", "grok", "copilot", "agy", "opencode"];
const INSTALLED_ON_DEMAND: readonly CardKind[] = ["grok", "kiro", "muse"];

export const agentName = (k: CardKind) => ({ name: AGENTS[k].displayName ?? AGENTS[k].label });

function itemsOf(kind: CardKind): SettingsItem[] {
  const caps = AGENTS[kind].caps;
  const id = (name: string) => `agents.${kind}.${name}`;
  const under = agentName(kind);
  const vendor: MsgKey = `setw.vendor_${kind}`;
  const launch = (name: string, label: MsgKey, cls: ItemClass, values: ItemValues, words: MsgKey, resets?: string[]) =>
    pref(id(name), label, cls, values, [words, vendor], "agentLaunchDefaults", { under, effect: "new-session", ...(resets && { resets }) });
  const out: SettingsItem[] = [];

  if (kind === "lcpp") out.push(pref(id("enabled"), "agents.lcpp_enabled", "member", SWITCH, ["setw.agent_enabled", vendor], "lcppEnabled", { under }));
  else out.push(pref(id("enabled"), "agents.enabled", "member", SWITCH, ["setw.agent_enabled", vendor], "agentEnabled", { under }));
  out.push(launch("route", "agents.default_route", "careful", LIVE, "setw.route"));
  if (INSTALLED_ON_DEMAND.includes(kind)) out.push(held("agent", id("install"), "seti.cli_install", "member", NONE, ["setw.install", vendor], { under }));
  // pi has no launch defaults: its card is the head alone.
  if (kind === "pi") return out;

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
      resets: [id("model"), ...effort, ...chats, ...(kind === "claude" ? ["assistant.auto-reply-model"] : [])],
    }),
  );
  if (THINKING.includes(kind)) out.push(pref(id("thinking"), "agents.expand_thinking", "ordinary", SWITCH, ["setw.thinking", vendor], "expandThinking", { under }));
  if (RTK.includes(kind)) out.push(held("cli", id("rtk"), "agents.rtk_row", "ordinary", SWITCH, ["setw.rtk", vendor], { under, effect: "new-session" }));

  if (kind === "claude") {
    const cli = (name: string, label: MsgKey, cls: ItemClass, words: MsgKey) =>
      held("cli", id(name), label, cls, SWITCH, [words, vendor], { under, effect: "new-session" });
    out.push(
      pref(id("custom-models"), "agents.claude_custom_models", "careful", LIST, ["setw.custom_models", vendor], "claudeCustomModels", { under }),
      pref(id("stream"), "agents.stream_replies", "ordinary", oneOf(["off", "lines", "typewriter"]), ["setw.stream", vendor], "streamReplies", { under }),
      pref(id("resume-cut-off"), "agents.claude_abort_resume", "careful", SWITCH, ["setw.resume", vendor], "claudeAbortAutoResume", { under }),
      pref(id("resume-after-limit"), "agents.rate_limit_resume", "careful", oneOf(["af", "native", "off"]), ["setw.resume_limit", vendor], "claudeLimitResumeMode", { under }),
      cli("remote-control", "agents.remote_control", "member", "setw.remote_control"),
      cli("notifications", "agents.notifications", "careful", "setw.push"),
      cli("idle-compaction", "agents.idle_compaction", "careful", "setw.compact"),
      cli("compact-window", "agents.auto_compact_window", "careful", "setw.compact"),
    );
  }
  if (kind === "codex") {
    out.push(
      pref(id("remember-defaults"), "agents.codex_remember_defaults", "careful", SWITCH, ["setw.default_model", vendor], "codexRememberDefaults", { under }),
      pref(id("resume-after-limit"), "agents.rate_limit_resume", "careful", SWITCH, ["setw.resume_limit", vendor], "rateLimitAutoResume", { under }),
      held("cli", id("model-nudge"), "agents.codex_nudge", "careful", SWITCH, ["setw.limit", vendor], { under, effect: "new-session" }),
    );
  }
  if (kind === "muse") out.push(pref(id("contributor"), "agents.muse_contributor", "member", SWITCH, ["setw.training", vendor], "museContributorMode", { under, effect: "new-session" }));
  return out;
}

export const AGENT_ITEMS: SettingsItem[] = CARD_KINDS.flatMap(itemsOf);
