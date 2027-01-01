import { LIVE, LIST, NONE, SWITCH, TEXT, held, pref } from "./define.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import type { SettingsItem } from "./types.ts";

// A report: nothing on the page is a setting, but a link and the search still reach it.
const report = (section: string, label: MsgKey, words: readonly MsgKey[]): SettingsItem =>
  held("control-plane", `${section}.page`, label, "ordinary", NONE, words, { page: true });

export const REPORTS: SettingsItem[] = [
  report("usage", "set.tab_usage", ["setw.usage"]),
  report("cost", "set.tab_cost", ["setw.cost"]),
  report("uptime", "set.tab_uptime", ["setw.uptime"]),
  report("mcpcalls", "set.tab_mcp_calls", ["setw.usage", "setw.mcp"]),
];

export const SUBSCRIPTION: SettingsItem[] = [
  held("control-plane", "subscription.history", "limits.history.title", "ordinary", NONE, ["setw.limit"]),
  held("control-plane", "subscription.nickname", "limits.history.rename_label", "ordinary", TEXT, ["setw.nickname"]),
];

export const MACHINE: SettingsItem[] = [
  held("control-plane", "machine.boost", "boost.title", "member", NONE, ["setw.machine_size"], { effect: "workspace-start" }),
  held("agent", "machine.home", "machine.home_title", "member", NONE, ["setw.disk"]),
  held("agent", "machine.trash", "machine.disk_title", "member", NONE, ["setw.disk"]),
  held("agent", "machine.old-folders", "machine.afage_title", "member", NONE, ["setw.disk"]),
  held("agent", "machine.tool-caches", "machine.tool_title", "member", NONE, ["setw.disk", "setw.cache"]),
  pref("machine.go-cache", "machine.go_trim_switch", "careful", SWITCH, ["setw.disk", "setw.cache"], "goCacheAutoTrim"),
  held("agent", "machine.leftovers", "machine.left_title", "member", NONE, ["setw.disk"]),
];

export const ENV: SettingsItem[] = [
  held("control-plane", "env.update", "env.update_title", "member", NONE, ["setw.update"]),
  held("agent", "env.tool-versions", "env.tool_versions", "ordinary", NONE, ["setw.version"]),
  held("control-plane", "env.time-zone", "env.timezone", "careful", LIVE, ["setw.time_zone"], { file: "yes", effect: "new-session" }),
  held("control-plane", "env.go", { name: "Go (GOROOT)" }, "careful", LIVE, ["setw.toolchain"], { file: "yes", effect: "new-session" }),
  held("agent", "env.rust", { name: "Rust" }, "careful", NONE, ["setw.toolchain", "setw.install"]),
  held("control-plane", "env.java", { name: "Java (JAVA_HOME)" }, "careful", LIVE, ["setw.toolchain"], { file: "yes", effect: "new-session" }),
  held("control-plane", "env.node", { name: "Node.js" }, "careful", LIVE, ["setw.toolchain"], { file: "yes", effect: "new-session" }),
  held("agent", "env.installed", "env.installed_title", "member", NONE, ["setw.toolchain", "setw.disk"]),
  held("control-plane", "env.start-at-sign-in", "env.signin_start_label", "careful", SWITCH, ["setw.workspace_start"], { file: "yes" }),
  held("control-plane", "env.image-refresh", "env.auto_refresh_label", "careful", SWITCH, ["setw.update", "setw.workspace_start"], { file: "yes" }),
  held("control-plane", "env.agent-update", "env.agent_update_label", "careful", SWITCH, ["setw.update"], { file: "yes", effect: "workspace-start" }),
];

export const DATABASE: SettingsItem[] = [
  held("agent", "database.engines", "env.db_title", "member", NONE, ["setw.database"]),
  held("agent", "database.autostart", "env.db_autostart", "careful", SWITCH, ["setw.database", "setw.workspace_start"], { effect: "workspace-start" }),
];

export const PREVIEW: SettingsItem[] = [
  held("control-plane", "preview.ports", "env.preview_ports_label", "member", TEXT, ["setw.preview"], { file: "yes" }),
  held("control-plane", "preview.fixed-url", "env.preview_fixed_label", "member", SWITCH, ["setw.preview"], { file: "yes" }),
  held("control-plane", "preview.tenant", "env.preview_share_label", "member", SWITCH, ["setw.preview", "setw.share"], { file: "yes" }),
  held("control-plane", "preview.public", "env.preview_public_label", "member", SWITCH, ["setw.preview", "setw.share"], { file: "yes" }),
  held("control-plane", "preview.cross-origin", "env.preview_cross_origin_label", "member", SWITCH, ["setw.preview", "setw.cors"], { file: "yes" }),
  held("control-plane", "preview.reissue", "env.preview_reissue_label", "member", NONE, ["setw.preview"]),
  held("control-plane", "preview.dev-idp", "env.devidp_title", "member", NONE, ["setw.dev_idp"]),
  held("control-plane", "preview.personas", "env.persona_title", "member", LIST, ["setw.dev_idp"]),
];

export const INTERNAL_REPOS: SettingsItem[] = [
  held("control-plane", "internalrepos.list", "git.internal_name", "member", NONE, ["setw.internal_repos"]),
];

export const BACKUP: SettingsItem[] = [
  held("browser", "backup.export", "backup.export_title", "member", NONE, ["setw.export"]),
  held("browser", "backup.copies", "backup.copies_title", "member", NONE, ["setw.import"]),
  held("browser", "backup.import", "backup.import_title", "member", NONE, ["setw.import"]),
];

export const DANGER: SettingsItem[] = [
  held("control-plane", "danger.recreate", "env.recreate_head", "member", NONE, ["setw.recreate"]),
  held("control-plane", "danger.clean-home", "env.cleanhome_head", "member", NONE, ["setw.reset"]),
];
