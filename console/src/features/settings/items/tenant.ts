// Tenant settings, as reached from tenant settings itself and from a tenant opened under Deployment: both
// draw tenant/tenantScope.tsx. See OrgItem for what an entry here is for.
import { orgItems, reportPage } from "./define.ts";
import type { OrgItem, SettingsSection } from "./types.ts";

/** The pages, in the order of the rail. */
export const TENANT_SECTIONS: readonly SettingsSection[] = [
  { key: "limits", label: "tenant.tab_limits", words: "setw.page_t_limits" },
  { key: "limit-board", label: "limits.tenant_tab", words: "setw.page_limits" },
  { key: "signin", label: "tenant.tab_signin", words: "setw.page_t_signin" },
  { key: "rules", label: "tenant.tab_rules", words: "setw.page_t_rules" },
  { key: "network", label: "tenant.tab_network", words: "setw.page_t_network" },
  { key: "git-oauth", label: "tenant.tab_git_oauth", words: "setw.page_t_git_oauth" },
  { key: "members", label: "tenant.tab_members", words: "setw.page_t_members" },
  { key: "engine-access", label: "tenant.tab_engine_access", words: "setw.engine" },
  { key: "model-access", label: "tenant.tab_model_access", words: "setw.page_t_model_access" },
  { key: "sessions", label: "tenant.tab_sessions", words: "setw.page_t_sessions" },
  { key: "usage", label: "tenant.tab_usage", words: "setw.page_uptime" },
  { key: "cost", label: "tenant.tab_cost", words: "setw.page_cost" },
  { key: "mcp-calls", label: "tenant.tab_mcp_calls", words: "setw.page_mcpcalls" },
  { key: "audit", label: "tenant.tab_audit", words: "setw.page_t_audit" },
  { key: "mcp", label: "tenant.tab_mcp", words: "setw.page_mcp" },
  { key: "branch-rules", label: "tenant.tab_branch_rules", words: "setw.branch" },
  { key: "member-defaults", label: "tenant.tab_member_defaults", words: "setw.page_t_member_defaults" },
  { key: "external-memory", label: "tenant.tab_external_memory", words: "setw.memory_outside" },
  { key: "watch-sources", label: "tenant.tab_watch_sources", words: "setw.watch" },
  { key: "assistant-sources", label: "tenant.tab_assistant_sources", words: "setw.assistant_sources" },
  { key: "memo-queues", label: "tenant.tab_memo_queues", words: "setw.memo_run" },
  { key: "engines", label: "tenant.tab_engines", words: "setw.engine" },
];

const admin = orgItems("tenant", "tenant_admin");
/** Drawn for the deployment administrator alone. */
const operator = orgItems("tenant", "super_admin");
const report = reportPage("tenant", "tenant_admin");

const LIMITS: OrgItem[] = [
  operator("limits.workspaces", "admin.max_workspace", ["setw.quota"], { under: "admin.limits" }),
  operator("limits.sessions", "admin.max_session", ["setw.quota"], { under: "admin.limits" }),
  operator("limits.repositories", "admin.max_repos", ["setw.quota", "setw.internal_repos"], { under: "admin.limits" }),
  operator("limits.lfs", "admin.max_lfs", ["setw.quota", "setw.disk"], { under: "admin.limits" }),
  operator("limits.workspace-memory", "admin.max_ws_mem", ["setw.quota", "setw.machine_size"], { under: "admin.limits" }),
  operator("limits.token-days", "admin.pat_max_days", ["setw.token"], { under: "admin.limits" }),
  operator("limits.memo-runs", "admin.memo_run_limit_default", ["setw.memo_run"], { under: "admin.memo_run_group" }),
  operator("limits.session-halt", "admin.session_halt", ["setw.idle"], { under: "admin.idle_autostop" }),
  operator("limits.decision-halt", "admin.interaction_halt", ["setw.idle", "setw.approvals"], { under: "admin.idle_autostop" }),
  operator("limits.background-hold", "admin.background_hold", ["setw.idle"], { under: "admin.idle_autostop" }),
  operator("limits.workspace-stop", "admin.ws_stop", ["setw.idle"], { under: "admin.idle_autostop" }),
  operator("limits.image-refresh", "admin.image_refresh_quiet", ["setw.idle", "setw.update"], { under: "admin.idle_autostop" }),
  operator("limits.home-hibernate", "admin.hibernate_after", ["setw.home"], { under: "admin.hibernate_title", adminOnly: true }),
  operator("limits.home-backup", "admin.backup_every", ["setw.home", "setw.snapshot"], { under: "admin.backup_title", adminOnly: true }),
  operator("limits.terminal-log", "admin.retention", ["setw.terminal"], { under: "admin.term_log_title" }),
  operator("limits.sign-in-start", "admin.signin_start", ["setw.workspace_start"], { under: "admin.signin_start_title" }),
  operator("limits.agent-update", "admin.allow_self_update", ["setw.update"], { under: "admin.agent_cli_update" }),
  operator("limits.engine-ingest", "admin.allow_engine_ingest", ["setw.engine", "setw.model"], { under: "admin.engine_ingest_title" }),
  operator("limits.engine-chat", "admin.allow_engine_llm", ["setw.engine"], { under: "admin.engine_use_title" }),
  operator("limits.engine-image", "admin.allow_engine_image", ["setw.engine", "setw.image"], { under: "admin.engine_use_title" }),
  admin("limits.machine", "tenant.machine_title", ["setw.machine_size"]),
  admin("limits.boost", "tenant.boost_enabled", ["setw.machine_size"], { under: "tenant.boost_title" }),
  admin("limits.boost-size", "tenant.boost_max", ["setw.machine_size"], { under: "tenant.boost_title", needs: "tenant.limits.boost" }),
  admin("limits.boost-hours", "tenant.boost_hours", ["setw.budget"], { under: "tenant.boost_title", needs: "tenant.limits.boost" }),
  admin("limits.push-text", "tenant.push_include_text", ["setw.push"], { under: "tenant.push_title" }),
  operator("limits.delete", "admin.delete_tenant", ["setw.delete"], { holds: "area", adminOnly: true }),
];

const LIMIT_BOARD: OrgItem[] = [admin("limit-board.use", "limits.tenant_toggle", ["setw.limit_board"], { under: "limits.tenant_title" })];

const LOGIN: OrgItem[] = [
  admin("signin.methods", "admin.idp_title", ["setw.sso"], { holds: "area" }),
  admin("signin.accept", "admin.idp_accept", ["setw.sso"], { under: "admin.idp_title" }),
  admin("signin.show", "admin.idp_show", ["setw.sso"], { under: "admin.idp_title" }),
  operator("signin.approve", "admin.idp_approve", ["setw.sso", "setw.approvals"], { under: "admin.idp_title", holds: "area" }),
  admin("rules.auto-join", "admin.auto_join_domains", ["setw.mail_domain"], { under: "admin.login_rules" }),
  admin("rules.invite", "admin.invite_domains", ["setw.mail_domain"], { under: "admin.login_rules" }),
  admin("network.addresses", "tenant.net_allowed", ["setw.ip"], { under: "tenant.net_title" }),
  admin("network.mcp-oauth", "tenant.mcp_oauth_allow", ["setw.mcp", "setw.apps"], { under: "tenant.mcp_oauth_title" }),
  admin("network.ssh", "tenant.ssh_allow", ["setw.ssh"], { under: "tenant.ssh_title" }),
];

const GIT_OAUTH: OrgItem[] = [
  admin("git-oauth.github", { name: "GitHub" }, ["setw.oauth_app", "setw.git_host"], { holds: "area" }),
  admin("git-oauth.bitbucket", { name: "Bitbucket" }, ["setw.oauth_app", "setw.git_host"], { holds: "area" }),
  admin("git-oauth.jira", { name: "Jira" }, ["setw.oauth_app", "setw.tracker"], { holds: "area" }),
  admin("git-oauth.teams", { name: "Microsoft Teams" }, ["setw.oauth_app", "setw.chat_notify"], { holds: "area" }),
];

const MEMBERS: OrgItem[] = [
  admin("members.add", "admin.add_member", ["setw.invite"], { holds: "area" }),
  operator("members.add-role", "seti.new_member_role", ["setw.role"], { under: "admin.add_member" }),
  admin("members.size", "admin.ws_size_heading", ["setw.quota", "setw.machine_size", "setw.disk"], { holds: "area", ofMember: true }),
  admin("members.engine-access", "tenant.engine_access_title", ["setw.engine"], { holds: "area", ofMember: true }),
  operator("members.role", "admin.permissions", ["setw.role"], { holds: "area", ofMember: true }),
  admin("members.stop", "admin.force_stop_ws", ["setw.idle"], { holds: "area", ofMember: true }),
  admin("members.git-token", "admin.rotate_git_token", ["setw.internal_repos", "setw.token"], { holds: "area", ofMember: true }),
  admin("members.clean-home", "admin.clean_home", ["setw.home", "setw.reset"], { holds: "area", ofMember: true }),
  admin("members.delete-backups", "seti.delete_home_backups", ["setw.home", "setw.delete"], { holds: "area", ofMember: true }),
  admin("members.remove", "admin.remove_member", ["setw.delete"], { holds: "area", ofMember: true }),
  admin("members.destroy", "admin.destroy_ws", ["setw.delete"], { holds: "area", ofMember: true }),
  admin("members.delete-record", "admin.delete_member_row", ["setw.delete"], { holds: "area", ofMember: true }),
];

const ACCESS: OrgItem[] = [
  admin("engine-access.llm", "tenant.engine_access_llm", ["setw.engine"], { under: "tenant.engine_access_title" }),
  admin("engine-access.image", "tenant.engine_access_image", ["setw.engine", "setw.image"], { under: "tenant.engine_access_title" }),
  admin("engine-access.members", "tenant.tab_members", ["setw.engine"], { under: "tenant.engine_access_title", holds: "area" }),
  operator("model-access.cap", "admin.mpol_layer_tenant_cap", ["setw.route", "setw.model"], { holds: "area", view: "restrictions" }),
  admin("model-access.rule", "tenant.model_access_rule", ["setw.route", "setw.model"], { holds: "area", view: "restrictions" }),
  operator("model-access.grant", "admin.prov_grant_title", ["setw.provided"], { holds: "area", view: "provided" }),
  admin("model-access.who", "admin.prov_policy", ["setw.provided"], { under: "admin.prov_title", holds: "area", view: "provided" }),
  admin("model-access.budgets", "admin.prov_members", ["setw.provided"], { under: "admin.prov_title", holds: "area", view: "provided" }),
];

const TENANT_REPORTS: OrgItem[] = [
  report("sessions", "tenant.tab_sessions", ["setw.page_t_sessions"]),
  report("usage", "tenant.tab_usage", ["setw.uptime"]),
  report("cost", "tenant.tab_cost", ["setw.cost"]),
  report("mcp-calls", "tenant.tab_mcp_calls", ["setw.usage", "setw.mcp"]),
  report("audit", "tenant.tab_audit", ["setw.page_t_audit"]),
  // Opens the model catalogue in a pane of its own; with no engine it is a search.
  report("engines", "tenant.tab_engines", ["setw.engine", "setw.model"]),
];

const DISTRIBUTED: OrgItem[] = [
  admin("mcp.catalog-policy", "mcp.catalog_policy_title", ["setw.catalog", "setw.mcp"]),
  admin("mcp.featured", "mcp.featured_title", ["setw.catalog", "setw.mcp"], { holds: "area" }),
  admin("mcp.featured-auto", "mcp.featured_auto", ["setw.catalog", "setw.update"], { under: "mcp.featured_title" }),
  admin("mcp.servers", "admin.mcp_distributed", ["setw.mcp", "setw.distribute"], { holds: "area" }),
  admin("branch-rules.rules", "tenant.branch_rules_title", ["setw.branch"]),
  admin("member-defaults.agent", "tenant.member_defaults_agent", ["setw.agent_order"], { under: "tenant.member_defaults_title" }),
  admin("member-defaults.model", "tenant.member_defaults_model", ["setw.default_model"], { under: "tenant.member_defaults_launch" }),
  admin("member-defaults.driver", "tenant.member_defaults_driver", ["setw.execution"], { under: "tenant.member_defaults_launch" }),
  admin("member-defaults.permission", "tenant.member_defaults_perm", ["setw.permissions"], { under: "tenant.member_defaults_launch" }),
  admin("member-defaults.budget", "tenant.member_defaults_budget", ["setw.budget"], { under: "tenant.member_defaults_launch" }),
  admin("member-defaults.repositories", "tenant.member_defaults_repos", ["setw.git_host"]),
  admin("member-defaults.ops-grafana_url", "tenant.member_defaults_grafana", ["setw.monitoring"], { under: "tenant.member_defaults_ops" }),
  admin("member-defaults.ops-aws_sso_start_url", "tenant.member_defaults_sso", ["setw.aws"], { under: "tenant.member_defaults_ops" }),
  admin("member-defaults.ops-aws_account_id", "tenant.member_defaults_acct", ["setw.aws"], { under: "tenant.member_defaults_ops" }),
  admin("member-defaults.ops-aws_role_name", "tenant.member_defaults_role", ["setw.aws"], { under: "tenant.member_defaults_ops" }),
  admin("external-memory.use", "tenant.ext_memory_title", ["setw.memory", "setw.memory_outside"]),
  admin("watch-sources.use", "tenant.watch_src_title", ["setw.watch", "setw.mcp"]),
  admin("assistant-sources.use", "tenant.assistant_src_title", ["setw.assistant_sources", "setw.mcp"]),
  admin("memo-queues.use", "tenant.memo_queues_title", ["setw.memo_run"]),
];

export const TENANT_ITEMS: readonly OrgItem[] = [
  ...LIMITS, ...LIMIT_BOARD, ...LOGIN, ...GIT_OAUTH, ...MEMBERS, ...ACCESS, ...TENANT_REPORTS, ...DISTRIBUTED,
];
