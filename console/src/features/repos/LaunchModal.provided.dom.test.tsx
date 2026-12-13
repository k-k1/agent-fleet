// The deployment's provided route (ADR 0129 Q2): the dialog takes its model from the source's list,
// shows what is left of the budget, and sends both.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  getTenant: () => "",
  getUser: () => "",
  api: async (url: string) => (url.includes("api/ssm/profiles") ? [] : url.includes("api/me/ui-state") || url.includes("api/env/ui-prefs") ? {} : { branches: [] }),
  repoPromptTemplates: async () => ({ groups: [] }),
  errText: (e: { message?: string }) => e?.message ?? "",
  errDetail: (e: { message?: string }) => e?.message ?? "",
  isTransientErr: () => false,
}));

const { LaunchModal } = await import("./LaunchModal.tsx");
const { resetAttachDraftDB } = await import("../../lib/attachDraft.ts");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
import type { LaunchOpts, LaunchResult } from "./LaunchModal.tsx";
import type { LiveKindAccess } from "../../agents/launchAccess.ts";

const HAIKU = "jp.anthropic.claude-haiku-4-5-20251001-v1:0"; // model-id-lint:allow a fixture id
const SONNET = "jp.anthropic.claude-sonnet-4-5-20250929-v1:0"; // model-id-lint:allow a fixture id

let root: Root | null = null;
let host: HTMLDivElement;
const onLaunch = vi.fn<(o: LaunchOpts) => Promise<LaunchResult>>(async () => ({ ok: true }));

const claude: LiveKindAccess = {
  kind: "claude",
  routes: ["anthropic-subscription", "bedrock-deployment"],
  usableRoutes: ["anthropic-subscription", "bedrock-deployment"],
  providedRoutes: [{ route: "bedrock-deployment", models: [HAIKU, SONNET], remainingMicro: 1_250_000, reset: "2027-01-01T00:00:00Z" }],
};

const turns = async (n: number) => {
  for (let i = 0; i < n; i++) await act(async () => new Promise((r) => setTimeout(r, 10)));
};
const select = async (el: HTMLSelectElement, value: string) => {
  await act(async () => {
    el.value = value;
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
};
const selectWith = (value: string) => [...document.querySelectorAll("select")].find((s) => [...s.options].some((o) => o.value === value))!;
const launchBtn = () => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Start in a worktree"))!;

beforeEach(() => {
  localStorage.clear();
  globalThis.indexedDB = new IDBFactory();
  resetAttachDraftDB();
  onLaunch.mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

const open = async () => {
  await act(async () =>
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <LaunchModal repo="app" branch="main" kinds={["claude"]} access={{ kinds: new Map([["claude", claude]]), noRoute: false, allOff: false }} onClose={() => {}} onLaunch={onLaunch} />
        </ConfirmProvider>
      </ToastProvider>,
    ),
  );
  await turns(3);
  // The route picker sits behind the strip's route chip.
  if (!selectWith("bedrock-deployment")) {
    const chip = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Default"))!;
    await act(async () => chip.click());
  }
  await select(selectWith("bedrock-deployment"), "bedrock-deployment");
  await turns(2);
};

describe("the deployment's provided route", () => {
  it("offers only the source's models, shows the budget left and sends the picked model", async () => {
    await open();
    expect(document.querySelector(".launch-provided-budget")?.textContent).toContain("$1.25");
    const models = selectWith(HAIKU);
    expect([...models.options].map((o) => o.value)).toEqual([HAIKU, SONNET]);
    await select(models, SONNET);
    await act(async () => launchBtn().click());
    await turns(2);
    expect(onLaunch.mock.calls[0]?.[0]).toMatchObject({ route: "bedrock-deployment", model: SONNET });
  });

  it("starts from the first listed model", async () => {
    await open();
    await act(async () => launchBtn().click());
    await turns(2);
    expect(onLaunch.mock.calls[0]?.[0]).toMatchObject({ route: "bedrock-deployment", model: HAIKU });
  });
});
