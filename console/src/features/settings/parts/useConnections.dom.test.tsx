// useConnections: one shared snapshot with one request generation — latest reload wins across
// consumers, and a workspace stop clears it even when no consumer is mounted.
import { describe, it, expect, afterEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { create } from "zustand";

const api = vi.fn();
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (...args: unknown[]) => api(...args),
}));
const wsStore = create<{ state: string }>(() => ({ state: "running" }));
vi.mock("../../../core/store/workspace.ts", () => ({ useWorkspaceStore: wsStore }));

const tenantStore = create<{ tenant: string; identityRev: number }>(() => ({ tenant: "a", identityRev: 0 }));
vi.mock("../../../core/store/tenant.ts", () => ({ useTenantStore: tenantStore }));

const { useConnections, resetConnectionsCache } = await import("./useConnections.ts");
const { useSettingsUI } = await import("../store.ts");

let latest: ReturnType<typeof useConnections> | null = null;
function Probe() {
  latest = useConnections();
  return null;
}
const roots: Root[] = [];
async function mount() {
  const host = document.createElement("div");
  const root = createRoot(host);
  roots.push(root);
  await act(async () => root.render(<Probe />));
}
const flush = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });

afterEach(() => {
  roots.splice(0).forEach((r) => act(() => r.unmount()));
  resetConnectionsCache();
  wsStore.setState({ state: "running" });
  api.mockReset();
  latest = null;
});

function deferred() {
  const reqs: Array<(v: unknown) => void> = [];
  api.mockImplementation(() => new Promise((r) => reqs.push(r)));
  return reqs;
}

describe("useConnections", () => {
  it("refresh fetches again without telling the global listeners; reload tells them", async () => {
    api.mockImplementation(() => Promise.resolve({ opencode: { connected: true } }));
    await mount();
    const tick = () => useSettingsUI.getState().connTick;
    const before = tick();
    await act(async () => {
      await latest!.refresh();
    });
    expect(api).toHaveBeenCalledWith("api/connections");
    expect(latest!.conns).toEqual({ opencode: { connected: true } });
    expect(tick()).toBe(before);
    act(() => latest!.reload());
    await flush();
    expect(tick()).toBe(before + 1);
  });

  it("refresh failing leaves the page's state alone, and does not cancel a reload already out", async () => {
    api.mockImplementation(() => Promise.resolve({ opencode: { connected: true } }));
    await mount();
    act(() => latest!.reload());
    await flush();
    const { answered, failures } = latest!;
    expect(latest!.lastOk).toBe(true);

    api.mockImplementation(() => Promise.resolve({ error: { code: "http_503", message: "down" } }));
    let ok: boolean | undefined;
    await act(async () => {
      ok = await latest!.refresh();
    });
    expect(ok).toBe(false);
    expect(latest!.lastOk).toBe(true);
    expect(latest!.failures).toBe(failures);
    expect(latest!.answered).toBe(answered);
    expect(latest!.conns).toEqual({ opencode: { connected: true } });

    const reqs = deferred();
    let quiet: Promise<boolean> = Promise.resolve(true);
    act(() => {
      latest!.reload();
      quiet = latest!.refresh();
    });
    await act(async () => reqs[1]({ error: { code: "http_503", message: "down" } }));
    await act(async () => reqs[0]({ opencode: { connected: false } }));
    await flush();
    expect(await quiet).toBe(false);
    expect(latest!.conns).toEqual({ opencode: { connected: false } });
  });

  it("keeps the newer answer when a reload started earlier answers after a refresh", async () => {
    const reqs = deferred();
    await mount();
    act(() => {
      latest!.reload(); // started first
      void latest!.refresh();
    });
    await act(async () => reqs[1]({ opencode: { launch_ready: false } }));
    await act(async () => reqs[0]({ opencode: { launch_ready_pending: true } }));
    await flush();
    expect(latest!.conns).toEqual({ opencode: { launch_ready: false } });
  });

  it("lets the latest reload win when an older request answers last", async () => {
    const reqs = deferred();
    await mount();
    act(() => latest!.reload()); // old request, e.g. from an earlier mount
    await mount();
    act(() => latest!.reload()); // after a login: the newer state
    await act(async () => reqs[1]({ cursor: { connected: true } }));
    await act(async () => reqs[0]({ cursor: { connected: false } })); // slow, stale
    await flush();
    expect(latest!.conns).toEqual({ cursor: { connected: true } });
  });

  it("clears the snapshot when the workspace stops with no consumer mounted, and drops an old answer", async () => {
    const reqs = deferred();
    await mount();
    act(() => latest!.reload());
    await act(async () => reqs[0]({ a: 1 }));
    expect(latest!.conns).toEqual({ a: 1 });
    act(() => latest!.reload()); // request out
    roots.splice(0).forEach((r) => act(() => r.unmount())); // nobody mounted
    act(() => wsStore.setState({ state: "stopped" }));
    await act(async () => reqs[1]({ a: 2 })); // answers after the reset
    await mount();
    expect(latest!.conns).toBeNull();
  });

  it("drops the snapshot and in-flight answers when the tenant or the member changes", async () => {
    for (const change of [() => tenantStore.setState({ tenant: "b" }), () => tenantStore.setState((x) => ({ identityRev: x.identityRev + 1 }))]) {
      const reqs = deferred();
      await mount();
      act(() => latest!.reload());
      await act(async () => reqs[0]({ email: "a@example.com" }));
      expect(latest!.conns).toEqual({ email: "a@example.com" });
      act(() => latest!.reload());
      act(() => change());
      await act(async () => reqs[1]({ email: "late@example.com" }));
      expect(latest!.conns).toBeNull();
      roots.splice(0).forEach((r) => act(() => r.unmount()));
    }
  });
});
