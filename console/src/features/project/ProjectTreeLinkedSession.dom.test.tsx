// Render test (#5267): a session started through a symlink is stored as place "other"; the rail files
// it under the one listed copy that carries its working-copy id, in the tree and under a filter, and
// leaves a row whose id names no single copy to the Other section (OtherSessionsSection, not drawn here).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Repo } from "../repos/store.ts";
import type { Session } from "../../types/session.ts";

let served: Repo[] = [];

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: vi.fn(async (url: string) => (url.startsWith("api/repos") ? { repos: served } : {})),
  isTransientErr: () => false,
  getTenant: () => "",
  getUser: () => "",
}));

const { ProjectTree } = await import("./ProjectTree.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useProjectFilter } = await import("./filter.ts");

let root: Root | null = null;
let host: HTMLDivElement;

const REPOS: Repo[] = [
  { name: "af", branch: "develop", workingCopyId: "wc_af" },
  { name: "af@w", worktree: true, parent: "af", createdAt: "2026-09-01T00:00:00Z", workingCopyId: "wc_w" },
];
const other = { kind: "other" } as const;
const sess = (name: string, extra: Partial<Session>): Session => ({ name, title: name, kind: "claude", alive: true, ...extra });
const SESSIONS: Session[] = [
  sess("linked", { repo: "..", place: other, workingCopyId: "wc_w", createdAt: "2026-09-02T00:00:00Z" }),
  sess("quiet", { repo: "af@w", place: { kind: "worktree", id: "af@w", parent: "af" }, createdAt: "2026-09-04T00:00:00Z" }),
  sess("stray", { repo: "..", place: other, workingCopyId: "wc_gone", createdAt: "2026-09-03T00:00:00Z" }),
];

async function render(): Promise<void> {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <ProjectTree />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const nodeName = (li: Element) => li.querySelector(":scope > .proj-node-head [data-rail-repo]")?.getAttribute("data-rail-repo") ?? "";
const nodeFor = (name: string) => [...host.querySelectorAll<HTMLLIElement>("li.proj-node")].find((li) => nodeName(li) === name);
const rowsIn = (li: Element | undefined) =>
  [...(li?.querySelectorAll<HTMLElement>(":scope > .proj-node-body > ul.proj-sub-list .sess-l1") ?? [])].map((e) => e.textContent);

beforeEach(() => {
  localStorage.clear();
  useWorkspaceStore.setState({ state: "running" });
  useProjectFilter.setState({ q: "" });
  served = REPOS;
  useReposStore.setState({ repos: REPOS });
  useSessionsStore.setState({ sessions: SESSIONS });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

describe("a session started through a link", () => {
  it("is listed under the copy its working-copy id names; a stray one is in no copy (it stays in Other)", async () => {
    await render();
    expect(rowsIn(nodeFor("af@w")).sort()).toEqual(["linked", "quiet"]);
    expect(host.textContent).not.toContain("stray");
  });

  it("keeps that copy in the filtered tree when only the session matches", async () => {
    useProjectFilter.setState({ q: "linked" });
    await render();
    expect(rowsIn(nodeFor("af@w"))).toEqual(["linked"]);
  });
});
