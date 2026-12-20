import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

// The store imports the api client, which binds window.fetch, reads localStorage and
// resolves URLs against document.baseURI at module load — stub all three before importing.
const values = new Map<string, string>();
vi.stubGlobal("localStorage", {
  getItem: (key: string) => values.get(key) ?? null,
  setItem: (key: string, value: string) => values.set(key, value),
  removeItem: (key: string) => values.delete(key),
});
vi.stubGlobal("document", { baseURI: "http://localhost/" });
const fetchMock = vi.fn<() => Promise<Response>>();
vi.stubGlobal("window", { fetch: fetchMock });
vi.stubGlobal("fetch", fetchMock);

let setTenant: typeof import("../../core/api/client.ts")["setTenant"];
const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });

let useRepoJobsStore: typeof import("./jobs.ts")["useRepoJobsStore"];

beforeAll(async () => {
  ({ useRepoJobsStore } = await import("./jobs.ts"));
  ({ setTenant } = await import("../../core/api/client.ts"));
});

const job = (id: string) => ({ id, kind: "git" as const, name: id, state: "running" as const, startedAt: "" });

beforeEach(() => {
  fetchMock.mockReset();
  useRepoJobsStore.getState().reset();
  setTenant("alpha");
});

const deferFetch = () => {
  let answer!: (response: Response) => void;
  fetchMock.mockReturnValueOnce(new Promise<Response>((resolve) => { answer = resolve; }));
  return answer;
};
const nextTurn = () => new Promise<void>((resolve) => setTimeout(resolve, 0));

it.each([true, false])("refreshes past an in-flight poll after a mutation (poll returns first: %s)", async (pollFirst) => {
  const pointers = { ...job("pointers"), state: "incomplete", op: "worktree" } as const;
  const unrelated = { ...job("other"), state: "failed" } as const;
  useRepoJobsStore.setState({ jobs: [pointers, unrelated] });
  const answerPoll = deferFetch();
  const answerFresh = deferFetch();
  const poll = useRepoJobsStore.getState().refresh();
  const fresh = useRepoJobsStore.getState().refresh({ afterMutation: true });
  expect(fetchMock).toHaveBeenCalledTimes(2);

  if (pollFirst) {
    let pollSettled = false;
    void poll.then(() => { pollSettled = true; });
    answerPoll(json({ jobs: [pointers] }));
    await nextTurn();
    expect(pollSettled).toBe(false);
    expect(useRepoJobsStore.getState().jobs).toEqual([pointers, unrelated]);
  }
  answerFresh(json({ jobs: [unrelated] }));
  await fresh;
  if (!pollFirst) answerPoll(json({ jobs: [pointers] }));
  expect(await poll).toEqual([unrelated]);
  expect(useRepoJobsStore.getState().jobs).toEqual([unrelated]);
});

it.each([true, false])("keeps jobs and allows a retry after a network failure (after mutation: %s)", async (afterMutation) => {
  const pointers = { ...job("pointers"), state: "incomplete", op: "worktree" } as const;
  useRepoJobsStore.setState({ jobs: [pointers] });
  fetchMock.mockRejectedValueOnce(new Error("network"));
  expect(await useRepoJobsStore.getState().refresh({ afterMutation })).toEqual([pointers]);
  expect(useRepoJobsStore.getState().jobs).toEqual([pointers]);

  fetchMock.mockResolvedValueOnce(json({ jobs: [] }));
  await useRepoJobsStore.getState().refresh();
  expect(fetchMock).toHaveBeenCalledTimes(2);
  expect(useRepoJobsStore.getState().jobs).toEqual([]);
});

describe("repo jobs across a tenant switch", () => {
  it.each([true, false])("drops the old list when a tenant changes (new GET pending: %s)", async (pendingNewTenant) => {
    const answer = deferFetch();
    const pending = useRepoJobsStore.getState().refresh();
    setTenant("beta");
    useRepoJobsStore.getState().reset();
    const answerNew = pendingNewTenant ? deferFetch() : undefined;
    const fresh = answerNew ? useRepoJobsStore.getState().refresh() : undefined;
    answer(json({ jobs: [job("alpha-job")] }));
    const oldResult = await Promise.race([pending, nextTurn().then(() => "still pending")]);
    expect(oldResult).toEqual([]);
    expect(useRepoJobsStore.getState().jobs).toEqual([]);
    if (answerNew) {
      answerNew(json({ jobs: [job("beta-job")] }));
      expect(await fresh).toEqual([job("beta-job")]);
    }
  });

  it("does not hand the old tenant's in-flight request to a refresh after the switch", async () => {
    setTenant("alpha");
    fetchMock.mockReturnValueOnce(new Promise<Response>(() => {})); // never answers
    void useRepoJobsStore.getState().refresh();
    setTenant("beta");
    useRepoJobsStore.getState().reset();
    fetchMock.mockResolvedValueOnce(json({ jobs: [job("beta-job")] }));
    await useRepoJobsStore.getState().refresh();
    expect(useRepoJobsStore.getState().jobs.map((j) => j.id)).toEqual(["beta-job"]);
  });
});
