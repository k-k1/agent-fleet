// The search of the settings, in the real dialog: the keyboard, what is offered to this member here,
// tenant settings and Admin for who administers them, and that nothing typed leaves the browser.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { CARD_KINDS } from "./agents/agentPages.ts";

vi.setConfig({ testTimeout: 60_000 });

const requests: { method: string; path: string; body?: unknown }[] = [];
let answers: (path: string) => unknown = () => ({});
let wsState = "running";
const call = (path: string, method = "GET", body?: unknown) => {
  requests.push({ method, path, body });
  return Promise.resolve(answers(path));
};
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (path: string, init?: { method?: string; body?: unknown }) => call(path, init?.method, init?.body),
  apiJSON: (path: string, method: string, body?: unknown) => call(path, method, body),
  raw: async (path: string, init?: { method?: string; body?: unknown }) => new Response(JSON.stringify(await call(path, init?.method, init?.body))),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => false }));
vi.mock("../../core/store/workspace.ts", async (importActual) => {
  const actual = await importActual<typeof import("../../core/store/workspace.ts")>();
  const state = () => ({ ...actual.useWorkspaceStore.getState(), state: wsState });
  const store = Object.assign((sel?: (s: unknown) => unknown) => (sel ? sel(state()) : state()), actual.useWorkspaceStore, { getState: state });
  return { ...actual, useWorkspaceStore: store };
});

const { SettingsScreen } = await import("./SettingsScreen.tsx");
const { rememberTenantSlug, useSettingsUI } = await import("./store.ts");
const { setSettings } = await import("../../lib/settings.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { t } = await import("../../lib/i18n/index.ts");

const catalogOf = (kinds: readonly string[], off: readonly string[] = []) => ({
  kinds: kinds.map((kind) => ({ kind, routes: ["anthropic-api"], usableRoutes: ["anthropic-api"] })),
  access: { policyConfirmed: true, someOffByOwnSettings: off.length > 0, offByOwnSettings: off },
});
/** A deployment and a tenant that have everything. */
const has: Record<string, unknown> = {
  "api/push/config": { publicKey: "k" },
  "api/workspace/sizing": { supported: true },
  "api/env/ws-settings": { previewDomain: "p.example.test", previewPorts: [], devIdpAvailable: true, allowAgentUpdate: true, allowSigninStart: true },
  "api/mcp-oauth/grants": { enabled: true, grants: [] },
  "api/mcp-catalog": { enabled: true },
  "api/git-oauth": { teams: { configured: true } },
  "api/tts/status": { providers: { voicevox: { ready: true }, polly: { ready: true } } },
};
const standard = (path: string): unknown =>
  path in has
    ? has[path]
    : path === "api/agents/kinds"
    ? catalogOf(CARD_KINDS)
    : path === "api/ssh/devices"
      ? { devices: [] }
      : path === "api/cost/profile"
        ? { available: false }
        : {};

let root: Root | null = null;
let host: HTMLDivElement;

const settle = (ms = 50) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
async function open() {
  act(() => useSettingsUI.getState().openSettings("display"));
  root = createRoot(host);
  await act(async () => root!.render(<SettingsScreen />));
  await settle();
}
const q = <T extends Element = HTMLElement>(sel: string) => document.querySelector<T & HTMLElement>(sel);
const field = () => q<HTMLInputElement>(".settings-search input")!;
const hits = () => [...document.querySelectorAll<HTMLElement>(".settings-search-hit")].map((e) => e.dataset.hit!);
const chosen = () => q('.settings-search-hit[aria-selected="true"]')?.dataset.hit;
const page = () => q(".settings-content")!.querySelector("[data-settings-item]")?.getAttribute("data-settings-item")?.split(".")[0];
const flashed = () => [...document.querySelectorAll<HTMLElement>(".settings-item-flash, .p-card-flash")].map((e) => e.dataset.settingsItem);

async function type(text: string) {
  act(() => field().focus());
  // React reads the value through the element's own setter.
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  act(() => {
    set.call(field(), text);
    field().dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
}
async function press(key: string, more: KeyboardEventInit & { keyCode?: number } = {}, on: Element = field()) {
  const e = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...more });
  if (more.keyCode) Object.defineProperty(e, "keyCode", { value: more.keyCode });
  act(() => void on.dispatchEvent(e));
  await settle();
}
const results = async (text: string) => {
  await type(text);
  return hits();
};

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers();
  Element.prototype.scrollIntoView = () => {};
  host = document.body.appendChild(document.createElement("div"));
  answers = standard;
  wsState = "running";
  requests.length = 0;
  useTenantStore.setState({ whoami: { home_wipe: true } as never, showPicker: false, superAdmin: false, tenants: [] });
});
afterEach(() => {
  act(() => root?.unmount());
  act(() => useSettingsUI.getState().closeSettings());
  act(() => setSettings({ agentEnabled: {} }));
  root = null;
  host.remove();
  vi.useRealTimers();
});

describe("the settings search", () => {
  it("stands where the pages were while it holds words", async () => {
    await open();
    expect(q(".settings-rail-item")).not.toBeNull();
    await type("テーマ");
    expect(q(".settings-rail-item")).toBeNull();
    expect(hits()).toContain("display.theme");
    await type("　");
    expect(q(".settings-rail-item")).not.toBeNull();
    await type("no such setting anywhere");
    expect(q('.settings-rail [role="status"]')!.textContent).not.toBe("");
    expect(hits()).toEqual([]);
  });

  it("moves with the arrows and opens with Enter", async () => {
    await open();
    await type("session budget");
    expect(chosen()).toBe(hits()[0]);
    await press("ArrowUp");
    expect(chosen()).toBe(hits()[0]);
    while (chosen() !== "sessions.budget" && chosen() !== hits().at(-1)) await press("ArrowDown");
    expect(chosen()).toBe("sessions.budget");
    expect(field().getAttribute("aria-activedescendant")).toBe(q('[data-hit="sessions.budget"]')!.id);
    await press("Enter");
    expect(flashed()).toEqual(["sessions.budget"]);
    // The results stay, so the next one can be opened.
    expect(chosen()).toBe("sessions.budget");
  });

  it.each(["tap", "Enter"])("shows the page last open before it scrolls to a result on it (%s)", async (how) => {
    const shown: boolean[] = [];
    Element.prototype.scrollIntoView = function (this: HTMLElement) {
      if (this.dataset.settingsItem === "display.terminal-font") shown.push(!!this.closest(".settings-layout.entered"));
    };
    await open();
    expect(q(".settings-layout.entered")).toBeNull();
    await type("font");
    if (how === "tap") {
      act(() => q('[data-hit="display.terminal-font"]')!.click());
      await settle();
    } else {
      while (chosen() !== "display.terminal-font" && chosen() !== hits().at(-1)) await press("ArrowDown");
      await press("Enter");
    }
    expect(shown.length).toBeGreaterThan(0);
    expect(shown).not.toContain(false);
  });

  it("opens a page from its result", async () => {
    await open();
    await type("読み上げ");
    expect(chosen()).toBe("page:tts");
    await press("Enter");
    expect(useSettingsUI.getState().settingsSection).toBe("tts");
    expect(page()).toBe("tts");
  });

  it("does not open a result on the Enter that ends an IME conversion", async () => {
    await open();
    await type("読み上げ");
    await press("Enter", { isComposing: true });
    await press("Enter", { keyCode: 229 });
    await press("ArrowDown", { isComposing: true });
    expect(page()).toBe("display");
    expect(chosen()).toBe("page:tts");
  });

  it("clears on Escape and gives the focus back, and the next Escape closes the dialog", async () => {
    await open();
    const from = q<HTMLButtonElement>(".ui-modal-head button")!;
    act(() => from.focus());
    await type("テーマ");
    await press("Escape", { isComposing: true });
    expect(field().value).toBe("テーマ");
    expect(useSettingsUI.getState().settingsOpen).toBe(true);
    await press("Escape");
    expect(field().value).toBe("");
    expect(document.activeElement).toBe(from);
    expect(useSettingsUI.getState().settingsOpen).toBe(true);
    act(() => field().focus());
    await press("Escape");
    expect(useSettingsUI.getState().settingsOpen).toBe(false);
  });

  it("gives the focus back to a page of the rail, which the results took off the screen", async () => {
    await open();
    const rail = () => q<HTMLButtonElement>('.settings-rail [data-section="keys"]')!;
    act(() => rail().focus());
    await type("テーマ");
    expect(rail()).toBeNull();
    await press("Escape");
    expect(document.activeElement).toBe(rail());
  });

  it("gives the focus to the current page's entry when a result took away what had it", async () => {
    await open();
    act(() => q<HTMLButtonElement>(".settings-content [data-settings-item] button")!.focus());
    await type("読み上げ");
    await press("Enter");
    await press("Escape");
    expect(document.activeElement).toBe(q(".settings-rail-item--active"));
    expect((document.activeElement as HTMLElement).dataset.section).toBe("tts");
  });

  it("keeps the choice when a late answer takes out a result above it", async () => {
    let tell: (v: unknown) => void = () => {};
    const late = new Promise((resolve) => (tell = resolve));
    answers = (path) => (path === "api/mcp-catalog" ? late : standard(path));
    await open();
    await type("mcp");
    const above = hits().indexOf("mcp.catalog");
    const below = hits()[above + 1];
    expect(above).toBeGreaterThanOrEqual(0);
    expect(below).toBeTruthy();
    while (chosen() !== below) await press("ArrowDown");
    tell({ enabled: false });
    await settle();
    expect(hits()).not.toContain("mcp.catalog");
    expect(chosen()).toBe(below);
  });

  it("does not take the previous tenant's answer after a switch", async () => {
    let tell: (v: unknown) => void = () => {};
    const late = new Promise((resolve) => (tell = resolve));
    answers = (path) => (path === "api/mcp-catalog" ? late : standard(path));
    await open();
    await type("catalog");
    answers = standard;
    act(() => useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 })));
    await settle();
    tell({ enabled: false });
    await settle();
    expect(hits()).toContain("mcp.catalog");
  });

  it("shows what an agent's page has just asked the Agent again", async () => {
    let allowed: readonly string[] = CARD_KINDS.filter((k) => k !== "kiro");
    answers = (path) => (path === "api/agents/kinds" ? catalogOf(allowed) : standard(path));
    await open();
    act(() => useSettingsUI.getState().openSettings("claude"));
    await settle();
    expect(await results("kiro")).not.toContain("agents.kiro.enabled");
    allowed = CARD_KINDS;
    const off = [...document.querySelectorAll<HTMLButtonElement>('[data-settings-item="agents.claude.enabled"] button')].at(-1)!;
    act(() => off.click());
    // The page asks again once the save has landed, or after giving up on it; the periodic
    // refresh is further off.
    await settle(16_000);
    expect(hits()).toContain("agents.kiro.enabled");
  });

  it("lets the field go on a phone once a result is open", async () => {
    const before = window.matchMedia;
    window.matchMedia = ((query: string) => ({
      matches: true,
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
    })) as never;
    try {
      await open();
      await type("テーマ");
      expect(document.activeElement).toBe(field());
      await press("Enter");
      expect(document.activeElement).not.toBe(field());
      expect(q(".settings-layout.entered")).not.toBeNull();
    } finally {
      window.matchMedia = before;
    }
  });

  it("sends nothing of what is typed and writes nothing", async () => {
    await open();
    await type("zzqx");
    await type("テーマ");
    await press("Enter");
    expect(requests.filter((r) => r.method !== "GET")).toEqual([]);
    expect(requests.filter((r) => /zzqx|テーマ|%E3%83%86/i.test(r.path + JSON.stringify(r.body ?? "")))).toEqual([]);
  });

  it("asks what the deployment has only once it is used", async () => {
    await open();
    expect(requests.map((r) => r.path)).not.toContain("api/push/config");
    await type("a");
    await type("ab");
    expect(requests.filter((r) => r.path === "api/push/config")).toHaveLength(1);
  });

  it("works while the workspace is stopped", async () => {
    wsState = "stopped";
    await open();
    await type("codex model");
    expect(hits()).toContain("agents.codex.model");
    expect(requests.map((r) => r.path)).not.toContain("api/agents/kinds");
    expect(await results("codex")).not.toContain("page:codex");
  });
});

describe("what the search offers", () => {
  it("leaves out a page this deployment does not have", async () => {
    useTenantStore.setState({ whoami: { home_wipe: false } as never });
    await open();
    expect((await results("danger")).filter((h) => h === "page:danger" || h.startsWith("danger."))).toEqual([]);
    expect((await results("cost")).filter((h) => h === "page:cost")).toEqual([]);
  });

  it("leaves out an agent the policy forbids, and keeps one the member switched off", async () => {
    act(() => setSettings({ agentEnabled: { kiro: false, muse: false } }));
    // The Agent names the ones off by the switch alone: muse is forbidden as well.
    answers = (path) => (path === "api/agents/kinds" ? catalogOf(["claude"], ["kiro"]) : standard(path));
    await open();
    expect(await results("openai")).not.toContain("agents.codex.enabled");
    expect(hits()).not.toContain("credentials.codex");
    expect(hits()).not.toContain("credentials.openai");
    expect(hits()).not.toContain("page:codex");
    expect((await results("muse")).filter((h) => /^(page:|agents\.|credentials\.)muse\b/.test(h))).toEqual([]);
    expect(await results("anthropic")).toEqual(expect.arrayContaining(["agents.claude.enabled", "credentials.anthropic"]));
    expect(await results("kiro")).toContain("agents.kiro.enabled");
  });

  it("offers an agent's page only once the catalogue allows the agent", async () => {
    let answer: (v: unknown) => void = () => {};
    answers = (path) => (path === "api/agents/kinds" ? new Promise((r) => (answer = r)) : standard(path));
    await open();
    expect((await results("codex")).filter((h) => h.startsWith("page:"))).not.toContain("page:codex");
    await act(async () => answer(catalogOf(["codex"])));
    expect(await results("codex")).toContain("page:codex");
    expect((await results("claude")).filter((h) => h === "page:claude")).toEqual([]);
  });

  it("offers no agent's page when the catalogue cannot be read", async () => {
    answers = (path) => (path === "api/agents/kinds" ? { error: { code: "http_502" } } : standard(path));
    await open();
    expect(await results("codex")).not.toContain("page:codex");
  });

  it("offers no switched-off agent when the Agent is too old to name those the policy allows", async () => {
    act(() => setSettings({ agentEnabled: { kiro: false, muse: false } }));
    const { kinds } = catalogOf(["claude"]);
    answers = (path) => (path === "api/agents/kinds" ? { kinds, access: { policyConfirmed: true, someOffByOwnSettings: true } } : standard(path));
    await open();
    for (const kind of ["kiro", "muse"]) {
      expect((await results(kind)).filter((h) => new RegExp(`^(page:|agents\\.|credentials\\.)${kind}\\b`).test(h))).toEqual([]);
    }
  });

  const gates: [string, string, string, unknown][] = [
    ["voice", "tts.voicevox-voice", "api/tts/status", { providers: { voicevox: { ready: false }, polly: { ready: true } } }],
    ["push", "notifications.push.devices", "api/push/config", { enabled: false }],
    ["boost", "machine.boost", "api/workspace/sizing", { supported: false }],
    ["agent update", "env.agent-update", "api/env/ws-settings", { allowAgentUpdate: false, allowSigninStart: true }],
    ["persona", "preview.personas", "api/env/ws-settings", { previewDomain: "p.example.test", devIdpAvailable: false }],
    ["apps", "tokens.apps", "api/mcp-oauth/grants", { enabled: false, grants: [] }],
    ["catalog", "mcp.catalog", "api/mcp-catalog", { enabled: false }],
    ["teams", "chat.teams", "api/git-oauth", { teams: { configured: false } }],
  ];
  it.each(gates)("leaves out %s where the answer is no (%s)", async (query, id, path, no) => {
    await open();
    expect(await results(query)).toContain(id);
    act(() => root!.unmount());
    host.replaceChildren();
    // Some answers are kept for the life of the page, so the "no" comes from a fresh tenant.
    vi.setSystemTime(Date.now() + 60_000);
    answers = (p) => (p === path ? no : standard(p));
    await open();
    expect(await results(query)).not.toContain(id);
  });

  it("offers a tenant switch only where there are several tenants", async () => {
    await open();
    expect(await results("tenant")).not.toContain("display.per-tenant");
    act(() => useTenantStore.setState({ showPicker: true }));
    await settle();
    expect(hits()).toContain("display.per-tenant");
  });
});

describe("tenant settings and Admin in the search", () => {
  const orgHits = async (text: string) => (await results(text)).filter((h) => /^(page:)?(tenant|deployment)\./.test(h));
  const asked = () => requests.map((r) => r.path).filter((p) => p.startsWith("api/admin/"));
  const administers = (superAdmin: boolean, role = "tenant_admin") =>
    act(() => useTenantStore.setState({ superAdmin, tenants: superAdmin ? [] : ([{ slug: "a b", role }] as never) }));
  const org: Record<string, unknown> = {
    "api/admin/tenants": { tenants: [{ slug: "a b", allow_engine_ingest: true }] },
    "api/admin/ec2-pool": { runtime: "ecs-ec2" },
    "api/admin/engines": { engines: [] },
    "api/admin/tenants/a%20b/slot-class": { editable: true, classes: ["m"] },
    "api/admin/tenants/a%20b/boost": { editable: true },
    "api/admin/tenants/a%20b/ssh": { served: true },
    "api/admin/tenants/a%20b/mcp-oauth": { served: true },
    "api/admin/tenants/a%20b/provided-routes/deployment": { granted: true },
  };
  const deployment = (path: string) => (path in org ? org[path] : standard(path));
  beforeEach(() => {
    answers = deployment;
  });

  it("are neither shown to nor asked about for a member who administers nothing", async () => {
    administers(false, "member");
    await open();
    expect(await orgHits("network")).toEqual([]);
    expect(await orgHits("audit")).toEqual([]);
    expect(asked()).toEqual([]);
  });

  it("are shown to a tenant administrator as far as tenant settings, and nothing of Admin is asked", async () => {
    administers(false);
    await open();
    expect(asked()).toEqual([]);
    expect(await orgHits("audit")).toEqual(["page:tenant.audit"]);
    expect(await orgHits("max workspaces")).toEqual([]);
    expect(asked()).toContain("api/admin/tenants");
    expect(asked()).not.toContain("api/admin/ec2-pool");
    expect(asked()).not.toContain("api/admin/engines");
  });

  it("say where they are", async () => {
    administers(true);
    await open();
    await type("audit");
    const place = (id: string) => q(`[data-hit="${id}"] .settings-search-page`)!.textContent;
    expect(place("page:tenant.audit")).toBe(t("tenant.title"));
    expect(place("page:deployment.audit")).toBe(t("admin.title"));
    await type("allowed source addresses");
    expect(place("tenant.network.addresses")).toBe(`${t("tenant.title")} › ${t("tenant.tab_network")}`);
  });

  it("open in the Tenant or the Deployment scope, and nothing is written", async () => {
    administers(true);
    await open();
    const choose = async (text: string, id: string) => {
      await type(text);
      act(() => q(`[data-hit="${id}"]`)!.click());
      await settle();
    };
    const ui = () => useSettingsUI.getState();
    await choose("allowed source addresses", "tenant.network.addresses");
    expect(ui()).toMatchObject({ settingsOpen: true, settingsArea: "tenant", orgItem: { id: "tenant.network.addresses", section: "network", slug: "" } });
    await choose("audit", "page:tenant.audit");
    expect(ui()).toMatchObject({ settingsOpen: true, settingsArea: "tenant", tenantSection: "audit" });
    expect(q(".settings-current")!.textContent).toBe(t("tenant.tab_audit"));
    await choose("audit", "page:deployment.audit");
    expect(ui()).toMatchObject({ settingsOpen: true, settingsArea: "deployment", orgItem: { id: "deployment.audit", section: "audit" } });
    // A tenant's item that only a super_admin has.
    await choose(t("admin.hibernate_after"), "tenant.limits.home-hibernate");
    expect(ui()).toMatchObject({ settingsArea: "deployment", orgItem: { id: "tenant.limits.home-hibernate" } });
    expect(ui().settingsSection).toBe("display");
    expect(requests.filter((r) => r.method !== "GET")).toEqual([]);
  });

  const no: [string, string, string, unknown][] = [
    ["models a tenant takes in", "page:tenant.engines", "api/admin/tenants", { tenants: [{ slug: "a b" }] }],
    ["the pool", "page:deployment.pool", "api/admin/ec2-pool", { runtime: "ecs" }],
    ["the engines", "page:deployment.engines", "api/admin/engines", {}],
    ["the machine", "tenant.limits.machine", "api/admin/tenants/a%20b/slot-class", { editable: false }],
    ["boost", "tenant.limits.boost", "api/admin/tenants/a%20b/boost", { editable: false }],
    ["SSH", "tenant.network.ssh", "api/admin/tenants/a%20b/ssh", { served: false }],
    ["MCP sign-in", "tenant.network.mcp-oauth", "api/admin/tenants/a%20b/mcp-oauth", { served: false }],
    ["provided routes", "tenant.model-access.budgets", "api/admin/tenants/a%20b/provided-routes/deployment", { error: { code: "http_404" } }],
    ["text in notifications", "tenant.limits.push-text", "api/push/config", {}],
  ];
  it.each(no)("leave out %s where the answer is no, and keep it where there is none (%s)", async (_, id, path, answer) => {
    administers(true);
    const { TENANT_ITEMS, TENANT_SECTIONS } = await import("./items/tenant.ts");
    const { DEPLOYMENT_SECTIONS } = await import("./items/deployment.ts");
    const item = TENANT_ITEMS.find((i) => i.id === id);
    const section = [...TENANT_SECTIONS.map((s) => ({ ...s, at: "tenant" })), ...DEPLOYMENT_SECTIONS.map((s) => ({ ...s, at: "deployment" }))].find(
      (s) => id === `page:${s.at}.${s.key}`,
    );
    const label = item?.label ?? section!.label;
    const name = typeof label === "string" ? t(label) : label.name;
    const seen = async (given: unknown) => {
      answers = (p) => (p === path ? given : deployment(p));
      await open();
      const found = await results(name);
      act(() => root!.unmount());
      host.replaceChildren();
      vi.setSystemTime(Date.now() + 60_000);
      return found.includes(id);
    };
    expect(await seen(deployment(path))).toBe(true);
    expect(await seen({ error: { code: "http_502", message: "x" } })).toBe(path !== "api/push/config");
    expect(await seen(answer)).toBe(false);
  });

  it("open the models of a tenant in one that may take them in, whatever tenant was last used", async () => {
    administers(true);
    answers = (p) => (p === "api/admin/tenants" ? { tenants: [{ slug: "first" }, { slug: "has", allow_engine_ingest: true }] } : deployment(p));
    const opened = async (last: string) => {
      rememberTenantSlug(last);
      const slugs: (string | undefined)[] = [];
      const stop = useSettingsUI.subscribe((s) => void slugs.push(s.orgItem?.slug));
      await type(t("tenant.tab_engines"));
      act(() => q('[data-hit="page:tenant.engines"]')!.click());
      await settle();
      stop();
      return slugs[0];
    };
    await open();
    expect(await opened("first")).toBe("has");
    expect(await opened("has")).toBe("");
  });

  it.each([
    ["the only tenant", [{ slug: "a b" }], false],
    ["the first of several tenants, which says nothing about the others", [{ slug: "a b" }, { slug: "c" }], true],
  ])("judge the machine where no class is allowed to %s", async (_, tenants, has) => {
    administers(true);
    answers = (p) => (p === "api/admin/tenants" ? { tenants } : p === "api/admin/tenants/a%20b/slot-class" ? { editable: true, classes: [] } : deployment(p));
    await open();
    const { TENANT_ITEMS } = await import("./items/tenant.ts");
    const label = TENANT_ITEMS.find((i) => i.id === "tenant.limits.machine")!.label;
    expect((await results(typeof label === "string" ? t(label) : label.name)).includes("tenant.limits.machine")).toBe(has);
  });

  it.each([
    ["not answered", () => new Promise(() => {}), true],
    ["not readable", () => ({ error: { code: "http_502", message: "x" } }), true],
    ["yes", () => ({ available: true }), true],
    ["no", () => ({ available: false }), false],
  ] as const)("have the cost pages unless the answer is no (%s)", async (_, answer, has) => {
    administers(true);
    answers = (p) => (p === "api/cost/profile" ? answer() : deployment(p));
    await open();
    const found = await results("cost");
    expect([found.includes("page:tenant.cost"), found.includes("page:deployment.cost")]).toEqual([has, has]);
  });

  it("follow the role when it changes, and forget the answers of the identity before", async () => {
    administers(true);
    answers = (p) => (p === "api/admin/ec2-pool" ? { runtime: "ecs" } : deployment(p));
    await open();
    expect(await orgHits(t("admin.mode_pool"))).not.toContain("page:deployment.pool");
    // Not answered yet for the new identity, so not known: the "no" of the old one does not stand.
    answers = (p) => (p === "api/admin/ec2-pool" ? new Promise(() => {}) : deployment(p));
    act(() => useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 })));
    await settle();
    expect(hits()).toContain("page:deployment.pool");
    administers(false, "member");
    await settle();
    expect(hits().filter((h) => /^(page:)?(tenant|deployment)\./.test(h))).toEqual([]);
  });
});
