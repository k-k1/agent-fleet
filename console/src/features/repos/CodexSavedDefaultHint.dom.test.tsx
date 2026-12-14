// The launch dialog's line for a Codex launch left on Default. Damage: with no model in the launch,
// Codex takes the model and reasoning level a Terminal model picker saved in its user config, and
// the member learns it only from the first reply. The line must name what is saved, say nothing
// once a choice in the dialog or the "remember" setting (this tab's and the Agent's) overrides it,
// never show an answer to an earlier question while a newer one is pending, and warn about a saved
// model excluded in Settings, which a Default launch still runs. A project's pin for the launch
// location wins over the saved value, and where the Agent cannot resolve it the line says so.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let saved: unknown;
// A gate the next launch-defaults read waits on, for the pending-answer cases.
let gate: Promise<void> | null = null;
const api = vi.fn(async (path: string) => {
  if (path.startsWith("api/codex/launch-defaults")) {
    if (gate) await gate;
    if (saved instanceof Error) throw saved;
    return saved;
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

/** A current Agent's answer: nothing pinned by the project unless `over` says so. */
const answer = (over: Record<string, unknown> = {}) => ({ model: "gpt-5.6-luna", effort: "high", remembered: true, projectModel: "", projectEffort: "", unknown: "", ...over });

async function show(model: string, effort: string, at: Parameters<typeof CodexSavedDefaultHint>[0]["at"] = { repo: "app" }) {
  await act(async () => root.render(<CodexSavedDefaultHint kind="codex" model={model} effort={effort} at={at} />));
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
  saved = answer();
  gate = null;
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

  it("names a saved reasoning level alone when no model is saved", async () => {
    saved = answer({ model: "" });
    expect(await show("", "")).toEqual({ text: t("launch.codex_saved_effort", { effort: "high" }) + " " + settingsLink(), warn: false });
  });

  it.each([
    ["an explicit model", () => show("gpt-6.2-sol", "")],
    ["nothing saved", () => ((saved = answer({ model: "", effort: "" })), show("", ""))],
    ["a failed read", () => ((saved = new Error("network")), show("", ""))],
    ["an error body", () => ((saved = { error: "read_failed", message: "boom" }), show("", ""))],
    ["remembering switched off in this tab", () => (setSettings({ codexRememberDefaults: false }), show("", ""))],
    ["remembering still off on the Agent", () => ((saved = answer({ remembered: false })), show("", ""))],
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
    saved = answer({ model: "", effort: "" });
    save.open();
    await flush();
    expect(read().text).toBe("");
  });

  it("drops the old pin on focus until the new read lands, then follows it", async () => {
    expect((await show("", "")).text).toBe(lunaLine());
    const g = deferred();
    gate = g.p;
    saved = answer({ model: "gpt-6.2-sol", effort: "" });
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expect(read().text).toBe("");
    gate = null;
    g.open();
    await flush();
    expect(read().text).toBe(t("launch.codex_saved_model", { model: "gpt-6.2-sol" }) + " " + settingsLink());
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

  const projectBoth = () => t("launch.codex_project_model_effort", { model: "gpt-6-luna", effort: "low" }) + " " + settingsLink();

  it("names the project's pin over the saved values, remembered or not", async () => {
    saved = answer({ projectModel: "gpt-6-luna", projectEffort: "low" });
    expect((await show("", "")).text).toBe(projectBoth());
    setSettings({ codexRememberDefaults: false });
    expect((await show("", "")).text).toBe(projectBoth());
    // A choice made in the dialog still replaces it.
    expect((await show("", "medium")).text).toBe(t("launch.codex_project_model", { model: "gpt-6-luna" }) + " " + settingsLink());
    expect((await show("gpt-6.2-sol", "")).text).toBe("");
  });

  it.each([
    [
      "a project model with the saved reasoning level",
      { projectModel: "gpt-6-luna" },
      () => [t("launch.codex_project_model", { model: "gpt-6-luna" }), t("launch.codex_saved_effort", { effort: "high" })],
    ],
    [
      "a project reasoning level with the saved model",
      { projectEffort: "low" },
      () => [t("launch.codex_saved_model", { model: "gpt-5.6-luna" }), t("launch.codex_project_effort", { effort: "low" })],
    ],
  ])("names %s, the model first", async (_name, over, lines) => {
    saved = answer(over);
    expect((await show("", "")).text).toBe([...lines(), settingsLink()].join(" "));
  });

  it("warns about an excluded model a project pins", async () => {
    setSettings({ hiddenModels: { codex: ["gpt-6-luna"] } });
    saved = answer({ projectModel: "gpt-6-luna" });
    expect((await show("", "")).warn).toBe(true);
  });

  it.each([
    ["profile", "launch.codex_unknown_profile", true],
    ["project", "launch.codex_unknown_project", false],
  ] as const)("says it cannot tell for %s, naming nothing", async (unknown, key, warn) => {
    saved = answer({ unknown });
    expect(await show("", "")).toEqual({ text: t(key), warn });
    // An explicit model needs no such line.
    expect((await show("gpt-6.2-sol", "")).text).toBe("");
  });

  it("says a project can override when the Agent reads no project config yet", async () => {
    saved = { model: "gpt-5.6-luna", effort: "high", remembered: true };
    expect((await show("", "")).text).toBe(
      t("launch.codex_saved_model_effort", { model: "gpt-5.6-luna", effort: "high" }) + " " + t("launch.codex_saved_unchecked") + " " + settingsLink(),
    );
  });

  it("says a pin read from the fetched tip may not be what an unupdated branch has", async () => {
    saved = answer({ projectModel: "gpt-6-luna", projectAsFetched: true });
    expect((await show("", "")).text).toContain(t("launch.codex_project_as_fetched"));
    // The fetched tip may have dropped the pin, leaving nothing else to say.
    setSettings({ codexRememberDefaults: false });
    saved = answer({ projectAsFetched: true });
    expect((await show("", "")).text).toBe(t("launch.codex_project_as_fetched") + " " + settingsLink());
  });

  it("does not take a location's held answer for current when the dialog comes back to it", async () => {
    await show("", "", { repo: "app" });
    const g = deferred();
    gate = g.p;
    await show("", "", { repo: "app", subdir: "pkg" });
    expect((await show("", "", { repo: "app" })).text).toBe("");
    gate = null;
    g.open();
  });

  it("asks again for another location, and shows nothing of the last one meanwhile", async () => {
    await show("", "", { repo: "app", subdir: "pkg", worktree: { ref: "release/1", existing: true } });
    expect(api).toHaveBeenLastCalledWith("api/codex/launch-defaults?repo=app&subdir=pkg&worktree=1&ref=release%2F1&existing=1");
    const g = deferred();
    gate = g.p;
    saved = answer({ model: "gpt-6.2-sol", effort: "" });
    expect((await show("", "", { space: "s-abc" })).text).toBe("");
    expect(api).toHaveBeenLastCalledWith("api/codex/launch-defaults?space=s-abc");
    gate = null;
    g.open();
    await flush();
    expect(read().text).toContain("gpt-6.2-sol");
    await show("", "", {});
    expect(api).toHaveBeenLastCalledWith("api/codex/launch-defaults");
  });
});
