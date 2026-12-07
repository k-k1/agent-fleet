// Import job rows are pinned in the repo list's sticky filter band, outside the tree. jsdom
// applies no CSS, so this covers the placement; the stacking itself is CSS.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { RepoJob } from "../repos/jobs.ts";

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: vi.fn(async (url: string) => (url.startsWith("api/repos") ? { repos: [] } : {})),
  isTransientErr: () => false,
  getTenant: () => "",
  getUser: () => "",
}));

const { ProjectTree } = await import("./ProjectTree.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useRepoJobsStore } = await import("../repos/jobs.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement;

const job = (id: string, over: Partial<RepoJob> = {}): RepoJob => ({
  id,
  kind: "git",
  name: id,
  state: "running",
  startedAt: "2026-12-07T00:00:00Z",
  ...over,
});

beforeEach(async () => {
  localStorage.clear();
  useRepoJobsStore.setState({ jobs: [] });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <ProjectTree />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  useRepoJobsStore.setState({ jobs: [] });
});

const setJobs = (jobs: RepoJob[]) => act(async () => useRepoJobsStore.setState({ jobs }));
const emptyState = () => host.querySelector(".proj-tree")!.textContent;

describe("ProjectTree import jobs", () => {
  it("renders every job, settled ones too, in the sticky band and outside the tree", async () => {
    await setJobs([job("a"), job("b", { state: "failed", error: "fatal: nope" })]);
    const rows = [...host.querySelectorAll(".repo-job")];
    expect(rows).toHaveLength(2);
    for (const row of rows) {
      expect(row.closest(".proj-filter-bar")).not.toBeNull();
      expect(row.closest('[role="tree"]')).toBeNull();
    }
  });

  it("holds the progress line of a running job before it has any output", async () => {
    await setJobs([job("a")]);
    expect(host.querySelector(".repo-job-progress")).not.toBeNull();
    await setJobs([job("a", { items: 3, progress: "src/main.go" })]);
    expect(host.querySelector(".repo-job-count")?.textContent).toBe(t("pj.job_items", { n: "3" }));
    expect(host.querySelector(".repo-job-line")?.textContent).toBe("src/main.go");
  });

  it("hides the empty state while a job is listed and leaves no job block once it is gone", async () => {
    expect(emptyState()).toContain(t("pj.no_repos"));
    await setJobs([job("a")]);
    expect(emptyState()).not.toContain(t("pj.no_repos"));
    await setJobs([]);
    expect(host.querySelector(".repo-jobs")).toBeNull();
    expect(emptyState()).toContain(t("pj.no_repos"));
  });
});
