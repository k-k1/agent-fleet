// The Connections scope (ADR 0162 decision 8): the services that are connected, or not known to be not, are
// in the list with their state; the others are behind "Add a connection". Pinned most of all: a service
// whose state is not read is never offered as not connected.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
type Answer = unknown | (() => unknown);
let answers: Record<string, Answer> = {};
const asked: string[] = [];
const put = vi.fn<(path: string, method: string, body: unknown) => Promise<unknown>>();
const raw = vi.fn<(path: string, method?: unknown) => Promise<unknown>>();
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (path: string) => {
    asked.push(path);
    const a = answers[path];
    return Promise.resolve(typeof a === "function" ? a() : (a ?? {}));
  },
  apiJSON: (path: string, method: string, body: unknown) => put(path, method, body),
  raw: (path: string, init: unknown) => raw(path, init),
  rawJSON: (path: string, method: string) => raw(path, method),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => Promise.resolve(true) }));
vi.mock("../../ui/confirmBridge.ts", () => ({ askConfirm: () => Promise.resolve(stayOrGo()) }));
const stayOrGo = vi.fn(() => false);
const startWs = vi.fn(async () => {});
let wsState = "running";
vi.mock("../../core/store/workspace.ts", async (importActual) => {
  const actual = await importActual<typeof import("../../core/store/workspace.ts")>();
  const state = () => ({ ...actual.useWorkspaceStore.getState(), state: wsState, start: startWs });
  const store = (sel: (s: ReturnType<typeof state>) => unknown) => sel(state());
  return { ...actual, useWorkspaceStore: Object.assign(store, actual.useWorkspaceStore, { getState: state }) };
});

const { SettingsScreen } = await import("./SettingsScreen.tsx");
const { useSettingsUI } = await import("./store.ts");
const { openSettingsItem } = await import("./items/link.ts");
const { resetConnectionsCache } = await import("./parts/useConnections.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;
const settle = (ms = 5) => act(async () => void (await new Promise((r) => setTimeout(r, ms))));
async function open(go: () => void) {
  act(go);
  if (!root) {
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () => root!.render(<SettingsScreen />));
  }
  await settle();
}
/** Until the sign-in's own poll has answered, however busy the host is, and what follows is drawn. */
const pollEnded = async () => {
  for (let i = 0; i < 100 && put.mock.calls.length === 0; i++) await settle(20);
  expect(put).toHaveBeenCalled();
  await settle(30);
};
/** Until it holds, however busy the host is. The caller then says what it expects. */
const until = async (ok: () => boolean) => {
  for (let i = 0; i < 400 && !ok(); i++) await settle(20);
};
const to = (section?: string, target?: string) => open(() => useSettingsUI.getState().openSettings(section, { target }));
const q = <E extends HTMLElement>(sel: string) => document.querySelector<E>(sel);
const page = () => q("[data-connect-page]")?.dataset.connectPage ?? null;
const marked = () => q(".settings-rail-item--active")?.dataset.section;
const title = () => q(".agent-page-name")?.textContent;
/** Heading, then page and state of each item. */
const rail = () =>
  [...document.querySelectorAll(".settings-rail-group")].map((g) => [
    g.querySelector(".settings-rail-head")?.textContent ?? "",
    ...[...g.querySelectorAll<HTMLElement>(".settings-rail-item")].map((i) => [i.dataset.section, i.querySelector(".agent-state")?.textContent ?? ""].join(" ").trim()),
  ]);
const keys = (attr: "add" | "listed") => [...document.querySelectorAll<HTMLElement>(`[data-${attr}]`)].map((b) => b.dataset[attr]);
const press = async (label: string, within = "body") => {
  const b = [...document.querySelectorAll<HTMLButtonElement>(`${within} button`)].find((x) => x.textContent === label)!;
  await act(async () => b.click());
  await settle();
};
const count = (n: number) => t("connpage.state_count", { n });
/** The services that are lists of their own, read and empty. */
const NO_LISTS = {
  "api/ssm/profiles": [],
  "api/ssm/hosts": [],
  "api/ssm/sign-ins": [],
  "api/aws-login/profiles": { profiles: [] },
  "api/gcp/profiles": [],
  "api/gcp-login/profiles": { profiles: [] },
  "api/mcp-servers": { servers: [{ id: "af", name: "af", origin: "builtin", enabled: true, ready: true }] },
  "api/pat": { tokens: [] },
  "api/mcp-oauth/grants": { enabled: true, grants: [] },
  "api/ssh/devices": { devices: [] },
};
const aws = (name: string, over = {}) => ({ id: `id-${name}`, name, label: name, accountId: "123456789012", roleName: "dev", startUrl: "https://example.awsapps.com/start", ssoRegion: "us-east-1", ...over });

beforeEach(() => {
  localStorage.clear();
  wsState = "running";
  asked.length = 0;
  put.mockReset().mockResolvedValue({});
  raw.mockReset().mockResolvedValue({ ok: true, status: 200, json: async () => ({}) });
  stayOrGo.mockReset().mockReturnValue(false);
  resetConnectionsCache();
  answers = {
    ...NO_LISTS,
    "api/git-oauth": { github: { configured: true }, teams: { configured: true } },
    "api/git/identity": { name: "Me", email: "me@example.com" },
    "api/connections": {
      github: { connected: true, username: "octo" },
      forges: [{ host: "gitlab.com", kind: "gitlab", base_url: "https://gitlab.com", connected: true }, { host: "git.example.com", kind: "gitea", base_url: "https://git.example.com", connected: true }],
      slack: { connected: true, mode: "dm" },
      jira: { connected: true, authKind: "oauth", account: "A", confluenceScopes: "missing" },
    },
  };
});
afterEach(() => {
  act(() => root?.unmount());
  stayOrGo.mockReturnValue(true);
  act(() => useSettingsUI.getState().closeSettings());
  host?.remove();
  root = host = null;
});

describe("the list", () => {
  it("has what is connected with its state, and offers the rest behind one entry", async () => {
    await to("addconnection");
    expect(rail()).toEqual([
      ["", "addconnection"],
      [t("connpage.group_git"), `github ${t("conn.connected")}`, `forges ${t("connpage.state_count", { n: 2 })}`, `gitidentity ${t("connpage.state_set")}`],
      [t("connpage.group_talk"), `slack ${t("conn.connected")}`, `jira ${t("connpage.state_permission")}`],
    ]);
    expect(keys("add")).toEqual([
      "bitbucket", "svn", "discord", "teams",
      "pagerduty", "grafana", "zabbix", "cloudwatch", "awstoolkit",
      "awsprofiles", "ssmhosts", "gcp", "mcp", "tokens", "connectedapps", "ssh",
    ]);
    expect(keys("listed")).toEqual(["github", "forges", "gitidentity", "slack", "jira"]);
  });

  it("offers nothing as not connected while the answer is out, and does not hold back the page", async () => {
    answers["api/connections"] = () => new Promise(() => {});
    await to("bitbucket");
    const checking = t("conn.checking");
    expect(rail()[1]).toEqual([t("connpage.group_git"), `github ${checking}`, `bitbucket ${checking}`, `forges ${checking}`, `svn ${checking}`, `gitidentity ${t("connpage.state_set")}`]);
    expect(title()).toBe("Bitbucket" + checking);
    expect(document.body.textContent).not.toContain(t("git.connect_apptoken"));
    await to("addconnection");
    expect(keys("add")).not.toContain("bitbucket");
    expect(keys("listed")).toContain("bitbucket");
  });

  it("says that the state could not be read, and reads it again on request", async () => {
    answers["api/connections"] = { error: { code: "http_502" } };
    await to("github");
    await settle(2700); // the reader's own retries
    expect(title()).toBe("GitHub" + t("conn.check_failed"));
    expect(document.body.textContent).not.toContain(t("git.connect_token"));
    answers["api/connections"] = { github: { connected: false } };
    await press(t("conn.retry"));
    expect(title()).toBe("GitHub" + t("conn.disconnected"));
    expect(document.body.textContent).toContain(t("git.connect_token"));
  });

  it("keeps every service, without a state, while the workspace is stopped, and offers to start it", async () => {
    wsState = "stopped";
    answers["api/ssm/profiles"] = [aws("prod")];
    await to("slack");
    expect(rail().slice(1)).toEqual([
      [t("connpage.group_git"), "github", "bitbucket", "forges", "svn", "gitidentity"],
      [t("connpage.group_talk"), "slack", "discord", "teams", "jira"],
      [t("connpage.group_ops"), "pagerduty", "grafana", "zabbix", "cloudwatch", "awstoolkit"],
      // The Control Plane has these, so they are known.
      [t("connpage.group_cloud"), `awsprofiles ${count(1)}`],
      [t("connpage.group_tools"), "mcp"],
    ]);
    for (const path of ["api/connections", "api/mcp-servers", "api/aws-login/profiles", "api/gcp-login/profiles"]) expect(asked).not.toContain(path);
    await press(t("ops.start_ws"));
    expect(startWs).toHaveBeenCalled();
    await to("addconnection");
    expect(keys("add")).toEqual(["ssmhosts", "gcp", "tokens", "connectedapps", "ssh"]);
    await to("awsprofiles");
    expect(title()).toBe(t("set.tab_awsprofiles") + count(1));
    expect(q("[data-connect-page]")!.textContent).toContain("prod");
    expect(q("[data-connect-page]")!.textContent).toContain(t("connpage.login_ws_required"));
    expect(q("[data-connect-page] .ssm-add-toggle")!.textContent).toContain(t("ssm.add_profile"));
  });

  it("leaves Teams out where the tenant has no app, and waits for that answer", async () => {
    answers["api/git-oauth"] = () => new Promise(() => {});
    await to("addconnection");
    expect(keys("add")).toContain("discord");
    expect(keys("add")).not.toContain("teams");
    act(() => root!.unmount());
    root = null;
    answers["api/git-oauth"] = { teams: { configured: false } };
    await to("teams");
    expect([page(), marked()]).toEqual([null, "addconnection"]);
    expect(keys("add")).not.toContain("teams");
  });

  it("moves a service into the list when it is connected, without leaving its page", async () => {
    await to("bitbucket");
    expect([page(), marked()]).toEqual(["bitbucket", "addconnection"]);
    expect(q("[aria-current=page].settings-rail-item")).toBeNull();
    answers["api/connections"] = { bitbucket: { connected: true, username: "bb" } };
    await to("addconnection");
    await to("bitbucket");
    expect([page(), marked()]).toEqual(["bitbucket", "bitbucket"]);
    expect(title()).toBe("Bitbucket" + t("conn.connected"));
  });
});

describe("the services that are lists of their own", () => {
  it("are in the list with the number of their entries", async () => {
    answers["api/ssm/profiles"] = [aws("prod"), aws("stg")];
    answers["api/aws-login/profiles"] = { profiles: [{ name: "prod", state: "signed_in" }, { name: "stg", state: "renew" }] };
    answers["api/ssm/hosts"] = [{ id: "h1", alias: "web", profileId: "id-prod", instanceId: "i-0123456789abcdef0" }];
    answers["api/gcp/profiles"] = [{ id: "g1", name: "dev", label: "dev", projectId: "p" }];
    answers["api/gcp-login/profiles"] = { profiles: [{ name: "dev", state: "none" }] };
    answers["api/mcp-servers"] = { servers: [{ id: "docs", name: "docs", origin: "user", transport: "http", url: "https://example.com", enabled: true, ready: true }] };
    answers["api/pat"] = { tokens: [{ id: "1", name: "ci" }, { id: "2", name: "old", revoked: true }] };
    answers["api/mcp-oauth/grants"] = { enabled: true, grants: [{ id: "a", client_name: "App", scopes: [] }] };
    answers["api/ssh/devices"] = { devices: [{ id: "d", name: "laptop", idle_expires_at: 0, abs_expires_at: 0 }] };
    await to("addconnection");
    expect(rail().slice(3)).toEqual([
      [t("connpage.group_cloud"), `awsprofiles ${count(2)}`, `ssmhosts ${count(1)}`, `gcp ${t("connpage.state_login")}`],
      [t("connpage.group_tools"), `mcp ${count(1)}`],
      [t("set.group_outside"), `tokens ${count(1)}`, `connectedapps ${count(1)}`, `ssh ${count(1)}`],
    ]);
    await press(t("agentpage.state_attention"), ".conn-filter");
    expect(rail().flat()).toEqual([t("connpage.group_talk"), `jira ${t("connpage.state_permission")}`, t("connpage.group_cloud"), `gcp ${t("connpage.state_login")}`]);
  });

  const LISTS = Object.keys(NO_LISTS).filter((p) => p !== "api/ssm/sign-ins");
  it("are read once each, and one that is slow holds back neither the list nor the page of another", async () => {
    answers["api/ssm/profiles"] = () => new Promise(() => {});
    answers["api/ssm/hosts"] = { error: { code: "http_502" } };
    await to("github");
    await settle(2600); // the reader's own retries
    for (const path of LISTS.filter((p) => p !== "api/ssm/hosts")) expect([path, asked.filter((p) => p === path).length]).toEqual([path, 1]);
    expect(rail().slice(3)).toEqual([[t("connpage.group_cloud"), `awsprofiles ${t("conn.checking")}`, `ssmhosts ${t("conn.check_failed")}`]]);
    expect(title()).toBe("GitHub" + t("conn.connected"));
    await to("addconnection");
    expect(keys("add")).not.toContain("awsprofiles");
    expect(keys("add")).not.toContain("ssmhosts");
    await to("tokens");
    expect(title()).toBe(t("set.tab_tokens") + t("conn.disconnected"));
    expect(document.body.textContent).toContain(t("tokens.issue"));
    await to("awsprofiles");
    expect(title()).toBe(t("set.tab_awsprofiles") + t("conn.checking"));
  });

  it("leave out what the deployment does not have, and do not offer it before that is known", async () => {
    answers["api/mcp-oauth/grants"] = () => new Promise(() => {});
    await to("addconnection");
    expect([...keys("add"), ...keys("listed")]).not.toContain("connectedapps");
    act(() => root!.unmount());
    root = null;
    answers["api/mcp-oauth/grants"] = { enabled: false, grants: [] };
    await to("connectedapps");
    expect([page(), marked()]).toEqual([null, "addconnection"]);
    expect([...keys("add"), ...keys("listed")]).not.toContain("connectedapps");
  });

  it("join the list with the first entry, and leave it with the last, without leaving the page", async () => {
    await to("tokens");
    expect([page(), marked()]).toEqual(["tokens", "addconnection"]);
    put.mockImplementation(async () => ({ token: "secret" }));
    answers["api/pat"] = { tokens: [{ id: "1", name: "ci" }] };
    await type(q<HTMLInputElement>("[data-connect-page] input")!, "ci");
    await press(t("tokens.issue"), "[data-connect-page]");
    expect([page(), marked(), title()]).toEqual(["tokens", "tokens", t("set.tab_tokens") + count(1)]);
    // The value is shown once, and the change of the list does not take it away.
    expect(q("[data-connect-page]")!.textContent + [...document.querySelectorAll<HTMLInputElement>("[data-connect-page] input")].map((i) => i.value).join()).toContain("secret");
  });

  it("say that the workspace is needed for the servers, and offer to start it", async () => {
    wsState = "stopped";
    await to("mcp");
    expect(page()).toBe("mcp");
    await press(t("ops.start_ws"), "[data-connect-page]");
    expect(startWs).toHaveBeenCalled();
  });

  it("read everything again on entering the page that offers them", async () => {
    await to("github");
    answers["api/pat"] = { tokens: [{ id: "1", name: "ci" }] };
    await to("addconnection");
    expect(keys("listed")).toContain("tokens");
  });
});

describe("a list that could not be read again", () => {
  const BAD = { error: { code: "bad_request", message: "no" } };
  const TOKEN = { id: "1", name: "ci" };
  const APP = { id: "a", client_name: "App", scopes: [] };
  const entry = (key: string) => rail().flat().find((x) => x.split(" ")[0] === key);
  /** Whether the filter says of the service that it cannot judge it. */
  const notJudged = async (label: string) => {
    await press(t("agentpage.state_attention"), ".conn-filter");
    const said = [...document.querySelectorAll(".conn-filter-note")].map((p) => p.textContent).join();
    await press(t("connpage.filter_all"), ".conn-filter");
    return said.includes(label);
  };
  /** Answers the requests for `path` one by one, in any order. */
  const queue = (path: string) => {
    const open: ((v: unknown) => void)[] = [];
    answers[path] = () => new Promise((r) => open.push(r));
    return async (i: number, v: unknown) => {
      await act(async () => open[i](v));
      await settle();
    };
  };
  const issue = async () => {
    put.mockImplementation(async () => ({ token: "secret", ...TOKEN }));
    await type(q<HTMLInputElement>("[data-connect-page] input")!, "ci");
    await press(t("tokens.issue"), "[data-connect-page]");
  };

  it("does not say that nothing is there, also while it is read once more", async () => {
    await to("addconnection");
    expect(keys("add")).toContain("awsprofiles");
    await to("github");
    answers["api/ssm/profiles"] = BAD;
    await to("addconnection");
    await settle(2600);
    expect(keys("add")).not.toContain("awsprofiles");
    expect(entry("awsprofiles")).toBe(`awsprofiles ${t("conn.check_failed")}`);
    answers["api/ssm/profiles"] = () => new Promise(() => {});
    await to("awsprofiles");
    await press(t("conn.retry"));
    expect(entry("awsprofiles")).toBe(`awsprofiles ${t("conn.checking")}`);
  });

  it("keeps the number and says that it is not confirmed", async () => {
    answers["api/pat"] = { tokens: [TOKEN] };
    await to("addconnection");
    expect(await notJudged(t("set.tab_tokens"))).toBe(false);
    await to("github");
    answers["api/pat"] = BAD;
    await to("addconnection");
    await settle(2600);
    expect(entry("tokens")).toBe(`tokens ${count(1)}`);
    expect(await notJudged(t("set.tab_tokens"))).toBe(true);
  });

  it("knows a token that was just issued, and still shows its value", async () => {
    await to("tokens");
    answers["api/pat"] = BAD;
    await issue();
    expect(title()).toBe(t("set.tab_tokens") + count(1));
    expect(entry("tokens")).toBe(`tokens ${count(1)}`);
    expect(q(".pat-issued")!.closest("[hidden]")).toBeNull();
    expect(q(".pat-issued")!.textContent).toContain("secret");
  });

  it("does not take a host that was just added for not there", async () => {
    answers["api/ssm/profiles"] = [aws("prod")];
    await to("ssmhosts");
    expect(title()).toBe(t("set.tab_ssmhosts") + t("conn.disconnected"));
    answers["api/ssm/hosts"] = BAD;
    await act(async () => q("[data-connect-page] .ssm-add-toggle")!.click());
    const select = q<HTMLSelectElement>("[data-connect-page] select")!;
    await act(async () => {
      select.value = "id-prod";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    const inputs = document.querySelectorAll<HTMLInputElement>("[data-connect-page] .ssm-fgrid input");
    await type(inputs[0], "web");
    await type(inputs[1], "i-0123456789abcdef0");
    await press(t("ssm.add_host"), "[data-connect-page]");
    expect(raw).toHaveBeenCalled();
    expect(title()).toBe(t("set.tab_ssmhosts") + t("conn.check_failed"));
  });

  it("does not hold the number of apps for confirmed after one was revoked", async () => {
    answers["api/mcp-oauth/grants"] = { enabled: true, grants: [APP] };
    await to("connectedapps");
    expect(await notJudged(t("tokens.apps_title"))).toBe(false);
    answers["api/mcp-oauth/grants"] = BAD;
    await press(t("tokens.revoke"), "[data-connect-page]");
    expect(raw).toHaveBeenCalled();
    expect(await notJudged(t("tokens.apps_title"))).toBe(true);
  });

  it("drops an answer older than a change", async () => {
    const say = queue("api/pat");
    await to("tokens");
    await say(0, { tokens: [] }); // the list's own; the page then asks for itself
    await issue();
    await say(2, { tokens: [TOKEN] });
    await say(1, { tokens: [] });
    expect([marked(), title()]).toEqual(["tokens", t("set.tab_tokens") + count(1)]);
    // Nor does the page itself show it.
    expect([...document.querySelectorAll("[data-connect-page] button")].map((b) => b.textContent)).toContain(t("tokens.revoke"));
  });

  it("hears of a change whose page has been left since", async () => {
    answers["api/mcp-oauth/grants"] = { enabled: true, grants: [APP, { ...APP, id: "b" }] };
    await to("connectedapps");
    const say = queue("api/mcp-oauth/grants");
    await press(t("tokens.revoke"), "[data-connect-page]");
    await to("github");
    expect(entry("connectedapps")).toBe(`connectedapps ${count(2)}`);
    await say(0, { enabled: true, grants: [APP] });
    expect(entry("connectedapps")).toBe(`connectedapps ${count(1)}`);
  });

  const DOCS = { id: "docs", name: "docs", origin: "user", transport: "http", url: "https://example.com", enabled: true, ready: true, editable: true };
  it.each([
    ["awsprofiles", "api/ssm/profiles", [], [aws("prod")]],
    ["mcp", "api/mcp-servers", { servers: [] }, { servers: [DOCS] }],
    ["tokens", "api/pat", { tokens: [] }, { tokens: [TOKEN] }],
    ["connectedapps", "api/mcp-oauth/grants", { enabled: true, grants: [] }, { enabled: true, grants: [APP] }],
    ["ssh", "api/ssh/devices", { devices: [] }, { devices: [{ id: "d", name: "laptop", idle_expires_at: 0, abs_expires_at: 0 }] }],
  ])("hears from the page of %s that its own read failed", async (key, path, none, one) => {
    answers[path] = none;
    await to("addconnection");
    expect(keys("add")).toContain(key);
    answers[path] = BAD;
    await to(key);
    await settle(50);
    expect(entry(key)).toBe(`${key} ${t("conn.check_failed")}`);
    answers[path] = one;
    await press(t("conn.retry"));
    await settle(50);
    expect(entry(key)).toBe(`${key} ${count(1)}`);
    await to("github");
    answers[path] = BAD;
    const name = q(`.settings-rail-item[data-section="${key}"]`)!.firstChild!.textContent!;
    expect(await notJudged(name)).toBe(false);
    await to(key);
    await settle(50);
    expect(await notJudged(name)).toBe(true);
  });

  it("drops what an earlier visit to the page reads after a change made on a later one", async () => {
    const say = queue("api/mcp-oauth/grants");
    await to("github");
    const both = { enabled: true, grants: [APP, { ...APP, id: "b" }] };
    await say(0, both);
    await to("connectedapps");
    await say(1, both);
    await press(t("tokens.revoke"), "[data-connect-page]");
    await to("github");
    await to("connectedapps");
    await say(3, { enabled: true, grants: [APP] });
    await press(t("tokens.revoke"), "[data-connect-page]");
    await say(4, { enabled: true, grants: [] });
    expect(title()).toBe(t("tokens.apps_title") + t("conn.disconnected"));
    await say(2, { enabled: true, grants: [APP] }); // after the first change
    expect(title()).toBe(t("tokens.apps_title") + t("conn.disconnected"));
  });

  it("does not ask for a login that the last read could not confirm to be missing", async () => {
    answers["api/gcp/profiles"] = [{ id: "g1", name: "dev", label: "dev", projectId: "p" }];
    answers["api/gcp-login/profiles"] = { profiles: [{ name: "dev", state: "none" }] };
    await to("github");
    expect(entry("gcp")).toBe(`gcp ${t("connpage.state_login")}`);
    answers["api/gcp-login/profiles"] = BAD;
    await to("gcp");
    expect(entry("gcp")).toBe(`gcp ${count(1)}`);
    expect(await notJudged(t("set.tab_gcp"))).toBe(true);
  });

  it("does not take a server back that was deleted while those of the tenant were fetched", async () => {
    const other = { ...DOCS, id: "other", name: "other", origin: "tenant", editable: false };
    answers["api/mcp-servers"] = { servers: [DOCS, other], tenantFetchedAt: 1 };
    await to("mcp");
    expect(entry("mcp")).toBe(`mcp ${count(2)}`);
    let fetched: (v: unknown) => void = () => {};
    put.mockImplementation((path) => (path.endsWith("tenant-refresh") ? new Promise((r) => (fetched = r)) : Promise.resolve({})));
    await act(async () => [...document.querySelectorAll<HTMLButtonElement>("[data-connect-page] button")].find((b) => b.textContent!.includes(t("mcp.tenant_refresh")))!.click());
    answers["api/mcp-servers"] = { servers: [other], tenantFetchedAt: 1 };
    await act(async () => [...document.querySelectorAll<HTMLButtonElement>("[data-connect-page] button")].find((b) => b.textContent!.includes(t("common.delete")))!.click());
    await settle(50);
    expect(entry("mcp")).toBe(`mcp ${count(1)}`);
    await act(async () => fetched({ servers: [DOCS, other], tenantFetchedAt: 2 }));
    await settle(50);
    expect(entry("mcp")).toBe(`mcp ${count(1)}`);
  });

  it("does not confirm a list with an answer older than a change that could not be read", async () => {
    const say = queue("api/mcp-servers");
    await to("github");
    await say(0, { servers: [DOCS] });
    await to("mcp"); // starts from that, and reads again
    await press(t("common.delete"), "[data-connect-page]");
    await say(2, BAD);
    await say(1, { servers: [DOCS] });
    expect(await notJudged(t("set.tab_mcp"))).toBe(true);
  });

  it("lists the apps when it is not known whether the deployment has them now", async () => {
    answers["api/mcp-oauth/grants"] = { enabled: false, grants: [] };
    await to("github");
    expect(entry("connectedapps")).toBeUndefined();
    answers["api/mcp-oauth/grants"] = BAD;
    await to("addconnection");
    await settle(2600);
    expect(entry("connectedapps")).toBe(`connectedapps ${t("conn.check_failed")}`);
    answers["api/mcp-oauth/grants"] = { enabled: true, grants: [APP] };
    await to("connectedapps");
    await press(t("conn.retry"));
    expect(entry("connectedapps")).toBe(`connectedapps ${count(1)}`);
  });

  it("keeps the form for the first server when only the look for its switch failed", async () => {
    await to("mcp");
    await act(async () => [...document.querySelectorAll<HTMLButtonElement>("[data-connect-page] button")].find((b) => b.textContent!.includes(t("mcp.add")))!.click());
    answers["api/mcp-servers"] = BAD;
    await act(async () => void window.dispatchEvent(new Event("focus")));
    await settle(50);
    expect(title()).toBe(t("set.tab_mcp") + t("conn.disconnected"));
    expect(q("[data-connect-page] input")!.closest("[hidden]")).toBeNull();
  });

  it("does not take an answer without its list for an empty one", async () => {
    answers["api/pat"] = { ceiling: "write" };
    answers["api/mcp-oauth/grants"] = { enabled: true };
    answers["api/mcp-servers"] = {};
    await to("addconnection");
    await settle(2600);
    for (const key of ["tokens", "connectedapps", "mcp"]) expect(entry(key)).toBe(`${key} ${t("conn.check_failed")}`);
    expect(keys("add")).not.toContain("tokens");
  });

  it.each([
    ["tokens", "api/pat", { tokens: [TOKEN] }, { ceiling: "write" }],
    ["connectedapps", "api/mcp-oauth/grants", { enabled: true, grants: [APP] }, { enabled: true }],
    ["mcp", "api/mcp-servers", { servers: [{ id: "docs", name: "docs", origin: "user", transport: "http", url: "https://example.com", enabled: true, ready: true }] }, {}],
  ])("keeps what the page of %s has when the next answer is not whole", async (key, path, whole, part) => {
    answers[path] = whole;
    await to("github");
    answers[path] = part;
    await to(key);
    expect(entry(key)).toBe(`${key} ${count(1)}`);
    expect(page()).toBe(key);
  });
});

describe("an answer from before", () => {
  const BAD = { error: { code: "http_502" } };
  const pending = () => new Promise(() => {});
  /** Settings closed and opened again, with the shared answer kept. */
  const reopen = async (section: string) => {
    act(() => root!.unmount());
    root = null;
    act(() => useSettingsUI.getState().closeSettings());
    await to(section);
  };
  const entry = (key: string) => rail().flat().find((x) => x.split(" ")[0] === key);

  it("is not taken for not connected when the scope is opened again", async () => {
    await to("bitbucket");
    expect(title()).toBe("Bitbucket" + t("conn.disconnected"));
    answers["api/connections"] = pending;
    await reopen("bitbucket");
    expect(title()).toBe("Bitbucket" + t("conn.checking"));
    expect(entry("bitbucket")).toBe(`bitbucket ${t("conn.checking")}`);
    expect(entry("github")).toBe(`github ${t("conn.connected")}`);
    expect(document.body.textContent).not.toContain(t("git.connect_apptoken"));
    answers["api/connections"] = BAD;
    await reopen("bitbucket");
    await settle(2700);
    expect(title()).toBe("Bitbucket" + t("conn.check_failed"));
    expect(document.body.textContent).not.toContain(t("git.connect_apptoken"));
    answers["api/connections"] = { bitbucket: { connected: true } };
    await press(t("conn.retry"));
    expect(title()).toBe("Bitbucket" + t("conn.connected"));
  });

  it("is not taken for not connected on the way back from another scope", async () => {
    await to("bitbucket");
    await to("display");
    answers["api/connections"] = pending;
    await to("bitbucket");
    expect(title()).toBe("Bitbucket" + t("conn.checking"));
    expect(document.querySelector("[data-connect-page] .conn-box")).toBeNull();
    expect(document.body.textContent).not.toContain(t("git.connect_apptoken"));
  });

  it.each([
    ["bitbucket", "Bitbucket", "api/connections/git/bitbucket/oauth/start", "git.connect_oauth"],
    ["jira", "Jira / Confluence", "api/connections/jira/oauth/start", "tracker.jira_via_oauth"],
  ] as const)("is not taken for not connected after a sign-in to %s began in another tab", async (id, name, path, label) => {
    vi.stubGlobal("open", vi.fn());
    answers["api/connections"] = {};
    answers[path] = { authorize_url: "https://example.com/authorize" };
    put.mockImplementation(async (p) => answers[p] ?? {});
    await to(id);
    const start = [...document.querySelectorAll<HTMLButtonElement>("[data-connect-page] button")].find((b) => b.textContent!.includes(t(label)))!;
    await act(async () => start.click());
    await settle();
    expect(window.open).toHaveBeenCalled();
    await to("discord");
    answers["api/connections"] = pending;
    await to(id);
    expect(title()).toBe(name + t("conn.checking"));
    expect(document.querySelector("[data-connect-page] .conn-box")).toBeNull();
    // No other service is in doubt, so none jumps into the list.
    expect(entry("slack")).toBeUndefined();
    await to("discord");
    expect(title()).toBe("Discord" + t("conn.disconnected"));
    answers["api/connections"] = BAD;
    await to(id);
    expect(title()).toBe(name + t("conn.check_failed"));
    answers["api/connections"] = { [id]: { connected: true } };
    await press(t("conn.retry"));
    expect(title()).toBe(name + t("conn.connected"));
    vi.unstubAllGlobals();
  });

  /** What can be pressed or filled in on the page: a hidden card keeps its content. */
  const offered = () => [...document.querySelectorAll("[data-connect-page] .conn-box")].filter((x) => !x.closest("[hidden]")).length;
  const signIn = async (label: string) => {
    const b = [...document.querySelectorAll<HTMLButtonElement>("[data-connect-page] button")].find((x) => x.textContent!.includes(label))!;
    await act(async () => b.click());
  };
  const AGAIN = { connected: true, reconnect_needed: true };

  it.each([
    ["a new connection", { connected: false }, pending, "conn.checking"],
    ["a new connection", { connected: false }, () => BAD, "conn.check_failed"],
    ["an expired one", AGAIN, pending, "conn.checking"],
  ] as const)("does not offer the sign-in again that just ended on the page of GitHub: %s, %#", async (_what, github, read, state) => {
    answers["api/connections"] = { github };
    answers["api/connections/git/github/oauth/start"] = { flow_id: "f", user_code: "AB-12", verification_uri: "https://example.com/device", interval: 0.05 };
    put.mockImplementation(async () => ({ connected: true, not_installed: true }));
    await to("github");
    await signIn(t("git.connect_oauth"));
    expect(offered()).toBeGreaterThan(0);
    answers["api/connections"] = read;
    await pollEnded();
    await until(() => title() === "GitHub" + t(state));
    expect([title(), offered()]).toEqual(["GitHub" + t(state), 0]);
    answers["api/connections"] = { github: { connected: true } };
    await to("discord");
    await to("github");
    expect(title()).toBe("GitHub" + t("conn.connected"));
  });

  it("keeps what the sign-in reported for when the connection is read", async () => {
    answers["api/connections"] = { github: { connected: false } };
    answers["api/connections/git/github/oauth/start"] = { flow_id: "f", user_code: "AB-12", verification_uri: "https://example.com/device", interval: 0.05 };
    put.mockImplementation(async () => ({ connected: true, not_installed: true }));
    await to("github");
    await signIn(t("git.connect_oauth"));
    let answer: (v: unknown) => void = () => {};
    answers["api/connections"] = () => new Promise((r) => (answer = r));
    await pollEnded();
    expect(offered()).toBe(0);
    await act(async () => answer({ github: { connected: true } }));
    expect(offered()).toBeGreaterThan(0);
    expect(q("[data-connect-page]")!.textContent).toContain(t("git.github_app_not_installed"));
  });

  it("keeps a link to a setting until the card that could not be read is shown again", async () => {
    answers["api/connections"] = { github: { connected: false } };
    answers["api/connections/git/github/oauth/start"] = { flow_id: "f", user_code: "AB-12", verification_uri: "https://example.com/device", interval: 0.05 };
    put.mockImplementation(async () => ({ connected: true }));
    await to("github");
    await signIn(t("git.connect_oauth"));
    answers["api/connections"] = BAD;
    await until(() => title() === "GitHub" + t("conn.check_failed"));
    const card = () => q('[data-settings-item="git.github"]')!;
    expect([title(), card().hidden]).toEqual(["GitHub" + t("conn.check_failed"), true]);
    act(() => openSettingsItem("git.github"));
    // Longer than a link that found its setting keeps its request.
    await settle(1700);
    expect(card().className).not.toContain("settings-item-flash");
    expect(useSettingsUI.getState().settingsItem?.id).toBe("git.github");
    expect(q("[data-connect-page]")!.textContent).toContain(t("conn.check_failed_note"));
    answers["api/connections"] = { github: { connected: true } };
    await press(t("conn.retry"));
    expect([card().hidden, card().className.includes("settings-item-flash")]).toEqual([false, true]);
  }, 10_000);

  it.each([
    ["bitbucket", "Bitbucket", "api/connections/git/bitbucket/oauth/start", "git.connect_oauth"],
    ["jira", "Jira / Confluence", "api/connections/jira/oauth/start", "tracker.jira_connect_oauth"],
  ] as const)("does not offer the sign-in again that just ended on the page of %s", async (id, name, path, label) => {
    vi.stubGlobal("open", vi.fn());
    answers["api/connections"] = {};
    answers[path] = { authorize_url: "https://example.com/authorize" };
    put.mockImplementation(async (p) => answers[p] ?? {});
    await to(id);
    await signIn(t(label));
    await settle();
    let reads = 0;
    // The card's own poll sees the connection; the shared read after it does not come through.
    answers["api/connections"] = () => (reads++ === 0 ? { [id]: { connected: true } } : pending());
    await settle(2700);
    expect(reads).toBe(2);
    expect([title(), offered()]).toEqual([name + t("conn.checking"), 0]);
    vi.unstubAllGlobals();
  });

  const CHATS = [
    ["slack", "Slack", { botName: "bot", teamName: "team" }, { channels: [{ id: "C", name: "general" }] }],
    ["discord", "Discord", { botName: "bot", inviteUrl: "https://example.com/invite" }, { guilds: [{ name: "g", channels: [{ id: "C", name: "general" }] }] }],
  ] as const;
  const READS: [string, () => unknown][] = [["is slow", pending], ["fails", () => BAD]];
  const connectChat = async (id: string, inspect: unknown, channels: unknown) => {
    put.mockImplementation(async (p, method) => (method === "PUT" ? { connected: true, mode: "channel", channelId: "C" } : p.includes("inspect") ? inspect : channels));
    await type(q<HTMLInputElement>('[data-connect-page] input[type="password"]')!, "token");
    await act(async () => [...document.querySelectorAll<HTMLButtonElement>("[data-connect-page] .conn-box button")].find((b) => !b.disabled && !b.className.includes("linklike"))!.click());
    await settle();
    await press(t("conn.connect"), "[data-connect-page]");
    expect(put.mock.calls.some(([p, m]) => m === "PUT" && p === `api/connections/${id}`)).toBe(true);
  };

  describe.each(CHATS)("%s", (id, name, inspect, channels) => {
    it.each(READS)("does not hide what connecting saved when the read after it %s", async (_how, read) => {
      answers["api/connections"] = {};
      await to(id);
      answers["api/connections"] = read;
      await connectChat(id, inspect, channels);
      await settle(2700);
      const shown = () => [title(), entry(id), !!q('[data-connect-page] input[type="password"]')];
      const connected = [name + t("conn.connected"), `${id} ${t("conn.connected")}`, false];
      expect(shown()).toEqual(connected);
      await to("github");
      await to(id);
      expect(shown()).toEqual(connected);
    });

    it("keeps what connecting saved when a read from before it answers last", async () => {
      answers["api/connections"] = {};
      await to("github");
      let late: (v: unknown) => void = () => {};
      answers["api/connections"] = () => new Promise((r) => (late = r));
      await to(id);
      const older = late;
      answers["api/connections"] = { [id]: { connected: true, mode: "channel", channelId: "C" } };
      await connectChat(id, inspect, channels);
      await act(async () => older({}));
      await settle();
      expect([title(), entry(id)]).toEqual([name + t("conn.connected"), `${id} ${t("conn.connected")}`]);
    });
  });
});

describe("the filter", () => {
  it("leaves what needs the member, and names the services whose state it does not know", async () => {
    await to("addconnection");
    await press(t("agentpage.state_attention"), ".conn-filter");
    expect(rail()).toEqual([[t("connpage.group_talk"), `jira ${t("connpage.state_permission")}`]]);
    expect(q(".conn-filter [role=status]")!.textContent).toBe("");
    await press(t("connpage.filter_all"), ".conn-filter");
    expect(rail()[0]).toEqual(["", "addconnection"]);
  });

  it("says that nothing needs attention only when that is known", async () => {
    answers["api/connections"] = { github: { connected: true } };
    await to("addconnection");
    await press(t("agentpage.state_attention"), ".conn-filter");
    expect(q(".conn-filter [role=status]")!.textContent).toContain(t("connpage.filter_none"));
    act(() => root!.unmount());
    root = null;
    resetConnectionsCache();
    answers["api/connections"] = () => new Promise(() => {});
    await to("addconnection");
    await press(t("agentpage.state_attention"), ".conn-filter");
    expect(q(".conn-filter [role=status]")!.textContent).not.toContain(t("connpage.filter_none"));
    expect(q(".conn-filter [role=status]")!.textContent).toContain(t("conn.checking_note"));
  });

  const status = () => q(".conn-filter [role=status]")!.textContent!;
  const BAD = { error: { code: "http_502" } };

  it.each([
    ["is out", () => new Promise(() => {}), 0, "conn.checking_note"],
    ["failed", () => BAD, 2600, "conn.check_failed_note"],
  ] as const)("names the services it cannot tell of while the first read %s", async (_how, read, wait, note) => {
    answers["api/connections"] = read;
    await to("addconnection");
    await press(t("agentpage.state_attention"), ".conn-filter");
    await settle(wait);
    for (const s of ["GitHub", "Slack", "Grafana"]) expect(status()).toContain(s);
    expect(status()).toContain(t(note));
    expect(status()).not.toContain(t("connpage.filter_none"));
    answers["api/connections"] = { github: { connected: true } };
    await to("github");
    await to("addconnection");
    expect(status()).not.toContain("GitHub");
    expect(status()).toContain(t("connpage.filter_none"));
  });

  it("does not wait for the default identity, which never needs the member", async () => {
    answers["api/connections"] = {};
    answers["api/git/identity"] = () => new Promise(() => {});
    await to("addconnection");
    await press(t("agentpage.state_attention"), ".conn-filter");
    expect(status()).toContain(t("connpage.filter_none"));
    expect(status()).not.toContain(t("conn.checking_note"));
  });

  it("names the one service whose sign-in just ended until that is read", async () => {
    answers["api/connections"] = { github: { connected: true, reconnect_needed: true } };
    answers["api/connections/git/github/oauth/start"] = { flow_id: "f", user_code: "AB-12", verification_uri: "https://example.com/device", interval: 0.05 };
    put.mockImplementation(async () => ({ connected: true }));
    await to("github");
    await press(t("agentpage.state_attention"), ".conn-filter");
    expect(rail()).toEqual([[t("connpage.group_git"), `github ${t("connpage.state_sign_in")}`]]);
    await act(async () => [...document.querySelectorAll<HTMLButtonElement>("[data-connect-page] button")].find((b) => b.textContent!.includes(t("git.connect_oauth")))!.click());
    let answer: (v: unknown) => void = () => {};
    answers["api/connections"] = () => new Promise((r) => (answer = r));
    await pollEnded();
    expect(status()).toContain("GitHub");
    expect(status()).not.toContain("Slack");
    expect(status()).toContain(t("conn.checking_note"));
    expect(status()).not.toContain(t("connpage.filter_none"));
    await act(async () => answer({ github: { connected: true } }));
    expect(status()).not.toContain("GitHub");
    expect(status()).toContain(t("connpage.filter_none"));
  });
});

describe("the page of a service", () => {
  it("has account, settings and uses in this order once connected, and the ways to connect before", async () => {
    await to("github");
    const order = () => [...document.querySelectorAll("[data-connect-page] .ds-title")].map((h) => h.textContent);
    expect(order()).toEqual([t("connpage.settings"), t("connpage.uses")]);
    expect(q("[data-connect-page] .p-em")!.textContent).toBe("octo");
    await to("bitbucket");
    expect(order()).toEqual([t("connpage.ways"), t("connpage.uses")]);
  });

  it("shows the default identity only once it is read, and keeps what was saved", async () => {
    answers["api/git/identity"] = { error: { code: "http_502" } };
    await to("gitidentity");
    await settle(2700);
    expect(q("[data-connect-page] input")).toBeNull();
    answers["api/git/identity"] = { name: "Me", email: "" };
    await press(t("conn.retry"));
    const name = q<HTMLInputElement>('[data-connect-page] input[autocomplete="name"]')!;
    expect(name.value).toBe("Me");
    await type(name, "You");
    await press(t("common.save"), "[data-connect-page]");
    expect(put).toHaveBeenCalledWith("api/git/identity", "PUT", { name: "You", email: "" });
    await to("github");
    await to("gitidentity");
    expect(q<HTMLInputElement>('[data-connect-page] input[autocomplete="name"]')!.value).toBe("You");
  });

  it("does not let an answer asked for before a save take the place of what was saved", async () => {
    answers["api/connections"] = { error: { code: "http_502" } };
    await to("github");
    await settle(2700);
    let late: (v: unknown) => void = () => {};
    answers["api/git/identity"] = () => new Promise((r) => (late = r));
    const name = () => q<HTMLInputElement>('[data-connect-page] input[autocomplete="name"]')!;
    await press(t("conn.retry")); // reads everything again, the identity too
    await to("gitidentity");
    await type(name(), "Saved");
    await press(t("common.save"), "[data-connect-page]");
    await act(async () => late({ name: "Older", email: "" }));
    await to("github");
    await to("gitidentity");
    expect(name().value).toBe("Saved");
  });

  it("asks before it leaves input that is not saved", async () => {
    await to("gitidentity");
    await type(q<HTMLInputElement>('[data-connect-page] input[autocomplete="name"]')!, "Other");
    await to("github");
    expect([stayOrGo.mock.calls.length, page()]).toEqual([1, "gitidentity"]);
  });
});

const type = (input: HTMLInputElement, value: string) =>
  act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });

describe("links from before the services had pages", () => {
  it.each([
    ["git", "github", "github"],
    ["git", "gitlab", "forges"],
    ["chat", "discord", "discord"],
    ["tracker", undefined, "jira"],
    ["ops", "aws", "awstoolkit"],
    ["ssm", undefined, "awsprofiles"],
    ["ssm:add", undefined, "awsprofiles"],
    ["gcp", undefined, "gcp"],
    ["mcp", undefined, "mcp"],
    ["tokens", undefined, "tokens"],
    ["ssh", undefined, "ssh"],
  ])("%s, %s", async (section, target, id) => {
    await to(section, target);
    expect(page()).toBe(id);
  });

  it.each([["git", "connectgit"], ["chat", "connecttalk"], ["ops", "connectops"]])("%s alone opens the page that names all its services", async (section, group) => {
    await to(section);
    expect(marked()).toBe("addconnection");
    expect(q(`[data-settings-target="${group}"]`)).not.toBeNull();
  });

  it("reads the keys a browser still holds", async () => {
    localStorage.setItem("af-settings-section", "tracker");
    await to();
    expect(page()).toBe("jira");
    await to("display");
    localStorage.setItem("af-settings-scopes", JSON.stringify({ connections: "tracker" }));
    await act(async () => q('[data-scope="connections"]')!.click());
    expect(page()).toBe("jira");
    await to("display");
    localStorage.setItem("af-settings-scopes", JSON.stringify({ connections: "ssm" }));
    await act(async () => q('[data-scope="connections"]')!.click());
    expect(page()).toBe("awsprofiles");
  });

  it("says that a linked setting needs the workspace while that is stopped", async () => {
    wsState = "stopped";
    await open(() => openSettingsItem("git.github"));
    await settle(3100);
    expect(q(".settings-link-miss")?.textContent).toContain(t("set.link_stopped"));
  });

  it("opens the page of a service that is not connected for a link to its setting, and waits for a slow answer", async () => {
    let answer: (v: unknown) => void = () => {};
    answers["api/connections"] = () => new Promise((r) => (answer = r));
    await open(() => openSettingsItem("chat.slack.receive"));
    expect(page()).toBe("slack");
    await settle(3200); // longer than a link looks for its setting by itself
    expect(q(".settings-link-miss")).toBeNull();
    await act(async () => answer({ slack: { connected: true, mode: "channel", channelId: "C" } }));
    await settle();
    expect(q('[data-settings-item="chat.slack.receive"]')!.className).toContain("settings-item-flash");
    await open(() => openSettingsItem("git.bitbucket"));
    expect(page()).toBe("bitbucket");
  });
});
