import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

const listProjects = vi.fn();
vi.mock("./api.ts", async (orig) => ({ ...((await orig()) as object), listProjects: () => listProjects() }));
interface MirrorProps { session: string; readOnly: boolean; onResume: () => void }
let mirror: MirrorProps | null;
vi.mock("../mirror/MirrorView.tsx", () => ({
  MirrorView: (p: MirrorProps) => {
    mirror = p;
    return <div data-mirror={p.session} />;
  },
}));
vi.mock("../overview/SessionCard.tsx", () => ({ SessionCard: ({ s }: { s: Session }) => <div data-card={s.name} /> }));
vi.mock("../sessions/useSessionActions.tsx", () => ({ useSessionActions: () => ({}) }));
vi.mock("../sessions/open.ts", () => ({ openSessionTerminalSplit: vi.fn() }));

const { ProjectView } = await import("./ProjectView.tsx");
const { useProjectsStore } = await import("./store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { setUser } = await import("../../core/api/client.ts");
const { foldScopeKey } = await import("../../lib/foldStore.ts");
const { t } = await import("../../lib/i18n/index.ts");

const project = { id: "prj_1", name: "Shop", instructions: "", repos: [], revision: 1, createdAt: "", updatedAt: "" };
const lead = { name: "lead", kind: "claude", projectId: "prj_1", coordinator: true, alive: true } as Session;
const child = { name: "child", kind: "claude", projectId: "prj_1", alive: true } as Session;
const start = vi.fn();
let root: Root;
let width: number;
let host: HTMLDivElement;
const q = (sel: string) => host.querySelector(sel);
const button = (label: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === label)!;
const view = (showList = false) => act(async () => root.render(<ProjectView paneId="p1" projectId="prj_1" showList={showList} active />));
const sessions = (...list: Session[]) => act(async () => useSessionsStore.setState({ sessions: list, loaded: true, start } as never));

beforeEach(() => {
  mirror = null;
  setUser("me");
  start.mockReset().mockResolvedValue(true);
  listProjects.mockReset().mockResolvedValue({ projects: [project] });
  useProjectsStore.setState({ owner: null, projects: null, error: "" });
  useWorkspaceStore.setState({ state: "running" });
  useSessionsStore.setState({ sessions: [lead, child], owner: null, loaded: true, start } as never);
  useLayoutStore.getState().openTarget({ content: { kind: "home" } });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  width = 1200;
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockImplementation(() => width);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("shows the coordinator's conversation beside the other sessions", async () => {
  await view();
  expect(host.textContent).toContain("Shop");
  expect(mirror).toMatchObject({ session: "lead", readOnly: false });
  expect(q("[data-card=child]")).not.toBeNull();
  expect(q("[data-card=lead]")).toBeNull();
});

it("shows the sessions alone without a coordinator", async () => {
  await sessions(child);
  await view();
  expect(mirror).toBeNull();
  expect(q(".pjv-switch")).toBeNull();
  expect(q("[data-card=child]")).not.toBeNull();
  await sessions();
  expect(host.textContent).toContain(t("pjx.view_empty"));
});

it("gives way while the coordinator's own view is on screen", async () => {
  await view();
  await act(async () => useLayoutStore.getState().openTarget({ content: { kind: "terminal", chat: true }, session: "lead" }));
  expect(q("[data-mirror]")).toBeNull();
  expect(button(t("pjx.view_elsewhere_go"))).toBeTruthy();
  await act(async () => useLayoutStore.getState().openTarget({ content: { kind: "home" } }));
  expect(q("[data-mirror]")).not.toBeNull();
});

it("resumes a stopped coordinator only when asked", async () => {
  await sessions({ ...lead, alive: false });
  await view();
  expect(mirror!.readOnly).toBe(true);
  expect(start).not.toHaveBeenCalled();
  await act(async () => mirror!.onResume());
  expect(start).toHaveBeenCalledWith("lead");
  expect(mirror!.readOnly).toBe(false);
});

it("says that a project is gone, and keeps the sessions when the read fails", async () => {
  listProjects.mockResolvedValue({ projects: [] });
  await view();
  expect(host.textContent).toContain(t("pjx.view_gone"));
  listProjects.mockResolvedValue({ error: "unclear" });
  await act(async () => useProjectsStore.setState({ owner: null, projects: null }));
  await act(async () => useProjectsStore.getState().load());
  expect(host.textContent).toContain(t("pjx.load_failed"));
  expect(host.textContent).not.toContain(t("pjx.view_gone"));
  expect(q("[data-card=child]")).not.toBeNull();
});

it("has one of the two in a narrow pane, and no conversation behind the list", async () => {
  width = 500;
  await view();
  expect(q("[data-mirror]")).not.toBeNull();
  expect(q("[data-card]")).toBeNull();
  expect(button(t("pjx.view_sessions"))).toBeTruthy();
  await view(true);
  expect(q("[data-mirror]")).toBeNull(); // it could still be read aloud
  expect(q("[data-card=child]")).not.toBeNull();
});

it("shows nothing of the member before", async () => {
  await sessions(lead, child);
  await act(async () => useSessionsStore.setState({ owner: foldScopeKey() }));
  await view();
  expect(host.textContent).toContain("Shop");
  listProjects.mockReturnValue(new Promise(() => {}));
  await act(async () => setUser("somebody-else"));
  expect(host.textContent).not.toContain("Shop");
  expect(q("[data-mirror]")).toBeNull();
  expect(q("[data-card]")).toBeNull();
});

it("brings the coordinator's own view over from a column that a phone hides", async () => {
  const own = { id: "p2", session: "lead", wrap: null, content: { kind: "terminal", chat: true } };
  const mine = { id: "p1", session: null, wrap: null, content: { kind: "project", projectId: "prj_1" } };
  const cell = (id: string, v: { id: string }) => ({ id, selectedViewId: v.id, views: [v] });
  await act(async () =>
    useLayoutStore.setState({
      layout: { version: 3, mode: "split", colRatios: [0.5, 0.5], activeCellId: "g1", cols: [{ id: "c0", rowRatio: 0.5, cells: [cell("g1", mine)] }, { id: "c1", rowRatio: 0.5, cells: [cell("g2", own)] }] },
    } as never),
  );
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: query.includes("max-width"), addEventListener: () => {}, removeEventListener: () => {} }));
  await view();
  await act(async () => button(t("pjx.view_elsewhere_go")).click());
  const { layout } = useLayoutStore.getState();
  expect(layout.cols.map((c) => c.cells[0].id)).toEqual(["g2", "g1"]);
  expect(layout.activeCellId).toBe("g2");
});

it("takes the conversation away while a phone hides the pane's column", async () => {
  width = 0;
  await view();
  expect(q("[data-mirror]")).toBeNull();
});
