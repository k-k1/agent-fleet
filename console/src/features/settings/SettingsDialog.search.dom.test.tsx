// The search of the personal settings, in the real dialog: the keyboard, what is offered to this
// member here, and that nothing typed leaves the browser.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { CARD_KINDS } from "./items/agents.ts";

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

const { SettingsDialog } = await import("./SettingsDialog.tsx");
const { useSettingsUI } = await import("./store.ts");
const { setSettings } = await import("../../lib/settings.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");

const catalogOf = (kinds: readonly string[]) => ({
  kinds: kinds.map((kind) => ({ kind, routes: ["anthropic-api"], usableRoutes: ["anthropic-api"] })),
  access: { policyConfirmed: true },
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
  await act(async () => root!.render(<SettingsDialog />));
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
  useTenantStore.setState({ whoami: { home_wipe: true } as never, showPicker: false });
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
    act(() => setSettings({ agentEnabled: { kiro: false } }));
    answers = (path) => (path === "api/agents/kinds" ? catalogOf(["claude"]) : standard(path));
    await open();
    expect(await results("openai")).not.toContain("agents.codex.enabled");
    expect(hits()).not.toContain("credentials.codex");
    expect(hits()).not.toContain("credentials.openai");
    expect(await results("anthropic")).toEqual(expect.arrayContaining(["agents.claude.enabled", "credentials.anthropic"]));
    expect(await results("kiro")).toContain("agents.kiro.enabled");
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
