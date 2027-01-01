import type { MsgKey } from "../../../lib/i18n/index.ts";
import { AGENT_ITEMS, agentName } from "./agents.ts";
import { PROVIDER_IDS, type ProviderId } from "../agents/agentPages.ts";
import { LIST, NONE, SWITCH, TEXT, held, oneOf, pref } from "./define.ts";
import type { ItemText, SettingsItem, SettingsSection } from "./types.ts";
import { ADD_CONNECTION, CONNECT_IDS, type ConnectId } from "../connect/connectPages.ts";

// A connection card is one item: its form is typed and sent as a whole, and nothing in it can be
// proposed or written to a file. A switch the card saves by itself is an item of its own.
const card = (id: string, label: ItemText, words: readonly MsgKey[], under?: ItemText, section?: string): SettingsItem =>
  held("agent", id, label, "member", NONE, words, { ...(under && { under }), ...(section && { section }) });

/** The providers several agents can use, by name. */
export const PROVIDER_NAME: Record<ProviderId, ItemText> = {
  anthropic: "cred.card_anthropic_key",
  openai: "cred.card_openai_key",
  google: "cred.card_gemini_key",
  "amazon-bedrock": { name: "Amazon Bedrock" },
  "af-engine": "cred.engine_name",
};
/** Their pages, in the order of the rail. */
export const PROVIDER_SECTIONS: SettingsSection[] = PROVIDER_IDS.map((key) => ({ key, label: PROVIDER_NAME[key], words: "setw.page_credentials" }));

const LOGINS = ["claude", "codex", "opencode", "agy", "muse", "copilot", "cursor", "grok", "kiro", "lcpp"] as const;

const KEY_WORDS = { anthropic: "setw.vendor_claude", openai: "setw.vendor_codex", google: "setw.vendor_agy" } as const;

/** What the Agents scope signs in with. A credential only one agent uses is on that agent's page, one
 *  that several can use on the page of its provider (ADR 0162 decisions 4 and 5). */
export const CREDENTIALS: SettingsItem[] = [
  card("credentials.remove-unusable", "cred.unusable_remove", ["setw.sign_in"], undefined, "agents"),
  pref("credentials.reset-own", "cred.own_settings_reset", "member", NONE, ["setw.agent_enabled", "setw.reset"], ["agentEnabled", "lcppEnabled"], {
    section: "agents",
    file: "no",
    resets: AGENT_ITEMS.filter((i) => i.id.endsWith(".enabled")).map((i) => i.id),
  }),
  ...LOGINS.map((k) => card(`credentials.${k}`, agentName(k), ["setw.sign_in", `setw.vendor_${k}`], undefined, k)),
  pref("credentials.opencode.enabled", "agents.oc_enabled", "member", SWITCH, ["setw.agent_enabled", "setw.vendor_opencode"], "opencodeCatalog", { section: "opencode", under: agentName("opencode") }),
  pref("credentials.opencode.usage", "agents.oc_usage", "member", oneOf(["own", "free", "go", "zen"]), ["setw.billing", "setw.vendor_opencode"], "opencodeCatalog", { section: "opencode", under: agentName("opencode"), needs: "credentials.opencode.enabled" }),
  card("credentials.provider-keys", "cred.card_other_keys", ["setw.api_key", "setw.other_providers"], agentName("opencode"), "opencode"),
  card("credentials.pi", "conn.pi_chatgpt", ["setw.sign_in", "setw.vendor_pi"], undefined, "pi"),
  ...(["anthropic", "openai", "google"] as const).map((id) =>
    card(`credentials.${id}`, PROVIDER_NAME[id], ["setw.api_key", KEY_WORDS[id]], undefined, id),
  ),
  held("control-plane", "credentials.amazon-bedrock", PROVIDER_NAME["amazon-bedrock"], "member", NONE, ["setw.aws"], { section: "amazon-bedrock" }),
  held("control-plane", "credentials.af-engine", PROVIDER_NAME["af-engine"], "member", NONE, ["setw.engine"], { section: "af-engine" }),
];

const CONNECT_TEXT: Record<ConnectId, [ItemText, MsgKey]> = {
  github: [{ name: "GitHub" }, "setw.page_git"],
  bitbucket: [{ name: "Bitbucket" }, "setw.page_git"],
  forges: ["git.forge_add_title", "setw.page_git"],
  svn: [{ name: "Subversion" }, "setw.page_git"],
  gitidentity: ["connpage.identity", "setw.git_identity"],
  slack: [{ name: "Slack" }, "setw.page_chat"],
  discord: [{ name: "Discord" }, "setw.page_chat"],
  teams: [{ name: "Microsoft Teams" }, "setw.page_chat"],
  jira: [{ name: "Jira / Confluence" }, "setw.page_tracker"],
  pagerduty: [{ name: "PagerDuty" }, "setw.page_ops"],
  grafana: [{ name: "Grafana" }, "setw.page_ops"],
  zabbix: [{ name: "Zabbix" }, "setw.page_ops"],
  cloudwatch: [{ name: "Amazon CloudWatch" }, "setw.page_ops"],
  awstoolkit: [{ name: "Agent Toolkit for AWS" }, "setw.page_ops"],
  awsprofiles: ["set.tab_awsprofiles", "setw.page_awsprofiles"],
  ssmhosts: ["set.tab_ssmhosts", "setw.page_ssmhosts"],
  gcp: ["set.tab_gcp", "setw.page_gcp"],
  mcp: ["set.tab_mcp", "setw.page_mcp"],
  tokens: ["set.tab_tokens", "setw.page_tokens"],
  connectedapps: ["tokens.apps_title", "setw.page_connectedapps"],
  ssh: ["set.tab_ssh", "setw.page_ssh"],
};
/** The pages of the connected services, in the order of the rail. */
export const CONNECT_SECTIONS: (SettingsSection & { key: ConnectId })[] = CONNECT_IDS.map((key) => ({ key, label: CONNECT_TEXT[key][0], words: CONNECT_TEXT[key][1] }));

export const ADD: SettingsItem[] = [held("browser", `${ADD_CONNECTION}.page`, "connpage.add", "ordinary", NONE, [`setw.page_${ADD_CONNECTION}`], { page: true })];

export const GIT: SettingsItem[] = [
  card("git.github", { name: "GitHub" }, ["setw.git_host"], undefined, "github"),
  card("git.bitbucket", { name: "Bitbucket" }, ["setw.git_host"], undefined, "bitbucket"),
  card("git.forge", "git.forge_add_title", ["setw.git_host"], undefined, "forges"),
  card("git.svn", { name: "Subversion" }, ["setw.svn"], undefined, "svn"),
  card("git.identity", "git.global_identity_cat", ["setw.git_identity"], undefined, "gitidentity"),
];

export const OPS: SettingsItem[] = [
  card("ops.pagerduty", { name: "PagerDuty" }, ["setw.monitoring"], undefined, "pagerduty"),
  held("agent", "ops.pagerduty.eu", "ops.pd_eu_region", "member", SWITCH, ["setw.monitoring"], { section: "pagerduty", under: { name: "PagerDuty" }, needs: "ops.pagerduty" }),
  card("ops.grafana", { name: "Grafana" }, ["setw.monitoring"], undefined, "grafana"),
  card("ops.zabbix", { name: "Zabbix" }, ["setw.monitoring"], undefined, "zabbix"),
  card("ops.cloudwatch", { name: "Amazon CloudWatch" }, ["setw.monitoring", "setw.aws"], undefined, "cloudwatch"),
  card("ops.aws", { name: "Agent Toolkit for AWS" }, ["setw.aws"], undefined, "awstoolkit"),
  held("agent", "ops.aws.write", "ops.aws_write", "member", SWITCH, ["setw.aws"], { section: "awstoolkit", under: { name: "Agent Toolkit for AWS" }, needs: "ops.aws" }),
];

export const TRACKER: SettingsItem[] = [card("tracker.jira", { name: "Jira" }, ["setw.tracker"], undefined, "jira")];

const CHAT_EVENTS = [
  ["answer-ready", "ops.ev_answer_ready"],
  ["question", "ops.ev_question"],
  ["permission-request", "ops.ev_permission"],
  ["exit", "ops.ev_exit"],
  ["session-report", "ops.ev_report"],
] as const;

function chatService(kind: "discord" | "slack", name: string): SettingsItem[] {
  const under = { name };
  const row = (id: string, label: MsgKey, values = SWITCH as SettingsItem["values"]) =>
    held("agent", `chat.${kind}.${id}`, label, "member", values, ["setw.chat_notify"], { section: kind, under, needs: `chat.${kind}${id === "mirror" ? ".threads" : ""}` });
  return [
    card(`chat.${kind}`, under, ["setw.chat_notify"], undefined, kind),
    row("threads", "ops.dc_threads_label"),
    kind === "discord" ? row("mention", "ops.dc_mention_label", TEXT) : row("member-id", "ops.sl_user_label", TEXT),
    row("receive", "ops.dc_receive_label"),
    row("mirror", "ops.dc_mirror_label"),
    ...CHAT_EVENTS.map(([k, label]) => row(`event.${k}`, label)),
    row("full-text", "ops.dc_fulltext_label"),
  ];
}

export const CHAT: SettingsItem[] = [
  ...chatService("discord", "Discord"),
  ...chatService("slack", "Slack"),
  card("chat.teams", { name: "Microsoft Teams" }, ["setw.chat_notify"], undefined, "teams"),
];

export const MCP: SettingsItem[] = [
  held("agent", "mcp.servers", "set.tab_mcp", "member", NONE, ["setw.mcp"], { effect: "new-session" }),
  held("agent", "mcp.catalog", "mcp.catalog_title", "member", NONE, ["setw.mcp", "setw.catalog"], { effect: "new-session" }),
];

export const SSM: SettingsItem[] = [
  held("control-plane", "ssm.profiles", "ssm.profile_cat", "member", NONE, ["setw.aws", "setw.cloud_profile"], { section: "awsprofiles", file: "yes" }),
  held("control-plane", "ssm.hosts", "ssm.host_cat", "member", NONE, ["setw.aws", "setw.hosts"], { section: "ssmhosts", file: "yes" }),
  pref("ssm.host-color", "ssm.term_color", "ordinary", LIST, ["setw.color", "setw.hosts"], "ssmHostColors", { section: "ssmhosts", under: "ssm.host_cat" }),
  held("agent", "ssm.runs", "cloudruns.recent", "member", NONE, ["setw.cloud_runs"], { section: "awsprofiles" }),
];

export const GCP: SettingsItem[] = [
  held("control-plane", "gcp.profiles", "gcp.profile_cat", "member", NONE, ["setw.gcp", "setw.cloud_profile"], { file: "yes" }),
  held("agent", "gcp.runs", "cloudruns.recent", "member", NONE, ["setw.cloud_runs"]),
];

export const TOKENS: SettingsItem[] = [
  held("control-plane", "tokens.issue", "tokens.issue", "member", NONE, ["setw.token"]),
  held("control-plane", "tokens.list", "seti.issued_tokens", "member", NONE, ["setw.token"]),
  held("control-plane", "tokens.apps", "tokens.apps_title", "member", NONE, ["setw.token", "setw.apps"], { section: "connectedapps" }),
];

export const SSH: SettingsItem[] = [
  held("control-plane", "ssh.devices", "tokens.ssh_title", "member", NONE, ["setw.ssh"]),
  held("control-plane", "ssh.workspace", "tokens.ssh_ws_title", "member", NONE, ["setw.ssh"]),
  held("control-plane", "ssh.install", "tokens.ssh_install_title", "member", NONE, ["setw.ssh", "setw.install"]),
];
