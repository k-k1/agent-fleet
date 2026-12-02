// The limit history is told the NEWEST answer of the Agent, not the chip's last good value. A
// chip that keeps showing account A's numbers across a failed read must still post the Agent's
// "signed out / another account, nothing observed yet" answer (an epoch-only `limits`), or the CP
// keeps A's row as current. Real useUsage and real useUsageResetNotify, with only the transport
// (the shared feed and the POST) replaced.
import { describe, it, expect, afterEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const apiJSON = vi.fn();
vi.mock("../../core/api/client.ts", async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
}));

let push: (d: unknown) => void = () => {};
vi.mock("./usageAll.ts", () => ({
  subscribeUsage: (_t: unknown, _k: string, _e: string, cb: (d: unknown) => void) => {
    push = cb;
    return () => {};
  },
  refreshUsage: () => Promise.resolve(),
}));
vi.mock("./usageReadings.ts", () => ({ recordUsageReading: () => {} }));

import { useUsage } from "./usageCommon.tsx";
import { useUsageResetNotify } from "../usageResetNotify.ts";

const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
let root: Root | null = null;
let shown: { ok?: boolean; fiveHour?: { pct: number } } | null = null;

function Probe() {
  const { usage, latest, refresh } = useUsage("t", { kind: "claude", endpoint: "api/claude/usage" });
  useUsageResetNotify({ kind: "claude", endpoint: "api/claude/usage" }, latest, refresh);
  shown = usage;
  return null;
}

const envelope = (epoch: string, units: unknown[]) => ({
  v: 1,
  kinds: { claude: { epoch, epochSince: "2026-10-12T08:00:00.000000000Z", units } },
});
const A = envelope("aaaaaaaaaaaaaaaa", [
  { unit: "5h", usedPct: 40, resetsAt: "2099-01-01T00:00:00Z", observedAt: "2026-10-12T11:50:00Z" },
]);
const B = envelope("bbbbbbbbbbbbbbbb", []);

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  apiJSON.mockReset();
});

describe("usage observation post uses the newest answer", () => {
  it("posts an epoch-only answer while the chip still shows the last good reading", async () => {
    g.IS_REACT_ACT_ENVIRONMENT = true;
    const host = document.createElement("div");
    root = createRoot(host);
    await act(async () => root!.render(<Probe />));

    await act(async () => push({ ok: true, authed: true, fiveHour: { pct: 40, resetsAt: "2099-01-01T00:00:00Z" }, limits: A }));
    expect(apiJSON).toHaveBeenCalledTimes(1);
    expect(apiJSON.mock.calls[0]?.[2]).toMatchObject({ source: "claude", limits: A });

    // Signed in to B: nothing observed yet, so the Agent answers ok:false with an epoch alone.
    await act(async () => push({ ok: false, authed: true, limits: B }));
    expect(apiJSON).toHaveBeenCalledTimes(2);
    const body = apiJSON.mock.calls[1]?.[2] as Record<string, unknown>;
    expect(body.limits).toBe(B);
    // A's windows are not composed with B's envelope.
    expect(body).not.toHaveProperty("windows");
    // The chip itself keeps showing the last good reading.
    expect(shown?.ok).toBe(true);
    expect(shown?.fiveHour?.pct).toBe(40);
  });
});
