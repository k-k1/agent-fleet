// useMemberCatalog fails closed: a failed request leaves no kinds, and a new principal never sees
// the previous one's catalogue, even before its own answer arrives.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const pending: { resolve: (v: unknown) => void; reject: (e: unknown) => void }[] = [];
vi.mock("../../../core/api/client.ts", () => ({
  api: () => new Promise((resolve, reject) => pending.push({ resolve, reject })),
  apiJSON: async () => ({}),
  getTenant: () => "",
  getUser: () => "",
}));

const { useMemberCatalog, parseMemberCatalog, CATALOG_REFRESH_MS } = await import("./memberCatalog.ts");
const { useTenantStore } = await import("../../../core/store/tenant.ts");

let root: Root | null = null;
let host: HTMLDivElement;
let seen: ReturnType<typeof useMemberCatalog> | null = null;

function Probe() {
  seen = useMemberCatalog(true);
  return null;
}

const answer = (kind: string) => ({ kinds: [{ kind }], access: { policyConfirmed: true } });
const flush = async () => {
  for (let i = 0; i < 3; i++) await act(async () => void (await Promise.resolve()));
};

beforeEach(() => {
  pending.length = 0;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root?.unmount());
  // A request left unanswered stays in flight for its principal, and the next test would ride it.
  for (const p of pending) p.reject(new Error("over"));
  await flush();
  root = null;
  host.remove();
});

describe("useMemberCatalog", () => {
  it("is pending, then holds the answer, and drops it when a later request fails", async () => {
    await act(async () => root!.render(<Probe />));
    expect(seen!.kinds).toBeNull();
    expect(seen!.pending).toBe(true);
    pending[0].resolve(answer("claude"));
    await flush();
    expect([...seen!.kinds!.keys()]).toEqual(["claude"]);
    await act(async () => void seen!.refresh());
    pending[pending.length - 1].reject(new Error("network"));
    await flush();
    expect(seen!.kinds).toBeNull();
    expect(seen!.pending).toBeFalsy();
  });

  it("takes the answer to what another mounted reader asks, with one request", async () => {
    let other: ReturnType<typeof useMemberCatalog> | null = null;
    const Other = () => {
      other = useMemberCatalog(true);
      return null;
    };
    await act(async () => root!.render(<><Probe /><Other /></>));
    expect(pending).toHaveLength(1);
    pending[0].resolve(answer("claude"));
    await flush();
    await act(async () => void other!.refresh());
    expect(pending).toHaveLength(2);
    pending[1].resolve(answer("codex"));
    await flush();
    expect([...seen!.kinds!.keys()]).toEqual(["codex"]);
    expect([...other!.kinds!.keys()]).toEqual(["codex"]);
  });

  it("keeps its catalogue when another reader's request fails, and still closes in time", async () => {
    vi.useFakeTimers();
    try {
      const Other = () => {
        useMemberCatalog(true);
        return null;
      };
      await act(async () => root!.render(<Probe />));
      pending[0].resolve(answer("claude"));
      await flush();
      await act(async () => root!.render(<><Probe /><Other /></>));
      expect(pending).toHaveLength(2);
      pending[1].reject(new Error("network"));
      await flush();
      expect([...seen!.kinds!.keys()]).toEqual(["claude"]);
      // Its own requests go on as before; none is answered for a whole period.
      await act(async () => void (await vi.advanceTimersByTimeAsync(2 * CATALOG_REFRESH_MS)));
      expect(seen!.kinds).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not let an older request of its own replace the newer catalogue it took", async () => {
    let other: ReturnType<typeof useMemberCatalog> | null = null;
    const Other = () => {
      other = useMemberCatalog(true);
      return null;
    };
    await act(async () => root!.render(<><Probe /><Other /></>));
    pending[0].resolve(answer("claude"));
    await flush();
    await act(async () => void seen!.refresh());
    await act(async () => void other!.refresh());
    pending[2].resolve(answer("codex"));
    await flush();
    pending[1].resolve(answer("claude"));
    await flush();
    expect([...seen!.kinds!.keys()]).toEqual(["codex"]);
  });

  it("never shows the previous principal's catalogue after an identity switch", async () => {
    await act(async () => root!.render(<Probe />));
    pending[0].resolve(answer("claude"));
    await flush();
    expect(seen!.kinds?.has("claude")).toBe(true);
    await act(async () => useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 })));
    expect(seen!.kinds).toBeNull();
    // The old principal's late answer is not taken either.
    const fresh = pending[pending.length - 1];
    fresh.resolve(answer("codex"));
    await flush();
    expect([...seen!.kinds!.keys()]).toEqual(["codex"]);
  });
});

// The gate every member screen filters by (ADR 0138 D10a, D12): a catalogue is trusted only when
// the Agent vouches that it is filtered by the policy in force.
describe("parseMemberCatalog", () => {
  const kinds = [{ kind: "claude", routes: ["anthropic-api"] }];

  it("refuses an answer that is not confirmed, has no access block, or is not a catalogue", () => {
    expect(parseMemberCatalog({ kinds, access: { policyConfirmed: false } })).toBeNull();
    expect(parseMemberCatalog({ kinds, access: {} })).toBeNull();
    // An older Agent: the same kinds, no access summary.
    expect(parseMemberCatalog({ kinds })).toBeNull();
    expect(parseMemberCatalog({ error: { code: "http_502" } })).toBeNull();
    expect(parseMemberCatalog(null)).toBeNull();
  });

  it("reads a confirmed answer: kinds, the two lines and the addable routes", () => {
    const c = parseMemberCatalog({
      kinds: [...kinds, { nokind: true }],
      access: { policyConfirmed: true, noRouteAvailable: false, allOffByOwnSettings: true, someOffByOwnSettings: true, addableRoutes: ["member-llamacpp", 3], restricted: true },
    });
    expect(c).not.toBeNull();
    expect([...c!.kinds!.keys()]).toEqual(["claude"]);
    expect(c!.allOff).toBe(true);
    expect(c!.hiddenByOwn).toBe(true);
    expect(c!.noRoute).toBe(false);
    expect([...c!.addable]).toEqual(["member-llamacpp"]);
    expect(c!.restricted).toBe(true);
    expect(parseMemberCatalog({ kinds: [], access: { policyConfirmed: true, noRouteAvailable: true } })!.noRoute).toBe(true);
  });
});
