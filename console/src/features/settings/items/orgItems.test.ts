// ./tenant.ts and ./deployment.ts cover every control of tenant settings and Admin (ADR 0162
// decision 2). When this fails on a control you added, do as settingsItems.test.ts says, with an
// entry in one of those two files; a control that sets nothing goes into NOT_ITEMS below.
import { existsSync, readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { en } from "../../../lib/i18n/locales/en.ts";
import { ja } from "../../../lib/i18n/locales/ja.ts";
import { SettingsScan, unexplained, type NotItem } from "../../../test/settingsItemScan.ts";
import { DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS } from "./deployment.ts";
import { SETTINGS_ITEMS } from "./index.ts";
import { TENANT_ITEMS, TENANT_SECTIONS } from "./tenant.ts";
import type { OrgItem } from "./types.ts";

const SRC = new URL("../../../", import.meta.url);
const read = (file: string) => {
  const url = new URL(file, SRC);
  return existsSync(url) ? readFileSync(url, "utf8") : undefined;
};

const S = "features/settings/";
const TENANT_DIALOG = S + "TenantDialog.tsx";
const ADMIN_DIALOG = S + "AdminDialog.tsx";
const TENANT_PAGES = S + "tenant/tenantScope.tsx";
const DEPLOYMENT_PAGES = S + "admin/AdminTab.tsx";
/** The page a scope shows when no `if` names the section: its body falls through to it. */
const FALLTHROUGH: Record<string, string> = { [TENANT_PAGES]: "signin", [DEPLOYMENT_PAGES]: "tenants" };

const ALL: readonly OrgItem[] = [...TENANT_ITEMS, ...DEPLOYMENT_ITEMS];
// The registry search is one component with personal settings, and carries its id there. Here it is
// opened from inside tenant.mcp.servers.
const PERSONAL = "mcp.catalog";
const coverOf = (id: RegExp) => {
  if (id.test(PERSONAL)) return "area";
  const hit = ALL.filter((i) => id.test(i.id));
  if (!hit.length) return undefined;
  return hit.some((i) => i.holds === "area") ? "area" : "value";
};

const SKIP = new Set(["ui/Modal.tsx", "ui/ToastProvider.tsx", "ui/ConfirmProvider.tsx", "ui/ConfirmDialog.tsx"]);
const scanOf = (reader = read) =>
  new SettingsScan({
    read: reader,
    dialogs: new Set([TENANT_PAGES, DEPLOYMENT_PAGES]),
    coverOf,
    skip: SKIP,
    single: new Set(["ui/ModelPicker.tsx#ModelPicker"]),
    loads: new Set(["features/sessions/attentionJump.ts"]),
  });

const not = (why: string, ...controls: [at: string, ...sources: string[]][]): NotItem[] =>
  controls.flatMap(([at, ...sources]) => sources.map((source) => ({ at: at.startsWith("features/") ? at : S + at, source, why })));

const NOT_ITEMS: NotItem[] = [
  ...not(
    "saves the fields of the page",
    ["tenant/tenantScope.tsx#TenantLimits", "saveLimits"],
    ["tenant/tenantLoginRules.tsx#TenantLoginRules", "onClick={save}"],
    ["tenant/tenantNetwork.tsx#TenantNetworkView", "onClick={save}"],
    ["tenant/tenantBranchRules.tsx#TenantBranchRulesView", "onClick={save}"],
    ["tenant/tenantMemberDefaults.tsx#TenantMemberDefaultsPanel", "onClick={save}"],
    ["admin/adminMcpTrusted.tsx#McpTrustedHostsView", 'send("PUT"', 'send("DELETE")'],
    ["admin/adminBrand.tsx#BrandAdminView", "onClick={save}", "onClick={reset}"],
  ),
  ...not(
    "reads the page again",
    ["mcp/mcpAdmin.tsx#McpAdminView", "onClick={load}"],
    ["tenant/tenantBranchRules.tsx#TenantBranchRulesView", "onClick={load}"],
    ["tenant/tenantMemberDefaults.tsx#TenantMemberDefaultsPanel", "onClick={load}"],
    ["admin/adminEgress.tsx#EgressView", "void load()"],
    ["admin/adminMcpTrusted.tsx#McpTrustedHostsView", "onClick={load}"],
    ["admin/adminTts.tsx#TtsAdminView", "onClick={load}"],
    ["admin/adminBrand.tsx#BrandAdminView", "onClick={load}"],
    ["admin/adminDevIdp.tsx#DevIdpAdminView", "onClick={load}"],
    ["admin/adminReleaseNotice.tsx#ReleaseNoticeAdminView", "onClick={load}"],
    ["admin/adminEngines.tsx#EnginesAdminView", "onClick={load}"],
  ),
  ...not(
    "switches the view of the page",
    ["tenant/tenantModelAccess.tsx#TenantModelAccessView", "<TabbedViews"],
    ["tenant/tenantProvidedRoutes.tsx#TenantProvidedRoutesBody", "showRestrictions"],
    ["admin/adminModelAccess.tsx#AdminModelAccessView", "<TabbedViews"],
    ["admin/adminModelAccess.tsx#OverviewLink", "data-goto"],
  ),
  ...not(
    "goes to another page",
    ["tenant/tenantScope.tsx#TenantScopeBody/page:members", "onCloseMember"],
    ["tenant/tenantMembers.tsx#MemberCard", "onOpen"],
    ["admin/adminTenants.tsx#TenantsList", "onOpen(t.slug)"],
    ["admin/adminModelAccess.tsx#TenantRow", "onOpen(tenant.slug)"],
    ["admin/adminEngines.tsx#EnginesAdminView", "openCatalog("],
    ["admin/AdminTab.tsx#AdminTab", "leaveScope", "settings-rail-item", "setEntered(false)"],
  ),
  ...not("draws a retry when a page fails", ["admin/AdminTab.tsx#AdminTab", "<SectionBoundary"]),
  ...not(
    "picks what a report or a list shows",
    ["features/cost/CloudCostView.tsx#CostRangeBar", 'type="date"', "onApply()", "<RangePresets"],
    ["features/usage/UptimeHeatmap.tsx#UptimeRangeBar", 'type="date"', "onApply()", "<RangePresets"],
    ["features/usage/UptimeHeatmap.tsx#UptimeHeatmap", "setMetric(m)", "setShowTable("],
    ["tenant/tenantMembers.tsx#MemberGrid", "setFilter(f)", "setSort(", 'type="search"'],
    ["mcp/mcpAdmin.tsx#McpAdminView", "selectTenant("],
    ["admin/adminEgress.tsx#EgressView", "setDays("],
    ["admin/adminModelAccess.tsx#AdminTenantsTable", "setShown("],
    ["admin/adminEngineModels.tsx#EngineBrowse", "setQ(", "setKind(k)", "setSource(sr)", "setSort(sr)", "run()"],
    ["admin/EngineUptime.tsx#EngineUptimePanel", "setMetric(m)", "setShowTable("],
  ),
  ...not(
    "a form opened from tenant.mcp.servers",
    ["mcp/mcpTenantCatalog.tsx#DistributeDialog", "<input", "<Button"],
    ["mcp/mcpTenantCatalog.tsx#IssuerConfirmDialog", "<input", "<Button"],
    ["mcp/mcpServerRow.tsx#OAuthProbeView", "onSignIn"],
  ),
  ...not("a choice in the confirmation of tenant.members.remove", ["tenant/tenantMemberDetail.tsx#MemberView", "setPurge("]),
  ...not("the acknowledgement in a confirmation of deployment.pool.slots", ["tenant/ec2Pool.tsx#PoolView", "setStopAck("]),
];

/** What the two dialogs draw around the pages. */
const FRAME: NotItem[] = [
  ...not("picks the tenant shown", ["TenantDialog.tsx#TenantDialog", "tenant-picker"]),
  ...not("goes to another page", ["TenantDialog.tsx#TenantDialog", "settings-rail-item", "setEntered(false)"]),
  ...not("draws a retry when a page fails", ["TenantDialog.tsx#TenantDialog", "<SectionBoundary"]),
];

const reports = (items: readonly OrgItem[]) => new Set(items.filter((i) => i.page).map((i) => i.section));
const explains = (x: NotItem, f: { at: string; source: string }) => x.at === f.at && f.source.includes(x.source);

function check(scan: SettingsScan): { missing: string[]; used: Set<NotItem> } {
  // A page branch is named with its line, which the reasons above leave out.
  const lines = new Map<string, string>();
  for (const roots of scan.pages(TENANT_PAGES).values()) for (const r of roots) lines.set(r.replace(/:\d+$/, ""), r);
  const known = new Map(NOT_ITEMS.map((x) => [{ ...x, at: lines.get(x.at) ?? x.at }, x]));
  const tenant = unexplained(scan, TENANT_PAGES, reports(TENANT_ITEMS), [...known.keys()]);
  const deployment = unexplained(scan, DEPLOYMENT_PAGES, reports(DEPLOYMENT_ITEMS), [...known.keys()]);
  const used = new Set([...tenant.used, ...deployment.used].map((x) => known.get(x)!));
  const missing = new Set([...tenant.missing, ...deployment.missing]);
  for (const root of [`${TENANT_DIALOG}#TenantDialog`, `${ADMIN_DIALOG}#AdminDialog`]) {
    for (const f of scan.uncovered(root)) {
      const why = [...FRAME, ...NOT_ITEMS].filter((x) => explains(x, f));
      why.forEach((x) => used.add(x));
      if (!why.length) missing.add(`${f.at}: ${f.source}`);
    }
  }
  return { missing: [...missing], used };
}

/** The real tree with one file changed; the change must take. */
function changed(file: string, from: string, to: string): (f: string) => string | undefined {
  const text = read(file)!;
  expect(text.split(from).length, `${file} no longer holds ${from}`).toBe(2);
  return (f) => (f === file ? text.replace(from, () => to) : read(f));
}

describe("every control in tenant settings and Admin has an entry", () => {
  const scan = scanOf();
  const { missing, used } = check(scan);
  const { anchors, problems } = scan.anchors();

  it("finds the entry of every control", () => {
    expect(missing).toEqual([]);
  });

  it("names only entries that exist, on elements that reach the page and hold one value each", () => {
    expect(problems).toEqual([]);
  });

  it("draws every entry on its own page", () => {
    const undrawn: string[] = [];
    for (const [file, items] of [
      [TENANT_PAGES, TENANT_ITEMS],
      [DEPLOYMENT_PAGES, DEPLOYMENT_ITEMS],
    ] as const) {
      const pages = scan.pages(file);
      for (const i of items) {
        const roots = pages.get(i.section === FALLTHROUGH[file] ? "" : i.section) ?? [];
        const drawn = i.page ? roots.length > 0 : roots.some((r) => scan.anchorsFrom(r).some((a) => a.id.test(i.id)));
        if (!drawn) undrawn.push(i.id);
      }
    }
    expect(anchors.length).toBeGreaterThan(90);
    expect(undrawn).toEqual([]);
  });

  it("keeps no reason for a control that is gone", () => {
    expect([...NOT_ITEMS, ...FRAME].filter((x) => !used.has(x)).map((x) => `${x.at} ${x.source}`)).toEqual([]);
  });

  it("reads every page of both", () => {
    for (const [file, sections] of [
      [TENANT_PAGES, TENANT_SECTIONS],
      [DEPLOYMENT_PAGES, DEPLOYMENT_SECTIONS],
    ] as const) {
      const pages = [...scan.pages(file).keys()].filter(Boolean);
      expect([...pages, FALLTHROUGH[file]].sort()).toEqual(sections.map((s) => s.key).sort());
    }
  });

  it("has an entry for every provider, engine role and operations field a page repeats itself for", () => {
    const keys = (file: string, name: string) => [...new RegExp(`const ${name}[^=]*= \\{([^}]*)\\}`).exec(read(file)!)![1].matchAll(/(\w+): "/g)].map((m) => m[1]);
    const named = (prefix: string) => TENANT_ITEMS.filter((i) => i.id.startsWith(prefix)).map((i) => i.id.slice(prefix.length));
    expect(named("tenant.git-oauth.").sort()).toEqual(keys(S + "tenant/tenantGitOAuth.tsx", "PROVIDER_LABEL").sort());
    expect(named("tenant.engine-access.").sort()).toEqual([...keys(S + "tenant/tenantEngineAccess.tsx", "ROLE_LABEL"), "members"].sort());
    const fields = [...read(S + "tenant/tenantMemberDefaults.tsx")!.matchAll(/\["(\w+)", "(tenant\.member_defaults_\w+)"\]/g)].map((m) => [m[1], m[2]]);
    const prefix = "tenant.member-defaults.ops-";
    expect(fields).toHaveLength(4);
    expect(TENANT_ITEMS.filter((i) => i.id.startsWith(prefix)).map((i) => [i.id.slice(prefix.length), i.label])).toEqual(fields);
  });
});

// Each case reads the whole tree again, which takes seconds on a busy host.
describe("a control left out on purpose", { timeout: 30_000 }, () => {
  const bare = '<input id="left-out" />';

  it("is reported when its field loses its id", () => {
    for (const [file, id] of [
      [TENANT_PAGES, "tenant.limits.workspaces"],
      [S + "admin/adminTts.tsx", "deployment.tts.engine"],
      [S + "tenant/tenantPush.tsx", "tenant.limits.push-text"],
    ]) {
      const { missing } = check(scanOf(changed(file, ` data-settings-item="${id}"`, "")));
      expect(missing.length, id).toBeGreaterThan(0);
      expect(missing.filter((m) => !m.startsWith(file))).toEqual([]);
    }
  });

  it("is reported when it is added to a page or beside the pages", () => {
    for (const [file, at] of [
      [S + "admin/adminBrand.tsx", '<p className="muted">{tr("admin.brand_note")}</p>'],
      [TENANT_DIALOG, "<TenantScopeBody"],
      [ADMIN_DIALOG, "<AdminTab"],
    ]) {
      const { missing } = check(scanOf(changed(file, at, `${bare}${at}`)));
      expect(missing, file).toEqual([expect.stringContaining("left-out")]);
    }
  });

  it("is reported when a switch is added to a report page or inside a table's entry", () => {
    const onOff = "<OnOff value={true} onChange={() => {}} />";
    for (const [file, at, to] of [
      [S + "admin/adminEngineCatalogLauncher.tsx", '<p className="muted pad">{tr("common.loading")}</p>', (x: string) => `<>${onOff}${x}</>`],
      [S + "tenant/tenantEngineAccess.tsx", '<th>{tr("tenant.tab_members")}</th>', (x: string) => x.replace("</th>", `${onOff}</th>`)],
    ] as const) {
      const page = changed(file, at, to(at));
      const withImport = (f: string) => (f === file ? 'import { OnOff } from "../parts/controls.tsx";\n' + page(f) : page(f));
      expect(check(scanOf(withImport)).missing, file).toEqual([expect.stringContaining("<OnOff")]);
    }
  });

  it("is reported when it joins the field of another setting", () => {
    const at = '<label className="admin-fld" data-settings-item="tenant.limits.workspaces">';
    const scan = scanOf(changed(TENANT_PAGES, at, at + bare));
    check(scan);
    expect(scan.anchors().problems).toEqual([expect.stringContaining("2 controls under one value")]);
  });
});

describe("the entries", () => {
  it("have ids of their own, made of their scope, their page and a name", () => {
    expect(new Set(ALL.map((i) => i.id)).size).toBe(ALL.length);
    expect(ALL.filter((i) => !i.id.startsWith(`${i.scope}.${i.section}.`) || !/^[\w.-]+$/.test(i.id)).map((i) => i.id)).toEqual([]);
    expect(new Set(TENANT_ITEMS.map((i) => i.scope))).toEqual(new Set(["tenant"]));
    expect(new Set(DEPLOYMENT_ITEMS.map((i) => i.scope))).toEqual(new Set(["deployment"]));
  });

  it("are on a page of the rail, whose order and names the lists repeat", () => {
    for (const [file, name, items, sections] of [
      [TENANT_PAGES, "tenantScopeGroups", TENANT_ITEMS, TENANT_SECTIONS],
      [DEPLOYMENT_PAGES, "rootGroups", DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS],
    ] as const) {
      const rail = new RegExp(`function ${name}\\([\\s\\S]*?\\n\\}`).exec(read(file)!)![0];
      const pairs = [...rail.matchAll(/\["([\w-]+)", "([\w.]+)"\]/g)].map((m) => [m[1], m[2]]);
      expect(sections.map((s) => [s.key, s.label]).sort()).toEqual(pairs.sort());
      expect(sections.filter((s) => !items.some((i) => i.section === s.key)).map((s) => s.key)).toEqual([]);
      expect(items.filter((i) => !sections.some((s) => s.key === i.section)).map((i) => i.id)).toEqual([]);
    }
  });

  it("are for links and the search alone", () => {
    expect(ALL.filter((i) => i.class !== "member" || i.file !== "no").map((i) => i.id)).toEqual([]);
    // What proposes, backs up, exports and restores reads the member's own list.
    const personal = new Set(SETTINGS_ITEMS.map((i) => i.id));
    expect(ALL.filter((i) => personal.has(i.id)).map((i) => i.id)).toEqual([]);
    expect(SETTINGS_ITEMS.filter((i) => /^(tenant|deployment)\./.test(i.id)).map((i) => i.id)).toEqual([]);
  });

  it("of the deployment are the deployment administrator's", () => {
    expect(DEPLOYMENT_ITEMS.filter((i) => i.role !== "super_admin").map((i) => i.id)).toEqual([]);
  });

  it("name a view that their page has", () => {
    const views = (file: string) => [...read(file)!.matchAll(/\bkey: "(\w+)",\s*label:/g)].map((m) => m[1]);
    const page: Record<string, string[]> = {
      tenant: views(S + "tenant/tenantModelAccess.tsx"),
      deployment: views(S + "admin/adminModelAccess.tsx"),
    };
    const viewed = ALL.filter((i) => i.view);
    expect(viewed.length).toBeGreaterThan(5);
    expect(viewed.filter((i) => i.section !== "model-access" || !page[i.scope].includes(i.view!)).map((i) => i.id)).toEqual([]);
    expect(ALL.filter((i) => i.section === "model-access" && !i.view).map((i) => i.id)).toEqual([]);
  });

  it("have a label and search words in both languages", () => {
    const empty = new Set<string>();
    for (const cat of [ja, en] as Record<string, string>[]) {
      for (const i of ALL) {
        for (const x of [i.label, i.under]) if (x && !(typeof x === "string" ? cat[x] : x.name)?.trim()) empty.add(`${i.id} ${JSON.stringify(x)}`);
        if (!i.words.length) empty.add(`${i.id} words`);
      }
      const words = [...ALL.flatMap((i) => i.words), ...[...TENANT_SECTIONS, ...DEPLOYMENT_SECTIONS].map((s) => s.words)];
      for (const w of words) if (!cat[w]?.split(",").every((x) => x.trim())) empty.add(w);
    }
    expect([...empty]).toEqual([]);
  });
});
