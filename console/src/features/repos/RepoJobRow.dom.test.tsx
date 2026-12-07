// An incomplete clone's row: it is the only place that says which files are not there.
import { afterEach, describe, expect, it } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { RepoJobRow } from "./RepoJobRow.tsx";
import type { RepoJob } from "./jobs.ts";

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
    await render({ pointers: ["a/b.bin", "c.bin"], pointerCount: 5, error: "Object does not exist" });
    const items = [...host.querySelectorAll(".repo-job-pointers li")].map((li) => li.textContent);
    expect(items.slice(0, 2)).toEqual(["a/b.bin", "c.bin"]);
    expect(items[2]).toContain("3");
    expect(host.querySelector(".repo-job-error")?.textContent).toBe("Object does not exist");
    expect(host.querySelector(".codicon-warning")).not.toBeNull();
    expect(host.querySelectorAll("button")).toHaveLength(1);
  });

  it("shows no list when the files could not be listed", async () => {
    await render({ error: "boom" });
    expect(host.querySelector(".repo-job-pointers")).toBeNull();
    expect(host.querySelectorAll(".repo-job-hint")).toHaveLength(2);
  });
});
