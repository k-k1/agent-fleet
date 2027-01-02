// Opening a project's coordinator by name opens the project's pane (ADR 0158 decision 12).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";
import type { Layout, PaneContent } from "../../layout/types.ts";

const listProjects = vi.fn();
vi.mock("./api.ts", async (orig) => ({ ...((await orig()) as object), listProjects: () => listProjects() }));
vi.mock("../sessions/useSessionActions.tsx", () => ({ useSessionActions: () => ({}) }));

const { useLayoutStore } = await import("../../layout/store.ts");
const { allViews, activePane } = await import("../../layout/ops.ts");
const open = await import("../sessions/open.ts");
const { openProject } = await import("./open.ts");
const { useProjectsStore } = await import("./store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { foldScopeKey, setFoldScope } = await import("../../lib/foldStore.ts");
const { openSessionByName, PROJECTS_WAIT_MS } = await import("../../lib/sessionDeepLink.ts");
const { ownCell } = await import("../sessions/shown.ts");
const { setPopoutMode } = await import("../../lib/popoutMode.ts");
const { SessionMenu } = await import("../sessions/SessionMenu.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { t } = await import("../../lib/i18n/index.ts");

const project = { id: "prj_1", name: "Shop", instructions: "", repos: [], revision: 1, createdAt: "", updatedAt: "" };
const sess = (name: string, extra: Partial<Session> = {}): Session => ({ name, kind: "claude", alive: true, state: "idle", createdAt: "2026-11-01T00:00:00Z", ...extra });
const lead = sess("lead", { projectId: "prj_1", coordinator: true });
const former = sess("former", { projectId: "prj_1" });
const orphan = sess("orphan", { projectId: "prj_gone", coordinator: true });

const terminal = (id: string, session: string, chat = true) => ({ id, session, wrap: null, content: { kind: "terminal", chat } as PaneContent });
const file = (id: string) => ({ id, session: null, wrap: null, content: { kind: "file", filePath: "/a" } as PaneContent });
type V = ReturnType<typeof terminal | typeof file>;
const layout = (mode: "split" | "tabs", active: number, ...cells: V[][]): Layout => ({
  version: 3, mode, activeCellId: "g" + active, colRatios: cells.map(() => 1 / cells.length),
  cols: cells.map((views, i) => ({ id: "c" + i, rowRatio: 0.5, cells: [{ id: "g" + i, selectedViewId: views[0]?.id ?? null, views }] })),
});
const shape = () =>
  useLayoutStore.getState().layout.cols.flatMap((c) => c.cells).map((c) =>
    c.views.map((v) => (v.content.kind === "project" ? "project:" + v.content.projectId : v.content.kind === "terminal" ? v.session : v.content.kind)));
const activeKind = () => activePane(useLayoutStore.getState().layout)?.content.kind;
const set = (l: Layout) => useLayoutStore.setState({ layout: l });
const known = () => useProjectsStore.setState({ owner: foldScopeKey(), projects: [project], error: "" });

beforeEach(() => {
  localStorage.clear();
  setFoldScope({ user: "u", tenant: "t1" });
  useWorkspaceStore.setState({ state: "running" });
  useSessionsStore.setState({ sessions: [lead, former, orphan], owner: foldScopeKey(), loaded: true });
  listProjects.mockReset().mockResolvedValue({ projects: [project] });
  known();
  set(layout("split", 0, []));
});

describe("opening a coordinator by name", () => {
  it.each([
    ["openSessionChat", () => open.openSessionChat("lead")],
    ["openSessionChatSplit", () => open.openSessionChatSplit("lead")],
    ["openSessionFromList", () => void open.openSessionFromList(lead, false, true)],
    ["openSessionFromList beside", () => void open.openSessionFromList(lead, true, true)],
    ["openSessionByName", () => open.openSessionByName("lead")],
  ])("%s opens the project's pane", (_, go) => {
    go();
    expect(allViews(useLayoutStore.getState().layout).map((v) => v.content)).toEqual([{ kind: "project", projectId: "prj_1" }]);
  });

  it.each(["former", "orphan"])("opens %s as an ordinary session", (name) => {
    open.openSessionChat(name);
    expect(shape()).toEqual([[name]]);
  });

  it("opens as an ordinary session while the projects are not read", () => {
    useProjectsStore.setState({ owner: null, projects: null });
    open.openSessionChat("lead");
    expect(shape()).toEqual([["lead"]]);
  });

  it("keeps the terminal openers on the session's own pane", () => {
    open.openSessionTerminal("lead");
    expect(shape()).toEqual([["lead"]]);
  });

  it("turns the session's own pane into the project's, where it was", () => {
    set(layout("split", 0, [terminal("p0", "former")], [terminal("p1", "lead")]));
    open.openSessionChat("lead");
    expect(shape()).toEqual([["former"], ["project:prj_1"]]);
    expect(useLayoutStore.getState().layout.activeCellId).toBe("g1");
  });

  it("blanks the session's own pane when the project has one already", () => {
    set(layout("split", 0, [terminal("p0", "lead")], [{ ...file("p1"), content: { kind: "project", projectId: "prj_1", showList: true } }]));
    open.openSessionChat("lead");
    expect(shape()).toEqual([[], ["project:prj_1"]]);
    expect(activePane(useLayoutStore.getState().layout)?.content).toEqual({ kind: "project", projectId: "prj_1" });
  });

  it("keeps a raw terminal beside the project's pane, which still shows the conversation", () => {
    set(layout("split", 0, [terminal("p0", "lead", false)], [{ ...file("p1"), content: { kind: "project", projectId: "prj_1" } }]));
    openProject("prj_1");
    expect(shape()).toEqual([["lead"], ["project:prj_1"]]);
    expect(ownCell(useLayoutStore.getState().layout, "lead")).toBe("");
  });

  it("takes the terminal of a managed session, which is its mirror", () => {
    useSessionsStore.setState({ sessions: [{ ...lead, driver: "managed" }] });
    set(layout("split", 0, [terminal("p0", "lead", false)]));
    openProject("prj_1");
    expect(shape()).toEqual([["project:prj_1"]]);
  });

  it("keeps the columns and widths of a tabbed split", () => {
    const before = layout("tabs", 0, [terminal("p0", "lead")], [{ ...file("p1"), content: { kind: "project", projectId: "prj_1" } }]);
    set({ ...before, colRatios: [0.3, 0.7] });
    openProject("prj_1");
    expect(shape()).toEqual([[], ["project:prj_1"]]);
    expect(useLayoutStore.getState().layout.colRatios).toEqual([0.3, 0.7]);
  });

  it("opens as an ordinary session while the session list is another tenant's", () => {
    useSessionsStore.setState({ owner: "someone else" });
    open.openSessionChat("lead");
    expect(shape()).toEqual([["lead"]]);
  });

  it("leaves a lone raw terminal where it is and opens the project beside it", () => {
    set(layout("split", 0, [terminal("p0", "lead", false)]));
    open.openSessionFromList(lead, false, true);
    expect(shape()).toEqual([["lead"], ["project:prj_1"]]);
  });

  it("keeps a pop-out's one pane", () => {
    setPopoutMode("popout");
    set(layout("split", 0, [terminal("p0", "lead", false)]));
    open.openSessionFromList(lead, false, true);
    expect(shape()).toEqual([["project:prj_1"]]);
    setPopoutMode(null);
  });

  it("replaces only the raw terminal itself when no pane is free", () => {
    const cells = [terminal("p0", "lead", false), terminal("p1", "former"), terminal("p2", "a"), terminal("p3", "b")];
    set({
      version: 3, mode: "split", activeCellId: "g0", colRatios: [0.25, 0.25, 0.25, 0.25],
      cols: cells.map((v, i) => ({ id: "c" + i, rowRatio: 0.5, cells: [0, 1].map((j) => ({
        id: j ? "h" + i : "g" + i, selectedViewId: j ? "q" + i : v.id, views: [j ? terminal("q" + i, "x" + i) : v],
      })) })),
    });
    open.openSessionFromList(lead, false, true);
    expect(shape()).toEqual([["project:prj_1"], ["x0"], ["former"], ["x1"], ["a"], ["x2"], ["b"], ["x3"]]);
  });

  it("takes a hidden tab of the session too", () => {
    set(layout("tabs", 0, [file("p0"), terminal("p1", "lead")]));
    openProject("prj_1");
    expect(shape()).toEqual([["file", "project:prj_1"]]);
    expect(activeKind()).toBe("project");
  });
});

const onPhone = () =>
  vi.spyOn(window, "matchMedia").mockImplementation((query) => ({ matches: true, media: query, addEventListener() {}, removeEventListener() {} }) as unknown as MediaQueryList);

describe("on a phone", () => {
  it("does not take another session's pane to keep the raw terminal", () => {
    const phone = onPhone();
    set({
      version: 3, mode: "split", activeCellId: "g0", colRatios: [1],
      cols: [{ id: "c0", rowRatio: 0.5, cells: [
        { id: "g0", selectedViewId: "p0", views: [terminal("p0", "lead", false)] },
        { id: "g1", selectedViewId: "p1", views: [terminal("p1", "former")] },
      ] }],
    });
    open.openSessionFromList(lead, false, true);
    expect(shape()).toEqual([["project:prj_1"], ["former"]]);
    phone.mockRestore();
  });

  it("brings the conversation's terminal forward from a hidden column", () => {
    set(layout("split", 0, [{ ...file("p0"), content: { kind: "project", projectId: "prj_1" } }], [terminal("p1", "lead", false)]));
    const phone = onPhone();
    open.openSessionTerminalSplit("lead");
    const l = useLayoutStore.getState().layout;
    expect(l.cols[0].cells[0].views[0]).toMatchObject({ session: "lead", content: { kind: "terminal", chat: false } });
    expect(l.activeCellId).toBe(l.cols[0].cells[0].id);
    phone.mockRestore();
  });
});

describe("the menu's own pane on a phone", () => {
  it("brings the pane it has in a hidden column forward", () => {
    // A layout made on a desktop: the project on the left, the raw terminal on the right.
    set(layout("split", 0, [{ ...file("p0"), content: { kind: "project", projectId: "prj_1" } }], [terminal("p1", "lead", false)]));
    const phone = vi.spyOn(window, "matchMedia").mockImplementation((query) => ({ matches: true, media: query, addEventListener() {}, removeEventListener() {} }) as unknown as MediaQueryList);
    open.openSessionOwnPane("lead");
    const l = useLayoutStore.getState().layout;
    expect(l.cols[0].cells[0].views[0]).toMatchObject({ session: "lead", content: { kind: "terminal", chat: true } });
    expect(l.activeCellId).toBe(l.cols[0].cells[0].id);
    phone.mockRestore();
  });
});

describe("a push tap that has to wait for the projects", () => {
  let answer: (v: unknown) => void;
  beforeEach(() => {
    vi.useFakeTimers();
    useProjectsStore.setState({ owner: null, projects: null });
    listProjects.mockImplementation(() => new Promise((r) => (answer = r)));
    useLayoutStore.setState({ hydrated: true });
  });
  afterEach(() => vi.useRealTimers());
  const tick = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const answered = () => act(async () => answer({ projects: [project] }));

  it("opens the session as any other after the wait, once", async () => {
    openSessionByName("lead");
    await tick(PROJECTS_WAIT_MS);
    expect(shape()).toEqual([["lead"]]);
    await answered();
    expect(shape()).toEqual([["lead"]]);
  });

  it("is dropped when the member opened something else meanwhile", async () => {
    openSessionByName("lead");
    useLayoutStore.getState().openTarget({ content: { kind: "home" } });
    await answered();
    await tick(PROJECTS_WAIT_MS);
    expect(shape()).toEqual([["home"]]);
  });

  it("is dropped after a switch of tenant, even with a session of the same name there", async () => {
    openSessionByName("lead");
    setFoldScope({ user: "u", tenant: "t2" });
    useSessionsStore.setState({ sessions: [sess("lead")], owner: foldScopeKey() });
    await tick(PROJECTS_WAIT_MS);
    expect(shape()).toEqual([[]]);
  });

  it("is dropped for a later link whose session is not listed yet", async () => {
    openSessionByName("lead");
    openSessionByName("late");
    await answered();
    expect(shape()).toEqual([[]]);
    useSessionsStore.setState({ sessions: [lead, sess("late")] });
    await tick(1000);
    expect(shape()).toEqual([["late"]]);
  });

  it("is dropped for a later link", async () => {
    openSessionByName("lead");
    openSessionByName("former");
    await answered();
    await tick(PROJECTS_WAIT_MS);
    expect(shape()).toEqual([["former"]]);
  });
});

describe("a push tap before the projects were read", () => {
  it("reads them, then opens the project's pane", async () => {
    useProjectsStore.setState({ owner: null, projects: null });
    openSessionByName("lead");
    await act(async () => new Promise((r) => setTimeout(r, 5)));
    expect(shape()).toEqual([["project:prj_1"]]);
  });
});

describe("the coordinator's menu", () => {
  let root: Root;
  let host: HTMLDivElement;
  beforeEach(() => {
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
  });
  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
  });
  const render = (s: Session) =>
    act(async () => root.render(
      <ToastProvider><ConfirmProvider><SessionMenu s={s} actions={{} as never} running open place={() => {}} onClose={() => {}} /></ConfirmProvider></ToastProvider>,
    ));
  const item = () => [...document.querySelectorAll<HTMLElement>(".sess-menu .ui-menu-item")].find((e) => e.textContent?.includes(t("srow.open_as_session")));

  it("opens its own pane on purpose", async () => {
    await render(lead);
    await act(async () => item()!.click());
    expect(shape()).toEqual([["lead"]]);
  });

  it("has no such item on another session", async () => {
    await render(former);
    expect(item()).toBeUndefined();
  });
});
