import { describe, expect, it } from "vitest";
import {
  accountName,
  forecastModel,
  forecastText,
  isHistoryKind,
  labelCacheKey,
  offGaps,
  readLabelCache,
  remaining,
  seriesModel,
  sortUnits,
  spanMsOf,
  unitModel,
  writeLabelCache,
  type Forecast,
  type HistoryRun,
  type HistoryUnit,
} from "./limitHistory.ts";

const T0 = Date.parse("2026-12-02T10:00:00Z");
const iso = (min: number) => new Date(T0 + min * 60_000).toISOString();
const run = (first: number, last: number, used: number, extra: Partial<HistoryRun> = {}): HistoryRun => ({
  windowId: "w1",
  windowReset: iso(300),
  resetApprox: false,
  windowMins: 300,
  usedPct: used,
  first: iso(first),
  last: iso(last),
  period: 1,
  ...extra,
});

describe("remaining", () => {
  it("is 100 minus used, clamped", () => {
    expect(remaining(30)).toBe(70);
    expect(remaining(120)).toBe(0);
    expect(remaining(-5)).toBe(100);
  });
});

describe("seriesModel", () => {
  const lo = T0 - 60 * 60_000;
  const hi = T0 + 600 * 60_000;

  it("draws a run as a level from its first to its last observation", () => {
    const m = seriesModel({ key: "k", runs: [run(0, 30, 40)] }, lo, hi);
    expect(m.levels).toEqual([{ t0: T0, t1: T0 + 30 * 60_000, rem: 60, windowId: "w1", point: false }]);
  });

  it("marks a single observation as a point", () => {
    const m = seriesModel({ key: "k", runs: [run(10, 10, 40)] }, lo, hi);
    expect(m.levels[0].point).toBe(true);
  });

  it("steps between two runs of one window with a dotted riser", () => {
    const m = seriesModel({ key: "k", runs: [run(0, 30, 40), run(45, 60, 55)] }, lo, hi);
    expect(m.levels).toHaveLength(2);
    expect(m.risers).toEqual([{ t0: T0 + 30 * 60_000, t1: T0 + 45 * 60_000, rem0: 60, rem1: 45 }]);
  });

  it("breaks at a reset: no riser between windows, and the next starts at its first observation", () => {
    const next = run(310, 330, 2, { windowId: "w2", windowReset: iso(610) });
    const m = seriesModel({ key: "k", runs: [run(0, 250, 90), next] }, lo, hi);
    expect(m.risers).toEqual([]);
    expect(m.resets.map((r) => r.t)).toEqual([T0 + 300 * 60_000]);
    // Nothing is drawn back up to 100: the second level begins at its own value.
    expect(m.levels[1].rem).toBe(98);
    expect(m.levels[1].t0).toBe(T0 + 310 * 60_000);
  });

  it("does not bridge a collection period change", () => {
    const m = seriesModel({ key: "k", runs: [run(0, 30, 40), run(500, 520, 41, { period: 2 })] }, lo, hi);
    expect(m.risers).toEqual([]);
  });

  it("keeps an approximate reset flagged and draws a reset once", () => {
    const m = seriesModel({ key: "k", runs: [run(0, 10, 1, { resetApprox: true }), run(20, 30, 2, { resetApprox: true })] }, lo, hi);
    expect(m.resets).toEqual([{ t: T0 + 300 * 60_000, approx: true }]);
  });

  it("clips a level to the span", () => {
    const m = seriesModel({ key: "k", runs: [run(-120, 30, 40)] }, T0, hi);
    expect(m.levels[0].t0).toBe(T0);
  });

  it("ignores a run with an unreadable time", () => {
    const m = seriesModel({ key: "k", runs: [run(0, 30, 40, { first: "nope" })] }, lo, hi);
    expect(m.levels).toEqual([]);
  });
});

describe("offGaps", () => {
  it("shades the stretch between two collection periods, across accounts", () => {
    const g = offGaps(
      [
        { key: "a", runs: [run(0, 30, 10, { period: 1 })] },
        { key: "b", runs: [run(200, 220, 10, { period: 2 })] },
      ],
      T0 - 1e9,
      T0 + 1e9,
    );
    expect(g).toEqual([{ t0: T0 + 30 * 60_000, t1: T0 + 200 * 60_000 }]);
  });
  it("is empty within one period", () => {
    expect(offGaps([{ key: "a", runs: [run(0, 30, 10), run(60, 70, 11)] }], T0 - 1e9, T0 + 1e9)).toEqual([]);
  });
});

describe("forecastModel", () => {
  const f = (over: Partial<Forecast> = {}): Forecast => ({
    state: "forecast",
    observedAt: iso(60),
    usedPct: 40,
    resetsAt: iso(300),
    average: { usedAtReset: 80 },
    ...over,
  });
  const now = T0 + 70 * 60_000;

  it("is empty for none", () => {
    expect(forecastModel({ state: "none" }, now).state).toBe("none");
  });
  it("draws the lines from the newest observation to the reset", () => {
    const m = forecastModel(f({ recent: { usedAtReset: 100, runOutAt: iso(200) }, runOutFrom: iso(200) }), now);
    expect(m.start).toEqual({ t: T0 + 60 * 60_000, rem: 60 });
    expect(m.lines.map((l) => [l.name, l.end.t, l.end.rem])).toEqual([
      ["average", T0 + 300 * 60_000, 20],
      ["recent", T0 + 200 * 60_000, 0],
    ]);
    expect(m.band?.remLow).toBe(0);
    expect(m.band?.remHigh).toBe(20);
  });
  it("widens the drawn band for whole-number sources, without moving the lines", () => {
    const m = forecastModel(f({ bandWiden: 1 }), now);
    expect(m.band).toEqual({ tEnd: T0 + 300 * 60_000, remLow: 19, remHigh: 21 });
    expect(m.lines[0].end.rem).toBe(20);
  });
  it("removes the band past the reset or an hour after the observation, on a screen left open", () => {
    expect(forecastModel(f(), T0 + 301 * 60_000).state).toBe("none");
    expect(forecastModel(f(), T0 + 60 * 60_000 + 61 * 60_000).state).toBe("none");
  });
  it("answers exhausted without lines", () => {
    const m = forecastModel(f({ state: "exhausted", usedPct: 100 }), now);
    expect(m.state).toBe("exhausted");
    expect(m.lines).toEqual([]);
  });
});

describe("forecastText", () => {
  const tr = (k: string, v?: Record<string, string | number>) => `${k}|${JSON.stringify(v ?? {})}`;
  const fmt = (t: number) => `T${t - T0}`;
  it("words an interval, a from, none and exhausted", () => {
    const base = { state: "forecast" as const, lines: [] };
    expect(forecastText(tr as never, { ...base, runOutFrom: T0 + 1, runOutTo: T0 + 2 }, fmt)).toContain("runout_between");
    expect(forecastText(tr as never, { ...base, runOutFrom: T0 + 1 }, fmt)).toContain("runout_from");
    expect(forecastText(tr as never, base, fmt)).toContain("no_runout");
    expect(forecastText(tr as never, { state: "exhausted", lines: [], observedAt: T0 }, fmt)).toContain("exhausted");
    expect(forecastText(tr as never, { state: "none", lines: [] }, fmt)).toBe("");
  });
});

describe("accountName", () => {
  const n = (o: number) => `Account ${o}`;
  it("prefers the nickname, then the masked identity, then the order", () => {
    expect(accountName({ key: "k", current: true, ordinal: 2, nickname: " work " }, { k: "k1***@x.com" }, n)).toBe("work");
    expect(accountName({ key: "k", current: true, ordinal: 2 }, { k: "k1***@x.com" }, n)).toBe("k1***@x.com");
    expect(accountName({ key: "k", current: true, ordinal: 2 }, undefined, n)).toBe("Account 2");
  });
});

describe("units", () => {
  it("gives a 5-hour panel 48 hours and a weekly one four weeks", () => {
    expect(spanMsOf("5h")).toBe(48 * 3_600_000);
    expect(spanMsOf("window")).toBe(48 * 3_600_000);
    expect(spanMsOf("7d")).toBe(28 * 86_400_000);
    expect(spanMsOf("weekly")).toBe(28 * 86_400_000);
    expect(spanMsOf("gemini:7d")).toBe(28 * 86_400_000);
    expect(spanMsOf("gemini:5h")).toBe(48 * 3_600_000);
  });
  it("lists the short windows before the weekly ones", () => {
    const u = (unit: string): HistoryUnit => ({ unit, series: [], forecast: { state: "none" } });
    expect(sortUnits([u("7d"), u("5h"), u("argon:7d"), u("argon:5h")]).map((x) => x.unit)).toEqual(["5h", "argon:5h", "7d", "argon:7d"]);
  });
  it("builds a model spanning the panel's window ending now", () => {
    const m = unitModel({ unit: "5h", series: [], forecast: { state: "none" } }, T0);
    expect(m.t1 - m.t0).toBe(48 * 3_600_000);
  });
  it("charts four kinds only", () => {
    expect(["claude", "codex", "muse", "agy"].every(isHistoryKind)).toBe(true);
    expect(isHistoryKind("copilot")).toBe(false);
  });
});

describe("label cache", () => {
  const mem = () => {
    const m = new Map<string, string>();
    return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v) };
  };
  it("is keyed by user and tenant under the af prefix, so logout clears it", () => {
    expect(labelCacheKey("u1", "t1")).toBe("af-limit-labels:u1|t1");
    expect(labelCacheKey("u1", "t1")).not.toBe(labelCacheKey("u1", "t2"));
    expect(labelCacheKey("u1", "t1")).not.toBe(labelCacheKey("u2", "t1"));
  });
  it("round-trips and drops what is not a charted kind or a string", () => {
    const s = mem();
    writeLabelCache(s, "k", { claude: { a: "k1***@x.com" } });
    expect(readLabelCache(s, "k")).toEqual({ claude: { a: "k1***@x.com" } });
    s.setItem("k", JSON.stringify({ copilot: { a: "x" }, codex: { b: 3, c: "ok", d: "" } }));
    expect(readLabelCache(s, "k")).toEqual({ codex: { c: "ok" } });
    s.setItem("k", "not json");
    expect(readLabelCache(s, "k")).toEqual({});
  });
});
