import { describe, expect, it } from "vitest";
import {
  accountName,
  forecastModel,
  forecastText,
  forecastTimeFormatter,
  isHistoryKind,
  LABEL_CACHE_PREFIX,
  forgetScopeLabels,
  rememberScopeMember,
  scopeMemberKey,
  labelCacheKey,
  latestOf,
  timeTicks,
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

describe("a run that spans its window's reset", () => {
  const lo = T0 - 60 * 60_000;
  const hi = T0 + 600 * 60_000;
  it("is drawn up to the reset, then only as the point of its last real observation", () => {
    // agy sends real observations past the reset under the same window id.
    const m = seriesModel({ key: "k", runs: [run(0, 400, 30, { windowReset: iso(300) })] }, lo, hi);
    const reset = T0 + 300 * 60_000;
    const last = T0 + 400 * 60_000;
    expect(m.levels.map((l) => [l.t0, l.t1, l.point])).toEqual([
      [T0, reset, false],
      [last, last, true],
    ]);
    // Nothing is drawn at the reset after it, and nothing crosses it: the two sides do not meet.
    expect(m.levels.some((l) => l.t0 <= reset && reset < l.t1 && l.t0 !== T0)).toBe(false);
    expect(m.levels[1].t0).toBeGreaterThan(reset);
  });
  it("gets no riser across the mark between two runs of that window", () => {
    const m = seriesModel({ key: "k", runs: [run(0, 250, 30, { windowReset: iso(300) }), run(350, 380, 5, { windowReset: iso(300) })] }, lo, hi);
    expect(m.risers).toEqual([]);
    expect(m.levels).toHaveLength(2);
  });
});

describe("latestOf and timeTicks", () => {
  it("gives the newest reading as remaining percent", () => {
    expect(latestOf({ key: "k", runs: [run(0, 30, 40), run(45, 60, 55)] })).toEqual({ key: "k", t: T0 + 60 * 60_000, rem: 45 });
    expect(latestOf({ key: "k", runs: [] })).toBeUndefined();
  });
  it("ticks at whole multiples of the step", () => {
    expect(timeTicks(5, 35, 10)).toEqual([10, 20, 30]);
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
    // The later end gives the upper edge; the line that runs out stays an edge of the region.
    expect(m.band?.points).toEqual([
      { t: T0 + 60 * 60_000, rem: 60 },
      { t: T0 + 300 * 60_000, rem: 20 },
      { t: T0 + 300 * 60_000, rem: 0 },
      { t: T0 + 200 * 60_000, rem: 0 },
    ]);
  });
  it("widens the drawn band for whole-number sources, without moving the lines", () => {
    const m = forecastModel(f({ bandWiden: 1 }), now);
    expect(m.band?.points.map((p) => p.rem)).toEqual([60, 21, 19]);
    expect(m.lines[0].end.rem).toBe(20);
  });
  it("keeps both lines inside the region when they run out at different times", () => {
    const h = 3_600_000;
    const m = forecastModel(
      f({ usedPct: 50, observedAt: iso(0), average: { usedAtReset: 100, runOutAt: iso(180) }, recent: { usedAtReset: 100, runOutAt: iso(60) } }),
      T0 + 10 * 60_000,
    );
    const pts = m.band!.points;
    // start (50% left now), the later end at 0, and the earlier run-out as a corner on the floor.
    expect(pts).toEqual([
      { t: T0, rem: 50 },
      { t: T0 + 3 * h, rem: 0 },
      { t: T0 + 3 * h, rem: 0 },
      { t: T0 + h, rem: 0 },
    ]);
    // Every line's end is one of the region's corners, so no dashed line leaves the shading.
    for (const l of m.lines) expect(pts.some((p) => p.t === l.end.t && p.rem === l.end.rem)).toBe(true);
    // And the region has an area: the corners are not collinear.
    const [a, b, , d] = pts;
    expect((b.t - a.t) * (d.rem - a.rem) - (d.t - a.t) * (b.rem - a.rem)).not.toBe(0);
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

describe("forecastTimeFormatter", () => {
  const day = (t: number) => new Date(t).toISOString().slice(0, 10);
  const now = Date.UTC(2026, 11, 6, 23, 0);
  const f = forecastTimeFormatter(now, day, (t) => "T" + t, (t) => "D" + t);
  it("is time-only today and dated on any other day", () => {
    expect(f(now + 30 * 60_000)).toBe("T" + (now + 30 * 60_000));
    expect(f(now + 2 * 86_400_000)).toBe("D" + (now + 2 * 86_400_000));
  });
  it("dates only the end of a range that crosses midnight", () => {
    const from = now + 30 * 60_000;
    const to = now + 90 * 60_000;
    const text = forecastText(((k: string, v: Record<string, string>) => `${v.from}~${v.to}`) as never, { state: "forecast", lines: [], runOutFrom: from, runOutTo: to }, f);
    expect(text).toBe(`T${from}~D${to}`);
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
  it("builds a model with a fixed room ahead of now, forecast or not", () => {
    const m = unitModel({ unit: "5h", series: [], forecast: { state: "none" } }, T0);
    expect(m.t1 - m.t0).toBe(53 * 3_600_000);
    expect(m.now).toBe(T0);
    const w = unitModel({ unit: "7d", series: [], forecast: { state: "none" } }, T0);
    expect(w.t1 - w.t0).toBe(35 * 86_400_000);
    // The axis does not move when a forecast appears.
    const withF = unitModel({ unit: "5h", series: [], forecast: { state: "forecast", observedAt: iso(-10), usedPct: 10, resetsAt: iso(200), average: { usedAtReset: 50 } } }, T0);
    expect([withF.t0, withF.t1]).toEqual([m.t0, m.t1]);
    expect(m.ticks.every((t) => t % (12 * 3_600_000) === 0 && t >= m.t0 && t <= m.t1)).toBe(true);
    expect(m.ticks.length).toBeGreaterThan(3);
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
  it("is keyed by the membership fingerprint under the af prefix, so logout clears it", () => {
    expect(labelCacheKey("abc123")).toBe("af-limit-labels:abc123");
    expect(labelCacheKey("abc123")).not.toBe(labelCacheKey("def456"));
    expect(LABEL_CACHE_PREFIX.startsWith("af-")).toBe(true);
  });
  it("takes the old membership's names away when a scope approves another one", () => {
    const m = new Map<string, string>([["af-limit-labels:old", "{}"]]);
    const st = { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) };
    rememberScopeMember(st, "s", "old");
    rememberScopeMember(st, "s", "old"); // the same one again changes nothing
    expect(m.has("af-limit-labels:old")).toBe(true);
    rememberScopeMember(st, "s", "new");
    expect(m.has("af-limit-labels:old")).toBe(false);
    expect(m.get(scopeMemberKey("s"))).toBe("new");
  });
  it("forgets only the names of the membership a scope last had approved", () => {
    const m = new Map<string, string>([["af-limit-labels:mA", "{}"], ["af-limit-labels:mB", "{}"], ["af-other", "keep"]]);
    const st = { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) };
    rememberScopeMember(st, "tenantA|me", "mA");
    rememberScopeMember(st, "tenantB|me", "mB");
    forgetScopeLabels(st, "tenantA|me");
    expect([...m.keys()].sort()).toEqual(["af-limit-labels-scope:tenantB|me", "af-limit-labels:mB", "af-other"]);
    expect(scopeMemberKey("x").startsWith("af")).toBe(true); // logout's clearLocalState removes it
    forgetScopeLabels(st, "never-approved"); // nothing to forget, nothing breaks
    expect(m.has("af-limit-labels:mB")).toBe(true);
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
