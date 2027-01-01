// The Projects section of the Sessions view (ADR 0158), and what it takes out of "Other sessions".
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

const listProjects = vi.fn();
vi.mock("./api.ts", async (orig) => ({ ...((await orig()) as object), listProjects: () => listProjects() }));
const openProject = vi.fn();
vi.mock("./open.ts", () => ({ openProject: (id: string) => openProject(id) }));
vi.mock("../sessions/useSessionActions.tsx", () => ({ useSessionActions: () => ({ clearOrphans: vi.fn() }) }));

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
  openProject.mockReset();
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
  expect(openProject).toHaveBeenCalledWith("prj_1");
});

it("takes a listed project's coordinator out of Other sessions, and no other session", async () => {
  await render([lead, sess("home"), sess("former", { projectId: "prj_1" }), sess("orphanLead", { projectId: "prj_gone", coordinator: true })]);
  const titles = [...host.querySelectorAll(".sess-btn")].map((e) => (e.getAttribute("title") || "").split("ID: ")[1]);
  expect(titles.sort()).toEqual(["former", "home", "orphanLead"]);
  // The project is named on the row of a session that belongs to it.
  expect([...host.querySelectorAll(".sess-project-line")].map((e) => e.textContent)).toEqual(["Shop"]);
});

it("shows nothing while the workspace is stopped", async () => {
  useWorkspaceStore.setState({ state: "stopped" });
  await render([sess("home")]);
  expect(rows()).toEqual([]);
  expect(listProjects).not.toHaveBeenCalled();
  expect(host.querySelector(".sess-project-line")).toBeNull();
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
