import { beforeEach, describe, expect, it, vi } from "vitest";
import { announceWorktreePointers } from "./worktreePointers.ts";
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

describe("announceWorktreePointers", () => {
  beforeEach(() => {
    vi.mocked(toast).mockClear();
    setTenant("");
  });

  it("announces the row of the worktree just made, once", async () => {
    answers([row("app@other"), row("app@mine")]);
    await announceWorktreePointers("app@mine");
    expect(toast).toHaveBeenCalledTimes(1);
    expect(vi.mocked(toast).mock.calls[0][0]).toContain("app@mine");
  });

  it("says nothing for another worktree's row, a clone's or a running import's", async () => {
    answers([row("app@other"), row("app@mine", { op: undefined }), row("app@mine", { state: "running" })]);
    await announceWorktreePointers("app@mine");
    expect(toast).not.toHaveBeenCalled();
  });

  it("reads again when the first answer predates the worktree", async () => {
    const refresh = answers([row("app@other")], [row("app@other"), row("app@mine")]);
    await announceWorktreePointers("app@mine");
    expect(refresh).toHaveBeenCalledTimes(2);
    expect(toast).toHaveBeenCalledTimes(1);
  });

  it("stays quiet when the tenant changed meanwhile", async () => {
    useRepoJobsStore.setState({
      refresh: vi.fn(async () => {
        setTenant("another");
        return [row("app@mine")];
      }),
    });
    await announceWorktreePointers("app@mine");
    expect(toast).not.toHaveBeenCalled();
  });

  it("asks nothing without a folder name", async () => {
    const refresh = answers([]);
    await announceWorktreePointers("");
    expect(refresh).not.toHaveBeenCalled();
  });
});
