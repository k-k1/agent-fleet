// The sessions poll stands down while the push channel is healthy, except while the list on screen
// was asked for another fold scope: the Active view's folds are inert until a list for the scope
// now arrives, and a read that failed after a switch has to be retried even though no frame comes.
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const values = new Map<string, string>();
vi.stubGlobal("localStorage", {
  getItem: (key: string) => values.get(key) ?? null,
  setItem: (key: string, value: string) => values.set(key, value),
  removeItem: (key: string) => values.delete(key),
});
vi.stubGlobal("document", { baseURI: "http://localhost/", hidden: false });
const fetchMock = vi.fn<() => Promise<Response>>();
vi.stubGlobal("window", { fetch: fetchMock });
vi.stubGlobal("fetch", fetchMock);

let healthy = true;
vi.mock("../../core/push/events.ts", () => ({ pushHealthy: () => healthy, pushStamp: () => 0 }));
vi.mock("../../ui/toast.ts", () => ({ toast: () => {}, dismissToast: () => {} }));

let store: typeof import("./store.ts");
let fold: typeof import("../../lib/foldStore.ts");
let workspace: typeof import("../../core/store/workspace.ts");
beforeAll(async () => {
  store = await import("./store.ts");
  fold = await import("../../lib/foldStore.ts");
  workspace = await import("../../core/store/workspace.ts");
});

const jsonResponse = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
const list = () => jsonResponse({ sessions: [{ name: "spoll1", kind: "shell", alive: true }] });

let stop: (() => void) | null = null;
beforeEach(() => {
  vi.useFakeTimers();
  fetchMock.mockReset();
  healthy = true;
  (document as { hidden: boolean }).hidden = false;
  fold.setFoldScope({ user: "u", tenant: "t1" });
  workspace.useWorkspaceStore.setState({ state: "running" });
  store.useSessionsStore.setState({ sessions: [], owner: null, loaded: false });
});
afterEach(() => {
  stop?.();
  stop = null;
  vi.useRealTimers();
});

describe("startSessionsPolling", () => {
  it("stands down while push is healthy and the list is for the scope now", async () => {
    fetchMock.mockImplementation(async () => list());
    store.useSessionsStore.setState({ owner: fold.foldScopeKey() });
    stop = store.startSessionsPolling();
    await vi.advanceTimersByTimeAsync(12_000);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("asks for the new scope's list at once on a switch, and again until it arrives, whatever push says", async () => {
    store.useSessionsStore.setState({ owner: fold.foldScopeKey() });
    stop = store.startSessionsPolling();
    fetchMock.mockResolvedValueOnce(new Response("bad gateway", { status: 502 }));
    fold.setFoldScope({ tenant: "t2" });
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    // The read failed: the owner is still the previous scope's and the folds stay inert.
    expect(store.sessionListIsCurrent(store.useSessionsStore.getState().owner, fold.foldScopeKey())).toBe(false);
    fetchMock.mockResolvedValueOnce(list());
    await vi.advanceTimersByTimeAsync(4000);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(store.sessionListIsCurrent(store.useSessionsStore.getState().owner, fold.foldScopeKey())).toBe(true);
    // Current again: push is trusted, the poll stands down.
    await vi.advanceTimersByTimeAsync(12_000);
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("asks again for a whoami that lands late (user changes, tenant does not)", async () => {
    store.useSessionsStore.setState({ owner: fold.foldScopeKey() });
    stop = store.startSessionsPolling();
    fetchMock.mockResolvedValueOnce(list());
    fold.setFoldScope({ user: "u2" });
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(store.useSessionsStore.getState().owner).toBe(fold.foldScopeKey());
  });

  // No push (an old CP's 404) and a stopped workspace: the poll is off, yet a list left over from
  // another scope must still be replaced, and the policy goes back once it is.
  it("retries a failed read after a switch while the workspace is stopped, then stands down again", async () => {
    workspace.useWorkspaceStore.setState({ state: "stopped" });
    healthy = false;
    store.useSessionsStore.setState({ owner: fold.foldScopeKey() });
    stop = store.startSessionsPolling();
    await vi.advanceTimersByTimeAsync(8000);
    expect(fetchMock).not.toHaveBeenCalled();
    fetchMock.mockResolvedValueOnce(new Response("bad gateway", { status: 502 }));
    fold.setFoldScope({ tenant: "t2" });
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    fetchMock.mockResolvedValueOnce(list());
    await vi.advanceTimersByTimeAsync(4000);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(store.sessionListIsCurrent(store.useSessionsStore.getState().owner, fold.foldScopeKey())).toBe(true);
    await vi.advanceTimersByTimeAsync(12_000);
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("asks nothing while the tab is hidden, and asks once it is shown again", async () => {
    store.useSessionsStore.setState({ owner: fold.foldScopeKey() });
    stop = store.startSessionsPolling();
    (document as { hidden: boolean }).hidden = true;
    fold.setFoldScope({ tenant: "t2" });
    await vi.advanceTimersByTimeAsync(12_000);
    expect(fetchMock).not.toHaveBeenCalled();
    (document as { hidden: boolean }).hidden = false;
    fetchMock.mockResolvedValueOnce(list());
    await vi.advanceTimersByTimeAsync(4000);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(store.useSessionsStore.getState().owner).toBe(fold.foldScopeKey());
  });
});
