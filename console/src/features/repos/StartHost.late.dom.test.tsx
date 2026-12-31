// Work started in the Start hub that answers after the hub was opened again, or after a tenant or
// account switch (#7463): a clone, a new folder, a launch and an SSM login each leave what is on
// screen now alone.
import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useTenantStore } from "../../core/store/tenant.ts";
import { t } from "../../lib/i18n/index.ts";

const openSessionTerminal = vi.fn();
vi.mock("../sessions/open.ts", () => ({ openSessionChat: vi.fn(), openSessionTerminal: (...a: unknown[]) => openSessionTerminal(...a) }));
vi.mock("./useRepoRail.ts", () => ({
  useRepoRailContext: () => ({ access: { kinds: { get: (k: string) => ({ kind: k }), has: () => true }, noRoute: false, allOff: false, refresh: () => {} }, launchKinds: ["claude"], connsSettling: false, claudeExpired: false }),
}));
vi.mock("../mirror/HandoffProposal.tsx", () => ({ markHandoffLaunched: vi.fn() }));

const ws = vi.hoisted(() => ({ tenant: "" }));
const apiGet = vi.fn(async (_path: string): Promise<unknown> => []);
const apiPost = vi.fn(async (..._a: unknown[]): Promise<unknown> => ({}));
vi.mock("../../core/api/client.ts", () => ({
  getTenant: () => ws.tenant,
  getUser: () => "",
  api: (path: string) => apiGet(path),
  apiJSON: (...a: unknown[]) => apiPost(...a),
  pasteImage: vi.fn(),
  repoPromptTemplates: vi.fn(async () => ({ groups: [] })),
  repoSkills: vi.fn(async () => ({ skills: [] })),
  isTransientErr: () => false,
  errText: (e: { message?: string }) => e?.message || "",
  errDetail: (e: { message?: string }) => e?.message || "",
}));
const stashStoredDraft = vi.fn(async (..._a: unknown[]): Promise<unknown> => ({ ok: true }));
vi.mock("../memo/launchStash.ts", () => ({
  stashStoredDraft: (...a: unknown[]) => stashStoredDraft(...a),
  toastDraftStash: () => {},
  fetchMemoAttachments: async () => [],
  stashLaunchDraft: async () => ({ ok: true }),
}));

// The login dialog as a real Modal with two buttons. Ready answers with the handler of the FIRST
// render for the name shown, as the real one's poll does for onReady. A cancel (the button, Escape, back) waits for
// `cancelling`, as the real one does for the delete of its session.
let cancelling: Promise<unknown> | null = null;
vi.mock("../sessions/SsmLoginModal.tsx", async () => {
  const { useRef } = await import("react");
  const { Modal } = await import("../../ui/Modal.tsx");
  return {
    SsmLoginModal: ({ name, onReady, onCancel }: { name: string; onReady: (n: string) => void; onCancel: () => void }) => {
      const ready = useRef({ name, onReady });
      if (ready.current.name !== name) ready.current = { name, onReady };
      const cancel = () => (cancelling ? void cancelling.then(onCancel) : onCancel());
      return (
        <Modal onClose={cancel}>
          <div className="ui-modal-body" data-testid="ssm-login" data-name={name}>
            <button type="button" data-testid="ssm-ready" onClick={() => ready.current.onReady(name)} />
            <button type="button" data-testid="ssm-cancel" onClick={cancel} />
          </div>
        </Modal>
      );
    },
  };
});
vi.mock("./CloneForm.tsx", () => ({
  CloneForm: ({ onChange }: { onChange: (s: { cloneUrl: string; branch: string }) => void }) => (
    <button type="button" data-testid="clone-url" onClick={() => onChange({ cloneUrl: "https://git.example/team/fresh.git", branch: "" })} />
  ),
}));
const cloneRepo = vi.fn();
const initRepo = vi.fn();
vi.mock("./clone.ts", () => ({ cloneRepo: (...a: unknown[]) => cloneRepo(...a), svnCheckout: vi.fn(), initRepo: (...a: unknown[]) => initRepo(...a) }));

const { StartHost } = await import("./StartHost.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useLaunchSeed, useLaunchTarget, useReposStore } = await import("./store.ts");
const { useUIStateStore } = await import("../../core/store/uiState.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { writeFoldValue } = await import("../../lib/foldStore.ts");
const { getSettings, setSettings } = await import("../../lib/settings.ts");
const { useSpacesStore } = await import("../spaces/store.ts");

let root: Root | null = null;
let host: HTMLDivElement;

const settle = async () => {
  for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};
const click = async (el: Element | null | undefined) => {
  expect(el).toBeTruthy();
  await act(async () => {
    el!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  });
  await settle();
};
const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(label));
const byTest = (id: string) => document.querySelector(`[data-testid=${id}]`);
const hubBox = () => document.querySelector<HTMLTextAreaElement>("#start-draft-text");
const spaceGo = () => document.querySelector<HTMLButtonElement>(".start-space-actions button")!;
const openSec = () => document.querySelector(".start-sec--open .start-sec-label")?.textContent ?? null;
const createCalls = () => apiPost.mock.calls.filter((c) => c[0] === "api/sessions");
const peel: Record<"Escape" | "back", () => boolean> = {
  Escape: () => document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })),
  back: () => window.dispatchEvent(new PopStateEvent("popstate", { state: null })),
};
// useBackClose swallows one popstate per history.back() of its own (module scope), and jsdom
// delivers fewer than were asked for when a whole stack unmounts. Spent with nothing open, the ones
// earlier tests left cannot eat the press under test.
const spendEchoes = async () => {
  await act(async () => await new Promise((r) => setTimeout(r, 30)));
  for (let i = 0; i < 50; i++) peel.back();
};

async function typeInto(box: HTMLInputElement | HTMLTextAreaElement, text: string): Promise<void> {
  const proto = box instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  await act(async () => {
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(box, text);
    box.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function openAt(stage: "ssm" | "space" | null = null): Promise<void> {
  await act(async () => (stage ? useSessionsStore.getState().openStartAt(stage) : useSessionsStore.getState().openStart()));
  await settle();
}
const switchTo = async (state: { tenant?: string; whoami?: unknown }) => {
  await act(async () => {
    if (state.tenant !== undefined) ws.tenant = state.tenant;
    useTenantStore.setState(state as never);
  });
  await settle();
};
const switches: [string, () => Promise<void>][] = [
  ["a tenant switch", () => switchTo({ tenant: "other" })],
  ["an account switch", () => switchTo({ whoami: { email: "second@example.com" } })],
  ["a switch away and back", async () => {
    await switchTo({ tenant: "other" });
    await switchTo({ tenant: "" });
  }],
];

beforeEach(async () => {
  ws.tenant = "";
  localStorage.clear();
  useTenantStore.setState({ tenant: "", resolved: true, whoami: { email: "member@example.com" } });
  useUIStateStore.setState({ state: {} as never });
  useReposStore.setState({ repos: ["app", "fresh"].map((name) => ({ name, path: "/home/dev/repos/" + name, branch: "main" })) as never, loadState: "ok" });
  useSpacesStore.getState().clear();
  useSessionsStore.setState({ sessions: [] });
  openSessionTerminal.mockClear();
  cloneRepo.mockReset();
  initRepo.mockReset();
  stashStoredDraft.mockReset();
  stashStoredDraft.mockImplementation(async () => ({ ok: true }));
  apiGet.mockReset();
  apiGet.mockImplementation(async (path: string) =>
    path === "api/ssm/hosts" ? [{ id: "h1", alias: "web", instanceId: "i-1", profileId: "p1" }]
      : path === "api/ssm/profiles" ? [{ id: "p1", label: "prod" }]
        : path === "api/spaces" ? { spaces: [{ folder: "old-aaa", name: "Budget", dir: "/home/dev/spaces/old-aaa" }] } : []);
  apiPost.mockReset();
  apiPost.mockImplementation(async () => ({}));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <StartHost />
      </ToastProvider>,
    );
  });
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  useLaunchSeed.getState().clear();
  useLaunchTarget.getState().clear();
});

describe.each(["clone", "new folder"] as const)("a %s that finishes late", (what) => {
  let answer!: (v: unknown) => void;
  const start = async () => {
    const out = new Promise((r) => (answer = r));
    writeFoldValue("af-start-section", "other");
    await openAt();
    if (what === "clone") {
      useReposStore.setState({ repos: [{ name: "app", path: "/home/dev/repos/app", branch: "main" }] as never });
      cloneRepo.mockReturnValue(out);
      await click(button(t("start.clone_title")));
      await click(byTest("clone-url"));
      await click(button(t("start.clone_continue")));
      expect(cloneRepo).toHaveBeenCalledTimes(1);
    } else {
      useReposStore.setState({ repos: [{ name: "app", path: "/home/dev/repos/app", branch: "main" }] as never });
      initRepo.mockReturnValue(out);
      await click(button(t("start.newdir_title")));
      await typeInto(document.querySelector<HTMLInputElement>(".ui-modal-body input")!, "fresh");
      await click(button(t("start.create_and_continue")));
      expect(initRepo).toHaveBeenCalledTimes(1);
    }
  };
  const finish = async () => {
    await act(async () => {
      useReposStore.setState({ repos: ["app", "fresh"].map((name) => ({ name, path: "/home/dev/repos/" + name, branch: "main" })) as never });
      answer({ ok: true, name: "fresh" });
    });
    await settle();
  };

  it("opens the repository dialog in the opening it was started in", async () => {
    await start();
    await finish();
    expect(useLaunchTarget.getState().target).toMatchObject({ name: "fresh" });
  });

  it("opens nothing over a newer opening, which keeps its place and its draft", async () => {
    await start();
    await openAt("space");
    await typeInto(hubBox()!, "newer draft");
    await finish();
    expect(useLaunchTarget.getState().target).toBeNull();
    expect(openSec()).toBe(t("start.sec_space"));
    expect(hubBox()!.value).toBe("newer draft");
    expect(spaceGo().disabled).toBe(false); // the older work no longer holds the hub
  });

  it("does not take a newer opening off the stage it is on", async () => {
    await start();
    await openAt("ssm");
    await finish();
    expect(useLaunchTarget.getState().target).toBeNull();
    expect(button("web")).toBeTruthy(); // still the SSM host picker
  });

  it.each(switches)("opens nothing after %s", async (_, move) => {
    await start();
    await move();
    expect(hubBox()).not.toBeNull(); // the new scope's hub is not on the older one's stage
    await finish();
    expect(useLaunchTarget.getState().target).toBeNull();
    expect(hubBox()).not.toBeNull();
  });
});

describe("a new folder made with a working set selected", () => {
  let answer!: (v: unknown) => void;
  const make = async () => {
    setSettings({ workingSets: [{ id: "w1", name: "Set", repos: [], convs: [], sessions: [], schedules: [] }], workingSetActive: "w1" });
    useReposStore.setState({ repos: [] });
    initRepo.mockReturnValue(new Promise((r) => (answer = r)));
    writeFoldValue("af-start-section", "other");
    await openAt();
    await click(button(t("start.newdir_title")));
    await typeInto(document.querySelector<HTMLInputElement>(".ui-modal-body input")!, "fresh");
    await click(button(t("start.create_and_continue")));
    expect(initRepo).toHaveBeenCalledTimes(1);
  };
  const members = async () => {
    await act(async () => answer({ ok: true, name: "fresh" }));
    await settle();
    return (getSettings().workingSets as { repos: string[] }[])[0].repos;
  };
  afterEach(() => setSettings({ workingSets: [], workingSetActive: "" }));

  it("joins it", async () => {
    await make();
    expect(await members()).toEqual(["fresh"]);
  });
  it.each(switches.slice(0, 2))("joins no set of the scope switched to after %s", async (_, move) => {
    await make();
    await move();
    expect(await members()).toEqual([]);
  });
});

it("still opens the dialog of a clone when only the account became known meanwhile", async () => {
  useTenantStore.setState({ whoami: null });
  let answer!: (v: unknown) => void;
  useReposStore.setState({ repos: [] });
  cloneRepo.mockReturnValue(new Promise((r) => (answer = r)));
  writeFoldValue("af-start-section", "other");
  await openAt();
  await click(button(t("start.clone_title")));
  await click(byTest("clone-url"));
  await click(button(t("start.clone_continue")));
  await switchTo({ whoami: { email: "member@example.com" } });
  await act(async () => {
    useReposStore.setState({ repos: [{ name: "fresh", path: "/home/dev/repos/fresh", branch: "main" }] as never });
    answer({ ok: true, name: "fresh" });
  });
  await settle();
  expect(useLaunchTarget.getState().target).toMatchObject({ name: "fresh" });
});

it("opens nothing over a newer opening when a pick's draft save finishes late", async () => {
  let saved!: (v: unknown) => void;
  stashStoredDraft.mockReturnValue(new Promise((r) => (saved = r)));
  writeFoldValue("af-start-section", "repo");
  useLaunchSeed.getState().set("memo text");
  useLaunchSeed.getState().setMemoId("m1");
  await openAt();
  await click(button("app"));
  expect(stashStoredDraft).toHaveBeenCalledTimes(1);
  await openAt(); // the same memo's seed, opened again
  await act(async () => saved({ ok: true }));
  await settle();
  expect(useLaunchTarget.getState().target).toBeNull();
  expect(hubBox()!.value).toBe("memo text");
});

describe.each(switches)("a dialog stacked on the hub when %s comes", (_, move) => {
  beforeEach(spendEchoes);
  describe.each([["home", "other", (): string => t("start.home_title")], ["repository", "repo", (): string => "app"]] as const)("%s", (_name, section, row) => {
    it.each(["Escape", "back"] as const)("stays above it, keeps the focus, and is what %s closes", async (key) => {
      writeFoldValue("af-start-section", section);
      await openAt();
      await click(button(row()));
      const panels = () => [...document.querySelectorAll(".ui-modal")];
      const [, dialog] = panels();
      const box = dialog.querySelector("textarea")!;
      await act(async () => box.focus());
      await move();
      await act(async () => useLaunchSeed.getState().set("new scope's seed"));
      expect(panels()).toHaveLength(2);
      expect(panels()[1]).toBe(dialog); // later in the document at one z-index: in front
      expect(document.activeElement).toBe(box);
      await act(async () => void peel[key]());
      await settle();
      expect(panels()).toHaveLength(1);
      expect(hubBox()).not.toBeNull();
      expect(useLaunchSeed.getState().prompt).toBe("new scope's seed");
    });
  });

  // Opened from outside the hub (a clone's toast), so it can also cover an SSM login or a hub
  // locked to a space.
  describe.each(["an SSM login", "a hub seeded with a space"])("over %s", (what) => {
    it.each(["Escape", "back"] as const)("stays above the new scope's hub, and is what %s closes", async (key) => {
      if (what === "an SSM login") {
        let created!: (v: unknown) => void;
        apiPost.mockImplementation((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (created = r)) : Promise.resolve({})));
        await openAt("ssm");
        await click(button("web"));
        // Not at once: the lock's own history.back() has to land before the unlock pushes again,
        // since jsdom drops a traversal that a pushState overtakes.
        await act(async () => await new Promise((r) => setTimeout(r, 30)));
        await act(async () => created({ name: "ssm-1" }));
        await settle();
        expect(byTest("ssm-login")).not.toBeNull();
      } else {
        useLaunchSeed.getState().set("older text");
        useLaunchSeed.getState().setSpace("old-aaa");
        await openAt();
      }
      await act(async () => useLaunchTarget.getState().open({ name: "app", path: "/home/dev/repos/app", branch: "main" } as never));
      await settle();
      const panels = () => [...document.querySelectorAll(".ui-modal")];
      const dialog = panels().pop()!;
      await move();
      expect(byTest("ssm-login")).toBeNull();
      expect(panels()).toHaveLength(2);
      expect(panels()[1]).toBe(dialog);
      await act(async () => void peel[key]());
      await settle();
      expect(panels()).toHaveLength(1);
      expect(hubBox()).not.toBeNull();
      expect(document.querySelector<HTMLButtonElement>(".start-place-chip--btn")!.disabled).toBe(false); // no longer locked to the older scope's space
    });
  });
});

it("neither clones in the scope switched to nor unlocks its hub when a team clone's connection check answers late", async () => {
  useUIStateStore.setState({ state: { effective: { launch: { agent: "", model: "", driver: "", permission_mode: "", budget_usd: null }, repos: ["team/fresh"], ops: {} } } as never });
  useReposStore.setState({ repos: [{ name: "app", path: "/home/dev/repos/app", branch: "main" }] as never });
  const conns = { github: { connected: true } };
  const answers: ((v: unknown) => void)[] = [];
  let hold = false;
  const usual = apiGet.getMockImplementation()!;
  apiGet.mockImplementation((path: string) => (path !== "api/connections" ? usual(path) : hold ? new Promise((r) => answers.push(r)) : Promise.resolve(conns)));
  writeFoldValue("af-start-section", "repo");
  await openAt();
  hold = true;
  await click(button("team/fresh"));
  expect(answers).toHaveLength(1);
  hold = false;
  await switchTo({ tenant: "other" });
  // The new scope's own work, out while the older check answers.
  writeFoldValue("af-start-section", "other");
  await settle();
  initRepo.mockReturnValue(new Promise(() => {}));
  await click([...document.querySelectorAll(".start-sec-head")].find((b) => b.textContent?.includes(t("start.sec_other"))));
  await click(button(t("start.newdir_title")));
  await typeInto(document.querySelector<HTMLInputElement>(".ui-modal-body input")!, "mine");
  await click(button(t("start.create_and_continue")));
  expect(initRepo).toHaveBeenCalledTimes(1);
  const locked = () => !!document.querySelector(".ui-modal-lock")!.hasAttribute("inert");
  expect(locked()).toBe(true);
  await act(async () => answers[0](conns));
  await settle();
  expect(cloneRepo).not.toHaveBeenCalled();
  expect(locked()).toBe(true);
});

describe("a launch that finishes late", () => {
  let answer!: (v: unknown) => void;
  beforeEach(() => {
    apiPost.mockImplementation((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answer = r)) : Promise.resolve({})));
  });
  const finish = async () => {
    await act(async () => answer({ name: "late-1" }));
    await settle();
  };
  const newScopeWrites = async () => {
    await act(async () => useLaunchSeed.getState().set("new scope's seed"));
    await typeInto(hubBox()!, "new scope's draft");
  };
  const expectUntouched = () => {
    expect(hubBox()?.value).toBe("new scope's draft");
    expect(useLaunchSeed.getState().prompt).toBe("new scope's seed");
  };

  describe.each(switches)("after %s", (_, move) => {
    it.each([["a hub seeded with a space", true], ["an ordinary hub", false]])("leaves the new scope's hub, draft and seed alone (%s)", async (_name, seeded) => {
      if (seeded) {
        useLaunchSeed.getState().set("older text", "older title", "src", "p-1");
        useLaunchSeed.getState().setSpace("old-aaa");
      }
      await openAt("space");
      await click(spaceGo());
      expect(createCalls()).toHaveLength(1);
      await move();
      await newScopeWrites();
      expect(spaceGo().disabled).toBe(false); // the older launch does not lock it
      await finish();
      expectUntouched();
    });

    it("takes only the home dialog away, not the hub under it", async () => {
      writeFoldValue("af-start-section", "other");
      await openAt();
      await click(button(t("start.home_title")));
      const boxes = () => document.querySelectorAll("textarea").length;
      expect(boxes()).toBe(2);
      await act(async () => {
        [...document.querySelectorAll("textarea")].pop()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(1);
      await move();
      await newScopeWrites();
      await finish();
      expect(boxes()).toBe(1);
      expectUntouched();
    });

    it("takes only the repository dialog away, not the hub under it", async () => {
      writeFoldValue("af-start-section", "repo");
      await openAt();
      await click(button("app"));
      expect(useLaunchTarget.getState().target).toMatchObject({ name: "app" });
      await act(async () => {
        [...document.querySelectorAll("textarea")].pop()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
      });
      await settle();
      expect(createCalls()).toHaveLength(1);
      await move();
      await newScopeWrites();
      await finish();
      expect(useLaunchTarget.getState().target).toBeNull();
      expectUntouched();
    });
  });

  it("starts the space form over for a space-seeded opening, and does not lock it", async () => {
    await openAt("space");
    await click(spaceGo());
    await act(async () => {
      useLaunchSeed.getState().set("newer text");
      useLaunchSeed.getState().setSpace("old-aaa");
    });
    await openAt();
    expect(document.querySelector<HTMLButtonElement>(".start-place-chip--btn")!.disabled).toBe(true); // the seeded space
    expect(spaceGo().disabled).toBe(false);
    await finish();
    expect(hubBox()?.value).toBe("newer text");
    expect(useLaunchSeed.getState()).toMatchObject({ prompt: "newer text", space: "old-aaa" });
  });

  it("leaves a newer ordinary opening with its draft, and not locked", async () => {
    await openAt("space");
    await click(spaceGo());
    await openAt();
    await typeInto(hubBox()!, "newer draft");
    await finish();
    expect(hubBox()?.value).toBe("newer draft");
    expect(spaceGo().disabled).toBe(false);
    await click(document.querySelector(`button[aria-label="${t("ui.close")}"]`));
    expect(hubBox()).toBeNull();
  });
});

describe("an SSM login", () => {
  let answer!: (v: unknown) => void;
  beforeEach(async () => {
    await spendEchoes();
    apiPost.mockImplementation((...a: unknown[]) => (a[0] === "api/sessions" ? new Promise((r) => (answer = r)) : Promise.resolve({})));
    await openAt("ssm");
    await click(button("web"));
    expect(createCalls()).toHaveLength(1);
  });
  const created = async () => {
    await act(async () => answer({ name: "ssm-1" }));
    await settle();
  };
  const newerOpening = async () => {
    await act(async () => useLaunchSeed.getState().set("newer text", "newer title", "src", "p-1"));
    await openAt("space");
  };
  const ends = [["finished", "ssm-ready"], ["cancelled", "ssm-cancel"]] as const;

  it.each(ends)("closes the opening it was started in when %s", async (_, id) => {
    await created();
    await click(byTest(id));
    expect(byTest("ssm-login")).toBeNull();
    expect(document.querySelector(".ui-modal-body")).toBeNull();
    expect(openSessionTerminal).toHaveBeenCalledTimes(id === "ssm-ready" ? 1 : 0);
  });

  describe.each([["before its session was created", true], ["while the login was shown", false]])("with an opening that arrived %s", (_name, before) => {
    it.each(ends)("gives way to that opening, with its draft and seed, when %s", async (_, id) => {
      if (before) await newerOpening();
      await created();
      if (!before) await newerOpening();
      expect(byTest("ssm-login")).not.toBeNull();
      await click(byTest(id));
      expect(byTest("ssm-login")).toBeNull();
      expect(openSec()).toBe(t("start.sec_space"));
      expect(hubBox()?.value).toBe("newer text");
      expect(useLaunchSeed.getState()).toMatchObject({ prompt: "newer text", handoffId: "p-1" });
      expect(openSessionTerminal).toHaveBeenCalledTimes(id === "ssm-ready" ? 1 : 0);
      expect(spaceGo().disabled).toBe(false);
    });
  });

  it("leaves the login of the scope switched to alone when its own cancel answers late", async () => {
    await created();
    let deleted!: () => void;
    cancelling = new Promise<void>((r) => (deleted = r));
    await click(byTest("ssm-cancel"));
    cancelling = null;
    await switchTo({ tenant: "other" });
    await openAt("ssm");
    await click(button("web"));
    await act(async () => answer({ name: "ssm-2" }));
    await settle();
    expect(byTest("ssm-login")).not.toBeNull();
    await act(async () => deleted());
    await settle();
    expect(byTest("ssm-login")).not.toBeNull();
    await click(byTest("ssm-ready"));
    expect(openSessionTerminal).toHaveBeenCalledWith("ssm-2");
    expect(document.querySelector(".ui-modal-body")).toBeNull();
  });

  it("is not carried into the scope switched to, where its session's name means nothing", async () => {
    await created();
    expect(byTest("ssm-login")).not.toBeNull();
    await switchTo({ tenant: "other" });
    expect(byTest("ssm-login")).toBeNull();
    expect(hubBox()).not.toBeNull();
  });

  // A space-seeded opening starts the hub's contents over (#7474); the login is not one of them.
  const seededOpening = async () => {
    await act(async () => {
      useLaunchSeed.getState().set("newer text", "newer title", "src", "p-1");
      useLaunchSeed.getState().setSpace("old-aaa");
    });
    await openAt();
  };
  const otherSection = () => [...document.querySelectorAll<HTMLButtonElement>(".start-sec-head")].find((b) => b.textContent?.includes(t("start.sec_other")))!;

  describe.each([["before its session was created", true], ["while the login was shown", false]])("with a space-seeded opening that arrived %s", (_name, before) => {
    it.each(ends)("leaves the space's hub with its draft and seed when %s", async (_, id) => {
      if (before) await seededOpening();
      await created();
      if (!before) await seededOpening();
      expect(byTest("ssm-login")).not.toBeNull();
      expect(hubBox()).not.toBeNull(); // a hub already under the login stays there
      await click(byTest(id));
      expect(byTest("ssm-login")).toBeNull();
      expect(openSec()).toBe(t("start.sec_space"));
      expect(otherSection().disabled).toBe(true); // the form is the seeded one
      expect(hubBox()?.value).toBe("newer text");
      expect(useLaunchSeed.getState()).toMatchObject({ prompt: "newer text", handoffId: "p-1", space: "old-aaa" });
      expect(openSessionTerminal).toHaveBeenCalledTimes(id === "ssm-ready" ? 1 : 0);
      expect(spaceGo().disabled).toBe(false);
    });
  });

  it("does not lock the space-seeded hub while the older create is out", async () => {
    const dialog = document.querySelector(".ui-modal");
    await seededOpening();
    expect(spaceGo().disabled).toBe(false);
    // Mounted again it would come up over the login once that shows.
    expect(document.querySelector(".ui-modal")).toBe(dialog);
  });

  it("neither locks nor unlocks an ordinary opening that came after the seeded one", async () => {
    await seededOpening();
    await act(async () => useLaunchSeed.getState().clear());
    await openAt();
    expect(spaceGo().disabled).toBe(false);
  });

  it("leaves the space-seeded hub's own launch locked when the older create answers", async () => {
    const older = answer;
    await seededOpening();
    await click(spaceGo());
    expect(createCalls()).toHaveLength(2);
    const locked = () => document.querySelector(".ui-modal-lock")!.hasAttribute("inert");
    expect(locked()).toBe(true);
    await act(async () => older({ name: "ssm-1" }));
    await settle();
    expect(byTest("ssm-login")).not.toBeNull();
    expect(locked()).toBe(true);
  });

  it("is still shown when the space-seeded hub was closed while its create was out", async () => {
    await seededOpening();
    await click(document.querySelector(`button[aria-label="${t("ui.close")}"]`));
    expect(hubBox()).toBeNull();
    await created();
    await click(byTest("ssm-ready"));
    expect(openSessionTerminal).toHaveBeenCalledWith("ssm-1");
    expect(byTest("ssm-login")).toBeNull();
  });

  const topPanel = () => [...document.querySelectorAll(".ui-modal")].pop()!;

  it.each(["Escape", "back"] as const)("keeps %s when a launch out in the space-seeded hub under it fails", async (key) => {
    const older = answer;
    await seededOpening();
    await click(spaceGo());
    // Not at once: the lock's own history traversals have to land first (see spendEchoes).
    await act(async () => await new Promise((r) => setTimeout(r, 30)));
    await act(async () => older({ name: "ssm-1" }));
    await settle();
    await act(async () => answer({ error: { message: "no" } }));
    await settle();
    expect(spaceGo().disabled).toBe(false);
    await act(async () => void peel[key]());
    await settle();
    expect(byTest("ssm-login")).toBeNull();
    expect(hubBox()?.value).toBe("newer text");
  });

  it.each(["Escape", "back"] as const)("stays in front of a hub asked for while it shows alone, which comes once %s closes it", async (key) => {
    await seededOpening();
    await click(document.querySelector(`button[aria-label="${t("ui.close")}"]`));
    await created();
    expect(hubBox()).toBeNull();
    await act(async () => await new Promise((r) => setTimeout(r, 30)));
    await seededOpening(); // closing the hub dropped the seed
    expect(hubBox()).toBeNull();
    expect(topPanel().querySelector("[data-testid=ssm-login]")).not.toBeNull();
    await act(async () => void peel[key]());
    await settle();
    expect(byTest("ssm-login")).toBeNull();
    expect(hubBox()?.value).toBe("newer text");
    expect(otherSection().disabled).toBe(true); // the form is the seeded one
    expect(spaceGo().disabled).toBe(false);
  });

  // The hub waits only for the login it would have covered, never for one that shows over it.
  it("does not take the hub away when a later login shows over it", async () => {
    await seededOpening();
    await click(document.querySelector(`button[aria-label="${t("ui.close")}"]`));
    await created();
    await openAt("ssm");
    await click(byTest("ssm-ready"));
    await click(button("web"));
    await act(async () => answer({ name: "ssm-2" }));
    await settle();
    expect(byTest("ssm-login")).not.toBeNull();
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(2);
  });

  // A second connect while the first create is still out. Each session is offered its sign-in, one
  // at a time, and the one shown is not replaced by the one that answers after it (#7548).
  const shown = () => byTest("ssm-login")?.getAttribute("data-name") ?? null;
  const secondConnect = async () => {
    await seededOpening();
    await act(async () => useLaunchSeed.getState().clear());
    await openAt("ssm");
    await click(button("web"));
    expect(createCalls()).toHaveLength(2);
    // Not at once: the lock's own history.back() has to land first (see spendEchoes).
    await act(async () => await new Promise((r) => setTimeout(r, 30)));
  };
  const answerWith = async (create: (v: unknown) => void, name: string) => {
    await act(async () => create({ name }));
    await settle();
  };
  const bothCreated = async () => {
    const older = answer;
    await secondConnect();
    await answerWith(older, "ssm-1");
    await answerWith(answer, "ssm-2");
  };

  it.each([["older", false], ["newer", true]])("offers both sign-ins in turn when the %s create answers first", async (_, newerFirst) => {
    const older = answer;
    await secondConnect();
    const order: [(v: unknown) => void, string][] = [[older, "ssm-1"], [answer, "ssm-2"]];
    if (newerFirst) order.reverse();
    for (const [create, name] of order) await answerWith(create, name);
    for (const [, name] of order) {
      expect(shown()).toBe(name);
      await click(byTest("ssm-ready"));
    }
    expect(openSessionTerminal.mock.calls).toEqual(order.map(([, name]) => [name]));
    expect(document.querySelector(".ui-modal")).toBeNull();
  });

  it.each(["Escape", "back"] as const)("closes one sign-in per %s press", async (key) => {
    await bothCreated();
    await act(async () => void peel[key]());
    await settle();
    expect(shown()).toBe("ssm-2");
    await act(async () => void peel[key]());
    await settle();
    expect(shown()).toBeNull();
    expect(openSessionTerminal).not.toHaveBeenCalled();
  });

  it("keeps the next sign-in when the one before it is cancelled twice while its delete is out", async () => {
    await bothCreated();
    let deleted!: () => void;
    cancelling = new Promise<void>((r) => (deleted = r));
    await click(byTest("ssm-cancel"));
    await click(byTest("ssm-cancel"));
    cancelling = null;
    await act(async () => deleted());
    await settle();
    expect(shown()).toBe("ssm-2");
  });

  it.each(switches)("drops the waiting sign-in too on %s", async (_, move) => {
    await bothCreated();
    await move();
    expect(shown()).toBeNull();
    await openAt("ssm");
    await click(button("web"));
    await answerWith(answer, "ssm-3");
    expect(shown()).toBe("ssm-3");
    await click(byTest("ssm-ready"));
    expect(shown()).toBeNull();
  });

  it.each([["first", false], ["second", true]])("keeps a hub asked for while the %s sign-in shows alone until the last one has ended", async (_, afterFirst) => {
    const older = answer;
    await secondConnect();
    const newer = answer;
    await seededOpening(); // unlocks the hub with both creates out
    await click(document.querySelector(`button[aria-label="${t("ui.close")}"]`));
    await answerWith(older, "ssm-1");
    await answerWith(newer, "ssm-2");
    await act(async () => await new Promise((r) => setTimeout(r, 30)));
    if (afterFirst) await click(byTest("ssm-ready"));
    await seededOpening();
    expect(hubBox()).toBeNull();
    if (!afterFirst) await click(byTest("ssm-ready"));
    expect(shown()).toBe("ssm-2");
    expect(hubBox()).toBeNull();
    await act(async () => void peel.Escape());
    await settle();
    expect(shown()).toBeNull();
    expect(hubBox()).not.toBeNull();
  });

  // Session names are unique only within a workspace, and only among the sessions it still has.
  it("does not take the hub away for a later sign-in with the name of one a hub waited for", async () => {
    await seededOpening();
    await click(document.querySelector(`button[aria-label="${t("ui.close")}"]`));
    await created(); // ssm-1, alone
    await act(async () => await new Promise((r) => setTimeout(r, 30)));
    await seededOpening(); // waits for it
    await switchTo({ tenant: "other" });
    expect(hubBox()).not.toBeNull();
    await openAt("ssm");
    await click(button("web"));
    await answerWith(answer, "ssm-1");
    expect(shown()).toBe("ssm-1");
    expect(document.querySelectorAll(".ui-modal")).toHaveLength(2);
  });

  // Opened from outside the hub (a clone's toast) over the first sign-in: the next one takes the
  // first's place under it, or what is typed there and its Escape would go to the new sign-in.
  it.each([["finished", "ssm-ready"], ["cancelled", "ssm-cancel"]])("leaves a dialog opened over a sign-in in front when that one is %s", async (_, id) => {
    await bothCreated();
    await act(async () => useLaunchTarget.getState().open({ name: "app", path: "/home/dev/repos/app", branch: "main" } as never));
    await settle();
    const dialog = topPanel();
    await click(byTest(id));
    expect(shown()).toBe("ssm-2");
    expect(topPanel()).toBe(dialog);
    await act(async () => void peel.Escape());
    await settle();
    expect(useLaunchTarget.getState().target).toBeNull();
    expect(shown()).toBe("ssm-2");
  });
});
