import { beforeEach, describe, expect, it, vi } from "vitest";
import { watchWorktreePointers } from "./worktreePointers.ts";
import { useRepoJobsStore, type RepoJob } from "./jobs.ts";
import { toast } from "../../ui/toast.ts";
import { api, setTenant } from "../../core/api/client.ts";

vi.mock("../../ui/toast.ts", () => ({ toast: vi.fn() }));
vi.mock("../../core/api/client.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../core/api/client.ts")>()),
  api: vi.fn(),
}));

const row = (name: string, over: Partial<RepoJob> = {}): RepoJob => ({
  id: name,
  kind: "git",
  name,
  state: "incomplete",
  op: "worktree",
  startedAt: "2026-12-07T00:00:00Z",
  ...over,
});

const answer = (d: unknown) => vi.mocked(api).mockResolvedValue(d as never);

describe("watchWorktreePointers", () => {
  const refresh = vi.fn(async (): Promise<RepoJob[]> => []);

  beforeEach(() => {
    vi.mocked(toast).mockClear();
    vi.mocked(api).mockReset();
    refresh.mockClear();
    useRepoJobsStore.setState({ refresh });
    setTenant("here");
  });

  it("announces the row of the worktree just made, once, and brings the panel up to date", async () => {
    answer({ jobs: [row("app@other"), row("app@mine")] });
    await watchWorktreePointers()("app@mine");
    expect(toast).toHaveBeenCalledTimes(1);
    expect(vi.mocked(toast).mock.calls[0][0]).toContain("app@mine");
    await vi.waitFor(() => expect(refresh).toHaveBeenCalledTimes(2));
  });

  it("says nothing for another worktree's row, a clone's or a running import's", async () => {
    answer({ jobs: [row("app@other"), row("app@mine", { op: undefined }), row("app@mine", { state: "running" })] });
    await watchWorktreePointers()("app@mine");
    expect(toast).not.toHaveBeenCalled();
  });

  it("does not go by the store's list, which keeps an old row when a read fails", async () => {
    refresh.mockResolvedValue([row("app@mine")]);
    answer({ error: { code: "bad_gateway" } });
    await watchWorktreePointers()("app@mine");
    vi.mocked(api).mockRejectedValue(new Error("network"));
    await watchWorktreePointers()("app@mine");
    expect(toast).not.toHaveBeenCalled();
    refresh.mockResolvedValue([]);
  });

  it("stays quiet when the tenant changed since before the request", async () => {
    answer({ jobs: [row("app@mine")] });
    const announce = watchWorktreePointers();
    setTenant("another");
    await announce("app@mine");
    expect(toast).not.toHaveBeenCalled();
  });

  it("asks nothing without a folder name", async () => {
    await watchWorktreePointers()("");
    expect(api).not.toHaveBeenCalled();
    expect(refresh).not.toHaveBeenCalled();
  });
});
