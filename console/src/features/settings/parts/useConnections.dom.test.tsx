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
const { subscribeUsage } = await import("../../../app/wsbar/usageAll.ts");
const { readingsFor, recordUsageReading, useUsageReadings } = await import("../../../app/wsbar/usageReadings.ts");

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
  // Another member: forgets the last logins seen, or the next test's would count as a change.
  tenantStore.setState((s) => ({ identityRev: s.identityRev + 1 }));
  useUsageReadings.setState({ tenant: "", byKind: {} });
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

  it("sends no retry once the snapshot was reset, whose answer would be dropped", async () => {
    vi.useFakeTimers();
    try {
      api.mockImplementation(() => Promise.resolve({ error: { code: "http_503", message: "down" } }));
      await mount();
      act(() => latest!.reload());
      await act(() => vi.advanceTimersByTimeAsync(1300));
      expect(api).toHaveBeenCalledTimes(2); // it does retry while it is the current one
      act(() => resetConnectionsCache());
      await act(() => vi.advanceTimersByTimeAsync(5000));
      expect(api).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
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

  describe("a reload that runs out of retries", () => {
    const down = { error: { code: "http_503", message: "down" } };
    // Drives a reload to its last attempt: the first two answer 503 at once, the third stays out.
    async function reloadToLastAttempt() {
      vi.useFakeTimers();
      const last: Array<(v: unknown) => void> = [];
      let calls = 0;
      api.mockImplementation(() => (++calls <= 2 ? Promise.resolve(down) : new Promise((r) => last.push(r))));
      await mount();
      await act(async () => latest!.reload());
      await act(async () => vi.advanceTimersByTimeAsync(1200));
      await act(async () => vi.advanceTimersByTimeAsync(1200));
      expect(last).toHaveLength(1);
      return { last, calls: () => calls };
    }
    afterEach(() => vi.useRealTimers());

    it("marks the page failed when nothing newer answered", async () => {
      const { last } = await reloadToLastAttempt();
      const failures = latest!.failures;
      await act(async () => last[0](down));
      expect(latest!.lastOk).toBe(false);
      expect(latest!.failures).toBe(failures + 1);
      expect(latest!.failed).toBe(true);
    });

    it("does not override a refresh that started later and already published", async () => {
      const { last } = await reloadToLastAttempt();
      const failures = latest!.failures;
      const answered = latest!.answered;
      // The quiet refresh starts after the reload's last attempt and answers first.
      api.mockImplementationOnce(() => Promise.resolve({ opencode: { connected: true } }));
      await act(async () => {
        expect(await latest!.refresh()).toBe(true);
      });
      expect(latest!.lastOk).toBe(true);
      expect(latest!.answered).toBe(answered + 1);

      await act(async () => last[0](down)); // the reload's final failure arrives late
      expect(latest!.lastOk).toBe(true);
      expect(latest!.failures).toBe(failures);
      expect(latest!.failed).toBe(false);
      expect(latest!.conns).toEqual({ opencode: { connected: true } });
    });
  });

  for (const [kind, was, now] of [
    ["claude", { claude: { connected: true, email: "a@example.com" } }, { claude: { connected: true, email: "b@example.com" } }],
    ["muse", { muse: { connected: true } }, { muse: { connected: false } }],
    ["copilot", { copilot: { connected: true }, github: { username: "a" } }, { copilot: { connected: true }, github: { username: "b" } }],
  ] as const) {
    for (const each of [false, true]) {
      it(`drops what was read for the former login of ${kind}, a late answer too, and reads again${each ? " (old Agent)" : ""}`, async () => {
        let conns: unknown = was;
        const out: Array<(pct: number) => void> = [];
        const endpoint = `api/${kind}/usage`;
        api.mockImplementation((path: string) => {
          if (path === "api/connections") return Promise.resolve(conns);
          if (each && path.startsWith("api/usage/all")) return Promise.resolve({ error: { code: "http_404" } });
          return new Promise((r) => out.push((pct) => {
            const u = { ok: true, authed: true, fiveHour: { pct, resetsAt: "x" } };
            r(each ? u : { kinds: { [kind]: u } });
          }));
        });
        const pct = () => readingsFor(useUsageReadings.getState(), "a")[kind]?.reading.fiveHour?.pct;
        const off = subscribeUsage("a", kind, endpoint, (d) => recordUsageReading("a", kind, d));
        try {
          await mount();
          await act(async () => latest!.reload());
          await flush();
          recordUsageReading("a", kind, { ok: true, fiveHour: { pct: 91, resetsAt: "x" } });
          recordUsageReading("a", "codex", { ok: true, fiveHour: { pct: 7, resetsAt: "x" } });
          expect(pct()).toBe(91);
          expect(out.length).toBe(1);
          conns = now;
          await act(async () => latest!.reload());
          await flush();
          expect(pct()).toBeUndefined();
          expect(readingsFor(useUsageReadings.getState(), "a").codex).toBeDefined();
          expect(out.length).toBe(2);
          out[0](92);
          await flush();
          expect(pct()).toBeUndefined();
          out[1](12);
          await flush();
          expect(pct()).toBe(12);
        } finally {
          off();
        }
      });
    }
  }

  // The limits are polled from the start, the connections only once something asks for them.
  it("keeps a reading from before the first answer only when it names the account signed in", async () => {
    const limits: string[] = [];
    api.mockImplementation((path: string) => {
      if (path === "api/connections")
        return Promise.resolve({ claude: { connected: true, email: "a@example.com" }, codex: { connected: true, email: "b@example.com" }, muse: { connected: true }, agy: { connected: false } });
      limits.push(path);
      return new Promise(() => {});
    });
    const fiveHour = { pct: 91, resetsAt: "x" };
    recordUsageReading("a", "claude", { ok: true, user: "A@example.com", fiveHour });
    recordUsageReading("a", "codex", { ok: true, user: "a@example.com", fiveHour });
    recordUsageReading("a", "muse", { ok: true, fiveHour });
    recordUsageReading("a", "agy", { ok: false, authed: false });
    const offs = ["claude", "codex", "muse", "agy"].map((k) => subscribeUsage("a", k, `api/${k}/usage`, (d) => recordUsageReading("a", k, d)));
    try {
      await flush();
      limits.length = 0;
      await mount();
      await act(async () => latest!.reload());
      await flush();
      expect(Object.keys(readingsFor(useUsageReadings.getState(), "a")).sort()).toEqual(["agy", "claude"]);
      expect(limits.map((p) => new URLSearchParams(p.split("?")[1]).get("kind"))).toEqual(["codex", "muse"]);
    } finally {
      offs.forEach((off) => off());
    }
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
