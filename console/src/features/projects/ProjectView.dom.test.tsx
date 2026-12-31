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
const { useProjectsStore, currentProjects } = await import("./store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { setUser } = await import("../../core/api/client.ts");
const { t } = await import("../../lib/i18n/index.ts");

const project = { id: "prj_1", name: "Shop", instructions: "", repos: [], revision: 1, createdAt: "", updatedAt: "" };
const lead = { name: "lead", kind: "claude", projectId: "prj_1", coordinator: true, alive: true } as Session;
const child = { name: "child", kind: "claude", projectId: "prj_1", alive: true } as Session;
const start = vi.fn();
let root: Root;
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
  useProjectsStore.setState({ owner: "", projects: null, error: "" });
  useWorkspaceStore.setState({ state: "running" });
  useSessionsStore.setState({ sessions: [lead, child], loaded: true, start } as never);
  useLayoutStore.getState().openTarget({ content: { kind: "home" } });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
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
  await act(async () => useProjectsStore.setState({ owner: "", projects: null }));
  await act(async () => useProjectsStore.getState().load());
  expect(host.textContent).toContain(t("pjx.load_failed"));
  expect(host.textContent).not.toContain(t("pjx.view_gone"));
  expect(q("[data-card=child]")).not.toBeNull();
});

it("drops a list that was read for another member", async () => {
  let answer!: (r: unknown) => void;
  listProjects.mockReturnValueOnce(new Promise((r) => (answer = r)));
  const read = useProjectsStore.getState().load();
  setUser("somebody-else");
  answer({ projects: [project] });
  await read;
  expect(currentProjects(useProjectsStore.getState())).toBeNull();
  setUser("me");
  useProjectsStore.getState().put([project]);
  expect(currentProjects(useProjectsStore.getState())).toHaveLength(1);
  setUser("somebody-else");
  expect(currentProjects(useProjectsStore.getState())).toBeNull();
});
