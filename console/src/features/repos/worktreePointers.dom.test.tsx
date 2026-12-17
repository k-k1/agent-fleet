import { beforeEach, describe, expect, it, vi } from "vitest";
import { watchWorktreePointers } from "./worktreePointers.ts";
import { useRepoJobsStore, type RepoJob } from "./jobs.ts";
import { toast } from "../../ui/toast.ts";

vi.mock("../../ui/toast.ts", () => ({ toast: vi.fn() }));

const row = (id: string, over: Partial<RepoJob> = {}): RepoJob => ({
  id,
  kind: "git",
  name: id,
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
    useRepoJobsStore.setState({ jobs: [] });
  });

  it("announces only the worktree row that was not there before", async () => {
    useRepoJobsStore.setState({ jobs: [row("old")] });
    const announce = watchWorktreePointers();
    answers([row("old"), row("new"), row("clone", { op: undefined }), row("running", { state: "running" })]);
    await announce();
    expect(toast).toHaveBeenCalledTimes(1);
    expect(vi.mocked(toast).mock.calls[0][0]).toContain("new");
  });

  it("reads again when the first answer predates the worktree", async () => {
    const announce = watchWorktreePointers();
    const refresh = answers([], [row("new")]);
    await announce();
    expect(refresh).toHaveBeenCalledTimes(2);
    expect(toast).toHaveBeenCalledTimes(1);
  });

  it("says nothing for a clean worktree", async () => {
    const announce = watchWorktreePointers();
    answers([]);
    await announce();
    expect(toast).not.toHaveBeenCalled();
  });
});
