// The history view (ADR 0148 decision 4): it asks for the member's own history, hides at once when
// the CP says the board is off or the membership is gone, drops answers of an earlier generation,
// names an account by nickname, then masked identity, then its order, and keeps the masked names
// per user and tenant.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
const toast = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<typeof import("../../core/api/client.ts")>()),
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  errText: (e: { message?: string }) => e?.message || "",
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));

import { LimitHistoryView } from "./LimitHistoryView.tsx";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useSettingsUI } from "../settings/store.ts";
import { setFormatPrefs } from "../../lib/intl.ts";
import { labelCacheKey, scopeMemberKey } from "./limitHistory.ts";

const MEMBER = "m1m1m1m1m1m1";
const cacheKey = () => labelCacheKey(MEMBER);
const SCOPE = "t1|alice@example.com"; // identityScope of the fixture
const seedCache = (scope = SCOPE, member = MEMBER) => {
  localStorage.setItem(labelCacheKey(member), JSON.stringify({ claude: { aaaaaaaaaaaa: "k1***@example.com" } }));
  localStorage.setItem(scopeMemberKey(scope), member);
};

const iso = (minAgo: number) => new Date(Date.now() - minAgo * 60_000).toISOString();
const run = (first: number, last: number, used: number, extra = {}) => ({
  windowId: "w1",
  windowReset: iso(-120),
  resetApprox: false,
  windowMins: 300,
  usedPct: used,
  first: iso(first),
  last: iso(last),
  period: 1,
  ...extra,
});
const answer = (over = {}) => ({
  enabled: true,
  member: MEMBER,
  kind: "claude",
  now: iso(0),
  from: iso(60 * 24 * 28),
  to: iso(0),
  accounts: [
    { key: "aaaaaaaaaaaa", current: false, ordinal: 1 },
    { key: "bbbbbbbbbbbb", current: true, ordinal: 2, nickname: "work" },
  ],
  units: [
    {
      unit: "5h",
      series: [
        { key: "aaaaaaaaaaaa", runs: [run(200, 150, 40)] },
        { key: "bbbbbbbbbbbb", runs: [run(100, 20, 10), run(10, 5, 12)] },
      ],
      forecast: { state: "none" },
    },
  ],
  truncated: false,
  ...over,
});
const err = (status: number, code: string) => ({ error: { code, message: code, status } });

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<LimitHistoryView />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

function route(h: unknown, l: unknown) {
  api.mockImplementation((path: string) => Promise.resolve(path.startsWith("api/limit-history") ? h : l));
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  api.mockReset();
  apiJSON.mockReset();
  toast.mockReset();
  localStorage.clear();
  useTenantStore.setState({ tenant: "t1", whoami: { email: "alice@example.com" } as never });
  route(answer(), { member: MEMBER, labels: { claude: { aaaaaaaaaaaa: "k1***@example.com" } } });
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
});

describe("LimitHistoryView", () => {
  it("names an account by nickname, then masked identity, then order, and marks the current one", async () => {
    await mount();
    const names = Array.from(document.querySelectorAll(".lh-legend li")).map((li) => li.textContent);
    expect(names[0]).toContain("k1***@example.com");
    expect(names[1]).toContain("work");
    expect(names[1]).toContain("現在");
    expect(document.querySelectorAll(".lh-chart")).toHaveLength(1);
    expect(document.querySelectorAll(".lh-level").length).toBeGreaterThan(0);
  });

  it("falls back to the order when nothing names the account", async () => {
    route(answer({ accounts: [{ key: "aaaaaaaaaaaa", current: true, ordinal: 1 }] }), { error: { status: 409, code: "workspace_stopped" } });
    await mount();
    expect(document.querySelector(".lh-legend li")?.textContent).toContain("アカウント 1");
  });

  it("asks for the history of the selected agent and re-asks when another is chosen", async () => {
    await mount();
    expect(api).toHaveBeenCalledWith("api/limit-history?kind=claude");
    await act(async () => {
      (Array.from(document.querySelectorAll(".lh-kinds button")).find((b) => b.textContent?.includes("Codex")) as HTMLButtonElement).click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(api).toHaveBeenCalledWith("api/limit-history?kind=codex");
  });

  it("holds the view's height while another agent loads, and releases it with the answer", async () => {
    await mount();
    const view = document.querySelector(".lh-view") as HTMLElement;
    // jsdom has no layout: give the view the height it would have with both charts drawn.
    Object.defineProperty(view, "offsetHeight", { configurable: true, value: 900 });
    let release!: (v: unknown) => void;
    api.mockImplementation((path: string) =>
      path.startsWith("api/limit-history")
        ? new Promise((r) => {
            release = r;
          })
        : Promise.resolve({ member: MEMBER, labels: {} }),
    );
    await act(async () => {
      (Array.from(document.querySelectorAll(".lh-kinds button")).find((b) => b.textContent?.includes("Codex")) as HTMLButtonElement).click();
    });
    // Loading: the previous agent's charts are gone, only the space stays.
    expect(document.querySelector(".lh-chart")).toBeNull();
    expect(view.style.minHeight).toBe("900px");
    await act(async () => {
      release(answer({ kind: "codex" }));
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-chart")).not.toBeNull();
    expect(view.style.minHeight).toBe("");
  });

  it("releases the held height when the new agent's answer fails", async () => {
    await mount();
    const view = document.querySelector(".lh-view") as HTMLElement;
    Object.defineProperty(view, "offsetHeight", { configurable: true, value: 900 });
    let release!: (v: unknown) => void;
    api.mockImplementation((path: string) =>
      path.startsWith("api/limit-history")
        ? new Promise((r) => {
            release = r;
          })
        : Promise.resolve({ member: MEMBER, labels: {} }),
    );
    await act(async () => {
      (Array.from(document.querySelectorAll(".lh-kinds button")).find((b) => b.textContent?.includes("Codex")) as HTMLButtonElement).click();
    });
    expect(view.style.minHeight).toBe("900px");
    await act(async () => {
      release(err(500, "boom"));
      await Promise.resolve();
    });
    expect(view.style.minHeight).toBe("");
  });

  it("scrolls to the view and consumes the target when opened from a chip's deep link", async () => {
    const scrollIntoView = vi.fn();
    Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, value: scrollIntoView });
    useSettingsUI.setState({ settingsTarget: "limit-history:codex" });
    try {
      await mount();
      const view = document.querySelector(".lh-view") as HTMLElement;
      expect(scrollIntoView).toHaveBeenCalledTimes(1);
      expect(scrollIntoView.mock.contexts[0]).toBe(view);
      expect(useSettingsUI.getState().settingsTarget).toBeNull();
      expect(api).toHaveBeenCalledWith("api/limit-history?kind=codex");
    } finally {
      delete (HTMLElement.prototype as { scrollIntoView?: unknown }).scrollIntoView;
      useSettingsUI.setState({ settingsTarget: null });
    }
  });

  it("hides everything at once on a 403 and forgets the cached account names", async () => {
    seedCache();
    route(err(403, "limit_board_off"), { member: MEMBER, labels: {} });
    await mount();
    expect(document.querySelector(".lh-chart")).toBeNull();
    expect(document.querySelector(".lh-legend")).toBeNull();
    expect(document.body.textContent).toContain("オフ");
    expect(localStorage.getItem(cacheKey())).toBeNull();
  });

  it("hides when only the label relay says 403", async () => {
    route(answer(), err(403, "limit_board_off"));
    await mount();
    expect(document.querySelector(".lh-chart")).toBeNull();
  });

  it("shows nothing stale when a refresh fails", async () => {
    await mount();
    expect(document.querySelector(".lh-chart")).not.toBeNull();
    route(err(500, "internal"), { member: MEMBER, labels: {} });
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-chart")).toBeNull();
    expect(document.body.textContent).toContain("読み込めませんでした");
  });

  it("drops an answer that arrives after a newer one", async () => {
    let releaseFirst!: (v: unknown) => void;
    const first = new Promise((r) => (releaseFirst = r));
    let n = 0;
    api.mockImplementation((path: string) => {
      if (!path.startsWith("api/limit-history")) return Promise.resolve({ member: MEMBER, labels: {} });
      n++;
      return n === 1 ? first : Promise.resolve(answer({ accounts: [{ key: "cccccccccccc", current: true, ordinal: 1, nickname: "newer" }], units: [] }));
    });
    await mount();
    await act(async () => {
      window.dispatchEvent(new Event("focus")); // a second read starts and finishes first
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.body.textContent).toContain("newer");
    await act(async () => {
      releaseFirst(answer()); // the older answer arrives late
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.body.textContent).toContain("newer");
    expect(document.body.textContent).not.toContain("k1***@example.com");
  });

  it("drops an answer for a tenant that is no longer current", async () => {
    const pending: ((v: unknown) => void)[] = [];
    api.mockImplementation((path: string) =>
      path.startsWith("api/limit-history") ? new Promise((r) => pending.push(r)) : Promise.resolve({ member: MEMBER, labels: {} }),
    );
    await mount();
    await act(async () => {
      useTenantStore.setState({ tenant: "t2" }); // starts a second read for the new tenant
    });
    expect(pending.length).toBeGreaterThanOrEqual(2);
    await act(async () => {
      pending[0](answer({ accounts: [{ key: "dddddddddddd", current: true, ordinal: 1, nickname: "tenant-one" }], units: [] }));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.body.textContent).not.toContain("tenant-one");
    await act(async () => {
      pending[pending.length - 1](answer({ accounts: [{ key: "eeeeeeeeeeee", current: true, ordinal: 1, nickname: "tenant-two" }], units: [] }));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.body.textContent).toContain("tenant-two");
  });

  it("caches the masked names per user and tenant, and keeps them when the workspace is stopped", async () => {
    await mount();
    const key = cacheKey();
    expect(JSON.parse(localStorage.getItem(key)!)).toEqual({ claude: { aaaaaaaaaaaa: "k1***@example.com" } });
    expect(localStorage.getItem(labelCacheKey("another-member"))).toBeNull();
    act(() => root?.unmount());
    host?.remove();
    route(answer(), err(409, "workspace_stopped"));
    await mount();
    expect(document.querySelector(".lh-legend li")?.textContent).toContain("k1***@example.com");
  });

  it("saves a nickname for the account's series key and re-reads", async () => {
    apiJSON.mockResolvedValue({});
    await mount();
    await act(async () => {
      (document.querySelector(".lh-legend li button") as HTMLButtonElement).click();
    });
    const input = document.querySelector(".lh-legend input") as HTMLInputElement;
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(input, "personal");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      (document.querySelector(".lh-legend form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(apiJSON).toHaveBeenCalledWith("api/limit-history/labels", "PUT", { kind: "claude", seriesKey: "aaaaaaaaaaaa", nickname: "personal" });
  });

  it("hides when saving a nickname finds the board off", async () => {
    apiJSON.mockResolvedValue(err(403, "limit_board_off"));
    await mount();
    await act(async () => {
      (document.querySelector(".lh-legend li button") as HTMLButtonElement).click();
    });
    const input = document.querySelector(".lh-legend input") as HTMLInputElement;
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(input, "x");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      (document.querySelector(".lh-legend form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(document.querySelector(".lh-chart")).toBeNull();
  });

  it("stays when the nickname is refused because another user signed in", async () => {
    apiJSON.mockResolvedValue(err(403, "signed_in_as_other"));
    await mount();
    await act(async () => {
      (document.querySelector(".lh-legend li button") as HTMLButtonElement).click();
    });
    const input = document.querySelector(".lh-legend input") as HTMLInputElement;
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(input, "x");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      (document.querySelector(".lh-legend form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(document.querySelector(".lh-chart")).not.toBeNull();
  });

  it("draws the forecast band and says when it may run out", async () => {
    const f = {
      state: "forecast",
      observedAt: iso(5),
      usedPct: 12,
      resetsAt: iso(-120),
      average: { usedAtReset: 90 },
      recent: { usedAtReset: 100, runOutAt: iso(-60) },
      runOutFrom: iso(-60),
    };
    route(answer({ units: [{ unit: "5h", series: [{ key: "bbbbbbbbbbbb", runs: [run(100, 5, 12)] }], forecast: f }] }), { member: MEMBER, labels: {} });
    await mount();
    expect(document.querySelector(".lh-band")).not.toBeNull();
    expect(document.querySelectorAll(".lh-fline")).toHaveLength(2);
    expect(document.querySelector(".lh-runout")?.textContent).toContain("尽きる見込み");
  });

  describe("forecast times in the member's time zone", () => {
    const at = (iso8601: string) => new Date(iso8601).toISOString();
    beforeEach(() => setFormatPrefs("auto", "Asia/Tokyo"));
    afterEach(() => {
      setFormatPrefs("auto", "auto");
      vi.useRealTimers();
    });
    const withForecast = (forecast: unknown) =>
      route(answer({ units: [{ unit: "5h", series: [{ key: "bbbbbbbbbbbb", runs: [] }], forecast }] }), { member: MEMBER, labels: {} });

    it("dates only the end of a range that crosses local midnight", async () => {
      // 23:50 on 12/6 in Tokyo is still 12/6 in UTC, so a UTC day key would drop the 12/7.
      vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-06T14:50:00Z") });
      withForecast({
        state: "forecast",
        observedAt: at("2026-12-06T14:49:00Z"),
        usedPct: 90,
        resetsAt: at("2026-12-06T18:00:00Z"),
        average: { usedAtReset: 100, runOutAt: at("2026-12-06T14:55:00Z") },
        recent: { usedAtReset: 100, runOutAt: at("2026-12-06T15:30:00Z") },
        runOutFrom: at("2026-12-06T14:55:00Z"),
        runOutTo: at("2026-12-06T15:30:00Z"),
      });
      await mount();
      const text = document.querySelector(".lh-runout")?.textContent ?? "";
      expect(text).toContain("23:55");
      expect(text).toContain("12/7");
      expect(text).not.toContain("12/6");
    });

    it("dates a used-up time seen on the previous local day", async () => {
      vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-06T15:05:00Z") }); // 12/7 00:05 in Tokyo
      withForecast({ state: "exhausted", observedAt: at("2026-12-06T14:55:00Z"), usedPct: 100, resetsAt: at("2026-12-06T18:00:00Z") });
      await mount();
      const text = document.querySelector(".lh-runout")?.textContent ?? "";
      expect(text).toContain("12/6");
      expect(text).toContain("23:55");
    });
  });

  it("marks a reset and a board-off gap", async () => {
    const units = [
      {
        unit: "5h",
        series: [{ key: "bbbbbbbbbbbb", runs: [run(300, 280, 50, { period: 1, windowReset: iso(250) }), run(100, 90, 5, { windowId: "w2", period: 2 })] }],
        forecast: { state: "none" },
      },
    ];
    route(answer({ units }), { member: MEMBER, labels: {} });
    await mount();
    expect(document.querySelectorAll(".lh-reset").length).toBeGreaterThan(0);
    expect(document.querySelectorAll(".lh-gap").length).toBe(1);
    expect(document.querySelectorAll(".lh-riser")).toHaveLength(0);
  });

  it("hides at once on a new 403 even while its labels are still pending, and an older 200 cannot bring it back", async () => {
    let n = 0;
    const releases: Record<number, (v: unknown) => void> = {};
    api.mockImplementation((path: string) => {
      if (!path.startsWith("api/limit-history")) return new Promise(() => {}); // the labels never answer
      n++;
      if (n === 1) return Promise.resolve(answer());
      if (n === 2) return new Promise((r) => (releases[2] = r)); // an older read, still on its way
      return Promise.resolve(err(403, "limit_board_off")); // a newer one, refused
    });
    await mount();
    expect(document.querySelector(".lh-chart")).not.toBeNull(); // shown, labels not needed for it
    await act(async () => {
      window.dispatchEvent(new Event("focus")); // read 2
    });
    await act(async () => {
      window.dispatchEvent(new Event("focus")); // read 3: the refusal
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-chart")).toBeNull();
    await act(async () => {
      releases[2](answer()); // the older 200 arrives last
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-chart")).toBeNull();
    expect(document.body.textContent).toContain("オフ");
  });

  it("does not wait for the labels to show the history", async () => {
    api.mockImplementation((path: string) => (path.startsWith("api/limit-history") ? Promise.resolve(answer()) : new Promise(() => {})));
    await mount();
    expect(document.querySelectorAll(".lh-chart")).toHaveLength(1);
  });

  it("treats a dropped connection as a failed read: nothing stale stays", async () => {
    await mount();
    expect(document.querySelector(".lh-chart")).not.toBeNull();
    api.mockImplementation(() => Promise.reject(new TypeError("network down")));
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-chart")).toBeNull();
    expect(document.body.textContent).toContain("読み込めませんでした");
  });

  it("a 403 on saving a nickname ends the reads in flight, so a late 200 cannot re-show the history", async () => {
    let late!: (v: unknown) => void;
    let n = 0;
    api.mockImplementation((path: string) => {
      if (!path.startsWith("api/limit-history")) return Promise.resolve({ member: MEMBER, labels: {} });
      n++;
      return n === 1 ? Promise.resolve(answer()) : new Promise((r) => (late = r));
    });
    apiJSON.mockResolvedValue(err(403, "limit_board_off"));
    await mount();
    await act(async () => {
      window.dispatchEvent(new Event("focus")); // a read is now waiting
    });
    await act(async () => {
      (document.querySelector(".lh-legend li button") as HTMLButtonElement).click();
    });
    const input = document.querySelector(".lh-legend input") as HTMLInputElement;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "x");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      (document.querySelector(".lh-legend form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(document.querySelector(".lh-chart")).toBeNull();
    await act(async () => {
      late(answer());
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-chart")).toBeNull();
  });

  it("clears the cached names on a refusal even when it arrives for a scope that was already left", async () => {
    seedCache();
    const pending: ((v: unknown) => void)[] = [];
    api.mockImplementation((path: string) =>
      path.startsWith("api/limit-history") ? new Promise((r) => pending.push(r)) : Promise.resolve({ member: MEMBER, labels: {} }),
    );
    await mount();
    await act(async () => {
      useTenantStore.setState({ tenant: "t2" }); // an automatic switch after the removal; the new scope's read waits
    });
    expect(pending.length).toBeGreaterThanOrEqual(2);
    await act(async () => {
      pending[0](err(403, "membership_removed")); // the old scope's refusal arrives for a scope already left
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(localStorage.getItem(cacheKey())).toBeNull();
  });

  it("writes nothing back after the view is closed, a signed-out cache included", async () => {
    let releaseLabels!: (v: unknown) => void;
    api.mockImplementation((path: string) =>
      path.startsWith("api/limit-history") ? Promise.resolve(answer()) : new Promise((r) => (releaseLabels = r)),
    );
    await mount();
    act(() => root?.unmount());
    host?.remove();
    root = null;
    localStorage.clear(); // sign-out's clearLocalState
    await act(async () => {
      releaseLabels({ member: MEMBER, labels: { claude: { aaaaaaaaaaaa: "k1***@example.com" } } });
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(localStorage.getItem(cacheKey())).toBeNull();
  });

  it("shows the cached names for this membership at once, and another membership's cache is not used", async () => {
    localStorage.setItem(cacheKey(), JSON.stringify({ claude: { aaaaaaaaaaaa: "cached***@example.com" } }));
    localStorage.setItem(labelCacheKey("someone-else"), JSON.stringify({ claude: { aaaaaaaaaaaa: "other***@example.com" } }));
    api.mockImplementation((path: string) => (path.startsWith("api/limit-history") ? Promise.resolve(answer()) : new Promise(() => {})));
    await mount();
    const text = document.querySelector(".lh-legend")?.textContent ?? "";
    expect(text).toContain("cached***@example.com");
    expect(text).not.toContain("other***");
  });

  it("labels the axes and each account's newest reading", async () => {
    await mount();
    expect(document.querySelectorAll(".lh-yaxis span")).toHaveLength(5);
    const dates = Array.from(document.querySelectorAll<HTMLElement>(".lh-xaxis span"));
    expect(dates.length).toBeGreaterThan(2);
    // Each date hands its place to the stylesheet, which keeps the outermost ones inside the axis.
    for (const d of dates) {
      const at = Number(d.style.getPropertyValue("--at") || NaN);
      expect(at).toBeGreaterThanOrEqual(0);
      expect(at).toBeLessThanOrEqual(1);
    }
    expect(document.querySelector(".lh-now")).not.toBeNull();
    const latest = Array.from(document.querySelectorAll(".lh-latest li")).map((li) => li.textContent);
    expect(latest.length).toBe(2);
    expect(latest.join(" ")).toMatch(/残り 88%/);
  });

  it("ignores an older labels refusal once a newer history is on screen", async () => {
    let labelsDone!: (v: unknown) => void;
    let n = 0;
    api.mockImplementation((path: string) => {
      if (path.startsWith("api/limit-history")) return Promise.resolve(answer());
      n++;
      return n === 1 ? new Promise((r) => (labelsDone = r)) : Promise.resolve({ member: MEMBER, labels: {} });
    });
    await mount(); // history 1 on screen, its labels still pending
    await act(async () => {
      window.dispatchEvent(new Event("focus")); // history 2 (the board came back): on screen too
    });
    await act(async () => {
      await Promise.resolve();
    });
    await act(async () => {
      labelsDone(err(403, "limit_board_off")); // the old read's labels refusal arrives last
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-chart")).not.toBeNull();
  });

  it("hides on the labels refusal of the current read without waiting for a slow history", async () => {
    let n = 0;
    let labelReads = 0;
    api.mockImplementation((path: string) => {
      if (path.startsWith("api/limit-history")) {
        n++;
        return n === 1 ? Promise.resolve(answer()) : new Promise(() => {}); // the refresh never answers
      }
      labelReads++;
      return labelReads === 1 ? Promise.resolve({ member: MEMBER, labels: {} }) : Promise.resolve(err(403, "limit_board_off"));
    });
    await mount();
    expect(document.querySelector(".lh-chart")).not.toBeNull();
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-chart")).toBeNull();
  });

  it("applies labels only to the history of the same membership", async () => {
    let labels!: (v: unknown) => void;
    api.mockImplementation((path: string) => (path.startsWith("api/limit-history") ? Promise.resolve(answer()) : new Promise((r) => (labels = r))));
    await mount(); // the history is approved first, then the labels of another membership arrive
    await act(async () => {
      labels({ member: "another-member", labels: { claude: { aaaaaaaaaaaa: "intruder***@example.com" } } });
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-legend")?.textContent).not.toContain("intruder");
    expect(localStorage.getItem(labelCacheKey("another-member"))).toBeNull();
    expect(localStorage.getItem(cacheKey())).toBeNull();
  });

  it("keeps labels that answered before the history until the history approves their membership", async () => {
    let history!: (v: unknown) => void;
    api.mockImplementation((path: string) =>
      path.startsWith("api/limit-history") ? new Promise((r) => (history = r)) : Promise.resolve({ member: MEMBER, labels: { claude: { aaaaaaaaaaaa: "early***@example.com" } } }),
    );
    await mount();
    await act(async () => {
      history(answer());
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-legend")?.textContent).toContain("early***@example.com");
  });

  it("a refusal in one tenant forgets only that scope's cached names", async () => {
    seedCache(SCOPE, MEMBER);
    localStorage.setItem(labelCacheKey("m-b"), JSON.stringify({ claude: { aaaaaaaaaaaa: "b***@example.com" } }));
    localStorage.setItem(scopeMemberKey("t2|alice@example.com"), "m-b");
    route(err(403, "limit_board_off"), { member: MEMBER, labels: {} });
    await mount();
    expect(localStorage.getItem(cacheKey())).toBeNull();
    expect(localStorage.getItem(labelCacheKey("m-b"))).not.toBeNull();
    expect(localStorage.getItem(scopeMemberKey("t2|alice@example.com"))).toBe("m-b");
  });

  it("does not paint the saved agent's data into another agent's panels when a save finishes late", async () => {
    let finishSave!: (v: unknown) => void;
    apiJSON.mockImplementation(() => new Promise((r) => (finishSave = r)));
    await mount();
    await act(async () => {
      (document.querySelector(".lh-legend li button") as HTMLButtonElement).click();
    });
    const input = document.querySelector(".lh-legend input") as HTMLInputElement;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "work2");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      (document.querySelector(".lh-legend form") as HTMLFormElement).dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    await act(async () => {
      (Array.from(document.querySelectorAll(".lh-kinds button")).find((b) => b.textContent?.includes("Codex")) as HTMLButtonElement).click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    const reads = (k: string) => api.mock.calls.filter((c) => String(c[0]) === "api/limit-history?kind=" + k).length;
    const claude = reads("claude");
    const codex = reads("codex");
    await act(async () => {
      finishSave({});
    });
    await act(async () => {
      await Promise.resolve();
    });
    // The chosen agent's own read is already under way; the save asks for no other.
    expect(reads("claude")).toBe(claude);
    expect(reads("codex")).toBe(codex);
  });

  it("hides on the old read's labels refusal while the newer history is still pending", async () => {
    let labelsDone!: (v: unknown) => void;
    let n = 0;
    api.mockImplementation((path: string) => {
      if (path.startsWith("api/limit-history")) {
        n++;
        return n === 1 ? Promise.resolve(answer()) : new Promise(() => {}); // the refresh never answers
      }
      return new Promise((r) => (labelsDone = r)); // the only labels read stays on its way
    });
    await mount();
    expect(document.querySelector(".lh-chart")).not.toBeNull();
    await act(async () => {
      window.dispatchEvent(new Event("focus")); // the newer read starts; no second labels read (one at a time)
    });
    await act(async () => {
      labelsDone(err(403, "limit_board_off"));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.querySelector(".lh-chart")).toBeNull();
  });

  it("drops the old membership's cached names when the same scope comes back under a new one", async () => {
    // The scope last approved "m-old"; the person was removed and re-invited: the answer is for MEMBER.
    seedCache(SCOPE, "m-old");
    api.mockImplementation((path: string) => (path.startsWith("api/limit-history") ? Promise.resolve(answer()) : new Promise(() => {})));
    await mount();
    expect(localStorage.getItem(labelCacheKey("m-old"))).toBeNull();
    expect(localStorage.getItem(scopeMemberKey(SCOPE))).toBe(MEMBER);
    expect(document.querySelector(".lh-legend")?.textContent).not.toContain("k1***@example.com");
    // A later refusal now forgets the new membership's names too.
    localStorage.setItem(cacheKey(), JSON.stringify({ claude: { aaaaaaaaaaaa: "new***@example.com" } }));
    route(err(403, "membership_removed"), { member: MEMBER, labels: {} });
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(localStorage.getItem(cacheKey())).toBeNull();
    expect(localStorage.getItem(scopeMemberKey(SCOPE))).toBeNull();
  });
});
