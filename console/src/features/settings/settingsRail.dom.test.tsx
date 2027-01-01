// The settings rail's shape. Two things here are contracts rather than layout:
//
//   - a section key is a DEEP LINK (openSettings("awsprofiles") from the CloudWatch card, the
//     remembered last-opened tab in localStorage). Moving an item between groups must not
//     rename it, or those links land on Display with no error anywhere.
//   - every item in the rail needs a renderer. A key with no `section === "…"` branch
//     renders an empty pane — the rail highlights it, nothing appears, and no test that
//     mounts one tab at a time would notice.
import { describe, it, expect } from "vitest";
import { readFileSync, readdirSync } from "node:fs";
import source from "./SettingsScreen.tsx?raw";
import { GROUPS } from "./SettingsScreen.tsx";
import { CARD_KINDS, isAgentPage, isProviderPage, PROVIDER_IDS } from "./agents/agentPages.ts";
import { CONNECT_IDS, connectPageFor, isConnectPage } from "./connect/connectPages.ts";
import { t } from "../../lib/i18n/index.ts";

/** Every .ts/.tsx under a directory, recursively. */
function* walk(dir: string): Generator<string> {
  for (const e of readdirSync(dir, { withFileTypes: true })) {
    const p = dir + "/" + e.name;
    if (e.isDirectory()) yield* walk(p);
    else if (/\.tsx?$/.test(e.name)) yield p;
  }
}

const groupOf = (key: string) => GROUPS.find((g) => g.items.some(([k]) => k === key))?.key;

describe("settings rail", () => {
  it("keeps each section in the group whose audience it belongs to", () => {
    // Machine sits with the workspace's own infrastructure, above the toolchains that run
    // on it.
    expect(groupOf("machine")).toBe("workspace");
    // An AWS profile and a host to log into are connections, not properties of the workspace.
    expect(groupOf("awsprofiles")).toBe("connectcloud");
    // Agent memory is what the agent carries into a session, next to the instructions.
    expect(groupOf("memory")).toBe("personal");
    // Memory snapshots is a second entry in the same group, right after Agent memory (#2324):
    // two objects, two entries.
    expect(groupOf("memorysnapshots")).toBe("personal");
    const personal = GROUPS.find((g) => g.key === "personal")!.items.map(([k]) => k);
    expect(personal.indexOf("memorysnapshots")).toBe(personal.indexOf("memory") + 1);
    // Databases belong to the workspace, not to the toolchains they used to hang off:
    // they hold a member's data and are created and destroyed (ADR 0086).
    expect(groupOf("database")).toBe("workspace");
  });

  // MCP tokens are inbound (outside → Workspace); every other page of the Connections scope is outbound (#2680).
  // The section key stays "tokens" so openSettings("tokens") and the remembered tab survive.
  it("keeps the inbound MCP tokens page apart from the outbound connections, in its own group", () => {
    expect(groupOf("tokens")).toBe("outside");
    expect(groupOf("mcp")).toBe("connecttools");
    const outside = GROUPS.find((g) => g.key === "outside")!;
    // Workspace SSH is inbound too but is not MCP (#6624): its own entry after the tokens and the apps.
    expect(outside.items).toEqual([["tokens", "set.tab_tokens"], ["connectedapps", "tokens.apps_title"], ["ssh", "set.tab_ssh"]]);
    expect(t("set.tab_ssh")).toBe("Workspace SSH");
    expect(t("set.group_outside")).toBe("Access from outside");
  });

  // ADR 0138 D16: Sessions and Image generation left the Agents page for pages of their own in the
  // personal group.
  it("gives Sessions and Image generation their own personal pages", () => {
    expect(groupOf("sessions")).toBe("personal");
    expect(groupOf("imagegen")).toBe("personal");
    const personal = GROUPS.find((g) => g.key === "personal")!.items.map(([k]) => k);
    expect(personal.indexOf("sessions")).toBe(personal.indexOf("assistant") - 1);
    expect(personal.indexOf("imagegen")).toBe(personal.indexOf("aiassist") + 1);
    expect(t("set.tab_sessions")).toBe("Sessions");
    expect(t("set.tab_imagegen")).toBe("Image generation");
  });

  // ADR 0162: a scope is what the settings are about, and holds its groups in this order.
  it("puts every group in its scope", () => {
    expect(GROUPS.map((g) => [g.scope, g.key])).toEqual([
      ["me", "personal"],
      ["agents", "agents"],
      ["agents", "agentpages"],
      ["agents", "shared"],
      ["connections", "connectadd"],
      ["connections", "connectgit"],
      ["connections", "connecttalk"],
      ["connections", "connectops"],
      ["connections", "connectcloud"],
      ["connections", "connecttools"],
      ["connections", "outside"],
      ["me", "workspace"],
      ["reports", "reports"],
    ]);
    const reports = GROUPS.find((g) => g.key === "reports")!.items.map(([k]) => k);
    expect(reports).toEqual(["usage", "subscription", "cost", "uptime", "mcpcalls"]);
  });

  // ADR 0162 decisions 4 to 6. "agents" keeps its key, so what links to it lands.
  it("opens the Agents scope on the connection status, then a page per agent and per shared provider", () => {
    const pages = GROUPS.filter((g) => g.scope === "agents").map((g) => g.items.map(([k]) => k));
    expect(pages).toEqual([["agents"], [...CARD_KINDS], [...PROVIDER_IDS]]);
    expect(t("set.tab_agents")).toBe("Connection status");
  });

  // ADR 0162 decision 8.
  it("opens the Connections scope on what can be added, then a page per service", () => {
    const pages = GROUPS.filter((g) => g.scope === "connections").map((g) => g.items.map(([k]) => k));
    expect(pages).toEqual([
      ["addconnection"],
      ["github", "bitbucket", "forges", "svn", "gitidentity"],
      ["slack", "discord", "teams", "jira"],
      ["pagerduty", "grafana", "zabbix", "cloudwatch", "awstoolkit"],
      ["awsprofiles", "ssmhosts", "gcp"],
      ["mcp"],
      ["tokens", "connectedapps", "ssh"],
    ]);
    expect(pages.slice(1).flat()).toEqual([...CONNECT_IDS]);
  });

  it("has a renderer for every item in the rail", () => {
    const missing = GROUPS.flatMap((g) => g.items.map(([k]) => k)).filter(
      (k) => !source.includes(isAgentPage(k) ? "isAgentPage(section) && <AgentPage" : isProviderPage(k) ? "isProviderPage(section) && <ProviderPage" : isConnectPage(k) ? "isConnectPage(section) && <ConnectPage" : `section === "${k}"`),
    );
    expect(missing).toEqual([]);
  });

  it("labels the two memory entries with their own names", () => {
    const items = GROUPS.flatMap((g) => g.items);
    expect(items).toContainEqual(["memory", "set.tab_memory"]);
    expect(items).toContainEqual(["memorysnapshots", "set.tab_memory_snapshots"]);
    expect(t("set.tab_memory")).not.toBe(t("set.tab_memory_snapshots"));
  });

  it("names every section exactly once", () => {
    const keys = GROUPS.flatMap((g) => g.items.map(([k]) => k));
    expect(keys.length).toBe(new Set(keys).size);
  });

  // Every deep link in the app has to name a section that exists. A key that no longer does
  // silently opens Display instead — the modal falls back rather than failing — so the
  // hand-over from a card or a chip lands on the wrong screen with nothing to report it.
  it("only deep-links to sections that exist", () => {
    // Read with fs rather than import.meta.glob(?raw): the glob puts every file in src
    // through the transform pipeline, which cost ~9s of this suite for one grep.
    const keys = new Set(GROUPS.flatMap((g) => g.items.map(([k]) => k)));
    const bad: string[] = [];
    let seen = 0;
    // process.cwd() is the console project root (vitest's root); import.meta.url is an
    // http URL under jsdom, so it cannot be turned into a path here.
    for (const path of walk(process.cwd() + "/src")) {
      if (path.includes(".test.")) continue;
      for (const m of readFileSync(path, "utf8").matchAll(/openSettings\("([a-z]+)(?::[a-z]+)?"\)/g)) {
        seen++;
        if (!keys.has(connectPageFor(m[1], undefined)?.section ?? m[1])) bad.push(`${path}: ${m[1]}`);
      }
    }
    // Positive control: a glob that matched nothing would make the check above vacuous.
    expect(seen).toBeGreaterThan(3);
    expect(bad).toEqual([]);
  });
});
