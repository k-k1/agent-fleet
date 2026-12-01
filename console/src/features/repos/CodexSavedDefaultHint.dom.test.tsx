// The launch dialog's line for a Codex launch left on Default. Damage: with no model in the launch,
// Codex takes the model and reasoning level a Terminal model picker saved in its user config, and
// the member learns it only from the first reply. The line must name what is saved, say nothing
// once a choice in the dialog or the "remember" setting (this tab's and the Agent's) overrides it,
// never show an answer to an earlier question while a newer one is pending, and warn about a saved
// model only from what it is (excluded here) or from the Agent's catalog verdict.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let saved: unknown;
// The Agent's ?check=1 verdict for the saved model; null = it could not read the catalog.
let verdict: { listed: boolean; retiring: boolean } | null = null;
// A gate the next launch-defaults read waits on, for the pending-answer cases.
let gate: Promise<void> | null = null;
// The model the ?check=1 read finds in the file, when it changed after the first read.
let checkedModel: string | null = null;
const api = vi.fn(async (path: string) => {
  if (path.startsWith("api/codex/launch-defaults")) {
    if (gate) await gate;
    if (saved instanceof Error) throw saved;
    if (!path.includes("check=1") || !verdict || typeof saved !== "object") return saved;
    return { ...saved, ...(checkedModel ? { model: checkedModel } : {}), ...verdict };
  }
  return {};
});
vi.mock("../../core/api/client.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, api: (path: string) => api(path) };
});
// Whether this tab's settings reached the Agent; the hint reads only after they did.
let prefsSaved: () => Promise<boolean> = () => Promise.resolve(true);
vi.mock("../../lib/settings/sync.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, waitPrefsSaved: () => prefsSaved() };
});

const { CodexSavedDefaultHint } = await import("./CodexSavedDefaultHint.tsx");
const { t } = await import("../../lib/i18n/index.ts");
const { setSettings } = await import("../../lib/settings.ts");

let root: Root;
let host: HTMLDivElement;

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

function deferred() {
  let open: () => void = () => {};
  const p = new Promise<void>((r) => (open = r));
  return { p, open };
}

const settingsLink = () => t("launch.codex_saved_settings");
const lunaLine = () => t("launch.codex_saved_model_effort", { model: "gpt-5.6-luna", effort: "high" }) + " " + settingsLink();

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  setSettings({ codexRememberDefaults: true, hiddenModels: {} });
  saved = { model: "gpt-5.6-luna", effort: "high", remembered: true };
  verdict = { listed: true, retiring: false };
  gate = null;
  checkedModel = null;
  prefsSaved = () => Promise.resolve(true);
  api.mockClear();
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("CodexSavedDefaultHint", () => {
  it("names the saved model and reasoning level a Default launch inherits", async () => {
    expect(await show("", "")).toEqual({ text: lunaLine(), warn: false });
  });

  it("drops the saved reasoning level when the launch sends one", async () => {
    expect((await show("", "low")).text).toBe(t("launch.codex_saved_model", { model: "gpt-5.6-luna" }) + " " + settingsLink());
  });

  it("names a saved reasoning level alone, without asking for a catalog verdict", async () => {
    saved = { model: "", effort: "high", remembered: true };
    expect(await show("", "")).toEqual({ text: t("launch.codex_saved_effort", { effort: "high" }) + " " + settingsLink(), warn: false });
    expect(api.mock.calls.some(([p]) => p.includes("check=1"))).toBe(false);
  });

  it.each([
    ["an explicit model", () => show("gpt-6.2-sol", "")],
    ["nothing saved", () => ((saved = { model: "", effort: "", remembered: true }), show("", ""))],
    ["a failed read", () => ((saved = new Error("network")), show("", ""))],
    ["an error body", () => ((saved = { error: "read_failed", message: "boom" }), show("", ""))],
    ["remembering switched off in this tab", () => (setSettings({ codexRememberDefaults: false }), show("", ""))],
    ["remembering still off on the Agent", () => ((saved = { model: "gpt-5.6-luna", effort: "high", remembered: false }), show("", ""))],
    ["settings that never reached the Agent", () => ((prefsSaved = () => Promise.resolve(false)), show("", ""))],
  ])("stays silent for %s", async (_name, run) => {
    expect((await run()).text).toBe("");
  });

  it("shows nothing from before a remember off-and-on until the new save and read land", async () => {
    expect((await show("", "")).text).toBe(lunaLine());
    const save = deferred();
    prefsSaved = () => save.p.then(() => true);
    await act(async () => setSettings({ codexRememberDefaults: false }));
    await act(async () => setSettings({ codexRememberDefaults: true }));
    await flush();
    expect(read().text).toBe("");
    // Meanwhile another launch cleared the keys.
    saved = { model: "", effort: "", remembered: true };
    save.open();
    await flush();
    expect(read().text).toBe("");
  });

  it("drops the old pin on focus until the new read lands, then follows it", async () => {
    expect((await show("", "")).text).toBe(lunaLine());
    const g = deferred();
    gate = g.p;
    saved = { model: "gpt-6.2-sol", effort: "", remembered: true };
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expect(read().text).toBe("");
    gate = null;
    g.open();
    await flush();
    expect(read().text).toBe(t("launch.codex_saved_model", { model: "gpt-6.2-sol" }) + " " + settingsLink());
  });

  it("warns when the Agent's catalog read does not list the saved model", async () => {
    saved = { model: "gpt-0-gone", effort: "", remembered: true };
    verdict = { listed: false, retiring: false };
    expect(await show("", "")).toEqual({
      text: t("launch.codex_saved_model", { model: "gpt-0-gone" }) + " " + t("launch.codex_saved_unlisted") + " " + settingsLink(),
      warn: true,
    });
  });

  it("warns when the Agent's catalog read marks the saved model retiring", async () => {
    verdict = { listed: true, retiring: true };
    const r = await show("", "");
    expect(r.warn).toBe(true);
    expect(r.text).toContain(t("launch.codex_saved_retiring"));
  });

  it("does not warn when the Agent could not read its catalog", async () => {
    saved = { model: "gpt-0-gone", effort: "", remembered: true };
    verdict = null;
    expect((await show("", "")).warn).toBe(false);
  });

  it("ignores a verdict about another model than the one shown", async () => {
    // The file changed between the two reads: the verdict answers for a model not on screen.
    checkedModel = "gpt-0-other";
    verdict = { listed: false, retiring: true };
    expect(await show("", "")).toEqual({ text: lunaLine(), warn: false });
    expect(api.mock.calls.some(([p]) => p.includes("check=1"))).toBe(true);
  });

  it("warns when the saved model is excluded in Settings, and stops once it is not", async () => {
    setSettings({ hiddenModels: { codex: ["gpt-5.6-luna"] } });
    const r = await show("", "");
    expect(r.warn).toBe(true);
    expect(r.text).toContain(t("launch.codex_saved_hidden"));
    await act(async () => setSettings({ hiddenModels: {} }));
    await flush();
    expect(read()).toEqual({ text: lunaLine(), warn: false });
  });
});
