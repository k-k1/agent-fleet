// A link to one item of the settings list, in the real dialog: the page, what hides the item, the
// flash, the reason when the item is not there, and that none of it writes anything.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { CARD_KINDS } from "./agents/agentPages.ts";

vi.setConfig({ testTimeout: 60_000 });

const writes: string[] = [];
let answers: (path: string) => unknown = () => ({});
let wsState = "running";
const call = (path: string, init?: { method?: string }) => {
  if (init?.method && init.method !== "GET") writes.push(`${init.method} ${path}`);
  return Promise.resolve(answers(path));
};
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (path: string, init?: { method?: string }) => call(path, init),
  apiJSON: (path: string, method: string) => call(path, { method }),
  raw: (path: string, init?: { method?: string }) => call(path, init),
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
const { useSettingsUI } = await import("./store.ts");
const { openSettingsItem } = await import("./items/link.ts");
const { SETTINGS_ITEMS, SETTINGS_SECTIONS } = await import("./items/index.ts");
const { getSettings, setSettings } = await import("../../lib/settings.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { t } = await import("../../lib/i18n/index.ts");

const kinds = CARD_KINDS.map((kind) => ({ kind, routes: ["anthropic-api"], usableRoutes: ["anthropic-api"] }));
const catalog = { kinds, access: { policyConfirmed: true } };
/** Answers without which a page cannot be drawn at all. */
const pages: Record<string, unknown> = {
  "api/agents/memory/roots": { roots: [{ kind: "claude", label: "Claude", scopes: false, files: 1, bytes: 1, projects: [] }], auto: false, autoLocked: false },
  "api/limit-board/me": { audience: "none", level: "state", members: [], publishes: [] },
  "api/limit-history": { accounts: [] },
  "api/env/ws-settings": { previewDomain: "preview.example.test", previewPorts: [] },
};
const standard = (path: string) =>
  path === "api/agents/kinds"
    ? catalog
    : path.includes("/models")
      ? { models: [{ id: "m1", label: "m1" }, { id: "m2", label: "m2" }] }
      : path === "api/ssh/devices"
        ? { devices: [] }
        : path === "api/cost/profile"
          ? { available: false }
          : (pages[path.split("?")[0]] ?? {});

let root: Root | null = null;
let host: HTMLDivElement;
const scrolled: string[] = [];
/** Items scrolled to while the page was still behind the list: a phone would not move. */
const hidden: string[] = [];

const settle = (ms = 50) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
async function open(id: string) {
  act(() => openSettingsItem(id));
  if (!root) {
    root = createRoot(host);
    await act(async () => root!.render(<SettingsScreen />));
  }
  await settle();
}
const q = (sel: string) => document.querySelector<HTMLElement>(sel);
const el = (id: string) => q(`[data-settings-item="${id}"]`);
const flashed = () => [...document.querySelectorAll<HTMLElement>(".settings-item-flash, .p-card-flash")].map((e) => e.dataset.settingsItem);
const miss = () => q(".settings-link-miss")?.textContent ?? "";
const page = () => q(".settings-rail-item--active")?.dataset.section;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers();
  Element.prototype.scrollIntoView = function (this: HTMLElement) {
    if (!this.dataset.settingsItem) return;
    scrolled.push(this.dataset.settingsItem);
    if (!this.closest(".settings-layout.entered")) hidden.push(this.dataset.settingsItem);
  };
  host = document.body.appendChild(document.createElement("div"));
  answers = standard;
  wsState = "running";
  writes.length = scrolled.length = hidden.length = 0;
  useTenantStore.setState({ whoami: { home_wipe: true } as never });
});
afterEach(() => {
  act(() => root?.unmount());
  act(() => useSettingsUI.getState().closeSettings());
  root = null;
  host.remove();
  vi.useRealTimers();
});

describe("a link to an item", () => {
  it("scrolls to it and flashes it, then forgets the request", async () => {
    await open("display.theme");
    expect(page()).toBe("display");
    expect(scrolled).toContain("display.theme");
    expect(flashed()).toEqual(["display.theme"]);
    expect(q(".settings-layout")!.classList.contains("entered")).toBe(true); // a phone goes past the list
    await settle(4000);
    expect(useSettingsUI.getState().settingsItem).toBeNull();
    expect(flashed()).toEqual([]);
    expect(miss()).toBe("");
  });

  it("says that the key of a provider the policy forbids is not offered", async () => {
    answers = (path) => (path === "api/agents/kinds" ? { kinds: [{ kind: "claude", routes: ["anthropic-api"] }], access: { policyConfirmed: true } } : standard(path));
    await open("credentials.google");
    await settle(20_000);
    expect(miss()).toContain(t("set.link_other"));
    expect(q("[data-provider-page]")).toBeNull();
    expect(q('.settings-rail-item[data-section="google"]')).toBeNull();
  });

  it("shows the page before it scrolls, when the list is over the page of the item", async () => {
    await open("display.theme");
    await settle(4000);
    act(() => q(".settings-back")!.click());
    expect(q(".settings-layout.entered")).toBeNull();
    scrolled.length = 0;
    await open("display.terminal-font");
    expect(scrolled).toContain("display.terminal-font");
    expect(hidden).toEqual([]);
    expect(flashed()).toEqual(["display.terminal-font"]);
  });

  it("opens the agent's page for one of its settings", async () => {
    await open("agents.codex.effort");
    expect(page()).toBe("codex");
    expect(flashed()).toEqual(["agents.codex.effort"]);
  });

  it("unfolds a chat card", async () => {
    answers = (path) => (path === "api/connections" ? { discord: { connected: true, mode: "dm", events: [] } } : standard(path));
    await open("chat.discord.full-text");
    expect(flashed()).toEqual(["chat.discord.full-text"]);
  });

  it("shows the view that holds it", async () => {
    await open("memorysnapshots.auto");
    expect(flashed()).toEqual(["memorysnapshots.auto"]);
    await open("memorysnapshots.transfer");
    expect(flashed()).toContain("memorysnapshots.transfer");
    expect(el("memorysnapshots.auto")).toBeNull();
  });

  it("works while the dialog is open, on the same page and twice", async () => {
    await open("display.theme");
    await settle(4000);
    await open("display.wrap");
    expect(flashed()).toEqual(["display.wrap"]);
    await settle(4000);
    await open("display.wrap");
    expect(flashed()).toEqual(["display.wrap"]);
    await open("sessions.budget");
    expect(page()).toBe("sessions");
    expect(flashed()).toContain("sessions.budget");
  });

  it("highlights the whole time again when asked for during the first highlight", async () => {
    await open("display.theme");
    await settle(1000);
    const classes: string[] = [];
    const seen = new MutationObserver((rs) => rs.forEach((r) => classes.push(r.oldValue ?? "")));
    seen.observe(el("display.theme")!, { attributeFilter: ["class"], attributeOldValue: true });
    await open("display.theme");
    // Away and back: an animation does not start again while the class stays.
    expect(classes.some((c) => !c.includes("settings-item-flash"))).toBe(true);
    seen.disconnect();
    await settle(1500); // past the end of the first one
    expect(flashed()).toEqual(["display.theme"]);
    await settle(1000);
    expect(flashed()).toEqual([]);
  });

  it("is still found when the item goes away before it settled", async () => {
    act(() => setSettings({ ttsEnabled: true, ttsAutoReadMirror: true, ttsWorkRead: "all" as never }));
    await open("tts.work-volume");
    expect(flashed()).toEqual(["tts.work-volume"]);
    act(() => setSettings({ ttsEnabled: false }));
    await settle(5000);
    expect(miss()).toMatch(/depends on “.+”/);
    act(() => setSettings({ ttsEnabled: true }));
    await settle();
    expect(flashed()).toEqual(["tts.work-volume"]);
    expect(miss()).toBe("");
    act(() => setSettings({ ttsEnabled: false }));
  });

  it("marks the new element when the page draws the item anew", async () => {
    await open("display.theme");
    const old = el("display.theme")!;
    const anew = old.cloneNode(true) as HTMLElement;
    anew.classList.remove("settings-item-flash");
    const parent = old.parentElement!;
    const next = old.nextSibling;
    parent.replaceChild(anew, old);
    await settle();
    expect(anew.classList.contains("settings-item-flash")).toBe(true);
    // React still owns the first one.
    anew.remove();
    parent.insertBefore(old, next);
  });

  it("does not scroll someone who has started to use the page", async () => {
    let answer: (v: unknown) => void = () => {};
    answers = (path) => (path === "api/agents/kinds" ? new Promise((r) => (answer = r)) : standard(path));
    await open("agents.codex.effort");
    act(() => void q(".settings-content")!.dispatchEvent(new Event("wheel", { bubbles: true })));
    answer(catalog);
    await settle();
    expect(flashed()).toEqual(["agents.codex.effort"]);
    expect(scrolled).toEqual([]);
  });
});

describe("an item that is not on the page", () => {
  it("names the setting it depends on, and is found once that is changed", async () => {
    act(() => setSettings({ ttsEnabled: false }));
    await open("tts.work-volume");
    expect(miss()).toBe("");
    await settle(3100);
    expect(page()).toBe("tts");
    expect(miss()).toMatch(/depends on “.+”/);
    act(() => setSettings({ ttsEnabled: true, ttsAutoReadMirror: true, ttsWorkRead: "all" as never }));
    await settle();
    expect(flashed()).toEqual(["tts.work-volume"]);
    expect(miss()).toBe("");
    act(() => setSettings({ ttsEnabled: false }));
  });

  it("does not blame a switch that is on", async () => {
    act(() => setSettings({ quickRepliesEnabled: true }));
    await open("keys.learned-replies"); // none learned yet
    await settle(3100);
    expect(miss()).toMatch(/nothing to show yet/);
    act(() => setSettings({ quickRepliesEnabled: false }));
    await settle();
    expect(miss()).toMatch(/depends on “.+”/);
  });

  it("says that the workspace is stopped", async () => {
    wsState = "stopped";
    await open("mcp.catalog");
    await settle(3100);
    expect(miss()).toMatch(/workspace is not running/);
  });

  it("says that the agent is not offered", async () => {
    answers = (path) => (path === "api/agents/kinds" ? { ...catalog, kinds: kinds.filter((k) => k.kind !== "muse") } : standard(path));
    await open("agents.muse.model");
    await settle(3100);
    expect(miss()).toMatch(/Muse.* is not offered to you/);
    // The rail does not name the agent beyond what the link asked for.
    act(() => q('.settings-rail-item[data-section="claude"]')!.click());
    await settle();
    expect(miss()).toBe("");
    expect(q('.settings-rail-item[data-section="muse"]')).toBeNull();
  });

  it("says that the deployment does not have the page", async () => {
    await open("cost.page");
    expect(miss()).toMatch(/deployment does not offer this page/);
    useTenantStore.setState({ whoami: { home_wipe: false } as never });
    await open("danger.recreate");
    expect(page()).toBeUndefined();
    expect(miss()).toMatch(/deployment does not offer this page/);
    expect(el("danger.recreate")).toBeNull();
  });

  it("says that an id is unknown, on the page it names", async () => {
    await open("agents.codex.gone");
    expect(page()).toBe("agents");
    expect(miss()).toMatch(/does not know/);
    expect(miss()).not.toContain("gone");
  });

  it("drops the reason when the member goes to another page", async () => {
    await open("agents.codex.gone");
    act(() => q('.settings-rail-item[data-section="claude"]')!.click());
    await settle();
    expect(miss()).toBe("");
  });
});

describe("opening a link writes nothing", () => {
  // lcpp has no default model of its own, and its row used to save the first one by being shown.
  const before = () => ({ ...getSettings(), agentLaunchDefaults: { ...getSettings().agentLaunchDefaults, lcpp: { model: "", effort: "", startMode: "normal" as const, skipPermissions: true } } });

  it.each(SETTINGS_SECTIONS.map((s) => s.key))("on the page %s", async (section) => {
    act(() => setSettings(before()));
    await settle(5000);
    writes.length = 0;
    const was = JSON.stringify(getSettings());
    // One item per card or view is enough to unfold everything on the page.
    const parts = new Map(SETTINGS_ITEMS.filter((i) => i.section === section).map((i) => [i.view ?? i.id.split(".").slice(0, 2).join("."), i.id]));
    for (const id of parts.values()) {
      await open(id);
      await settle(3100);
      // A page that failed to render would write nothing either.
      expect(q('.settings-content [role="alert"] .ui-empty')).toBeNull();
    }
    await settle(5000);
    expect(JSON.stringify(getSettings())).toBe(was);
    expect(writes).toEqual([]);
  });
});
