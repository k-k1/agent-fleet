// The launch dialog's line for a Codex launch left on Default. Damage: with no model in the launch,
// Codex takes the model and reasoning level a Terminal model picker saved in its user config, and
// the member learns it only from the first reply. The line must name what is saved, say nothing
// once a choice in the dialog or the "remember" setting (this tab's and the Agent's) overrides it,
// follow a pin saved while the dialog is open, and warn about a saved model that is excluded,
// unlisted or retiring only from a catalog read again for it.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let saved: unknown;
let models: unknown[] = [];
let modelReads = 0;
const api = vi.fn(async (path: string) => {
  if (path.startsWith("api/codex/launch-defaults")) {
    if (saved instanceof Error) throw saved;
    return saved;
  }
  if (path.startsWith("api/agents/codex/models")) {
    modelReads++;
    return { models };
  }
  return {};
});
vi.mock("../../core/api/client.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, api: (path: string) => api(path) };
});
// Whether this tab's settings reached the Agent; the hint reads only after they did.
let prefsSaved: Promise<boolean> = Promise.resolve(true);
vi.mock("../../lib/settings/sync.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, waitPrefsSaved: () => prefsSaved };
});

const { CodexSavedDefaultHint } = await import("./CodexSavedDefaultHint.tsx");
const { t } = await import("../../lib/i18n/index.ts");
const { setSettings } = await import("../../lib/settings.ts");

let root: Root;
let host: HTMLDivElement;

const SOL = { id: "gpt-6.2-sol", label: "gpt-6.2-sol" };
const LUNA = { id: "gpt-5.6-luna", label: "gpt-5.6-luna" };

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => await Promise.resolve());
};
const read = () => {
  const hint = host.querySelector(".ui-field-hint");
  return { text: hint?.textContent || "", warn: !!hint?.classList.contains("ui-field-hint--warn") };
};

async function show(model: string, effort: string) {
  await act(async () => root.render(<CodexSavedDefaultHint kind="codex" model={model} effort={effort} />));
  await flush();
  return read();
}

const settingsLink = () => t("launch.codex_saved_settings");

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  setSettings({ codexRememberDefaults: true, hiddenModels: {} });
  models = [SOL, LUNA];
  modelReads = 0;
  saved = { model: "gpt-5.6-luna", effort: "high", remembered: true };
  prefsSaved = Promise.resolve(true);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("CodexSavedDefaultHint", () => {
  it("names the saved model and reasoning level a Default launch inherits", async () => {
    expect(await show("", "")).toEqual({
      text: t("launch.codex_saved_model_effort", { model: "gpt-5.6-luna", effort: "high" }) + " " + settingsLink(),
      warn: false,
    });
  });

  it("drops the saved reasoning level when the launch sends one", async () => {
    expect((await show("", "low")).text).toBe(t("launch.codex_saved_model", { model: "gpt-5.6-luna" }) + " " + settingsLink());
  });

  it("names a saved reasoning level alone when no model is saved", async () => {
    saved = { model: "", effort: "high", remembered: true };
    expect(await show("", "")).toEqual({ text: t("launch.codex_saved_effort", { effort: "high" }) + " " + settingsLink(), warn: false });
  });

  it.each([
    ["an explicit model", () => show("gpt-6.2-sol", "")],
    ["nothing saved", () => ((saved = { model: "", effort: "", remembered: true }), show("", ""))],
    ["a failed read", () => ((saved = new Error("network")), show("", ""))],
    ["an error body", () => ((saved = { error: "read_failed", message: "boom" }), show("", ""))],
    ["remembering switched off in this tab", () => (setSettings({ codexRememberDefaults: false }), show("", ""))],
    ["remembering still off on the Agent", () => ((saved = { model: "gpt-5.6-luna", effort: "high", remembered: false }), show("", ""))],
    ["settings that never reached the Agent", () => ((prefsSaved = Promise.resolve(false)), show("", ""))],
  ])("stays silent for %s", async (_name, run) => {
    expect((await run()).text).toBe("");
  });

  it("reads again on focus, following a pin saved while the dialog is open", async () => {
    await show("", "");
    saved = { model: "gpt-6.2-sol", effort: "", remembered: true };
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expect(read().text).toBe(t("launch.codex_saved_model", { model: "gpt-6.2-sol" }) + " " + settingsLink());
  });

  it("warns when the saved model is not in a catalog read again for it", async () => {
    saved = { model: "gpt-0-gone", effort: "", remembered: true };
    expect(await show("", "")).toEqual({
      text: t("launch.codex_saved_model", { model: "gpt-0-gone" }) + " " + t("launch.codex_saved_unlisted") + " " + settingsLink(),
      warn: true,
    });
  });

  it("does not trust the list cached earlier in this Console load", async () => {
    await show("", "");
    await act(async () => root.unmount());
    root = createRoot(host);
    // A model added to the catalog and saved from a Terminal since the first read.
    models = [SOL, LUNA, { id: "gpt-7-new", label: "gpt-7-new" }];
    saved = { model: "gpt-7-new", effort: "", remembered: true };
    const before = modelReads;
    expect((await show("", "")).warn).toBe(false);
    expect(modelReads).toBeGreaterThan(before);
  });

  it("does not call a model unlisted when the catalog came back empty", async () => {
    models = [];
    saved = { model: "gpt-0-gone", effort: "", remembered: true };
    expect((await show("", "")).warn).toBe(false);
  });

  it("warns when the saved model is excluded in Settings", async () => {
    setSettings({ hiddenModels: { codex: ["gpt-5.6-luna"] } });
    const r = await show("", "");
    expect(r.warn).toBe(true);
    expect(r.text).toContain(t("launch.codex_saved_hidden"));
  });

  it("warns when the saved model is retiring", async () => {
    models = [SOL, { ...LUNA, info: { retiring: { at: "2026-12-31", successor: "gpt-6.2-sol" } } }];
    const r = await show("", "");
    expect(r.warn).toBe(true);
    expect(r.text).toContain(t("launch.codex_saved_retiring"));
  });
});
