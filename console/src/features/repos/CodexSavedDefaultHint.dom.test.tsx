// The launch dialog's line for a Codex launch left on Default. Damage: with no model in the launch,
// Codex takes the model and reasoning level a Terminal model picker saved in its user config, and
// the member learns it only from the first reply. The line must name what is saved, say nothing
// once a choice in the dialog or the "remember" setting (this tab's and the Agent's) overrides it,
// never show an answer to an earlier question while a newer one is pending, and warn about a saved
// model excluded in Settings, which a Default launch still runs. A project's pin for the launch
// location wins over the saved value, and where the Agent cannot resolve it the line says so. A
// catalog verdict (not listed, retiring) is shown only from the checked answer that also carries
// the value it judged, and nothing is said without one.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, useLayoutEffect } from "react";
import { createRoot, type Root } from "react-dom/client";

let saved: unknown;
// What the check=1 read answers; undefined answers like the plain read.
let checkedSaved: unknown;
// Gates the next launch-defaults reads wait on, for the pending-answer cases.
let gate: Promise<void> | null = null;
let checkGate: Promise<void> | null = null;
const api = vi.fn(async (path: string) => {
  if (path.startsWith("api/codex/launch-defaults")) {
    const check = /[?&]check=1/.test(path);
    if (gate) await gate;
    if (check && checkGate) await checkGate;
    const body = check && checkedSaved !== undefined ? checkedSaved : saved;
    if (body instanceof Error) throw body;
    return body;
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
  checkedSaved = undefined;
  gate = null;
  checkGate = null;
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
    expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?repo=app&subdir=pkg&worktree=1&ref=release%2F1&existing=1");
    expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?repo=app&subdir=pkg&worktree=1&ref=release%2F1&existing=1&check=1");
    const g = deferred();
    gate = g.p;
    saved = answer({ model: "gpt-6.2-sol", effort: "" });
    expect((await show("", "", { space: "s-abc" })).text).toBe("");
    expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?space=s-abc");
    gate = null;
    g.open();
    await flush();
    expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?space=s-abc&check=1");
    expect(read().text).toContain("gpt-6.2-sol");
    await show("", "", {});
    expect(api).toHaveBeenCalledWith("api/codex/launch-defaults");
    expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?check=1");
  });

  it("says a new space, which a repository above it can pin a model for", async () => {
    await show("", "", { newSpace: true });
    expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?new_space=1");
    expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?new_space=1&check=1");
  });

  it("names the new branch once its typing settles, so the folder's trust is judged", async () => {
    vi.useFakeTimers();
    try {
      const at = (branch: string) => ({ repo: "app", worktree: { ref: "main", existing: false, branch } });
      await show("", "", at(""));
      expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?repo=app&worktree=1&ref=main");
      expect(read().text).toContain("gpt-5.6-luna");
      api.mockClear();
      // The shown answer is about the old name's folder from the first key on.
      expect((await show("", "", at("feature/"))).text).toBe("");
      await show("", "", at("feature/x"));
      expect(api).not.toHaveBeenCalled();
      await act(async () => vi.advanceTimersByTime(300));
      await flush();
      expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?repo=app&worktree=1&ref=main&branch=feature%2Fx");
      expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?repo=app&worktree=1&ref=main&branch=feature%2Fx&check=1");
      // An existing branch is named by ref alone, and is shown without waiting for the typed name.
      expect((await show("", "", { repo: "app", worktree: { ref: "work", existing: true, branch: "" } })).text).toContain("gpt-5.6-luna");
      expect(api).toHaveBeenCalledWith("api/codex/launch-defaults?repo=app&worktree=1&ref=work&existing=1");
    } finally {
      vi.useRealTimers();
    }
  });

  const unlisted = { listed: false, retiring: false };
  const retiring = { listed: true, retiring: true };
  const fine = { listed: true, retiring: false };

  it.each([
    ["not listed", unlisted, "launch.codex_saved_unlisted"],
    ["retiring", retiring, "launch.codex_saved_retiring"],
    ["not listed and deprecated", { listed: false, retiring: true }, "launch.codex_saved_unlisted"],
  ] as const)("warns about a saved model the catalog check finds %s", async (_name, verdict, key) => {
    checkedSaved = answer({ modelCatalog: verdict });
    expect(await show("", "")).toEqual({ text: t("launch.codex_saved_model_effort", { model: "gpt-5.6-luna", effort: "high" }) + " " + t(key) + " " + settingsLink(), warn: true });
  });

  it("says nothing about the catalog for a listed model, a missing verdict or a failed check", async () => {
    checkedSaved = answer({ modelCatalog: fine });
    expect(await show("", "")).toEqual({ text: lunaLine(), warn: false });
    // An Agent without the check, or one whose catalog read failed, answers without a verdict.
    checkedSaved = answer();
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expect(read()).toEqual({ text: lunaLine(), warn: false });
    checkedSaved = new Error("timeout");
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expect(read()).toEqual({ text: lunaLine(), warn: false });
  });

  it("names the model first, then shows the checked answer's own value with its verdict", async () => {
    const g = deferred();
    checkGate = g.p;
    // Between the two reads a Terminal saved a newer pin; the verdict is about that one.
    checkedSaved = answer({ model: "gpt-6.2-sol", effort: "", modelCatalog: unlisted });
    expect(await show("", "")).toEqual({ text: lunaLine(), warn: false });
    g.open();
    await flush();
    expect(read()).toEqual({ text: t("launch.codex_saved_model", { model: "gpt-6.2-sol" }) + " " + t("launch.codex_saved_unlisted") + " " + settingsLink(), warn: true });
  });

  it("sends the checked read only after the plain answer lands, and only when a model is named", async () => {
    const g = deferred();
    gate = g.p;
    checkedSaved = answer({ modelCatalog: unlisted });
    await show("", "");
    const checks = () => api.mock.calls.filter(([p]) => p.includes("check=1")).length;
    // A checked read sent beside the plain one could read the files first and land last.
    expect(checks()).toBe(0);
    gate = null;
    g.open();
    await flush();
    expect(checks()).toBe(1);
    expect(read().text).toContain(t("launch.codex_saved_unlisted"));
    for (const plainAnswer of [answer({ model: "", projectModel: "" }), answer({ unknown: "project" }), { error: "read_failed" }]) {
      api.mockClear();
      saved = plainAnswer;
      await act(async () => window.dispatchEvent(new Event("focus")));
      await flush();
      expect(checks()).toBe(0);
    }
  });

  it("sends no checked read for a location the dialog has left, or once it is closed", async () => {
    const checks = () => api.mock.calls.filter(([p]) => p.includes("check=1"));
    const g = deferred();
    gate = g.p;
    await show("", "", { repo: "old" });
    gate = null;
    await show("", "", { repo: "new" });
    g.open();
    await flush();
    expect(checks().map(([p]) => p)).toEqual(["api/codex/launch-defaults?repo=new&check=1"]);

    api.mockClear();
    const h = deferred();
    gate = h.p;
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    await act(async () => root.unmount());
    root = createRoot(host);
    h.open();
    await flush();
    expect(checks()).toEqual([]);
  });

  // The old answer is opened from a layout effect of the next render: after its commit, before
  // React runs the old effect's cleanup, which outside act is a later task.
  it.each([
    ["moves to another location", true, ["api/codex/launch-defaults?repo=new&check=1"]],
    ["is closed", false, []],
  ] as const)("sends no checked read for a question left when the dialog %s, before the old effect is cleaned up", async (_name, stays, want) => {
    const checks = () => api.mock.calls.map(([p]) => p).filter((p) => p.includes("check=1"));
    const g = deferred();
    gate = g.p;
    await show("", "", { repo: "old" });
    gate = null;
    function OpenAtCommit() {
      useLayoutEffect(() => g.open(), []);
      return null;
    }
    const env = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
    env.IS_REACT_ACT_ENVIRONMENT = false;
    try {
      root.render(
        <>
          {stays && <CodexSavedDefaultHint kind="codex" model="" effort="" at={{ repo: "new" }} />}
          <OpenAtCommit />
        </>,
      );
      await new Promise((r) => setTimeout(r, 50));
    } finally {
      env.IS_REACT_ACT_ENVIRONMENT = true;
    }
    await flush();
    expect(checks()).toEqual(want);
  });

  it("judges the project's pin, not the saved value it overrides", async () => {
    checkedSaved = answer({ projectModel: "gpt-6-luna", projectEffort: "low", modelCatalog: unlisted, projectModelCatalog: fine });
    expect(await show("", "")).toEqual({ text: projectBoth(), warn: false });
    checkedSaved = answer({ projectModel: "gpt-6-luna", projectEffort: "low", modelCatalog: fine, projectModelCatalog: retiring });
    await act(async () => window.dispatchEvent(new Event("focus")));
    await flush();
    expect(read().text).toBe(t("launch.codex_project_model_effort", { model: "gpt-6-luna", effort: "low" }) + " " + t("launch.codex_saved_retiring") + " " + settingsLink());
  });

  it("drops a verdict with the value it judged: an explicit model or remembering off", async () => {
    checkedSaved = answer({ modelCatalog: unlisted });
    expect((await show("gpt-6.2-sol", "")).text).toBe("");
    setSettings({ codexRememberDefaults: false });
    expect((await show("", "")).text).toBe("");
  });

  it("puts an excluded-model warning beside a catalog one", async () => {
    setSettings({ hiddenModels: { codex: ["gpt-5.6-luna"] } });
    checkedSaved = answer({ modelCatalog: retiring });
    expect((await show("", "")).text).toBe(
      t("launch.codex_saved_model_effort", { model: "gpt-5.6-luna", effort: "high" }) + " " + t("launch.codex_saved_hidden") + " " + t("launch.codex_saved_retiring") + " " + settingsLink(),
    );
  });
});
