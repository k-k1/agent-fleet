// A link to a page that not every deployment has. "Not offered" is said only when the deployment
// answered so: a read that failed is no answer.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// Each test imports the whole dialog afresh (see open), which is slow the first time.
vi.setConfig({ testTimeout: 30_000 });

const FAILED = { error: { code: "http_503", message: "unavailable" } };
let answers: Record<string, () => Promise<unknown>> = {};
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (path: string) => answers[path]?.() ?? Promise.resolve({}),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));

let root: Root | null = null;
let host: HTMLDivElement;

// The preview answer is kept for the life of the page, so every test starts from fresh modules.
async function open(id: string) {
  vi.resetModules();
  const { SettingsScreen } = await import("./SettingsScreen.tsx");
  const { openSettingsItem } = await import("./items/link.ts");
  act(() => openSettingsItem(id));
  root = createRoot(host);
  vi.useFakeTimers();
  await act(async () => root!.render(<SettingsScreen />));
  await act(async () => void (await vi.advanceTimersByTimeAsync(3100)));
  return document.querySelector(".settings-link-miss")?.textContent ?? "";
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.body.appendChild(document.createElement("div"));
  answers = {};
});
afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  vi.useRealTimers();
});

const NOT_OFFERED = /deployment does not offer this page/;
const settings = "api/env/ws-settings";
const cost = "api/cost/profile";

describe("a link to a setting that needs VOICEVOX", () => {
  const engine = (ready: boolean) => async () => ({ providers: { voicevox: { ready, managed: false }, polly: { ready: true } } });
  const use = async (tts: object) => {
    vi.resetModules();
    const { getSettings, setSettings } = await import("../../lib/settings.ts");
    setSettings({ ...getSettings(), ...tts });
  };
  afterEach(() => localStorage.clear());
  // The status answers the same for a deployment without one and for an engine run elsewhere that is
  // down, so the reason must not claim the first.
  const NO_ENGINE = /needs VOICEVOX, which this deployment does not have or which is not answering/;
  const later = (answer: () => Promise<unknown>) => () => new Promise((resolve) => setTimeout(resolve, 6000)).then(answer);
  const pass = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const notice = () => document.querySelector(".settings-link-miss")?.textContent ?? "";
  const row = () => document.querySelector<HTMLElement>('[data-settings-item="tts.emotion"]');

  describe("whose answer is slow", () => {
    it("says so when the row it had shown meanwhile goes", async () => {
      await use({ ttsEnabled: true, ttsProvider: "auto" });
      answers = { "api/tts/status": later(engine(false)) };
      expect(await open("tts.emotion")).toBe("");
      expect(row()).not.toBeNull();
      await pass(3500);
      expect(row()).toBeNull();
      expect(notice()).toMatch(NO_ENGINE);
      await pass(15000); // the limit on the wait ended with the wait
      expect(notice()).toMatch(NO_ENGINE);
    });

    it.each([
      ["there is one", engine(true)],
      ["the status cannot be read", async () => FAILED],
      ["the request fails", async () => Promise.reject(new Error("offline"))],
    ])("ends the link at the row when %s", async (_, answer) => {
      await use({ ttsEnabled: true, ttsProvider: "auto" });
      answers = { "api/tts/status": later(answer) };
      await open("tts.emotion");
      const { useSettingsUI } = await import("./store.ts");
      expect(useSettingsUI.getState().settingsItem).not.toBeNull();
      await pass(3500); // the answer, which act draws at its end
      await pass(2000);
      expect(row()).not.toBeNull();
      expect(notice()).toBe("");
      expect(useSettingsUI.getState().settingsItem).toBeNull();
    });

    it("stops pulling the page to the row, and gives up, when no answer ever comes", async () => {
      await use({ ttsEnabled: true, ttsProvider: "auto" });
      answers = { "api/tts/status": () => new Promise(() => {}) };
      await open("tts.emotion"); // 3.1 s: found and settled
      const scroll = vi.fn();
      const old = Element.prototype.scrollIntoView;
      Element.prototype.scrollIntoView = scroll;
      try {
        document.querySelector(".settings-content")!.append(document.createElement("i"));
        await pass(100);
        expect(row()).not.toBeNull();
        expect(scroll).not.toHaveBeenCalled();
      } finally {
        Element.prototype.scrollIntoView = old;
      }
      const { useSettingsUI } = await import("./store.ts");
      expect(useSettingsUI.getState().settingsItem).not.toBeNull();
      await pass(9000);
      expect(useSettingsUI.getState().settingsItem).toBeNull();
      expect(notice()).toBe("");
    });
  });

  it.each(["emotion", "voicevox-voice", "zundamon-volume", "voice-pool", "particle-pause", "english-kana"])("says that it is not available: %s", async (id) => {
    await use({ ttsEnabled: true, ttsProvider: "auto" });
    answers = { "api/tts/status": engine(false) };
    expect(await open(`tts.${id}`)).toMatch(NO_ENGINE);
  });

  it("names the setting where the deployment has one", async () => {
    await use({ ttsEnabled: true, ttsProvider: "polly" });
    answers = { "api/tts/status": engine(true) };
    const text = await open("tts.voicevox-voice");
    expect(text).toMatch(/depends on “.+”/);
    expect(text).not.toMatch(NO_ENGINE);
  });
});

describe("a scope left on a page the deployment turns out not to have", () => {
  afterEach(() => localStorage.clear());

  it("moves on from the preview once the answer is no, and still remembers it", async () => {
    vi.resetModules();
    localStorage.setItem("af-settings-scopes", JSON.stringify({ me: "preview" }));
    let answer = (_body: unknown) => {};
    const held = new Promise((resolve) => (answer = resolve));
    answers = { [settings]: () => held };
    const { SettingsScreen } = await import("./SettingsScreen.tsx");
    const { useSettingsUI } = await import("./store.ts");
    act(() => useSettingsUI.getState().openSettings("mcp"));
    root = createRoot(host);
    await act(async () => root!.render(<SettingsScreen />));
    const active = () => document.querySelector(".settings-rail-item--active")?.getAttribute("data-section");
    await act(async () => document.querySelector<HTMLElement>('[data-scope="me"]')!.click());
    expect(active()).toBeUndefined();
    await act(async () => answer({ previewDomain: "" }));
    expect(active()).toBe("display");
    expect(JSON.parse(localStorage.getItem("af-settings-scopes")!).me).toBe("preview");
  });
});

describe("a link to a page the deployment may not have", () => {
  it("says that there is no preview", async () => {
    answers = { [settings]: async () => ({ previewDomain: "" }) };
    expect(await open("preview.ports")).toMatch(NOT_OFFERED);
  });

  it.each([
    ["an error body", async () => FAILED],
    ["no answer", async () => Promise.reject(new Error("offline"))],
  ])("does not say so for the preview after %s", async (_, answer) => {
    answers = { [settings]: answer };
    const text = await open("preview.ports");
    expect(text).toMatch(/cannot be read right now/);
    expect(text).not.toMatch(NOT_OFFERED);
  });

  it("says that there is no cost", async () => {
    answers = { [cost]: async () => ({ runtime: "docker", available: false, verified: false }) };
    expect(await open("cost.page")).toMatch(NOT_OFFERED);
  });

  it.each([
    ["an error body", async () => FAILED],
    ["no answer", async () => Promise.reject(new Error("offline"))],
  ])("says that the cost could not be checked after %s", async (_, answer) => {
    answers = { [cost]: answer };
    const text = await open("cost.page");
    expect(text).toMatch(/could not be checked/);
    expect(text).not.toMatch(NOT_OFFERED);
  });
});
