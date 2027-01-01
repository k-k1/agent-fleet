// The Projects section of the Sessions view (ADR 0158), and what it takes out of "Other sessions".
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

const listProjects = vi.fn();
vi.mock("./api.ts", async (orig) => ({ ...((await orig()) as object), listProjects: () => listProjects() }));
vi.mock("../sessions/useSessionActions.tsx", () => ({ useSessionActions: () => ({ clearOrphans: vi.fn() }) }));

const { useLayoutStore } = await import("../../layout/store.ts");
const { useProjectFilter } = await import("../project/filter.ts");
const { RETRY_MS } = await import("./useLeftProjects.ts");
const { ProjectsSection } = await import("./ProjectsSection.tsx");
const { OtherSessionsSection } = await import("../project/OtherSessionsSection.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useProjectsStore } = await import("./store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { foldScopeKey, setFoldScope } = await import("../../lib/foldStore.ts");
const { setSettings } = await import("../../lib/settings.ts");
const { t } = await import("../../lib/i18n/index.ts");

const project = (id: string, name: string, extra: object = {}) => ({ id, name, instructions: "", repos: [{ folder: "app", state: "ok" }], revision: 1, createdAt: "", updatedAt: "", ...extra });
const sess = (name: string, extra: Partial<Session> = {}): Session => ({ name, kind: "claude", alive: true, state: "idle", createdAt: "2026-11-01T00:00:00Z", ...extra });
const lead = sess("lead", { projectId: "prj_1", coordinator: true, state: "question" });

let root: Root;
let host: HTMLDivElement;
const rows = () => [...host.querySelectorAll("[data-project]")].map((e) => e.getAttribute("data-project"));
const row = (id: string) => host.querySelector<HTMLElement>(`[data-project=${id}]`)!;
const shownPanes = () => useLayoutStore.getState().layout.cols.flatMap((c) => c.cells.flatMap((x) => x.views.map((v) => v.content)));
const others = () => [...host.querySelectorAll(".sess-btn")].map((e) => (e.getAttribute("title") || "").split("ID: ")[1]).sort();
const search = (q: string) => act(async () => useProjectFilter.setState({ q }));
const visible = () => act(async () => void document.dispatchEvent(new Event("visibilitychange")));
const flush = () => act(async () => new Promise((r) => setTimeout(r, 5)));

async function render(sessions: Session[]) {
  useSessionsStore.setState({ sessions, owner: foldScopeKey(), loaded: true });
  await act(async () => root.render(<ToastProvider><ConfirmProvider><ProjectsSection /><OtherSessionsSection /></ConfirmProvider></ToastProvider>));
  await flush();
}

beforeEach(() => {
  localStorage.clear();
  setSettings({ workingSets: [], workingSetActive: "" });
  setFoldScope({ user: "u", tenant: "t1" });
  useProjectFilter.setState({ q: "" });
  useLayoutStore.getState().openTarget({ content: { kind: "home" } });
  listProjects.mockReset().mockResolvedValue({ projects: [project("prj_1", "Shop"), project("prj_2", "Docs", { repos: [], pause: { at: "2026-12-01T00:00:00Z", lifted: "", stopping: false, stopped: [] } })] });
  useProjectsStore.setState({ owner: null, projects: null, error: "" });
  useWorkspaceStore.setState({ state: "running" });
  useReposStore.setState({ repos: [{ name: "app" }], loaded: true });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

it("lists every project with its coordinator's state, with or without a coordinator", async () => {
  await render([lead]);
  expect(rows()).toEqual(["prj_2", "prj_1"]);
  expect(row("prj_1").querySelector(".session-state")!.className).toContain("question");
  expect(row("prj_1").className).toContain("pjx-rail-item--waiting");
  expect(row("prj_2").textContent).toContain(t("pjx.no_coordinator"));
  expect(row("prj_2").textContent).toContain(t("pjx.paused_chip"));
  await act(async () => row("prj_1").querySelector("button")!.click());
  expect(shownPanes()).toContainEqual({ kind: "project", projectId: "prj_1" });
});

it("takes a listed project's coordinator out of Other sessions, and no other session", async () => {
  await render([lead, sess("home"), sess("former", { projectId: "prj_1" }), sess("orphanLead", { projectId: "prj_gone", coordinator: true })]);
  const titles = [...host.querySelectorAll(".sess-btn")].map((e) => (e.getAttribute("title") || "").split("ID: ")[1]);
  expect(titles.sort()).toEqual(["former", "home", "orphanLead"]);
  // The project is named on the row of a session that belongs to it.
  expect([...host.querySelectorAll(".sess-project-line")].map((e) => e.textContent)).toEqual(["Shop"]);
});

it("finds a coordinator as a session, and never loses it between the two lists", async () => {
  await render([{ ...lead, title: "Release train" }, sess("home")]);
  for (const q of ["Release train", "lead", "Shop"]) {
    await search(q);
    expect(rows()).toEqual(["prj_1"]);
    expect(others()).toEqual([]);
  }
  await search("Shop -train");
  expect(rows()).toEqual([]);
  expect(others()).toEqual([]);
  await search("Docs -lead");
  expect(rows()).toEqual(["prj_2"]);
  await search("Shop -Docs");
  expect(rows()).toEqual(["prj_1"]);
  await search("");
  expect(rows()).toEqual(["prj_2", "prj_1"]);
  expect(others()).toEqual(["home"]);
});

it("keeps the coordinator under Other sessions until the list is read, and when it cannot be", async () => {
  listProjects.mockReturnValue(new Promise(() => {}));
  await render([lead]);
  expect(others()).toEqual(["lead"]);
  await act(async () => root.unmount());
  root = createRoot(host);
  listProjects.mockResolvedValue({ error: "unclear" });
  await render([lead]);
  expect(rows()).toEqual([]);
  expect(others()).toEqual(["lead"]);
});

it("lists a coordinator the working set holds directly under its project", async () => {
  setSettings({ workingSets: [{ id: "w", name: "W", repos: [], convs: [], sessions: ["lead"], schedules: [] }], workingSetActive: "w" });
  await render([lead]);
  expect(rows()).toEqual(["prj_1"]);
  expect(others()).toEqual([]);
});

it("takes the list away while the workspace is stopped and reads it again on the restart", async () => {
  const list = [lead, sess("w", { projectId: "prj_1" })];
  await render(list);
  expect(rows()).toHaveLength(2);
  await act(async () => useWorkspaceStore.setState({ state: "stopped" }));
  expect(rows()).toEqual([]);
  expect(host.querySelector(".sess-project-line")).toBeNull();
  await visible();
  expect(listProjects).toHaveBeenCalledTimes(1);
  await act(async () => useWorkspaceStore.setState({ state: "running" }));
  await flush();
  expect(listProjects).toHaveBeenCalledTimes(2);
  expect(rows()).toHaveLength(2);
});

it("tries a failed read again, a bounded number of times", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    listProjects.mockResolvedValue({ error: "unclear" });
    useSessionsStore.setState({ sessions: [lead], owner: foldScopeKey(), loaded: true });
    await act(async () => root.render(<ProjectsSection />));
    for (const ms of RETRY_MS) await act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    expect(listProjects).toHaveBeenCalledTimes(1 + RETRY_MS.length);
    await act(async () => void (await vi.advanceTimersByTimeAsync(10 * 60_000)));
    expect(listProjects).toHaveBeenCalledTimes(1 + RETRY_MS.length);
    listProjects.mockResolvedValue({ projects: [project("prj_1", "Shop")] });
    await visible();
    expect(rows()).toEqual(["prj_1"]);
  } finally {
    vi.useRealTimers();
  }
});

it("takes up a rename and a deletion made elsewhere when the tab is shown again", async () => {
  await render([lead]);
  listProjects.mockResolvedValue({ projects: [project("prj_1", "Store")] });
  await visible();
  expect(rows()).toEqual(["prj_1"]);
  expect(row("prj_1").textContent).toContain("Store");
});

it("asks about each unknown project once, however the others come and go", async () => {
  const a = sess("a", { projectId: "prj_gone" });
  const b = sess("b", { projectId: "prj_other" });
  await render([a]);
  const before = listProjects.mock.calls.length;
  for (const list of [[a, b], [a], [a, b], [a]]) await render(list);
  expect(listProjects).toHaveBeenCalledTimes(before + 1);
});

it("does not apply a first read that answers after the switch to another tenant", async () => {
  let late!: (v: unknown) => void;
  listProjects.mockReturnValueOnce(new Promise((r) => (late = r)));
  await render([]);
  listProjects.mockResolvedValue({ projects: [project("prj_9", "Theirs")] });
  await act(async () => setFoldScope({ tenant: "t2" }));
  await render([]);
  await act(async () => late({ projects: [project("prj_1", "Mine")] }));
  expect(rows()).toEqual(["prj_9"]);
});

it("closes the drawer and hands over the focus even when the pane is already there, and arrows move between rows", async () => {
  await render([lead]);
  const closed = vi.fn();
  window.addEventListener("af-nav-drawer-close", closed);
  const pane = document.body.appendChild(document.createElement("div"));
  pane.dataset.projectView = "prj_2";
  pane.tabIndex = -1;
  const button = row("prj_2").querySelector("button")!;
  const key = (k: string) => act(async () => void document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true })));
  button.focus();
  await key("ArrowDown");
  expect(document.activeElement).toBe(row("prj_1").querySelector("button"));
  await key("ArrowUp");
  expect(document.activeElement).toBe(button);
  await act(async () => button.click());
  await act(async () => button.click());
  await act(async () => new Promise((r) => requestAnimationFrame(() => r(undefined))));
  // The first press changed the layout, which closes the drawer by itself.
  expect(closed).toHaveBeenCalledTimes(1);
  expect(document.activeElement).toBe(pane);
  window.removeEventListener("af-nav-drawer-close", closed);
  pane.remove();
});

it("is narrowed by the working set through a repository or a session of the project", async () => {
  setSettings({ workingSets: [{ id: "w", name: "W", repos: ["app"], convs: [], sessions: [], schedules: [] }], workingSetActive: "w" });
  await render([]);
  expect(rows()).toEqual(["prj_1"]);
  await act(async () => setSettings({ workingSets: [{ id: "w", name: "W", repos: [], convs: [], sessions: ["x"], schedules: [] }] }));
  await render([sess("x", { projectId: "prj_2" })]);
  expect(rows()).toEqual(["prj_2"]);
});

it("reads the list again when a session names a project it does not hold", async () => {
  await render([]);
  expect(listProjects).toHaveBeenCalledTimes(1);
  listProjects.mockResolvedValue({ projects: [project("prj_3", "New")] });
  await render([sess("w", { projectId: "prj_3" })]);
  expect(listProjects).toHaveBeenCalledTimes(2);
  expect(rows()).toEqual(["prj_3"]);
});

it("shows no list of the previous member after a switch", async () => {
  await render([]);
  expect(rows()).toHaveLength(2);
  listProjects.mockReturnValue(new Promise(() => {}));
  await act(async () => setFoldScope({ tenant: "t2" }));
  expect(rows()).toEqual([]);
});
