import { afterEach, describe, expect, it } from "vitest";
import { setLocale, t } from "../../../lib/i18n/index.ts";
import { PROVIDER_IDS } from "../agents/agentPages.ts";
import { DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS } from "../items/deployment.ts";
import { SETTINGS_ITEMS, SETTINGS_SECTIONS } from "../items/index.ts";
import { TENANT_ITEMS, TENANT_SECTIONS } from "../items/tenant.ts";
import { itemText } from "../items/title.ts";
import type { ItemText, OrgItem } from "../items/types.ts";
import { foldText, queryWords } from "./normalize.ts";
import { isOrgItemOffered, isOrgPageOffered, tenantToOpen, type OrgOfferedBy } from "./orgGates.ts";
import { searchSettings, type Offered, type SearchHit } from "./search.ts";

const ALL: Offered = { page: () => true, item: () => true };
/** A member who administers nothing. */
const OWN: Offered = { page: (_, scope) => !scope, item: () => true };
const idOf = (h: SearchHit) => (h.kind === "item" ? h.item.id : `page:${h.scope ? `${h.scope}.` : ""}${h.section.key}`);
const ids = (query: string, offered = OWN) => searchSettings(query, offered).map(idOf);
const ORG: readonly OrgItem[] = [...TENANT_ITEMS, ...DEPLOYMENT_ITEMS];

afterEach(() => setLocale("ja"));

describe("foldText", () => {
  it("ignores width, case and kana", () => {
    expect(foldText("ＡＷＳ　Ｓｓｏ")).toBe("aws sso");
    expect(foldText("ﾌｫﾝﾄ")).toBe(foldText("フォント"));
    expect(foldText("ふぉんと")).toBe(foldText("フォント"));
    expect(foldText("ｶﾞﾒﾝ")).toBe(foldText("がめん"));
  });

  it("splits words at either width of space", () => {
    expect(queryWords(" 文字　サイズ ")).toEqual(["文字", "サイズ"]);
    expect(queryWords("　 ")).toEqual([]);
  });
});

describe("searchSettings", () => {
  it("finds nothing for a blank query", () => {
    expect(ids("")).toEqual([]);
    expect(ids("  　")).toEqual([]);
  });

  it("finds by label, page name and search words in either language, whatever the display language", () => {
    for (const locale of ["ja", "en"]) {
      setLocale(locale);
      expect(ids("テーマ")).toContain("display.theme");
      expect(ids("theme")).toContain("display.theme");
      // A page by its name, and an item by the name of its page.
      expect(ids("読み上げ")[0]).toBe("page:tts");
      expect(ids("Image generation")[0]).toBe("page:imagegen");
      expect(ids("Display wrap")).toContain("display.wrap");
      expect(ids("表示 折り返し")).toContain("display.wrap");
      // Search words only.
      expect(ids("dark mode")).toContain("display.theme");
      expect(ids("ダークモード")).toContain("display.theme");
    }
  });

  it("counts width, case and kana as the same", () => {
    expect(ids("ＴＨＥＭＥ")).toEqual(ids("theme"));
    expect(ids("てーま")).toEqual(ids("テーマ"));
    expect(ids("ﾃｰﾏ")).toEqual(ids("テーマ"));
  });

  it("puts a name that is exactly the query first, and leaves the rest in order", () => {
    for (const locale of ["ja", "en"]) {
      setLocale(locale);
      const found = ids("GitHub");
      // The connection and its page are named so; the page of GitHub Copilot, earlier in the rail, only contains it.
      const named = ["page:github", "git.github"];
      expect(found.slice(0, 3)).toEqual([...named, "page:copilot"]);
      expect(found.filter((x) => !named.includes(x))).toEqual(ids("GitHu").filter((x) => !named.includes(x)));
      expect(ids("　ｇｉｔｈｕｂ ")).toEqual(found);
    }
  });

  it("takes the label alone for the name of an item under a heading, in either language", () => {
    for (const query of ["font", "フォント", "ふぉんと"]) {
      expect(ids(query).slice(0, 4)).toEqual(["display.terminal-font", "display.viewer-font", "display.session-font", "display.reader-font"]);
      expect(ids(query)).toContain("display.cjk-font");
    }
  });

  it("asks for every word", () => {
    const both = ids("font terminal");
    expect(both).toContain("display.terminal-font");
    expect(both).not.toContain("display.viewer-font");
    expect(ids("font　ターミナル")).toEqual(both);
    expect(ids("font zzzz")).toEqual([]);
  });

  it("finds the new place by a former name", () => {
    for (const words of ["model credentials", "モデルの認証情報", "agent connections"]) {
      expect(ids(words)).toEqual(expect.arrayContaining(["page:agents", ...PROVIDER_IDS.map((id) => `page:${id}`)]));
    }
    for (const [vendor, kind] of [["anthropic", "claude"], ["openai", "codex"], ["google", "agy"], ["xai", "grok"], ["meta", "muse"]]) {
      expect(ids(vendor)).toContain(`credentials.${kind}`);
      expect(ids(vendor)).toContain(`agents.${kind}.enabled`);
    }
  });

  it("finds the page of every connected service by its name and by the tab it was on", () => {
    for (const [words, page] of [["Bitbucket", "bitbucket"], ["GitLab", "forges"], ["Gitea", "forges"], ["Subversion", "svn"], ["Slack", "slack"], ["Discord", "discord"], ["Teams", "teams"], ["Jira", "jira"], ["Confluence", "jira"]]) {
      expect(ids(words)).toContain(`page:${page}`);
    }
    for (const words of ["Git hosting", "Git ホスティング"]) expect(ids(words)).toEqual(expect.arrayContaining(["page:github", "page:bitbucket", "page:forges", "page:svn"]));
    for (const words of ["チャット連携", "bridge"]) expect(ids(words)).toEqual(expect.arrayContaining(["page:slack", "page:discord", "page:teams"]));
    for (const words of ["課題管理", "issue tracker"]) expect(ids(words)).toContain("page:jira");
  });

  it("finds every item of the list by its own label", () => {
    const name = (x: ItemText) => (typeof x === "string" ? t(x) : x.name);
    for (const locale of ["ja", "en"]) {
      setLocale(locale);
      const lost = SETTINGS_ITEMS.filter((i) => !ids(name(i.label)).includes(i.page ? `page:${i.section}` : i.id));
      expect(lost.map((i) => i.id)).toEqual([]);
    }
  });

  it("shows no two results under the same words", () => {
    const name = (x: ItemText | undefined) => (x === undefined ? "" : typeof x === "string" ? t(x) : x.name);
    for (const locale of ["ja", "en"]) {
      setLocale(locale);
      const shown = [...SETTINGS_ITEMS, ...ORG]
        .filter((i) => !i.page)
        .map((i) => ["scope" in i ? i.scope : "", i.section, name(i.under), name(i.label)].join(" | "));
      expect(shown.filter((x, n) => shown.indexOf(x) !== n)).toEqual([]);
    }
  });

  it("finds a page once, not beside the item that stands for it", () => {
    for (const i of SETTINGS_ITEMS.filter((x) => x.page)) {
      const found = ids(itemText(t, SETTINGS_SECTIONS.find((s) => s.key === i.section)!.label));
      expect(found.filter((x) => x === `page:${i.section}`)).toHaveLength(1);
      expect(found).not.toContain(i.id);
    }
  });

  it("leaves out what is not offered", () => {
    expect(ids("テーマ", { page: (s, scope) => !scope && s.key !== "display", item: () => true }).filter((x) => x === "page:display" || x.startsWith("display."))).toEqual([]);
    const some = ids("テーマ", { page: () => true, item: (i) => i.id !== "display.theme" });
    expect(some).not.toContain("display.theme");
    expect(some).toContain("display.session-theme");
  });
});

describe("tenant settings and Admin in the search", () => {
  const by = (over: Partial<OrgOfferedBy> = {}): Offered => {
    const of: OrgOfferedBy = { facts: {}, superAdmin: false, tenantAdmin: false, cost: true, ...over };
    return {
      page: (s, scope) => !scope || isOrgPageOffered(scope, s.key, of),
      item: (i) => !("scope" in i) || isOrgItemOffered(i, of),
    };
  };
  const org = (offered: Offered) => {
    // Every entry has a word of its page, so the pages' own words together find them all.
    const all = [...TENANT_SECTIONS, ...DEPLOYMENT_SECTIONS].flatMap((s) => ids(itemText(t, s.label), offered));
    return new Set(all.filter((x) => /^(page:)?(tenant|deployment)\./.test(x)));
  };
  const reachable = (items: readonly OrgItem[], sections: readonly { key: string }[], scope: string) => [
    ...items.filter((i) => !i.page).map((i) => i.id),
    ...sections.map((s) => `page:${scope}.${s.key}`),
  ];

  it("are found by label, page and search words in either language", () => {
    for (const locale of ["ja", "en"]) {
      setLocale(locale);
      expect(ids("Allowed source addresses", ALL)).toContain("tenant.network.addresses");
      expect(ids("ip restriction", ALL)).toContain("page:tenant.network");
      expect(ids("監査", ALL)).toEqual(expect.arrayContaining(["page:tenant.audit", "page:deployment.audit"]));
      const name = (x: ItemText) => (typeof x === "string" ? t(x) : x.name);
      const lost = ORG.filter((i) => !ids(name(i.label), ALL).includes(i.page ? `page:${i.scope}.${i.section}` : i.id));
      expect(lost.map((i) => i.id)).toEqual([]);
    }
  });

  it("come after the member's own settings where both match equally well", () => {
    const found = ids("MC", ALL).filter((x) => x.startsWith("page:"));
    expect(found.indexOf("page:mcp")).toBeLessThan(found.indexOf("page:tenant.mcp"));
    expect(found.indexOf("page:tenant.mcp")).toBeLessThan(found.indexOf("page:deployment.mcp"));
  });

  it("come first where the name is exactly the query and the member's own only contains it", () => {
    // Admin's page is named "MCP" in English; the member's is "MCP servers (used by sessions)".
    expect(ids("MCP", ALL)[0]).toBe("page:deployment.mcp");
  });

  it("are found by nobody who administers nothing", () => {
    expect([...org(by())]).toEqual([]);
  });

  it("are found by a tenant administrator only as far as tenant settings shows them", () => {
    const found = org(by({ tenantAdmin: true }));
    const want = reachable(TENANT_ITEMS.filter((i) => i.role === "tenant_admin"), TENANT_SECTIONS, "tenant");
    expect([...found].sort()).toEqual([...want].sort());
    expect(found.has("tenant.limits.workspaces")).toBe(false);
  });

  it("are all found by a deployment administrator, who need not administer a tenant", () => {
    const want = [...reachable(TENANT_ITEMS, TENANT_SECTIONS, "tenant"), ...reachable(DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS, "deployment")];
    expect([...org(by({ superAdmin: true }))].sort()).toEqual(want.sort());
  });

  it.each([
    ["tenant", ["page:tenant.limits", "tenant.network.addresses", "tenant.limits.delete"]],
    ["pool", ["page:deployment.pool", "deployment.pool.slots", "tenant.limits.home-hibernate", "tenant.limits.home-backup"]],
    ["engines", ["page:deployment.engines", "deployment.engines.mode", "page:deployment.engine-tokens", "deployment.engine-tokens.civitai"]],
    ["machine", ["tenant.limits.machine"]],
    ["boost", ["tenant.limits.boost", "tenant.limits.boost-size", "tenant.limits.boost-hours"]],
    ["push", ["tenant.limits.push-text"]],
    ["ssh", ["tenant.network.ssh"]],
    ["mcpOAuth", ["tenant.network.mcp-oauth"]],
    ["provided", ["tenant.model-access.grant", "tenant.model-access.who", "tenant.model-access.budgets", "deployment.model-access.source"]],
  ] as const)("are left out where the answer about %s is no, and only there", (fact, gone) => {
    const all = org(by({ superAdmin: true }));
    const left = org(by({ superAdmin: true, facts: { [fact]: false } }));
    expect(org(by({ superAdmin: true, facts: { [fact]: true } }))).toEqual(all);
    for (const id of gone) {
      expect(all.has(id), id).toBe(true);
      expect(left.has(id), id).toBe(false);
    }
    if (fact !== "tenant") expect(all.size - left.size).toBe(gone.length + (fact === "engines" ? DEPLOYMENT_ITEMS.filter((i) => /^engine/.test(i.section)).length - 2 : 0));
    else expect([...left].filter((x) => /^(page:)?tenant\./.test(x))).toEqual([]);
  });

  it.each([
    [undefined, true],
    [true, true],
    [false, false],
  ])("have a cost page unless the deployment is known to have none (%s)", (cost, has) => {
    const found = org(by({ superAdmin: true, cost }));
    expect(found.has("page:tenant.cost")).toBe(has);
    expect(found.has("page:deployment.cost")).toBe(has);
  });

  it("have the page of a tenant's models unless no tenant may take any in", () => {
    const has = (ingest?: string[]) => org(by({ tenantAdmin: true, facts: { ingest } })).has("page:tenant.engines");
    expect([has(undefined), has(["b"]), has([])]).toEqual([true, true, false]);
  });

  it("open a page only some tenants have in one of those, the last used if it is one", () => {
    expect(tenantToOpen("engines", { ingest: ["b", "c"] }, "a")).toBe("b");
    expect(tenantToOpen("engines", { ingest: ["b", "c"] }, "c")).toBe("");
    expect(tenantToOpen("engines", { ingest: [] }, "a")).toBe("");
    expect(tenantToOpen("engines", {}, "a")).toBe("");
    expect(tenantToOpen("network", { ingest: ["b"] }, "a")).toBe("");
  });
});
