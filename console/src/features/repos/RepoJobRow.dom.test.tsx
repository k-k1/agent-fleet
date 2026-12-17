// An incomplete clone's row: it is the only place that says which files are not there.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { RepoJobRow } from "./RepoJobRow.tsx";
import { useRepoJobsStore, type RepoJob } from "./jobs.ts";
import { t } from "../../lib/i18n/index.ts";

let root: Root | null = null;
let host: HTMLDivElement;

async function render(over: Partial<RepoJob>): Promise<void> {
  const job: RepoJob = { id: "rj1", kind: "git", name: "assets", state: "incomplete", startedAt: "2026-12-07T00:00:00Z", ...over };
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ConfirmProvider>
        <ul>
          <RepoJobRow job={job} />
        </ul>
      </ConfirmProvider>,
    );
  });
}

afterEach(() => {
  act(() => root?.unmount());
  host.remove();
});

describe("RepoJobRow: incomplete clone", () => {
  it("names the pointer files, counts the ones not listed and can be dismissed", async () => {
    // Before the render: the row reads `remove` from the store as it mounts.
    const remove = vi.fn(async () => {});
    useRepoJobsStore.setState({ remove });
    await render({ pointers: ["a/b.bin", "c.bin"], pointerCount: 5, error: "Object does not exist" });
    const items = [...host.querySelectorAll(".repo-job-pointers li")].map((li) => li.textContent);
    expect(items.slice(0, 2)).toEqual(["a/b.bin", "c.bin"]);
    expect(items[2]).toContain("3");
    expect(host.querySelector(".repo-job-error")?.textContent).toBe("Object does not exist");
    expect(host.querySelector(".codicon-warning")).not.toBeNull();
    expect(host.querySelector(".repo-job-title")?.textContent).toBe(t("pj.job_incomplete", { name: "assets" }));

    // A dismiss, not a cancel: it removes the record without asking first.
    const button = host.querySelector("button")!;
    expect(button.querySelector(".codicon-close")).not.toBeNull();
    await act(async () => button.click());
    expect(remove).toHaveBeenCalledWith("rj1");
  });

  it("shows no list when the files could not be listed", async () => {
    await render({ error: "boom" });
    expect(host.querySelector(".repo-job-pointers")).toBeNull();
    expect(host.querySelector(".repo-job-hint")?.textContent).toBe(t("pj.job_pointers_unknown"));
  });
});

describe("RepoJobRow: worktree with LFS pointers", () => {
  it("says the worktree was created, not cloned", async () => {
    await render({ name: "assets@work", op: "worktree", pointers: ["c.bin"], pointerCount: 1 });
    expect(host.querySelector(".repo-job-hint")?.textContent).toBe(t("pj.job_pointers_worktree", { n: "1" }));
    expect(host.querySelector(".repo-job-pointers li")?.textContent).toBe("c.bin");
  });

  it("says so too when the files could not be listed", async () => {
    await render({ name: "assets@work", op: "worktree" });
    expect(host.querySelector(".repo-job-hint")?.textContent).toBe(t("pj.job_pointers_worktree_unknown"));
  });
});
