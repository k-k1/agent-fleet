// Render tests for the changes list's row menu (right-click / ⋯): the three entries
// — Diff / View / Edit — and what each one opens.
//
// The row click already opened the diff before the menu existed; these cover the
// wiring that is easy to break: the ⋯ button must NOT also trigger the row's
// diff, View / Edit open the file itself (the home-relative path, not the
// repo-relative one the diff takes), and a deleted file offers the diff only.
// Plus the one exception to diff-on-click — an untracked file, which has no
// working diff to show and so opens the file view instead. The last block covers
// the auto-refresh at the end of a session's turn (replace only; keep the list on failure).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { scrollRail } from "../../test/scrollRail.ts";

interface Change {
  path: string;
  repo: string;
  untracked?: boolean;
  index?: string;
  worktree?: string;
}

let served: Change[] = [];
// For the auto-refresh checks: make the next api response a transient failure, or hold the
// response back by hand.
let failing = false;
let gate: { wait: Promise<void>; open: () => void } | null = null;

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  getTenant: () => "",
  api: vi.fn(async () => {
    const answer = served; // what the workspace holds when asked, delivered when the gate opens
    if (gate) await gate.wait;
    if (failing) return { error: { code: "http_502", status: 502 } };
    return { changes: answer };
  }),
  isTransientErr: (d: unknown) => {
    const err = (d as { error?: { code?: string; status?: number } } | null)?.error;
    return !!err && ((typeof err.status === "number" && err.status >= 500) || /^http_5\d\d$/.test(err.code || ""));
  },
}));

const openFileDiff = vi.fn();
const openFileMode = vi.fn();
vi.mock("../scm/open.ts", () => ({ openFileDiff: (...a: unknown[]) => openFileDiff(...a) }));
vi.mock("../viewer/openFile.ts", () => ({ openFileMode: (...a: unknown[]) => openFileMode(...a) }));

const { FilesChanges } = await import("./FilesChanges.tsx");
const { setSettings } = await import("../../lib/settings.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useFilesStore } = await import("../files/store.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");

let root: Root | null = null;
let host: HTMLDivElement;

async function render(): Promise<void> {
  await act(async () => {
    root!.render(<FilesChanges />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const rows = () => [...host.querySelectorAll<HTMLLIElement>(".chg-row")];
/** Each group's band, as [project, branch] — branch "" when it fell back to the folder. */
const bands = () =>
  [...host.querySelectorAll<HTMLDivElement>(".chg-repo")].map((b) => [
    b.querySelector(".wc-project")?.textContent ?? "",
    b.querySelector(".wc-branch-name")?.textContent ?? "",
  ]);
/** The menu is portaled to document.body, not into the rail. */
const menuItems = () =>
  [...document.querySelectorAll<HTMLButtonElement>(".chg-ctxmenu .ui-menu-item")];

async function fire(el: Element, type: "click" | "contextmenu"): Promise<void> {
  await act(async () => {
    el.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, clientX: 10, clientY: 20 }));
  });
}

beforeEach(() => {
  openFileDiff.mockClear();
  openFileMode.mockClear();
  useWorkspaceStore.setState({ state: "running" });
  useReposStore.setState({ repos: [] });
  useFilesStore.setState({ tick: 0, scoped: { prefix: "", n: 0 } });
  failing = false;
  gate = null;
  served = [{ path: "repos/demo/src/a.ts", repo: "demo", worktree: "M", index: " " }];
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

describe("changed-file row menu", () => {
  it("opens the diff on a plain row click", async () => {
    await render();
    await fire(rows()[0], "click");
    expect(openFileDiff).toHaveBeenCalledWith("demo", "src/a.ts", false);
    expect(menuItems()).toHaveLength(0);
  });

  it("right-click lists Diff / View / Edit without opening the diff", async () => {
    await render();
    await fire(rows()[0], "contextmenu");
    expect(menuItems().map((b) => b.textContent?.trim())).toEqual(["Diff", "View", "Edit"]);
    expect(openFileDiff).not.toHaveBeenCalled();
  });

  it("the ⋯ button opens the same menu instead of the diff", async () => {
    await render();
    await fire(rows()[0].querySelector(".chg-menu-btn")!, "click");
    expect(menuItems()).toHaveLength(3);
    expect(openFileDiff).not.toHaveBeenCalled();
  });

  it("View / Edit open the file itself, by its home-relative path", async () => {
    await render();
    await fire(rows()[0], "contextmenu");
    await fire(menuItems()[1], "click");
    expect(openFileMode).toHaveBeenCalledWith("repos/demo/src/a.ts", "view");
    expect(menuItems()).toHaveLength(0); // the menu closes behind the choice

    await fire(rows()[0], "contextmenu");
    await fire(menuItems()[2], "click");
    expect(openFileMode).toHaveBeenCalledWith("repos/demo/src/a.ts", "edit");
  });

  it("still opens the diff of a staged change, and offers every entry for an untracked file", async () => {
    served = [
      { path: "repos/demo/staged.ts", repo: "demo", index: "M", worktree: " " },
      { path: "repos/demo/new.ts", repo: "demo", untracked: true },
    ];
    await render();
    await fire(rows()[0], "contextmenu");
    await fire(menuItems()[0], "click");
    expect(openFileDiff).toHaveBeenCalledWith("demo", "staged.ts", true);

    await fire(rows()[1], "contextmenu");
    expect(menuItems().every((b) => !b.disabled)).toBe(true);
  });

  // git has no working diff for an untracked file, so the row click that opens
  // one everywhere else would land the reader on an empty diff pane. It opens
  // the file itself instead — by the home-relative path the file view takes.
  it("opens the file view, not the diff, on a click on an untracked row", async () => {
    served = [
      { path: "repos/demo/new.ts", repo: "demo", untracked: true },
      { path: "repos/demo/src/a.ts", repo: "demo", worktree: "M", index: " " },
    ];
    await render();
    await fire(rows()[0], "click");
    expect(openFileMode).toHaveBeenCalledWith("repos/demo/new.ts", "view");
    expect(openFileDiff).not.toHaveBeenCalled();

    // The tracked neighbour keeps the diff-on-click behavior.
    await fire(rows()[1], "click");
    expect(openFileDiff).toHaveBeenCalledWith("demo", "src/a.ts", false);
  });

  // The Diff entry stays reachable from the menu for an untracked file — the row
  // click changed, the menu did not.
  it("still opens the diff of an untracked file from the menu", async () => {
    served = [{ path: "repos/demo/new.ts", repo: "demo", untracked: true }];
    await render();
    await fire(rows()[0], "contextmenu");
    await fire(menuItems()[0], "click");
    expect(openFileDiff).toHaveBeenCalledWith("demo", "new.ts", false);
  });

  it("offers the diff only for a deleted file", async () => {
    served = [{ path: "repos/demo/gone.ts", repo: "demo", worktree: "D", index: " " }];
    await render();
    await fire(rows()[0], "contextmenu");
    expect(menuItems().map((b) => b.disabled)).toEqual([false, true, true]);
  });
});

// The band over each group names the working copy as project + branch, not
// as the "<base>@<slug>" folder the API groups by — a wip slug tells a reader
// nothing about which line of work the changes belong to.
describe("working-copy group bands", () => {
  it("titles a worktree group with its base project and branch", async () => {
    useReposStore.setState({
      repos: [
        { name: "agent-fleet", branch: "develop" },
        { name: "agent-fleet@wip-a", worktree: true, parent: "agent-fleet", branch: "temp/aaa" },
      ],
    });
    served = [{ path: "repos/agent-fleet@wip-a/x.ts", repo: "agent-fleet@wip-a", worktree: "M", index: " " }];
    await render();
    expect(bands()).toEqual([["agent-fleet", "temp/aaa"]]);
    // The folder stays reachable — it is still the identity behind the label.
    expect(host.querySelector(".chg-repo")?.getAttribute("title")).toBe("agent-fleet@wip-a");
  });

  it("falls back to the folder when the branch is unknown (SVN copy, or repo not loaded)", async () => {
    useReposStore.setState({ repos: [{ name: "svn-wc", vcs: "svn", revision: "42" }] });
    served = [
      { path: "repos/svn-wc/x.ts", repo: "svn-wc", worktree: "M", index: " " },
      { path: "repos/unknown/y.ts", repo: "unknown", worktree: "M", index: " " },
    ];
    await render();
    expect(bands()).toEqual([
      ["svn-wc", ""],
      ["unknown", ""],
    ]);
  });

  it("orders the groups like the rail: base first, then its worktrees oldest-first", async () => {
    useReposStore.setState({
      repos: [
        { name: "zzz", branch: "main" },
        { name: "af@wip-new", worktree: true, parent: "af", branch: "temp/new", createdAt: "2026-07-02T00:00:00Z" },
        { name: "af", branch: "develop" },
        { name: "af@wip-old", worktree: true, parent: "af", branch: "temp/old", createdAt: "2026-07-01T00:00:00Z" },
      ],
    });
    // Served in directory order — the API's order, which scatters the project.
    served = [
      { path: "repos/af@wip-new/a.ts", repo: "af@wip-new", worktree: "M", index: " " },
      { path: "repos/zzz/b.ts", repo: "zzz", worktree: "M", index: " " },
      { path: "repos/af/c.ts", repo: "af", worktree: "M", index: " " },
      { path: "repos/af@wip-old/d.ts", repo: "af@wip-old", worktree: "M", index: " " },
    ];
    await render();
    expect(bands()).toEqual([
      ["af", "develop"],
      ["af", "temp/old"],
      ["af", "temp/new"],
      ["zzz", "main"],
    ]);
  });
});

// Auto-refresh when a session goes back to waiting for input (the signal from
// features/files/sessionRefresh.ts). This list is where one sees what the agent touched, so
// catching up at the end of a turn is its whole point. But dropping back to "loading" on every
// reload just looks like the screen flickering on its own, so this pins that the list is only
// replaced.
describe("auto-refresh at the end of a turn", () => {
  const turnEnded = async () => {
    await act(async () => {
      useFilesStore.getState().refreshUnder("repos/demo");
    });
    await act(async () => {
      await Promise.resolve();
    });
  };

  it("replaces the list without clearing it (never falls back to loading)", async () => {
    await render();
    expect(rows()).toHaveLength(1);

    // Signal while the response is held back: the old list must stay visible during the reload.
    let open!: () => void;
    gate = { wait: new Promise<void>((r) => (open = r)), open: () => open() };
    served = [
      { path: "repos/demo/src/a.ts", repo: "demo", worktree: "M", index: " " },
      { path: "repos/demo/src/new.ts", repo: "demo", untracked: true },
    ];
    await turnEnded();
    expect(rows()).toHaveLength(1); // has not dropped to "loading"
    expect(host.querySelector(".ui-empty")).toBeNull();

    gate.open();
    gate = null;
    await act(async () => {
      await Promise.resolve();
    });
    expect(rows()).toHaveLength(2); // replaced
  });

  it("keeps the current list when the reload fails with a 502", async () => {
    await render();
    expect(rows()).toHaveLength(1);
    failing = true;
    await turnEnded();
    expect(rows()).toHaveLength(1);
    expect(host.querySelector(".ui-empty")).toBeNull();
  });
});

// The list is one git status per working copy (#4426). While the Files view is hidden a turn
// end only marks the list as owed, and showing the view pays that once.
const { ViewShownContext } = await import("../../lib/viewShown.ts");
const { api } = await import("../../core/api/client.ts");

describe("while the Files view is hidden", () => {
  const renderShown = async (shown: boolean) => {
    await act(async () => {
      root!.render(
        <ViewShownContext.Provider value={shown}>
          <FilesChanges />
        </ViewShownContext.Provider>,
      );
    });
    await act(async () => {
      await Promise.resolve();
    });
  };
  const turnEnded = async () => {
    await act(async () => {
      useFilesStore.getState().refreshUnder("repos/demo");
    });
    await act(async () => {
      await Promise.resolve();
    });
  };

  it("reads nothing at the end of a turn, then once when shown", async () => {
    await renderShown(true);
    await renderShown(false);
    vi.mocked(api).mockClear();

    await turnEnded();
    await turnEnded();
    expect(vi.mocked(api)).not.toHaveBeenCalled();

    served = [{ path: "repos/demo/src/new.ts", repo: "demo", untracked: true }];
    await renderShown(true);
    expect(vi.mocked(api)).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain("new.ts");
  });

  it("owes a return to the window and pays it with one read", async () => {
    await renderShown(true);
    await renderShown(false);
    vi.mocked(api).mockClear();
    await act(async () => window.dispatchEvent(new Event("focus")));
    await act(async () => window.dispatchEvent(new Event("focus")));
    expect(vi.mocked(api)).not.toHaveBeenCalled();

    await renderShown(true);
    expect(vi.mocked(api)).toHaveBeenCalledTimes(1);
  });

  it("reads once when a held tick and an owed turn end meet at the show", async () => {
    await renderShown(true);
    await renderShown(false);
    vi.mocked(api).mockClear();

    await act(async () => useFilesStore.getState().bump());
    await turnEnded();
    expect(vi.mocked(api)).not.toHaveBeenCalled();

    await renderShown(true);
    expect(vi.mocked(api)).toHaveBeenCalledTimes(1); // the held tick's load pays the turn end
  });
});

// A switch between two running workspaces fires no running edge and no files tick, so the list
// has to reload on the tenant itself (#4431).
describe("on a tenant switch", () => {
  const demo = (f: string): Change[] => [{ path: `repos/demo/${f}`, repo: "demo", worktree: "M", index: " " }];
  const names = () => rows().map((r) => r.querySelector(".fs-name")?.textContent);
  const switchTo = async (tenant: string) => {
    await act(async () => {
      useTenantStore.setState({ tenant });
    });
    await act(async () => {
      await Promise.resolve();
    });
  };
  const renderShown = async (shown: boolean) => {
    await act(async () => {
      root!.render(
        <ViewShownContext.Provider value={shown}>
          <FilesChanges />
        </ViewShownContext.Provider>,
      );
    });
    await act(async () => {
      await Promise.resolve();
    });
  };

  beforeEach(() => {
    useTenantStore.setState({ tenant: "alpha" });
    served = demo("alpha.ts");
  });

  it("replaces the list with the new workspace's changes", async () => {
    await renderShown(true);
    expect(names()).toEqual(["alpha.ts"]);
    served = demo("beta.ts");
    await switchTo("beta");
    expect(names()).toEqual(["beta.ts"]);
  });

  it("reads nothing while hidden, then once on show with the new tenant's list", async () => {
    await renderShown(true);
    await renderShown(false);
    vi.mocked(api).mockClear();
    served = demo("beta.ts");
    await switchTo("beta");
    expect(vi.mocked(api)).not.toHaveBeenCalled();
    await renderShown(true);
    expect(vi.mocked(api)).toHaveBeenCalledTimes(1);
    expect(names()).toEqual(["beta.ts"]);
  });

  it("never paints the previous tenant's list when a held switch is shown", async () => {
    await renderShown(true);
    await renderShown(false);
    served = demo("beta.ts");
    await switchTo("beta");
    let open!: () => void;
    gate = { wait: new Promise<void>((r) => (open = r)), open: () => open() };
    // The hidden view stays mounted, so whatever its DOM holds is what the first frame of the
    // show paints: the old tenant's rows must already be gone, not cleared by an effect later.
    expect(names()).toEqual([]);
    await renderShown(true); // the load under beta is held
    expect(host.textContent).not.toContain("alpha.ts");
    expect(names()).toEqual([]);
    gate.open();
    gate = null;
    await act(async () => {
      await Promise.resolve();
    });
    expect(names()).toEqual(["beta.ts"]);
  });

  it("ignores the previous tenant's answer that lands after the switch", async () => {
    await renderShown(true);
    let open!: () => void;
    gate = { wait: new Promise<void>((r) => (open = r)), open: () => open() };
    await switchTo("beta"); // beta's load starts and is held
    const oldGate = gate;
    gate = null;
    served = demo("beta.ts");
    await switchTo("gamma"); // fast second switch: gamma answers at once
    expect(names()).toEqual(["beta.ts"]);
    oldGate.open(); // the held answer, asked under beta, lands after the switch to gamma
    await act(async () => {
      await Promise.resolve();
    });
    expect(names()).toEqual(["beta.ts"]);
  });

  it("ignores an auto-refresh from the previous tenant that lands after the switch", async () => {
    await renderShown(true);
    let open!: () => void;
    gate = { wait: new Promise<void>((r) => (open = r)), open: () => open() };
    served = demo("old.ts");
    await act(async () => {
      useFilesStore.getState().refreshUnder("repos/demo");
    });
    const held = gate;
    gate = null;
    served = demo("beta.ts");
    await switchTo("beta");
    expect(names()).toEqual(["beta.ts"]);
    held.open();
    await act(async () => {
      await Promise.resolve();
    });
    expect(names()).toEqual(["beta.ts"]);
  });
});

describe("working-set scoping", () => {
  const SET = { id: "w1", name: "A", repos: ["app"], convs: [], sessions: [], schedules: [] };
  afterEach(() => setSettings({ workingSets: [], workingSetActive: "" }));

  it("places a listed worktree without a parent by its own folder, not by its prefix", async () => {
    // ~/repos/app is an unrelated clone; ~/repos/app@topic is listed with no parent
    useReposStore.setState({ repos: [{ name: "app" }, { name: "app@topic", worktree: true }] as never });
    served = [
      { path: "repos/app/a.ts", repo: "app", worktree: "M", index: " " },
      { path: "repos/app@topic/b.ts", repo: "app@topic", worktree: "M", index: " " },
    ];
    setSettings({ workingSets: [SET], workingSetActive: "w1" });
    await render();
    expect(rows()).toHaveLength(1);
    setSettings({ workingSets: [{ ...SET, repos: ["app@topic"] }], workingSetActive: "w1" });
    await render();
    expect(rows()).toHaveLength(1);
    expect(rows()[0].textContent).toContain("b.ts");
  });
});

describe("changed-file menu under a scroll", () => {
  it.each(["right-click", "⋯ button"])("closes the menu opened by %s when a scroll moves the row", async (how) => {
    await render();
    if (how === "right-click") await fire(rows()[0], "contextmenu");
    else await fire(rows()[0].querySelector(".chg-menu-btn")!, "click");
    expect(menuItems().length).toBeGreaterThan(0);
    await scrollRail(host, rows()[0], false);
    expect(menuItems().length).toBeGreaterThan(0);
    await scrollRail(host, rows()[0]);
    expect(menuItems()).toHaveLength(0);
  });
});
