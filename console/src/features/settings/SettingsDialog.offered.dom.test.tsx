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
  const { SettingsDialog } = await import("./SettingsDialog.tsx");
  const { openSettingsItem } = await import("./items/link.ts");
  act(() => openSettingsItem(id));
  root = createRoot(host);
  vi.useFakeTimers();
  await act(async () => root!.render(<SettingsDialog />));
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

  it.each(["emotion", "voicevox-voice", "zundamon-volume", "voice-pool", "particle-pause", "english-kana"])("says that the deployment has none: %s", async (id) => {
    await use({ ttsEnabled: true, ttsProvider: "auto" });
    answers = { "api/tts/status": engine(false) };
    expect(await open(`tts.${id}`)).toMatch(/deployment has no VOICEVOX/);
  });

  it("names the setting where the deployment has one", async () => {
    await use({ ttsEnabled: true, ttsProvider: "polly" });
    answers = { "api/tts/status": engine(true) };
    const text = await open("tts.voicevox-voice");
    expect(text).toMatch(/depends on “.+”/);
    expect(text).not.toMatch(/VOICEVOX, which/);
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
