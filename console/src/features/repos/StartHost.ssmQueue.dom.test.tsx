// Two SSM connects out of the Start hub at once (#7548), with the real login dialog and jsdom's own
// history: one dialog takes the sign-ins in turn, and each real back press ends the one shown.
import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useTenantStore } from "../../core/store/tenant.ts";

const openSessionTerminal = vi.fn();
vi.mock("../sessions/open.ts", () => ({ openSessionChat: vi.fn(), openSessionTerminal: (...a: unknown[]) => openSessionTerminal(...a) }));
vi.mock("./useRepoRail.ts", () => ({
  useRepoRailContext: () => ({ access: { kinds: { get: (k: string) => ({ kind: k }), has: () => true }, noRoute: false, allOff: false, refresh: () => {} }, launchKinds: ["claude"], connsSettling: false, claudeExpired: false }),
}));

/** Sessions whose SSO the CLI has finished. */
const ready = new Set<string>();
const creates: ((v: unknown) => void)[] = [];
const sessionDelete = vi.fn(async (_name: string, _o?: unknown): Promise<unknown> => ({}));
vi.mock("../../core/api/client.ts", () => ({
  getTenant: () => "",
  getUser: () => "",
  api: async (path: string) => {
    const login = /^api\/sessions\/([^/]+)\/ssm-login$/.exec(path);
    if (login) return ready.has(login[1]!) ? { phase: "ready" } : { phase: "authorize", url: "https://sso.example/device", code: "CODE-" + login[1] };
    if (path === "api/ssm/hosts") return [{ id: "h1", alias: "web", instanceId: "i-1", profileId: "p1" }];
    if (path === "api/ssm/profiles") return [{ id: "p1", label: "prod" }];
    if (path === "api/spaces") return { spaces: [{ folder: "old-aaa", name: "Budget", dir: "/home/dev/spaces/old-aaa" }] };
    return [];
  },
  apiJSON: (path: string) => (path === "api/sessions" ? new Promise((r) => creates.push(r)) : Promise.resolve({})),
  raw: vi.fn(),
  rawJSON: vi.fn(),
  sessionDelete: (name: string, o?: unknown) => sessionDelete(name, o),
  pasteImage: vi.fn(),
  repoPromptTemplates: vi.fn(async () => ({ groups: [] })),
  repoSkills: vi.fn(async () => ({ skills: [] })),
  isTransientErr: () => false,
  errText: () => "",
  errDetail: () => "",
}));

const { StartHost } = await import("./StartHost.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useLaunchSeed, useLaunchTarget, useReposStore } = await import("./store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");

let root: Root | null = null;
let host: HTMLDivElement;

const wait = (ms: number) => act(async () => await new Promise((r) => setTimeout(r, ms)));
// Several short waits, not one long: jsdom answers a step in the history a task or two later.
const settle = async () => {
  for (let i = 0; i < 6; i++) await wait(4);
};
/** Past the dialog's first poll. */
const polled = () => wait(750);
const click = async (el: Element | null | undefined) => {
  expect(el).toBeTruthy();
  await act(async () => {
    el!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  });
  await settle();
};
const back = async () => {
  await act(async () => history.back());
  await settle();
};
/** Where the history stands: the guard entry of a dialog, or the page's own. */
const at = () => ((history.state as { afModal?: boolean; at?: string } | null)?.afModal ? "a dialog" : (history.state as { at?: string } | null)?.at);
const hubBox = () => document.querySelector("#start-draft-text");
const panels = () => [...document.querySelectorAll(".ui-modal")];
const loginPanel = () => panels().find((p) => p.textContent?.includes("ssm-")) ?? null;
const shown = () => /ssm-\d/.exec(loginPanel()?.querySelector(".ui-modal-title")?.textContent ?? "")?.[0] ?? null;
const code = () => loginPanel()?.textContent?.match(/CODE-ssm-\d/g) ?? [];
const deleted = () => sessionDelete.mock.calls.map((c) => c[0]);

const connect = async () => {
  await act(async () => useSessionsStore.getState().openStartAt("ssm"));
  await settle();
  await click([...document.querySelectorAll("button")].find((b) => b.textContent?.includes("web")));
};
const seededOpening = async () => {
  await act(async () => {
    useLaunchSeed.getState().set("newer text");
    useLaunchSeed.getState().setSpace("old-aaa");
    useSessionsStore.getState().openStart();
  });
  await settle();
};
const answer = async (i: number) => {
  await act(async () => creates[i]!({ name: `ssm-${i + 1}` }));
  await settle();
};
/** Two creates out: the second from a newer opening's hub, which is the one still up. */
const twoOut = async () => {
  await connect();
  await seededOpening();
  await act(async () => useLaunchSeed.getState().clear());
  await connect();
  expect(creates).toHaveLength(2);
};

beforeEach(async () => {
  localStorage.clear();
  useTenantStore.setState({ tenant: "", resolved: true, whoami: { email: "member@example.com" } } as never);
  useReposStore.setState({ repos: [{ name: "app", path: "/home/dev/repos/app", branch: "main" }] as never, loadState: "ok" });
  useSessionsStore.setState({ sessions: [] });
  ready.clear();
  creates.length = 0;
  openSessionTerminal.mockClear();
  sessionDelete.mockReset();
  sessionDelete.mockImplementation(async () => ({}));
  history.pushState({ at: "before" }, "");
  history.pushState({ at: "work" }, "");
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
  await settle();
  host.remove();
  useLaunchSeed.getState().clear();
  useLaunchTarget.getState().clear();
});

describe("two SSM sign-ins", () => {
  beforeEach(async () => {
    await twoOut();
    await answer(0);
    await answer(1);
    await polled();
    expect(shown()).toBe("ssm-1");
    expect(code()).toEqual(["CODE-ssm-1"]);
  });

  it("end one per back press, then leave the history where it was", async () => {
    const dialog = loginPanel();
    await back();
    expect(deleted()).toEqual(["ssm-1"]);
    expect(shown()).toBe("ssm-2");
    expect(loginPanel()).toBe(dialog); // the same dialog, so the same place in the stacks
    expect(code()).toEqual([]); // nothing read for the first one
    expect(hubBox()).not.toBeNull();
    expect(at()).toBe("a dialog");
    await polled();
    expect(code()).toEqual(["CODE-ssm-2"]);
    await back();
    expect(deleted()).toEqual(["ssm-1", "ssm-2"]);
    expect(panels()).toHaveLength(0);
    expect(at()).toBe("work");
  });

  it("keep the dialog and its history entry while the delete of the first is out", async () => {
    let done!: () => void;
    sessionDelete.mockImplementationOnce(() => new Promise<void>((r) => (done = r)));
    sessionDelete.mockImplementationOnce(() => new Promise(() => {}));
    await back();
    await back();
    expect(shown()).toBe("ssm-1");
    expect(at()).toBe("a dialog");
    await act(async () => done());
    await settle();
    expect(shown()).toBe("ssm-2");
    expect(deleted()).toEqual(["ssm-1", "ssm-1"]);
    await back();
    expect(deleted()).toEqual(["ssm-1", "ssm-1", "ssm-2"]);
    expect(at()).toBe("work");
  });

  it("move on to the second when the first is ready, which one back press ends", async () => {
    ready.add("ssm-1");
    await wait(1600); // the next poll
    expect(openSessionTerminal).toHaveBeenCalledWith("ssm-1");
    expect(shown()).toBe("ssm-2");
    await polled();
    expect(code()).toEqual(["CODE-ssm-2"]);
    ready.add("ssm-2");
    await wait(1600);
    expect(openSessionTerminal.mock.calls).toEqual([["ssm-1"], ["ssm-2"]]);
    expect(deleted()).toEqual([]);
    expect(panels()).toHaveLength(0);
    expect(at()).toBe("work");
  });

  it("give the dialog the focus its first Cancel button took away", async () => {
    const cancel = [...loginPanel()!.querySelectorAll<HTMLButtonElement>("footer button")][0]!;
    await act(async () => cancel.focus());
    await click(cancel);
    expect(shown()).toBe("ssm-2");
    expect(document.activeElement).toBe(loginPanel());
  });

  // A touch device focuses nothing in a dialog by itself, so the focus can be on the body while a
  // dialog on top is the one in use.
  it("leave the focus on the body when the first had none of it", async () => {
    await act(async () => useLaunchTarget.getState().open({ name: "app", path: "/home/dev/repos/app", branch: "main" } as never));
    await settle();
    await act(async () => (document.activeElement as HTMLElement | null)?.blur());
    expect(document.activeElement).toBe(document.body);
    ready.add("ssm-1");
    await wait(1600);
    expect(shown()).toBe("ssm-2");
    expect(document.activeElement).toBe(document.body);
  });

  it("leave a dialog opened over the first in front when that one is ready", async () => {
    await act(async () => useLaunchTarget.getState().open({ name: "app", path: "/home/dev/repos/app", branch: "main" } as never));
    await settle();
    const dialog = panels().pop()!;
    const typing = dialog.querySelector("textarea")!;
    await act(async () => typing.focus());
    ready.add("ssm-1");
    await wait(1600);
    expect(shown()).toBe("ssm-2");
    expect(panels().pop()).toBe(dialog);
    expect(document.activeElement).toBe(typing);
    await back();
    expect(useLaunchTarget.getState().target).toBeNull();
    expect(shown()).toBe("ssm-2");
    expect(deleted()).toEqual([]);
    await back();
    expect(deleted()).toEqual(["ssm-2"]);
    expect(at()).toBe("work");
  });
});

it("brings the hub that waited once both sign-ins have ended, and one back press closes it", async () => {
  await connect();
  await seededOpening();
  await act(async () => useLaunchSeed.getState().clear());
  await connect();
  await seededOpening(); // unlocks the hub with both creates out
  await click(document.querySelector(".ui-modal-head button"));
  expect(panels()).toHaveLength(0);
  await answer(0);
  await answer(1);
  await seededOpening();
  expect(hubBox()).toBeNull();
  await back();
  expect(shown()).toBe("ssm-2");
  expect(hubBox()).toBeNull();
  await back();
  expect(deleted()).toEqual(["ssm-1", "ssm-2"]);
  expect(hubBox()).not.toBeNull();
  expect(at()).toBe("a dialog");
  await back();
  expect(panels()).toHaveLength(0);
  expect(at()).toBe("work");
});
