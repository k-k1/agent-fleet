import { beforeEach, describe, expect, it, vi } from "vitest";
import { watchWorktreePointers } from "./worktreePointers.ts";
import { useRepoJobsStore, type RepoJob } from "./jobs.ts";
import { toast } from "../../ui/toast.ts";
import { setTenant } from "../../core/api/client.ts";

vi.mock("../../ui/toast.ts", () => ({ toast: vi.fn() }));

const row = (name: string, over: Partial<RepoJob> = {}): RepoJob => ({
  id: name,
  kind: "git",
  name,
  state: "incomplete",
  op: "worktree",
  startedAt: "2026-12-07T00:00:00Z",
  ...over,
});

/** Each refresh answers the next list, the last one from then on. */
function answers(...lists: RepoJob[][]) {
  const refresh = vi.fn(async () => (lists.length > 1 ? lists.shift()! : lists[0]));
  useRepoJobsStore.setState({ refresh });
  return refresh;
}

describe("watchWorktreePointers", () => {
  beforeEach(() => {
    vi.mocked(toast).mockClear();
    setTenant("here");
  });

  it("announces the row of the worktree just made, once", async () => {
    answers([row("app@other"), row("app@mine")]);
    await watchWorktreePointers()("app@mine");
    expect(toast).toHaveBeenCalledTimes(1);
    expect(vi.mocked(toast).mock.calls[0][0]).toContain("app@mine");
  });

  it("says nothing for another worktree's row, a clone's or a running import's", async () => {
    answers([row("app@other"), row("app@mine", { op: undefined }), row("app@mine", { state: "running" })]);
    await watchWorktreePointers()("app@mine");
    expect(toast).not.toHaveBeenCalled();
  });

  it("goes by a read begun after the worktree was made, not one already in flight", async () => {
    // The old copy's row in the first answer, none in the next.
    answers([row("app@mine")], []);
    await watchWorktreePointers()("app@mine");
    expect(toast).not.toHaveBeenCalled();
    answers([], [row("app@mine")]);
    await watchWorktreePointers()("app@mine");
    expect(toast).toHaveBeenCalledTimes(1);
  });

  it("stays quiet when the tenant changed since before the request", async () => {
    answers([row("app@mine")]);
    const announce = watchWorktreePointers();
    setTenant("another");
    await announce("app@mine");
    expect(toast).not.toHaveBeenCalled();
  });

  it("asks nothing without a folder name", async () => {
    const refresh = answers([]);
    await watchWorktreePointers()("");
    expect(refresh).not.toHaveBeenCalled();
  });
});
