import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const workItemList = vi.fn();
const workItemRefresh = vi.fn();
vi.mock("./api.ts", () => ({
  workItemList: (...a: unknown[]) => workItemList(...a),
  workItemRefresh: (...a: unknown[]) => workItemRefresh(...a),
}));
vi.mock("../../core/push/events.ts", () => ({ pushHealthy: () => false }));

const { SETTLE_MS, ensureWorkItems, useWorkItemStore } = await import("./store.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");

const body = (fetchedAt: string) => ({ items: [], queries: [], sessions: [], fetchedAt, running: true });
const shown = () => useWorkItemStore.getState().payload?.fetchedAt;

const deferred = () => {
  let resolve: (v: unknown) => void = () => {};
  let reject: (e: unknown) => void = () => {};
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
};
const state = () => useWorkItemStore.getState();

// A GET started while the push stream was down can land after the reconnecting stream's first
// frame; the stream sends changes only, so the older answer would stay on screen (#5512). An
// overtaken GET is not dropped for good either: a read that starts after the frame is at least as
// new as it, so the store reads again.
describe("work item store revision guard", () => {
  beforeEach(() => {
    workItemList.mockReset();
    workItemRefresh.mockReset();
    state().reset();
  });

  it("applies a GET nothing overtook", async () => {
    workItemList.mockResolvedValue(body("rest"));
    expect(await state().refresh()).toBe(true);
    expect(shown()).toBe("rest");
    expect(state().loaded).toBe(true);
    expect(workItemList).toHaveBeenCalledTimes(1);
  });

  it("reports a failed list read and keeps the existing payload", async () => {
    state().applyPush(body("push"));
    workItemList.mockResolvedValue({ error: { code: "unavailable", message: "Try again" } });
    expect(await state().refresh()).toBe(false);
    expect(shown()).toBe("push");
    expect(state().loadErr).toBe("Try again");
  });

  it("does not apply a GET a push frame overtook, but reads again and applies that", async () => {
    const first = deferred();
    workItemList.mockImplementationOnce(() => first.promise).mockResolvedValueOnce(body("rest-reread"));
    const get = state().refresh();
    state().applyPush(body("push"));
    first.resolve(body("rest-older"));
    expect(await get).toBe(true);
    expect(workItemList).toHaveBeenCalledTimes(2);
    expect(shown()).toBe("rest-reread");
  });

  it("keeps a newer GET answer when a stale push frame arrives while it waits", async () => {
    // The CP cache was already new when the GET started; the frame was generated before it.
    const first = deferred();
    workItemList.mockImplementationOnce(() => first.promise).mockResolvedValueOnce(body("cache-new"));
    const get = state().refresh();
    state().applyPush(body("stale-frame"));
    first.resolve(body("cache-new"));
    await get;
    expect(shown()).toBe("cache-new");
  });

  describe("when every read is overtaken", () => {
    beforeEach(() => vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] }));
    afterEach(() => vi.useRealTimers());

    it("gives up after a few tries, then reads once more later and converges", async () => {
      let overtaken = true;
      workItemList.mockImplementation(async () => {
        if (overtaken) state().applyPush(body("push"));
        return body("cache-final");
      });
      expect(await state().refresh()).toBe(false);
      expect(workItemList).toHaveBeenCalledTimes(3);
      expect(shown()).toBe("push");
      overtaken = false; // the pushes stopped
      await vi.advanceTimersByTimeAsync(SETTLE_MS);
      expect(workItemList).toHaveBeenCalledTimes(4);
      expect(shown()).toBe("cache-final");
      await vi.advanceTimersByTimeAsync(60000);
      expect(workItemList).toHaveBeenCalledTimes(4); // one settle read, not a loop
    });

    it("does not chain settle reads under sustained pushes", async () => {
      workItemList.mockImplementation(async () => {
        state().applyPush(body("push"));
        return body("rest");
      });
      await state().refresh();
      expect(workItemList).toHaveBeenCalledTimes(3);
      await vi.advanceTimersByTimeAsync(SETTLE_MS * 200);
      expect(workItemList).toHaveBeenCalledTimes(4); // one settle try, overtaken, no new timer
    });

    it("skips the settle read while the tab is hidden", async () => {
      workItemList.mockImplementation(async () => {
        state().applyPush(body("push"));
        return body("rest");
      });
      Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
      try {
        await state().refresh();
        await vi.advanceTimersByTimeAsync(SETTLE_MS * 3);
        expect(workItemList).toHaveBeenCalledTimes(3);
      } finally {
        delete (document as unknown as Record<string, unknown>).hidden;
      }
    });

    it("keeps one settle read pending however many GETs gave up, and reset cancels it", async () => {
      workItemList.mockImplementation(async () => {
        state().applyPush(body("push"));
        return body("rest");
      });
      await state().refresh();
      await state().refresh();
      expect(workItemList).toHaveBeenCalledTimes(6);
      state().reset();
      await vi.advanceTimersByTimeAsync(SETTLE_MS * 3);
      expect(workItemList).toHaveBeenCalledTimes(6);
      expect(state().payload).toBeNull();
    });
  });

  it("drops the failure of a superseded GET", async () => {
    const first = deferred();
    workItemList.mockImplementationOnce(() => first.promise);
    const get = state().refresh();
    state().applyPush(body("push"));
    first.reject(new Error("down"));
    expect(await get).toBe(false);
    expect(state().loadErr).toBe(""); // fresh data is on screen; the failure says nothing about it
    expect(shown()).toBe("push");
  });

  it("drops a GET that lands after reset", async () => {
    const first = deferred();
    workItemList.mockImplementationOnce(() => first.promise);
    const get = state().refresh();
    state().reset();
    first.resolve(body("old-workspace"));
    expect(await get).toBe(false);
    expect(state().payload).toBeNull();
    expect(workItemList).toHaveBeenCalledTimes(1);
  });
});

describe("work item store across a tenant switch", () => {
  beforeEach(() => {
    workItemList.mockReset();
    useTenantStore.setState({ tenant: "a" });
    state().reset();
  });

  it("drops the previous tenant's rows and an answer still on its way, with no view mounted", async () => {
    workItemList.mockResolvedValue(body("a-cache"));
    await state().refresh();
    const late = deferred();
    workItemList.mockImplementationOnce(() => late.promise);
    const get = state().refresh();
    useTenantStore.setState({ tenant: "b" });
    expect(state().payload).toBeNull();
    expect(state().loaded).toBe(false);
    late.resolve(body("a-late"));
    expect(await get).toBe(false);
    expect(state().payload).toBeNull();
  });

  it("lets the one-shot load ask again at once", async () => {
    workItemList.mockResolvedValue(body("a-cache"));
    await ensureWorkItems();
    useTenantStore.setState({ tenant: "b" });
    workItemList.mockResolvedValue(body("b-cache"));
    await ensureWorkItems();
    expect(shown()).toBe("b-cache");
  });

  it("drops the rows on a sign-in as another member in the same tenant", async () => {
    workItemList.mockResolvedValue(body("a-cache"));
    await state().refresh();
    useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 }));
    expect(state().payload).toBeNull();
  });

  it("does not let a one-shot load from before the switch clear the one after it", async () => {
    const old = deferred();
    const next = deferred();
    workItemList.mockImplementationOnce(() => old.promise).mockImplementationOnce(() => next.promise);
    const first = ensureWorkItems();
    useTenantStore.setState({ tenant: "b" });
    const second = ensureWorkItems();
    old.resolve(body("a-late"));
    await first;
    expect(ensureWorkItems()).toBe(second);
    next.resolve(body("b-cache"));
    await second;
    expect(shown()).toBe("b-cache");
  });

  it("keeps the rows when the tenant stays", async () => {
    workItemList.mockResolvedValue(body("a-cache"));
    await state().refresh();
    useTenantStore.setState({ superAdmin: true });
    expect(shown()).toBe("a-cache");
  });
});

describe("work item store forceRefresh races", () => {
  beforeEach(() => {
    workItemList.mockReset();
    workItemRefresh.mockReset();
    state().reset();
  });

  it("applies a forced refresh nothing overtook and clears refreshing", async () => {
    workItemRefresh.mockResolvedValue(body("forced"));
    const p = state().forceRefresh();
    expect(state().refreshing).toBe(true);
    await p;
    expect(shown()).toBe("forced");
    expect(state().refreshing).toBe(false);
  });

  it("does not revive a store that was reset while the forced refresh ran", async () => {
    const d = deferred();
    workItemRefresh.mockImplementationOnce(() => d.promise);
    const p = state().forceRefresh();
    state().reset();
    d.resolve(body("old-workspace"));
    await p;
    expect(state().payload).toBeNull();
    expect(state().loaded).toBe(false);
  });

  it("lets an old forced refresh neither clear a newer one's refreshing nor outlive a reset", async () => {
    const a = deferred();
    const b = deferred();
    workItemRefresh.mockImplementationOnce(() => a.promise).mockImplementationOnce(() => b.promise);
    const pa = state().forceRefresh();
    state().reset();
    const pb = state().forceRefresh();
    a.resolve(body("old-workspace"));
    await pa;
    expect(state().refreshing).toBe(true); // still the second one's
    expect(state().payload).toBeNull();
    b.resolve(body("new-workspace"));
    await pb;
    expect(shown()).toBe("new-workspace");
    expect(state().refreshing).toBe(false);
  });

  it("does not show the failure of a forced refresh (error answer or reject) once newer data was applied", async () => {
    const d = deferred();
    workItemRefresh.mockImplementationOnce(() => d.promise);
    const p = state().forceRefresh();
    state().applyPush(body("push"));
    d.resolve({ error: { code: "x", message: "boom" } });
    await p;
    expect(state().loadErr).toBe("");

    const e = deferred();
    workItemRefresh.mockImplementationOnce(() => e.promise);
    const q = state().forceRefresh();
    state().applyPush(body("push-2"));
    e.reject(new Error("down"));
    await q;
    expect(state().loadErr).toBe("");
    expect(state().refreshing).toBe(false);
  });

  it("still shows a forced refresh's failure when nothing newer was applied", async () => {
    workItemRefresh.mockRejectedValueOnce(new Error("down"));
    await state().forceRefresh();
    expect(state().loadErr).not.toBe("");
    workItemRefresh.mockResolvedValueOnce({ error: { code: "x", message: "boom" } });
    state().applyPush(body("ok"));
    await state().forceRefresh();
    expect(state().loadErr).not.toBe("");
  });

  it("does not overwrite a push frame applied meanwhile with the forced answer; it reads again", async () => {
    const d = deferred();
    workItemRefresh.mockImplementationOnce(() => d.promise);
    workItemList.mockResolvedValue(body("cache-now"));
    const p = state().forceRefresh();
    state().applyPush(body("push"));
    d.resolve(body("forced-older"));
    await p;
    expect(shown()).toBe("cache-now");
    expect(state().refreshing).toBe(false);
  });
});
