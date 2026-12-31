// The deployment's provided route (ADR 0129 Q2): the dialog takes its model from the source's list,
// shows what is left of the budget, and sends both.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

// The profile list, held back by the test that needs it still loading.
const ssm = vi.hoisted(() => ({ profiles: Promise.resolve([] as unknown[]) }));

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  getTenant: () => "",
  getUser: () => "",
  api: async (url: string) => (url.includes("api/ssm/profiles") ? ssm.profiles : url.includes("api/me/ui-state") || url.includes("api/env/ui-prefs") ? {} : { branches: [] }),
  repoPromptTemplates: async () => ({ groups: [] }),
  errText: (e: { message?: string }) => e?.message ?? "",
  errDetail: (e: { message?: string }) => e?.message ?? "",
  isTransientErr: () => false,
}));

const { LaunchModal } = await import("./LaunchModal.tsx");
const { getSettings, setSettings, cancelPrefsTimersForTest } = await import("../../lib/settings.ts");
const { itHoldsPrefsSaves } = await import("../../test/prefsSavesHeld.ts");
const { rememberBedrockModel } = await import("./bedrockProfiles.ts");
const { fmtDateTime } = await import("../../lib/intl.ts");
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
  // No debounced save in this file: the stand-in reads the preferences back empty, so a save that a
  // slow run lets through removes the default the test has just set.
  cancelPrefsTimersForTest();
  localStorage.clear();
  globalThis.indexedDB = new IDBFactory();
  resetAttachDraftDB();
  onLaunch.mockClear();
  ssm.profiles = Promise.resolve([]);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

const render = async (k: LiveKindAccess = claude, kinds: string[] = ["claude"], claudeExpired = false, restricted = false) => {
  await act(async () =>
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <LaunchModal repo="app" branch="main" kinds={kinds} claudeExpired={claudeExpired} access={{ kinds: new Map([["claude", k], ["codex", { kind: "codex", fixedRoutes: ["codex-login"] }]]), noRoute: false, allOff: false, restricted }} onClose={() => {}} onLaunch={onLaunch} />
        </ConfirmProvider>
      </ToastProvider>,
    ),
  );
  await turns(3);
};

const open = async (k: LiveKindAccess = claude) => {
  await render(k);
  // The route picker sits behind the strip's route chip.
  if (!selectWith("bedrock-deployment")) {
    const chip = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Default"))!;
    await act(async () => chip.click());
  }
  await select(selectWith("bedrock-deployment"), "bedrock-deployment");
  await turns(2);
};

// Haiku's smallest reservation fits in $1.25, Sonnet's does not.
const withMins = (remainingMicro: number): LiveKindAccess => ({
  ...claude,
  providedRoutes: [{ ...claude.providedRoutes![0]!, remainingMicro, reservations: [{ model: HAIKU, minMicro: 1_000_000 }, { model: SONNET, minMicro: 6_600_000 }] }],
});

const usedUp: LiveKindAccess = {
  kind: "claude",
  routes: ["anthropic-subscription"],
  usableRoutes: ["anthropic-subscription"],
  providedRoutes: [{ route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true }],
};

const withSavedRoute = async (run: () => Promise<void>) => {
  const before = getSettings().agentLaunchDefaults;
  setSettings({ agentLaunchDefaults: { ...before, claude: { ...before.claude, route: { route: "bedrock-deployment" } } } });
  try {
    await run();
  } finally {
    setSettings({ agentLaunchDefaults: before });
  }
};

const press = async () => {
  await act(async () => launchBtn().click());
  await turns(2);
};

itHoldsPrefsSaves(await import("../../lib/settings.ts"));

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

  it("does not let an unaffordable model be picked, and says what it needs", async () => {
    // The one remembered from the last launch no longer fits.
    rememberBedrockModel("bedrock-deployment", SONNET);
    await open(withMins(1_250_000));
    const models = selectWith(HAIKU);
    const sonnet = [...models.options].find((o) => o.value === SONNET)!;
    expect(sonnet.disabled).toBe(true);
    expect(sonnet.textContent).toContain("$6.60");
    expect(models.value).toBe(HAIKU);
    await press();
    expect(onLaunch.mock.calls[0]?.[0]).toMatchObject({ route: "bedrock-deployment", model: HAIKU });
  });

  it("does not launch on the route when no model fits", async () => {
    await open(withMins(500_000));
    expect(launchBtn().disabled).toBe(true);
    expect(document.querySelector(".run-strip-why")?.textContent).toContain("Every model needs more");
    expect(selectWith(HAIKU).value).toBe("");
    await press();
    expect(onLaunch).not.toHaveBeenCalled();
  });

  it("lists a used-up route disabled with its reset time, and never sends it", async () => {
    await render(usedUp);
    const opt = [...selectWith("bedrock-deployment").options].find((o) => o.value === "bedrock-deployment")!;
    expect(opt.disabled).toBe(true);
    expect(opt.textContent).toContain("used up");
    expect(opt.textContent).toContain(fmtDateTime(new Date("2027-01-01T00:00:00Z")));
    await press();
    expect(onLaunch.mock.calls[0]?.[0].route).toBeUndefined();
  });

  it("waits rather than falling back when the picked route is used up under the open dialog", async () => {
    await open();
    await render(usedUp);
    expect(launchBtn().disabled).toBe(true);
    expect(document.querySelector(".run-strip-why")?.textContent).toContain("used up this month's budget");
    await press();
    expect(onLaunch).not.toHaveBeenCalled();
    await select(selectWith("bedrock-deployment"), "");
    await press();
    expect(onLaunch.mock.calls[0]?.[0].route).toBeUndefined();
  });

  const routeValues = () => [...selectWith("bedrock-deployment").options].map((o) => o.value);

  it("waits for a named route when the saved default is used up, and sends it", async () => {
    await withSavedRoute(async () => {
      await render(usedUp);
      expect(document.querySelector(".run-strip-why")?.textContent).toContain("used up this month's budget");
      expect(launchBtn().disabled).toBe(true);
      await press();
      expect(onLaunch).not.toHaveBeenCalled();
      // No "Default" here: it sends no route, and the Agent would put the saved one back.
      expect(routeValues()).not.toContain("");
      await select(selectWith("bedrock-deployment"), "anthropic-subscription");
      await press();
      expect(onLaunch.mock.calls[0]?.[0].route).toBe("anthropic-subscription");
    });
  });

  it("holds again when the route named instead loses its key", async () => {
    const withKey = (usableRoutes: string[]): LiveKindAccess => ({ ...usedUp, routes: ["anthropic-subscription", "anthropic-api"], usableRoutes });
    await withSavedRoute(async () => {
      await render(withKey(["anthropic-subscription", "anthropic-api"]));
      await select(selectWith("bedrock-deployment"), "anthropic-api");
      expect(launchBtn().disabled).toBe(false);
      await render(withKey(["anthropic-subscription"]));
      expect(launchBtn().disabled).toBe(true);
      expect(document.querySelector(".run-strip-why")?.textContent).toContain("used up this month's budget");
      await press();
      expect(onLaunch).not.toHaveBeenCalled();
      await select(selectWith("bedrock-deployment"), "anthropic-subscription");
      await press();
      expect(onLaunch.mock.calls[0]?.[0].route).toBe("anthropic-subscription");
    });
  });

  it("holds a \"Default\" picked before the saved default ran out", async () => {
    await withSavedRoute(async () => {
      await render(claude);
      await select(selectWith("bedrock-deployment"), "");
      await render(usedUp);
      expect(launchBtn().disabled).toBe(true);
      expect(routeValues()).not.toContain("");
    });
  });

  // A saved default whose key is gone, with no restriction and under one (sessionx applyDefaultRoute
  // fills it in and refuses the create only under one).
  const keyGone: LiveKindAccess = { kind: "claude", routes: ["anthropic-subscription", "anthropic-api"], usableRoutes: ["anthropic-subscription"] };
  const withSavedApiKey = async (run: () => Promise<void>) => {
    const before = getSettings().agentLaunchDefaults;
    setSettings({ agentLaunchDefaults: { ...before, claude: { ...before.claude, route: { route: "anthropic-api" } } } });
    try {
      await run();
    } finally {
      setSettings({ agentLaunchDefaults: before });
    }
  };
  const why = () => document.querySelector(".run-strip-why")?.textContent;
  // The strip is closed until its route chip is pressed; the picker is then the one with the routes.
  const picker = () => selectWith("anthropic-subscription");

  it("keeps \"Default\" over an unusable saved default with no restriction", async () => {
    await withSavedApiKey(async () => {
      await render(keyGone);
      expect([...picker().options].map((o) => o.value)).toContain("");
      await press();
      expect(onLaunch.mock.calls[0]?.[0].route).toBeUndefined();
    });
  });

  it("offers no \"Default\" over an unusable saved default under a restriction, and sends the named route", async () => {
    await withSavedApiKey(async () => {
      await render(keyGone, ["claude"], false, true);
      expect([...picker().options].filter((o) => !o.disabled).map((o) => o.value)).toEqual(["anthropic-subscription"]);
      expect(picker().value).toBe("");
      expect(launchBtn().disabled).toBe(true);
      expect(why()).toContain("Choose a route for this launch");
      await press();
      expect(onLaunch).not.toHaveBeenCalled();
      await select(picker(), "anthropic-subscription");
      await press();
      expect(onLaunch.mock.calls[0]?.[0].route).toBe("anthropic-subscription");
    });
  });

  it("points to Settings when the restriction leaves no route to name", async () => {
    await withSavedApiKey(async () => {
      await render({ ...keyGone, usableRoutes: [] }, ["claude"], false, true);
      expect(launchBtn().disabled).toBe(true);
      expect(why()).toContain("Change it in Settings");
      await press();
      expect(onLaunch).not.toHaveBeenCalled();
    });
  });

  it("holds a \"Default\" picked by hand while the saved Bedrock default's profiles are still loading", async () => {
    let answer!: (profiles: unknown[]) => void;
    ssm.profiles = new Promise((r) => (answer = r));
    const before = getSettings().agentLaunchDefaults;
    setSettings({ agentLaunchDefaults: { ...before, claude: { ...before.claude, route: { route: "bedrock", connection: "gone@" } } } });
    try {
      await render({ kind: "claude", routes: ["anthropic-subscription", "bedrock"], usableRoutes: ["anthropic-subscription", "bedrock"] }, ["claude"], false, true);
      await select(picker(), "anthropic-subscription");
      expect(launchBtn().disabled).toBe(false);
      await select(picker(), "");
      expect(launchBtn().disabled).toBe(true);
      await press();
      expect(onLaunch).not.toHaveBeenCalled();
      // The list arrives without the saved profile.
      await act(async () => answer([]));
      await turns(2);
      expect([...picker().options].filter((o) => !o.disabled).map((o) => o.value)).toEqual(["anthropic-subscription"]);
      expect(launchBtn().disabled).toBe(true);
    } finally {
      setSettings({ agentLaunchDefaults: before });
    }
  });

  it("says to change a used-up saved default when only a fixed route is left", async () => {
    await withSavedRoute(async () => {
      await render({ ...usedUp, routes: [], fixedRoutes: ["anthropic-subscription"] }, ["claude"], false, true);
      expect(launchBtn().disabled).toBe(true);
      expect(why()).toContain("used up this month's budget");
      expect(why()).toContain("Change it in Settings");
    });
  });

  it("keeps \"Default\" under a restriction while the saved default is usable", async () => {
    await withSavedApiKey(async () => {
      await render({ ...keyGone, usableRoutes: ["anthropic-subscription", "anthropic-api"] }, ["claude"], false, true);
      expect([...picker().options].map((o) => o.value)).toContain("");
      expect(launchBtn().disabled).toBe(false);
    });
  });

  // The caller drops claude from the offered kinds once nothing of it can run.
  const claudeGone: LiveKindAccess = { ...usedUp, usableRoutes: [] };

  it.each([
    ["picked", false],
    ["saved default", true],
  ])("keeps the harness when its %s route is used up and it stops being offered", async (_, saved) => {
    const run = async () => {
      if (saved) await render(claude, ["claude", "codex"]);
      else {
        await render(claude, ["claude", "codex"]);
        await select(selectWith("bedrock-deployment"), "bedrock-deployment");
      }
      await render(claudeGone, ["codex"]);
      expect(launchBtn().textContent).toContain("Claude Code");
      expect(launchBtn().disabled).toBe(true);
      expect(document.querySelector(".run-strip-why")?.textContent).toContain("used up this month's budget");
      await press();
      expect(onLaunch).not.toHaveBeenCalled();
      // The member can still change the harness.
      const codex = [...document.querySelectorAll<HTMLButtonElement>(".run-strip-panel button")].find((b) => b.textContent?.includes("Codex"))!;
      await act(async () => codex.click());
      await turns(2);
      await press();
      expect(onLaunch.mock.calls[0]?.[0].kind).toBe("codex");
    };
    if (saved) await withSavedRoute(run);
    else await run();
  });

  it("does not ask for a new subscription login while the used-up warning is up", async () => {
    await render(claude, ["claude"], true);
    await select(selectWith("bedrock-deployment"), "bedrock-deployment");
    await render(usedUp, ["claude"], true);
    expect(document.body.textContent).not.toContain("login has expired");
    await select(selectWith("bedrock-deployment"), "anthropic-subscription");
    expect(document.body.textContent).toContain("login has expired");
  });

  it("explains a harness that has nothing but the used-up route", async () => {
    await render({ ...usedUp, routes: [], usableRoutes: [] }, []);
    expect(document.querySelector(".launch-used-up-kind")?.textContent).toContain("Claude Code");
    // Not "authenticate one": the reason is the budget.
    expect(document.querySelector(".launch-noagents")).toBeNull();
    // Reachable now, and still unable to start anything.
    expect(launchBtn().disabled).toBe(true);
    await press();
    expect(onLaunch).not.toHaveBeenCalled();
  });
});
