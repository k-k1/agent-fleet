// A project's tab in the background: the strip never mounts its pane, so it reads the name itself.
import { afterEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Cell, PaneView } from "../../layout/types.ts";

vi.mock("../terminal/TerminalView.tsx", () => ({ TerminalView: () => null }));
vi.mock("../mirror/MirrorView.tsx", () => ({ MirrorView: () => null }));
vi.mock("../home/HomeView.tsx", () => ({ HomeView: () => null }));
vi.mock("../sessions/useSessionActions.tsx", () => ({ useSessionActions: () => ({}) }));
let answer: (r: unknown) => void;
vi.mock("../projects/api.ts", () => ({ listProjects: () => new Promise((r) => (answer = r)) }));

const { Pane } = await import("./Pane.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root;
let host: HTMLElement;
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

it("takes the project's name once the projects were read", async () => {
  const front: PaneView = { id: "v1", session: null, content: { kind: "home" }, wrap: null };
  const project: PaneView = { id: "v2", session: null, content: { kind: "project", projectId: "prj_1" }, wrap: null };
  const cell: Cell = { id: "c1", selectedViewId: "v1", views: [front, project] };
  const noop = () => {};
  useWorkspaceStore.setState({ state: "running" });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root.render(<Pane cell={cell} pane={front} tabbed onActivate={noop} onClose={noop} onSwap={noop} onDropSplit={noop} />));
  const name = () => host.querySelectorAll(".pane-tab")[1].querySelector(".pane-tab-title")!.textContent;
  expect(name()).toBe(t("pane.kind.project"));
  await act(async () => answer({ projects: [{ id: "prj_1", name: "Shop" }] }));
  expect(name()).toBe("Shop");
});
