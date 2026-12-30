// Admin, the pages about the whole deployment. A tenant opened there has the entries of ./tenant.ts.
// See OrgItem for what an entry here is for.
import { orgItems, reportPage } from "./define.ts";
import type { OrgItem, SettingsSection } from "./types.ts";

/** The pages, in the order of the rail. */
export const DEPLOYMENT_SECTIONS: readonly SettingsSection[] = [
  { key: "tenants", label: "admin.tenants_list", words: "setw.page_d_tenants" },
  { key: "register", label: "admin.tab_register", words: "setw.sso" },
  { key: "egress", label: "admin.mode_egress", words: "setw.page_d_egress" },
  { key: "mcp-trusted", label: "admin.mode_mcp_trusted", words: "setw.page_d_mcp_trusted" },
  { key: "tts", label: "admin.mode_tts", words: "setw.page_tts" },
  { key: "brand", label: "admin.mode_brand", words: "setw.page_d_brand" },
  { key: "dev-idp", label: "admin.mode_dev_idp", words: "setw.dev_idp" },
  { key: "release-notice", label: "admin.mode_release_notice", words: "setw.update" },
  { key: "model-access", label: "admin.mode_model_access", words: "setw.page_t_model_access" },
  { key: "engines", label: "admin.mode_engines", words: "setw.engine" },
  { key: "engine-tokens", label: "admin.mode_engine_tokens", words: "setw.page_d_engine_tokens" },
  { key: "pool", label: "admin.mode_pool", words: "setw.page_d_pool" },
  { key: "sessions", label: "admin.mode_sessions", words: "setw.page_t_sessions" },
  { key: "usage", label: "admin.mode_usage", words: "setw.page_uptime" },
  { key: "cost", label: "admin.mode_cost", words: "setw.page_cost" },
  { key: "audit", label: "admin.mode_audit", words: "setw.page_t_audit" },
  { key: "mcp", label: "admin.mode_mcp", words: "setw.page_mcp" },
];

const operator = orgItems("deployment", "super_admin");
const report = reportPage("deployment", "super_admin");

export const DEPLOYMENT_ITEMS: readonly OrgItem[] = [
  operator("tenants.add", "admin.new_tenant", ["setw.per_tenant"], { holds: "area" }),
  operator("register.methods", "admin.idp_register", ["setw.sso", "setw.approvals"], { holds: "area" }),
  operator("egress.mode", "admin.mode_label", ["setw.egress"], { under: "admin.mode_egress" }),
  operator("egress.proposed", "admin.egress_proposed", ["setw.egress", "setw.approvals"], { holds: "area" }),
  operator("egress.suggested", "admin.egress_suggest_title", ["setw.egress"], { holds: "area" }),
  operator("egress.allowlist", "admin.egress_allowlist", ["setw.egress"], { holds: "area" }),
  operator("mcp-trusted.hosts", "admin.mcptrust_hosts", ["setw.mcp", "setw.apps"], { under: "admin.mcptrust_title" }),
  operator("tts.engine", "admin.tts_engine_label", ["setw.speech_service"]),
  operator("tts.dictionary", "admin.tts_dict_title", ["setw.pronunciation"]),
  operator("brand.color", "admin.brand_color", ["setw.color"], { under: "admin.brand_title" }),
  operator("brand.label", "admin.brand_label", ["setw.brand_label"], { under: "admin.brand_title" }),
  operator("dev-idp.serve", "admin.devidp_label", ["setw.dev_idp"]),
  operator("release-notice.tell", "admin.relnotice_label", ["setw.update", "setw.version"]),
  operator("model-access.rule", "admin.mpol_layer_deployment", ["setw.route", "setw.model"], { holds: "area", view: "deployment" }),
  operator("model-access.source", "admin.prov_source_title", ["setw.provided"], { holds: "area", view: "provided" }),
  operator("engines.lan", "admin.engines_comfy_lan", ["setw.engine", "setw.image"], { holds: "area" }),
  operator("engines.mode", "seti.engine_mode", ["setw.engine"]),
  operator("engines.idle", "admin.engines_idle_label", ["setw.engine", "setw.idle"], { under: "admin.mode_engines" }),
  operator("engines.class", "seti.engine_class", ["setw.engine", "setw.machine_size"]),
  operator("engines.spot", "admin.engines_spot_allow", ["setw.engine", "setw.cost"]),
  operator("engines.negative", "admin.engines_negative_label", ["setw.negative"], { under: "admin.mode_engines" }),
  operator("engines.borrowing-token", "admin.engines_issue_head", ["setw.engine", "setw.token"], { holds: "area" }),
  operator("engine-tokens.huggingface", "admin.engines_hf_token", ["setw.api_key", "setw.model"], { holds: "area" }),
  operator("engine-tokens.civitai", "admin.engines_civitai_token", ["setw.api_key", "setw.model"], { holds: "area" }),
  operator("engine-tokens.civitai-red", "admin.engines_civitai_red_show", ["setw.model"], { under: "admin.engines_civitai_red" }),
  operator("pool.slots", "pool.slots_title", ["setw.hosts", "setw.machine_size"], { holds: "area" }),
  report("sessions", "admin.mode_sessions", ["setw.page_t_sessions"]),
  report("usage", "admin.mode_usage", ["setw.uptime"]),
  report("cost", "admin.mode_cost", ["setw.cost"]),
  report("audit", "admin.mode_audit", ["setw.page_t_audit"]),
  // Its controls are those of tenant settings, for a tenant picked on the page.
  report("mcp", "admin.mode_mcp", ["setw.mcp", "setw.distribute"]),
];
