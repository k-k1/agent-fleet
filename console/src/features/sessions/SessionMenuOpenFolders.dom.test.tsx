// "Open working directory" and "Open work folder ($AF_WORK_DIR)" in the session context menu
// (issue #6370). Pinned here: when each is offered, what it reveals, and that a folder that is
// gone is reported instead of silently selecting nothing. The reveal itself is openFolders.ts's
// and the Files tree's.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const toasts: unknown[] = [];
const toast = (m: unknown) => toasts.push(m);
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
let folderOk = true;
const opened: string[] = [];
vi.mock("./openFolders.ts", async (orig) => ({
  ...(await orig<typeof import("./openFolders.ts")>()),
  openSessionFolder: async (p: string) => {
    opened.push(p);
    return folderOk;
  },
}));
let mobile = false;
vi.mock("../../lib/device.ts", async (orig) => ({
  ...(await orig<typeof import("../../lib/device.ts")>()),
  useIsMobile: () => mobile,
}));

const { SessionMenu } = await import("./SessionMenu.tsx");
const { useReposStore } = await import("../repos/store.ts");
const { setPopoutMode } = await import("../../lib/popoutMode.ts");
const { setSetting } = await import("../../lib/settings.ts");
const { t } = await import("../../lib/i18n/index.ts");
type Session = import("../../types/session.ts").Session;
type Repo = import("../repos/store.ts").Repo;
type SessionActions = import("./useSessionActions.tsx").SessionActions;

const actions = new Proxy({}, { get: () => async () => {} }) as SessionActions;
const repo = (name: string, over: Partial<Repo> = {}): Repo => ({ name, path: `/r/${name}`, ...over }) as Repo;

let root: Root;
let host: HTMLDivElement;
let closed = 0;

const render = async (over: Partial<Session> = {}, running = true) => {
  const s = { name: "sk7f3q9", kind: "claude", alive: true, state: "idle", repo: "app@wip-sab", ...over } as Session;
  await act(async () => {
    root.render(<SessionMenu s={s} actions={actions} running={running} open place={() => {}} onClose={() => closed++} />);
  });
};
const entry = (label: string) =>
  [...document.querySelectorAll<HTMLElement>(".sess-menu button")].find((b) => b.textContent?.includes(label)) ?? null;
const workcopy = () => entry(t("srow.open_workcopy"));
const workdir = () => entry(t("srow.open_workdir"));
const press = async (b: HTMLElement | null) => {
  await act(async () => {
    b!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  });
};

beforeEach(() => {
  toasts.length = 0;
  opened.length = 0;
  folderOk = true;
  mobile = false;
  closed = 0;
  localStorage.clear();
  useReposStore.setState({ repos: [repo("app"), repo("app@wip-sab", { worktree: true, parent: "app" })] });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  setPopoutMode(null);
  setSetting("workingSetActive", "");
  setSetting("workingSets", []);
});

describe("session menu → session folders", () => {
  it("opens the working copy and the work directory in the Files tree", async () => {
    await render();
    await press(workcopy());
    await press(workdir());
    expect(opened).toEqual(["repos/app@wip-sab", ".af-work/sk7f3q9"]);
    expect(closed).toBe(2);
    expect(toasts).toHaveLength(0);
  });

  it("offers only the work directory to a session outside any working copy", async () => {
    await render({ repo: "", dir: "/home/dev" });
    expect(workcopy()).toBeNull();
    expect(workdir()).not.toBeNull();
  });

  it("offers neither while the workspace is stopped, in a pop-out or on a phone", async () => {
    await render({}, false);
    expect(workcopy() ?? workdir()).toBeNull();
    setPopoutMode("popout");
    await render();
    expect(workcopy() ?? workdir()).toBeNull();
    setPopoutMode(null);
    mobile = true;
    await render({ title: "re-render" });
    expect(workcopy() ?? workdir()).toBeNull();
  });

  it("says so when the folder is gone", async () => {
    folderOk = false;
    await render();
    await press(workdir());
    expect(toasts).toEqual([t("srow.folder_gone", { path: "~/.af-work/sk7f3q9" })]);
  });

  it("does not reveal a working copy the active working set hides, and says why", async () => {
    setSetting("workingSets", [{ id: "w1", name: "other", repos: ["lib"], convs: [], sessions: [], schedules: [] }]);
    setSetting("workingSetActive", "w1");
    await render();
    await press(workcopy());
    expect(opened).toEqual([]);
    expect(toasts).toEqual([t("srow.repo_menu_outside_wset", { name: "app@wip-sab" })]);
    await press(workdir()); // the home tree is not filtered by the set
    expect(opened).toEqual([".af-work/sk7f3q9"]);
  });
});
