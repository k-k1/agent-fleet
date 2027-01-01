// The WS bar's usage chips share one GET /usage/all per poll (#3127). What needs a real tree:
// every chip mounts in the same commit and must fold into ONE request, a chip's reload must
// force only its own kind, and against an Agent that has no /usage/all yet each chip must
// fall back to its own endpoint rather than go blank.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
vi.mock("../../core/api/client.ts", async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  api: (...args: unknown[]) => api(...args),
}));
vi.mock("../usageResetNotify.ts", () => ({ useUsageResetNotify: () => {} }));

import { UsageChip } from "./UsageChip.tsx";
import { CopilotUsageChip } from "./RemainingUsageChip.tsx";
import { USAGE_SOURCES } from "./usageSources.ts";
import { refreshUsage, subscribeUsage, USAGE_ALL } from "./usageAll.ts";
import { useUsageFeed } from "./usageFeed.ts";
import { readingsFor, useUsageReadings } from "./usageReadings.ts";
import { useTenantStore } from "../../core/store/tenant.ts";

const HOUR = 3600000;
const calm = (five: number, week: number) => ({
  ok: true,
  authed: true,
  fiveHour: { pct: five, resetsAt: new Date(Date.now() + 2 * HOUR).toISOString() },
  sevenDay: { pct: week, resetsAt: new Date(Date.now() + 40 * HOUR).toISOString() },
  ageSec: 30,
});
const copilot = { ok: true, authed: true, quotas: [{ id: "chat", remainingPct: 75 }], ageSec: 30 };

const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
let root: Root | null = null;
let host: HTMLDivElement | null = null;

const claudeSrc = USAGE_SOURCES.find((s) => s.kind === "claude")!;
const museSrc = USAGE_SOURCES.find((s) => s.kind === "muse")!;

async function settle() {
  for (let i = 0; i < 4; i++) await act(async () => void (await Promise.resolve()));
}

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <>
        <UsageChip src={claudeSrc} tenant="t" />
        <UsageChip src={museSrc} tenant="t" />
        <CopilotUsageChip tenant="t" />
      </>,
    );
  });
  await settle();
}

const nums = () => [...host!.querySelectorAll(".ws-usage-nums")].map((n) => n.textContent);
const calls = () => api.mock.calls.map((c) => String(c[0]));

beforeEach(() => {
  g.IS_REACT_ACT_ENVIRONMENT = true;
  api.mockReset();
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  delete g.IS_REACT_ACT_ENVIRONMENT;
});

describe("usage chips: one shared poll", () => {
  it("reads every chip from a single /usage/all", async () => {
    api.mockImplementation((p: string) =>
      p.startsWith(USAGE_ALL)
        ? Promise.resolve({ kinds: { claude: calm(14, 70), muse: calm(7, 29), copilot } })
        : Promise.reject(new Error("per-kind endpoint must not be called")),
    );
    await mount();
    expect(calls()).toEqual([USAGE_ALL]);
    expect(nums()).toEqual(["14% / 70%", "7% / 29%", "25%"]);
  });

  it("forces only the chip's own kind on reload", async () => {
    // claude's chip has the reload button (muse and codex are snapshots with nothing to refresh
    // towards); the forced answer carries a newer claude reading.
    api.mockImplementation((p: string) =>
      Promise.resolve({
        kinds: { claude: p.includes("kind=claude") ? calm(20, 71) : calm(14, 70), muse: calm(7, 29), copilot },
      }),
    );
    await mount();
    await act(async () => host!.querySelectorAll<HTMLButtonElement>(".ws-usage-btn")[0].click());
    await act(async () => host!.querySelector<HTMLButtonElement>(".wu-reload")!.click());
    await settle();
    expect(calls()).toEqual([USAGE_ALL, `${USAGE_ALL}?refresh=1&kind=claude`]);
    expect(nums()[0]).toBe("20% / 71%");
  });

  // api() resolves an HTTP error as {error}; only a network failure rejects. An Agent older than
  // this Console answers /usage/all with a 404, i.e. the resolved shape.
  for (const [name, answer] of [
    // What api() resolves for an old Agent's plain-text "404 page not found": no status.
    ["a plain-text 404 (code only)", () => Promise.resolve({ error: { code: "http_404", message: "404 page not found" } })],
    ["a JSON 404 (status stamped)", () => Promise.resolve({ error: { code: "not_found", message: "no route", status: 404 } })],
  ] as const) {
    it(`falls back to each chip's own endpoint on ${name}`, async () => {
      api.mockImplementation((p: string) => {
        if (p.startsWith(USAGE_ALL)) return answer();
        if (p.startsWith("api/claude/usage")) return Promise.resolve(calm(14, 70));
        if (p.startsWith("api/muse/usage")) return Promise.resolve(calm(7, 29));
        if (p.startsWith("api/copilot/usage")) return Promise.resolve(copilot);
        return Promise.resolve({});
      });
      await mount();
      expect(calls().sort()).toEqual([USAGE_ALL, "api/claude/usage", "api/copilot/usage", "api/muse/usage"].sort());
      expect(nums()).toEqual(["14% / 70%", "7% / 29%", "25%"]);
      // The reload falls back too, and reads only its own chip.
      api.mockClear();
      await act(async () => host!.querySelectorAll<HTMLButtonElement>(".ws-usage-btn")[0].click());
      await act(async () => host!.querySelector<HTMLButtonElement>(".wu-reload")!.click());
      await settle();
      expect(calls()).toEqual([`${USAGE_ALL}?refresh=1&kind=claude`, "api/claude/usage?refresh=1"]);
    });
  }

  it("against an old Agent, a chip and the bar's feed on the same kind still cost one request per endpoint, refresh included", async () => {
    api.mockImplementation((p: string) => {
      if (p.startsWith(USAGE_ALL)) return Promise.resolve({ error: { code: "http_404", message: "404 page not found" } });
      if (p.startsWith("api/claude/usage")) return Promise.resolve(calm(14, 70));
      return Promise.resolve({});
    });
    const Feed = () => {
      useUsageFeed("t");
      return null;
    };
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => root!.render(<><Feed /><UsageChip src={claudeSrc} tenant="t" /></>));
    await settle();
    const per = (path: string) => calls().filter((c) => c.startsWith(path)).length;
    expect(per("api/claude/usage")).toBe(1);
    expect(per("api/codex/usage")).toBe(1);
    expect(nums()).toEqual(["14% / 70%"]);
    api.mockClear();
    await act(async () => host!.querySelector<HTMLButtonElement>(".ws-usage-btn")!.click());
    await act(async () => host!.querySelector<HTMLButtonElement>(".wu-reload")!.click());
    await settle();
    expect(calls()).toEqual([`${USAGE_ALL}?refresh=1&kind=claude`, "api/claude/usage?refresh=1"]);
  });

  // Only a 404 means "no such route". Any other failure (the CP's 409 before a tenant is
  // selected, a 5xx, a dropped connection) would fail on every per-kind endpoint too: deliver
  // nothing, keep what the chips show, and let the next poll try again.
  for (const [name, answer] of [
    ["a 409", () => Promise.resolve({ error: { code: "tenant_selection_required", message: "select a tenant", status: 409 } })],
    ["a 500", () => Promise.resolve({ error: { code: "internal", message: "boom", status: 500 } })],
    ["a 503", () => Promise.resolve({ error: { code: "unavailable", message: "later", status: 503 } })],
    ["an error with neither a status nor a 404 code", () => Promise.resolve({ error: { code: "x", message: "?" } })],
    ["a network failure (rejected)", () => Promise.reject(new Error("offline"))],
  ] as const) {
    it(`does not fan out to the per-kind endpoints on ${name}`, async () => {
      api.mockImplementation((p: string) =>
        p.startsWith(USAGE_ALL) ? answer() : Promise.reject(new Error("per-kind endpoint must not be called")),
      );
      await mount();
      expect(calls()).toEqual([USAGE_ALL]);
      expect(nums()).toEqual([]);
    });
  }

  it("keeps the chips' readings and recovers on the next poll after a transient 5xx", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "setInterval"] });
    try {
      let n = 0;
      api.mockImplementation(() => {
        n++;
        if (n === 1) return Promise.resolve({ kinds: { claude: calm(14, 70), muse: calm(7, 29), copilot } });
        if (n === 2) return Promise.resolve({ error: { code: "internal", message: "boom", status: 503 } });
        return Promise.resolve({ kinds: { claude: calm(16, 71), muse: calm(7, 29), copilot } });
      });
      await mount();
      await act(async () => void vi.advanceTimersByTime(300000));
      await settle();
      expect(calls()).toEqual([USAGE_ALL, USAGE_ALL]);
      expect(nums()).toEqual(["14% / 70%", "7% / 29%", "25%"]); // kept, not blanked
      await act(async () => void vi.advanceTimersByTime(300000));
      await settle();
      expect(calls()).toEqual([USAGE_ALL, USAGE_ALL, USAGE_ALL]);
      expect(nums()[0]).toBe("16% / 71%");
    } finally {
      vi.useRealTimers();
    }
  });

  it("a refresh answered 409 reads no per-kind endpoint", async () => {
    api.mockImplementation((p: string) =>
      Promise.resolve(
        p.includes("refresh=1")
          ? { error: { code: "tenant_selection_required", message: "x", status: 409 } }
          : { kinds: { claude: calm(14, 70), muse: calm(7, 29), copilot } },
      ),
    );
    await mount();
    await act(async () => host!.querySelectorAll<HTMLButtonElement>(".ws-usage-btn")[0].click());
    await act(async () => host!.querySelector<HTMLButtonElement>(".wu-reload")!.click());
    await settle();
    expect(calls()).toEqual([USAGE_ALL, `${USAGE_ALL}?refresh=1&kind=claude`]);
    expect(nums()[0]).toBe("14% / 70%");
  });

  it("asks again shortly for the kinds the Agent answered as pending", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "setInterval"] });
    try {
      let n = 0;
      api.mockImplementation(() =>
        Promise.resolve(
          n++ === 0
            ? { kinds: { claude: calm(14, 70), muse: calm(7, 29) }, pending: ["copilot"] }
            : { kinds: { claude: calm(14, 70), muse: calm(7, 29), copilot } },
        ),
      );
      await mount();
      expect(nums()).toEqual(["14% / 70%", "7% / 29%"]); // copilot still reading: not shown yet
      await act(async () => void vi.advanceTimersByTime(5000));
      await settle();
      expect(calls()).toEqual([USAGE_ALL, USAGE_ALL]);
      expect(nums()).toEqual(["14% / 70%", "7% / 29%", "25%"]);
      // Nothing pending any more: no further follow-up.
      await act(async () => void vi.advanceTimersByTime(60000));
      expect(calls()).toHaveLength(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not follow up while the tab is hidden", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "setInterval"] });
    const hidden = vi.spyOn(document, "hidden", "get");
    try {
      api.mockImplementation(() => Promise.resolve({ kinds: { claude: calm(14, 70) }, pending: ["muse"] }));
      await mount();
      hidden.mockReturnValue(true);
      await act(async () => void vi.advanceTimersByTime(60000));
      expect(calls()).toEqual([USAGE_ALL]);
    } finally {
      hidden.mockRestore();
      vi.useRealTimers();
    }
  });

  // A reconnect can bring another member to the same tenant without a page load (identityRev).
  for (const [name, old] of [
    ["/usage/all", (pct: number) => ({ kinds: { claude: calm(pct, 70) } })],
    ["an old Agent's own endpoints", (pct: number) => calm(pct, 70)],
  ] as const) {
    it(`gives another member on the tenant none of the former one's readings, from ${name}`, async () => {
      const each = name !== "/usage/all";
      const out: Array<(v: unknown) => void> = [];
      api.mockImplementation((path: string) => {
        if (each && path.startsWith(USAGE_ALL)) return Promise.resolve({ error: { code: "http_404" } });
        if (each && !path.startsWith("api/claude/usage")) return Promise.resolve(null);
        return new Promise((r) => out.push(r));
      });
      const Feed = () => {
        useUsageFeed("t");
        return null;
      };
      const five = () => readingsFor(useUsageReadings.getState(), "t").claude?.reading.fiveHour?.pct;
      root = createRoot((host = document.createElement("div")));
      // The chip keeps the tenant's hub across the change, so the old answer still has a listener.
      await act(async () => root!.render(<><Feed /><UsageChip src={claudeSrc} tenant="t" /></>));
      await settle();
      await act(async () => out[0](old(14)));
      expect(five()).toBe(14);

      // The former member's next read is still out when the member changes.
      void refreshUsage("t", "claude");
      await settle();
      await act(async () => useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 })));
      expect(five()).toBeUndefined();
      await settle();
      expect(out.length).toBe(3); // asked again for the new member
      await act(async () => out[1](old(15)));
      await settle();
      expect(five()).toBeUndefined();
      await act(async () => out[2](old(40)));
      await settle();
      expect(five()).toBe(40);
    });
  }

  // Every delivery is a new object to a chip, and claude/codex/muse chips post a usage
  // observation on each: a reload of one chip must not make the others post.
  it("delivers a refresh only to the chip that asked", async () => {
    api.mockImplementation(() => Promise.resolve({ kinds: { claude: calm(14, 70), muse: calm(7, 29) } }));
    const got: string[] = [];
    const offC = subscribeUsage("t2", "claude", "api/claude/usage", () => got.push("claude"));
    const offM = subscribeUsage("t2", "muse", "api/muse/usage", () => got.push("muse"));
    try {
      await settle();
      expect(got.sort()).toEqual(["claude", "muse"]);
      got.length = 0;
      await refreshUsage("t2", "claude");
      expect(got).toEqual(["claude"]);
    } finally {
      offC();
      offM();
    }
  });

  it("keeps a chip's reading when the kind is missing from a later answer", async () => {
    let n = 0;
    api.mockImplementation(() =>
      Promise.resolve(n++ === 0 ? { kinds: { claude: calm(14, 70), muse: calm(7, 29), copilot } } : { kinds: { claude: calm(15, 70) } }),
    );
    await mount();
    await act(async () => host!.querySelectorAll<HTMLButtonElement>(".ws-usage-btn")[0].click());
    await act(async () => host!.querySelector<HTMLButtonElement>(".wu-reload")!.click());
    await settle();
    expect(nums()).toEqual(["15% / 70%", "7% / 29%", "25%"]);
  });
});
