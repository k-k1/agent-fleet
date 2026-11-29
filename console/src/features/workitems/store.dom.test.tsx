import { beforeEach, describe, expect, it, vi } from "vitest";

const workItemList = vi.fn();
const workItemRefresh = vi.fn();
vi.mock("./api.ts", () => ({
  workItemList: (...a: unknown[]) => workItemList(...a),
  workItemRefresh: (...a: unknown[]) => workItemRefresh(...a),
}));
vi.mock("../../core/push/events.ts", () => ({ pushHealthy: () => false }));

const { useWorkItemStore } = await import("./store.ts");

const body = (fetchedAt: string) => ({ items: [], queries: [], sessions: [], fetchedAt, running: true });
const shown = () => useWorkItemStore.getState().payload?.fetchedAt;

// A GET started while the push stream was down can land after the reconnecting stream's first
// frame; the stream sends changes only, so the older answer would stay on screen (#5512).
describe("work item store revision guard", () => {
  beforeEach(() => {
    workItemList.mockReset();
    useWorkItemStore.getState().reset();
  });

  it("applies a GET nothing overtook", async () => {
    workItemList.mockResolvedValue(body("rest"));
    await useWorkItemStore.getState().refresh();
    expect(shown()).toBe("rest");
    expect(useWorkItemStore.getState().loaded).toBe(true);
  });

  it("drops a GET answer that lands after a push frame applied meanwhile", async () => {
    let release: (v: unknown) => void = () => {};
    workItemList.mockImplementationOnce(() => new Promise((r) => (release = r)));
    const get = useWorkItemStore.getState().refresh();
    useWorkItemStore.getState().applyPush(body("push"));
    release(body("rest-older"));
    await get;
    expect(shown()).toBe("push");
  });

  it("drops the failure of a superseded GET too, and a later GET applies again", async () => {
    let fail: (e: unknown) => void = () => {};
    workItemList.mockImplementationOnce(() => new Promise((_, rej) => (fail = rej)));
    const get = useWorkItemStore.getState().refresh();
    useWorkItemStore.getState().applyPush(body("push"));
    fail(new Error("down"));
    await get;
    expect(useWorkItemStore.getState().loadErr).toBe("");
    workItemList.mockResolvedValue(body("rest-next"));
    await useWorkItemStore.getState().refresh();
    expect(shown()).toBe("rest-next");
  });

  it("drops the older of two overlapping GETs", async () => {
    const rel: ((v: unknown) => void)[] = [];
    workItemList.mockImplementation(() => new Promise((r) => rel.push(r)));
    const a = useWorkItemStore.getState().refresh();
    const b = useWorkItemStore.getState().refresh();
    rel[1](body("second"));
    await b;
    rel[0](body("first"));
    await a;
    expect(shown()).toBe("second");
  });
});
