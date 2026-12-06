// A submit that lands between the render that shows the catalogue and the effect that seeds the
// member's default route must not launch on no route: the gate holds until the seed has applied.
// Its own file because the test drives React outside act() to keep that window open.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Mock } from "vitest";
import { act } from "react";
import type { MutableRefObject } from "react";
import { createRoot, type Root } from "react-dom/client";

// The server copy of the prefs agrees with the fixture: a settings re-read in a slow run (the form
// retries it) must not bring back a copy without the saved default and take the route away.
const serverPrefs = { agentLaunchDefaults: { claude: { route: { route: "anthropic-api" } } } };
const apiMock = vi.fn(async (url: string) => {
  if (url.includes("api/env/ui-prefs")) return serverPrefs;
  if (url.includes("api/ssm/profiles")) return [];
  if (url.includes("api/me/ui-state")) return {};
  return { branches: [] };
});

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  getTenant: () => "",
  getUser: () => "",
  api: (...a: unknown[]) => apiMock(...(a as [string])),
  repoPromptTemplates: async () => ({ groups: [] }),
  errText: (e: { message?: string }) => e?.message ?? "",
  errDetail: (e: { message?: string }) => e?.message ?? "",
  isTransientErr: () => false,
}));

const { LaunchModal } = await import("./LaunchModal.tsx");
const { resetAttachDraftDB } = await import("../../lib/attachDraft.ts");
const { getSettings, setSettings } = await import("../../lib/settings.ts");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
import type { LaunchAccess, LaunchOpts, LaunchResult } from "./LaunchModal.tsx";
import type { LiveKindAccess } from "../../agents/launchAccess.ts";

type Launch = (o: LaunchOpts) => Promise<LaunchResult>;

let root: Root | null = null;
let host: HTMLDivElement;
let onLaunch: Mock<Launch>;

const access = (kinds: LiveKindAccess[] | null): LaunchAccess => ({
  kinds: kinds ? new Map(kinds.map((k) => [k.kind, k])) : null,
  noRoute: false,
  allOff: false,
});

const launchBtn = () => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Start in a worktree"));
// submitRef is a form prop the Start hub's space form sets; LaunchModal passes every prop on to its
// form, so the test hands it over the same way.
const tree = (a: LaunchAccess, submitRef?: MutableRefObject<(() => void) | null>) => (
  <ToastProvider>
    <ConfirmProvider>
      <LaunchModal repo="app" branch="main" kinds={["claude"]} access={a} {...({ submitRef } as object)} onClose={() => {}} onLaunch={onLaunch} />
    </ConfirmProvider>
  </ToastProvider>
);
const turns = async (n: number) => {
  for (let i = 0; i < n; i++) await new Promise((r) => setTimeout(r, 10));
};

beforeEach(() => {
  localStorage.clear();
  localStorage.setItem("af.launch-open.details", "1");
  globalThis.indexedDB = new IDBFactory();
  resetAttachDraftDB();
  setSettings({ agentLaunchDefaults: { ...getSettings().agentLaunchDefaults, claude: { ...getSettings().agentLaunchDefaults.claude, route: { route: "anthropic-api" } } } });
  onLaunch = vi.fn<Launch>(async () => ({ ok: true }));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  setSettings({ agentLaunchDefaults: { ...getSettings().agentLaunchDefaults, claude: { ...getSettings().agentLaunchDefaults.claude, route: undefined } } });
});

describe("default route seeding", () => {
  it("holds a submit made right after the catalogue arrives until the default route is applied", async () => {
    // The dialog is open before the catalogue is known.
    await act(async () => root!.render(tree(access(null))));
    await turns(3);
    expect(launchBtn()!.disabled).toBe(true);

    // The catalogue arrives outside act(), so the commit and the effect that seeds the route are
    // separate tasks. A click in the observer's microtask is the one that lands in between: on the
    // first commit where the button is enabled.
    const env = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
    const prev = env.IS_REACT_ACT_ENVIRONMENT;
    env.IS_REACT_ACT_ENVIRONMENT = false;
    let clicks = 0;
    const watch = new MutationObserver(() => {
      const b = launchBtn();
      if (b && !b.disabled && clicks === 0) {
        clicks++;
        b.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      }
    });
    watch.observe(document.body, { subtree: true, attributes: true, childList: true });
    try {
      root!.render(tree(access([{ kind: "claude", routes: ["anthropic-api", "anthropic-subscription"], usableRoutes: ["anthropic-api", "anthropic-subscription"] }])));
      await turns(10);
    } finally {
      watch.disconnect();
      env.IS_REACT_ACT_ENVIRONMENT = prev;
    }

    // The first commit where the button was enabled launched on the default route, once: the wait
    // ended, and nothing launched on no route.
    expect(clicks).toBe(1);
    for (const [o] of onLaunch.mock.calls) expect(o.route).toBe("anthropic-api");
    expect(onLaunch).toHaveBeenCalledTimes(1);
  });

  it("keeps a composer's send key from running the previous render's open gate", async () => {
    // Only the subscription is usable at first, so the API-key default is set aside and the
    // dialog may launch on no route; the key then becomes usable and the default is pending.
    const submitRef: MutableRefObject<(() => void) | null> = { current: null };
    const kind = (usable: string[]) => access([{ kind: "claude", routes: ["anthropic-api", "anthropic-subscription"], usableRoutes: usable }]);
    await act(async () => root!.render(tree(kind(["anthropic-subscription"]), submitRef)));
    await turns(3);
    expect(launchBtn()!.disabled).toBe(false);

    const env = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
    const prev = env.IS_REACT_ACT_ENVIRONMENT;
    env.IS_REACT_ACT_ENVIRONMENT = false;
    let pressed = 0;
    const watch = new MutationObserver(() => {
      // The commit that closes the gate: press the send key before any passive effect runs.
      if (launchBtn()?.disabled && pressed === 0) {
        pressed++;
        submitRef.current?.();
      }
    });
    watch.observe(document.body, { subtree: true, attributes: true, childList: true });
    try {
      root!.render(tree(kind(["anthropic-api", "anthropic-subscription"]), submitRef));
      await turns(10);
    } finally {
      watch.disconnect();
      env.IS_REACT_ACT_ENVIRONMENT = prev;
    }

    expect(pressed).toBe(1);
    expect(onLaunch).not.toHaveBeenCalled();
    // Once the default is applied the same key launches on it.
    await act(async () => submitRef.current?.());
    await turns(3);
    expect(onLaunch).toHaveBeenCalledTimes(1);
    expect(onLaunch.mock.calls[0][0].route).toBe("anthropic-api");
  });
});
