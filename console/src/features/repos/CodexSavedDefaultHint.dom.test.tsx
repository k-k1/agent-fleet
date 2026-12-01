// The launch dialog's line for a Codex launch left on Default. Damage: with no model in
// the launch, Codex takes the model and reasoning level a Terminal model picker saved in its user
// config, and the member learns it only from the first reply. The line must name what applies,
// say nothing once a choice in the dialog or the "remember" setting overrides it, and warn about a
// saved model that is excluded, unlisted or retiring without guessing from an unsettled catalog.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let saved: unknown = { model: "", effort: "" };
let models: unknown[] = [];
const api = vi.fn(async (path: string) => {
  if (path.startsWith("api/codex/launch-defaults")) {
    if (saved instanceof Error) throw saved;
    return saved;
  }
  if (path.startsWith("api/agents/codex/models")) return { models };
  throw new Error("unexpected " + path);
});
vi.mock("../../core/api/client.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, api: (path: string) => api(path) };
});

const { CodexSavedDefaultHint } = await import("./CodexSavedDefaultHint.tsx");
const { t } = await import("../../lib/i18n/index.ts");
const { setSettings } = await import("../../lib/settings.ts");

let root: Root;
let host: HTMLDivElement;
// Each case asks under its own hidden list, so the module's per-question catalog cache never
// answers one case with another's models.
let question = 0;

const SOL = { id: "gpt-6.2-sol", label: "gpt-6.2-sol" };
const LUNA = { id: "gpt-5.6-luna", label: "gpt-5.6-luna" };

async function show(model: string, effort: string, hidden: string[] = []) {
  question++;
  setSettings({ hiddenModels: { codex: [...hidden, `@test-${question}`] } });
  await act(async () =>
    root.render(<CodexSavedDefaultHint kind="codex" model={model} effort={effort} />),
  );
  for (let i = 0; i < 4; i++) await act(async () => await Promise.resolve());
  const hint = host.querySelector(".ui-field-hint");
  return { text: hint?.textContent || "", warn: !!hint?.classList.contains("ui-field-hint--warn") };
}

const settingsLink = () => t("launch.codex_saved_settings");

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  setSettings({ codexRememberDefaults: true });
  models = [SOL, LUNA];
  saved = { model: "gpt-5.6-luna", effort: "high" };
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("CodexSavedDefaultHint", () => {
  it("names the saved model and reasoning level a Default launch inherits", async () => {
    expect(await show("", "")).toEqual({
      text:
        t("launch.codex_saved_model_effort", { model: "gpt-5.6-luna", effort: "high" }) +
        " " +
        settingsLink(),
      warn: false,
    });
  });

  it("drops the saved reasoning level when the launch sends one", async () => {
    expect((await show("", "low")).text).toBe(
      t("launch.codex_saved_model", { model: "gpt-5.6-luna" }) + " " + settingsLink(),
    );
  });

  it("names a saved reasoning level alone when no model is saved", async () => {
    saved = { model: "", effort: "high" };
    expect(await show("", "")).toEqual({
      text: t("launch.codex_saved_effort", { effort: "high" }) + " " + settingsLink(),
      warn: false,
    });
  });

  it.each([
    ["an explicit model", () => show("gpt-6.2-sol", "")],
    ["nothing saved", () => ((saved = { model: "", effort: "" }), show("", ""))],
    ["an unreadable config", () => ((saved = new Error("http_500")), show("", ""))],
    [
      "remembering switched off in this tab",
      () => (setSettings({ codexRememberDefaults: false }), show("", "")),
    ],
  ])("stays silent for %s", async (_name, run) => {
    expect((await run()).text).toBe("");
  });

  it("warns when the saved model is not in the settled catalog", async () => {
    saved = { model: "gpt-0-gone", effort: "" };
    expect(await show("", "")).toEqual({
      text:
        t("launch.codex_saved_model", { model: "gpt-0-gone" }) +
        " " +
        t("launch.codex_saved_unlisted") +
        " " +
        settingsLink(),
      warn: true,
    });
  });

  it("does not call a model unlisted when the catalog came back empty", async () => {
    models = [];
    expect((await show("", "")).warn).toBe(false);
  });

  it("warns when the saved model is excluded in Settings", async () => {
    const r = await show("", "", ["gpt-5.6-luna"]);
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
