// The subscription limit history's wire shapes and drawing model (ADR 0148 decisions 2 to 4).
//
// Everything arrives already reduced by the CP (control-plane/limit_history_api.go): one line per
// provider account (an opaque series key, never the login epoch), runs as levels in observation
// order, and the forecast of the current account's open window. This file turns that into
// geometry; it decides nothing about what an observation means. Four rules of the drawing:
//   - y is REMAINING percent (100 - used), x is time;
//   - a run is a level from its first to its last real observation, and nothing is observed
//     between two runs, so the step between them is dotted;
//   - a window never continues across its reset: the line breaks and a mark is drawn, and the next
//     window starts at its first real observation (nothing is drawn back up to 100);
//   - a stretch with the board off is a gap, never a line through it.
import type { MsgKey } from "../../lib/i18n/index.ts";
import { unitLabel } from "./limitBoard.ts";

export const LIMIT_HISTORY_KINDS = ["claude", "codex", "muse", "agy"] as const;
export type LimitHistoryKind = (typeof LIMIT_HISTORY_KINDS)[number];
export const isHistoryKind = (kind: string): kind is LimitHistoryKind => (LIMIT_HISTORY_KINDS as readonly string[]).includes(kind);

export interface HistoryRun {
  windowId: string;
  windowReset: string;
  resetApprox: boolean;
  windowMins: number;
  usedPct: number;
  first: string;
  last: string;
  period: number;
}

export interface HistoryAccount {
  key: string;
  current: boolean;
  ordinal: number;
  nickname?: string;
}

export interface HistorySeries {
  key: string;
  runs: HistoryRun[];
}

export interface ForecastLine {
  usedAtReset: number;
  runOutAt?: string;
}

export interface Forecast {
  state: "none" | "forecast" | "exhausted";
  observedAt?: string;
  usedPct?: number;
  resetsAt?: string;
  average?: ForecastLine;
  recent?: ForecastLine;
  runOutFrom?: string;
  runOutTo?: string;
  bandWiden?: number;
}

export interface HistoryUnit {
  unit: string;
  series: HistorySeries[];
  forecast: Forecast;
}

export interface HistoryAnswer {
  enabled: boolean;
  /** An opaque fingerprint of the membership the answer is for, never the membership id. It keys
   *  the label cache, so a cache never outlives (or crosses) the membership it was written for. */
  member: string;
  kind: string;
  now: string;
  from: string;
  to: string;
  accounts: HistoryAccount[];
  units: HistoryUnit[];
  truncated: boolean;
}

const HOUR = 3_600_000;
const DAY = 24 * HOUR;

// WEEKLY_UNITS: units whose window is a week. Everything else is a 5-hour (or muse's "window")
// panel. A table, not a kind branch: agy's units are "<group>:5h" / "<group>:7d".
const isWeekly = (unit: string) => unit === "weekly" || unit.endsWith("7d");

/** How far back a panel reaches by default: 48 hours for a 5-hour window, four weeks for a weekly one. */
export const spanMsOf = (unit: string): number => (isWeekly(unit) ? 28 * DAY : 48 * HOUR);

/** The room kept ahead of "now" for a forecast: one window length. It is always there, forecast or
 *  not, so the same place on the axis never points at another time because a band appeared. */
export const aheadMsOf = (unit: string): number => (isWeekly(unit) ? 7 * DAY : 5 * HOUR);

/** The gap between time ticks: twelve hours on a 48-hour panel, a week on a four-week one. */
export const tickStepMsOf = (unit: string): number => (isWeekly(unit) ? 7 * DAY : 12 * HOUR);

/** The widest span any panel of a kind needs, so one request serves all of them. */
export const SPAN_MAX_MS = 28 * DAY;

/** Orders a kind's panels: the 5-hour ones before the weekly ones, then by name. */
export function sortUnits(units: HistoryUnit[]): HistoryUnit[] {
  return [...units].sort((a, b) => Number(isWeekly(a.unit)) - Number(isWeekly(b.unit)) || a.unit.localeCompare(b.unit));
}

// ---- labels --------------------------------------------------------------------------------

export type LabelMap = Record<string, Record<string, string>>;

/** The name an account line wears: the member's nickname, else the masked identity the Agent
 *  gave, else "Account N" in order of first sign-in. */
export function accountName(a: HistoryAccount, masked: Record<string, string> | undefined, accountN: (n: number) => string): string {
  return a.nickname?.trim() || masked?.[a.key] || accountN(a.ordinal);
}

// ---- geometry ------------------------------------------------------------------------------

export interface Level {
  t0: number;
  t1: number;
  /** remaining percent, 0 to 100 */
  rem: number;
  windowId: string;
  /** a single observation: drawn as a tick, since a level of no length is invisible */
  point: boolean;
}
export interface Riser {
  t0: number;
  t1: number;
  rem0: number;
  rem1: number;
}
export interface ResetMark {
  t: number;
  approx: boolean;
}
export interface Gap {
  t0: number;
  t1: number;
}
export interface SeriesModel {
  key: string;
  levels: Level[];
  risers: Riser[];
  resets: ResetMark[];
}
export interface ForecastModel {
  state: Forecast["state"];
  /** from the newest observation to the end of each line, in time and remaining percent */
  start?: { t: number; rem: number };
  lines: { name: "average" | "recent"; end: { t: number; rem: number } }[];
  /** The shaded region the lines stay inside, as polygon points. A line that runs out ends early at
   *  0%, so the region is not a triangle at the later end: it keeps that line as an edge. */
  band?: { points: { t: number; rem: number }[] };
  runOutFrom?: number;
  runOutTo?: number;
  observedAt?: number;
}
export interface UnitModel {
  unit: string;
  t0: number;
  t1: number;
  /** "now": the boundary between what was observed and the room kept for a forecast */
  now: number;
  /** aligned time ticks, and each account's newest remaining value for the labels */
  ticks: number[];
  latest: { key: string; t: number; rem: number }[];
  series: SeriesModel[];
  gaps: Gap[];
  forecast: ForecastModel;
}

const ms = (iso: string | undefined): number => (iso ? Date.parse(iso) : NaN);
const clamp = (v: number) => Math.max(0, Math.min(100, v));
export const remaining = (usedPct: number): number => clamp(100 - usedPct);

/** The levels, dotted risers and reset marks of one account's runs in [t0, t1]. A run that spans
 *  its own window's reset (agy sends real observations past it) is drawn up to the reset, and the
 *  part after it only as the point of its last real observation: no invented observation sits at
 *  the reset, and nothing connects the two sides of the mark. A riser never crosses a reset. */
export function seriesModel(s: HistorySeries, t0: number, t1: number): SeriesModel {
  const runs = [...s.runs].sort((a, b) => ms(a.first) - ms(b.first));
  const out: SeriesModel = { key: s.key, levels: [], risers: [], resets: [] };
  const seenReset = new Set<number>();
  let prev: HistoryRun | undefined;
  const level = (a: number, b: number, r: HistoryRun) => {
    if (b >= t0 && a <= t1) out.levels.push({ t0: Math.max(a, t0), t1: Math.min(b, t1), rem: remaining(r.usedPct), windowId: r.windowId, point: a === b });
  };
  for (const r of runs) {
    const a = ms(r.first);
    const b = ms(r.last);
    if (Number.isNaN(a) || Number.isNaN(b)) continue;
    const reset = ms(r.windowReset);
    if (!Number.isNaN(reset) && reset >= t0 && reset <= t1 && !seenReset.has(reset)) {
      seenReset.add(reset);
      out.resets.push({ t: reset, approx: r.resetApprox });
    }
    if (!Number.isNaN(reset) && a < reset && reset < b) {
      level(a, reset, r);
      level(b, b, r);
    } else {
      level(a, b, r);
    }
    // The step between two runs of one window and period is dotted: nothing was observed between.
    // A new window or period never gets one (a reset breaks the line, and the board was off), and
    // neither does a step that would cross the window's own reset.
    if (prev && prev.windowId === r.windowId && prev.period === r.period) {
      const p1 = ms(prev.last);
      const crosses = !Number.isNaN(reset) && p1 < reset && reset < a;
      if (p1 < a && a >= t0 && p1 <= t1 && !crosses) {
        out.risers.push({ t0: Math.max(p1, t0), t1: Math.min(a, t1), rem0: remaining(prev.usedPct), rem1: remaining(r.usedPct) });
      }
    }
    prev = r;
  }
  return out;
}

/** An account's newest reading in the panel: what its line ends at. */
export function latestOf(s: HistorySeries): { key: string; t: number; rem: number } | undefined {
  let best: HistoryRun | undefined;
  let bt = -Infinity;
  for (const r of s.runs) {
    const t = ms(r.last);
    if (!Number.isNaN(t) && t >= bt) {
      bt = t;
      best = r;
    }
  }
  return best ? { key: s.key, t: bt, rem: remaining(best.usedPct) } : undefined;
}

/** Ticks at whole multiples of step within [t0, t1], so they stay put while the panel slides. */
export function timeTicks(t0: number, t1: number, step: number): number[] {
  const out: number[] = [];
  for (let t = Math.ceil(t0 / step) * step; t <= t1; t += step) out.push(t);
  return out;
}

/** Stretches the board was off: between the last observation of one collection period and the
 *  first of the next, across every account. */
export function offGaps(series: HistorySeries[], t0: number, t1: number): Gap[] {
  const first = new Map<number, number>();
  const last = new Map<number, number>();
  for (const s of series) {
    for (const r of s.runs) {
      const a = ms(r.first);
      const b = ms(r.last);
      if (Number.isNaN(a) || Number.isNaN(b)) continue;
      first.set(r.period, Math.min(first.get(r.period) ?? a, a));
      last.set(r.period, Math.max(last.get(r.period) ?? b, b));
    }
  }
  const periods = [...first.keys()].sort((x, y) => x - y);
  const gaps: Gap[] = [];
  for (let i = 1; i < periods.length; i++) {
    const g0 = last.get(periods[i - 1])!;
    const g1 = first.get(periods[i])!;
    if (g1 > g0 && g1 >= t0 && g0 <= t1) gaps.push({ t0: Math.max(g0, t0), t1: Math.min(g1, t1) });
  }
  return gaps;
}

export function forecastModel(f: Forecast, nowMs: number): ForecastModel {
  const none: ForecastModel = { state: "none", lines: [] };
  if (f.state === "none") return none;
  const obs = ms(f.observedAt);
  const reset = ms(f.resetsAt);
  // The server removed nothing on its own while this screen stayed open: past the reset, or an
  // hour after the observation, the band goes (decision 3).
  if (Number.isNaN(obs) || Number.isNaN(reset) || nowMs >= reset || nowMs - obs > HOUR) return none;
  const start = { t: obs, rem: remaining(f.usedPct ?? 0) };
  if (f.state === "exhausted") return { state: "exhausted", start, lines: [], observedAt: obs };
  const widen = f.bandWiden ?? 0;
  const lines: ForecastModel["lines"] = [];
  const endOf = (l: ForecastLine) => {
    const runOut = ms(l.runOutAt);
    return { t: Number.isNaN(runOut) ? reset : runOut, rem: remaining(l.usedAtReset) };
  };
  if (f.average) lines.push({ name: "average", end: endOf(f.average) });
  if (f.recent) lines.push({ name: "recent", end: endOf(f.recent) });
  const m: ForecastModel = { state: "forecast", start, lines, observedAt: obs };
  if (lines.length) {
    // A line that runs out ends early at 0% and stays there, so the lower edge at the later end is
    // 0% too and the early line is an edge of the region; the lines that reach the reset set the
    // upper edge, widened by the source's rounding.
    const tEnd = Math.max(...lines.map((l) => l.end.t));
    const late = lines.filter((l) => l.end.t === tEnd).map((l) => l.end.rem);
    const early = lines.filter((l) => l.end.t < tEnd);
    const hi = clamp(Math.max(...late) + widen);
    const lo = early.length ? 0 : clamp(Math.min(...late) - widen);
    const points = [start, { t: tEnd, rem: hi }, { t: tEnd, rem: lo }];
    for (const e of early) points.push({ t: e.end.t, rem: e.end.rem });
    m.band = { points };
  }
  if (f.runOutFrom) m.runOutFrom = ms(f.runOutFrom);
  if (f.runOutTo) m.runOutTo = ms(f.runOutTo);
  return m;
}

export function unitModel(u: HistoryUnit, nowMs: number): UnitModel {
  const t0 = nowMs - spanMsOf(u.unit);
  const t1 = nowMs + aheadMsOf(u.unit);
  return {
    unit: u.unit,
    t0,
    t1,
    now: nowMs,
    ticks: timeTicks(t0, t1, tickStepMsOf(u.unit)),
    latest: u.series.map((s) => latestOf(s)).filter((x): x is { key: string; t: number; rem: number } => !!x),
    series: u.series.map((s) => seriesModel(s, t0, nowMs)),
    gaps: offGaps(u.series, t0, nowMs),
    forecast: forecastModel(u.forecast, nowMs),
  };
}

// ---- wording -------------------------------------------------------------------------------

type Tr = (key: MsgKey, vars?: Record<string, string | number>) => string;

export const panelTitle = (tr: Tr, kind: string, unit: string): string => unitLabel(tr, kind, { unit, status: "current" });

/** One colour per account, by ordinal, from the chart palette. The class names are in limits.css. */
export const accountColorClass = (ordinal: number): string => "lh-c" + (((ordinal - 1) % 6) + 1);

/** Formats a forecast time: time-only when it falls on the same calendar day as `now` (judged by
 *  `dayKey`, which must use the member's zone), otherwise with the date, so a weekly-window forecast
 *  days ahead is never an ambiguous bare clock time. The formatters are injected to keep this pure. */
export function forecastTimeFormatter(
  now: number,
  dayKey: (t: number) => string,
  timeOnly: (t: number) => string,
  withDate: (t: number) => string,
): (t: number) => string {
  const today = dayKey(now);
  return (t) => (dayKey(t) === today ? timeOnly(t) : withDate(t));
}

/** The run-out sentence under a panel: an interval, "from", the exhausted state, or nothing. */
export function forecastText(tr: Tr, f: ForecastModel, fmt: (t: number) => string): string {
  if (f.state === "exhausted" && f.observedAt) return tr("limits.history.exhausted", { time: fmt(f.observedAt) });
  if (f.state !== "forecast") return "";
  if (f.runOutFrom && f.runOutTo) return tr("limits.history.runout_between", { from: fmt(f.runOutFrom), to: fmt(f.runOutTo) });
  if (f.runOutFrom) return tr("limits.history.runout_from", { from: fmt(f.runOutFrom) });
  return tr("limits.history.no_runout");
}

// ---- the label cache -----------------------------------------------------------------------

/** The masked identities are cached per membership, by the opaque fingerprint the history answer
 *  carries, so a stopped workspace still names its lines and a cache never crosses a membership
 *  (a removal and a later return is a different one). Every key has the af prefix, which logout's
 *  clearLocalState removes in full. */
export const LABEL_CACHE_PREFIX = "af-limit-labels:";
export const labelCacheKey = (member: string): string => LABEL_CACHE_PREFIX + member;

/** Which membership a scope (tenant and identity) last had approved, so a refusal in one scope
 *  forgets that scope's names and no other's. */
export const scopeMemberKey = (scope: string): string => "af-limit-labels-scope:" + scope;

/** Records the membership a scope has approved now. Another one in its place (the old membership
 *  was removed and the person came back under the same tenant) takes its cached names with it: they
 *  would otherwise stay in storage unreachable by any later refusal. */
export function rememberScopeMember(storage: Pick<Storage, "getItem" | "setItem" | "removeItem">, scope: string, member: string): void {
  try {
    const old = storage.getItem(scopeMemberKey(scope));
    if (old && old !== member) storage.removeItem(labelCacheKey(old));
    storage.setItem(scopeMemberKey(scope), member);
  } catch {
    /* storage unavailable: the names are simply not cached */
  }
}

/** Removes the cached names of the membership this scope last had approved, and the record of it.
 *  What a 403 (board off, membership gone) in that scope must leave behind; other scopes keep theirs. */
export function forgetScopeLabels(storage: Pick<Storage, "getItem" | "removeItem">, scope: string): void {
  try {
    const member = storage.getItem(scopeMemberKey(scope));
    if (member) storage.removeItem(labelCacheKey(member));
    storage.removeItem(scopeMemberKey(scope));
  } catch {
    /* storage unavailable: nothing was cached */
  }
}

export function readLabelCache(storage: Pick<Storage, "getItem">, key: string): LabelMap {
  try {
    const v = JSON.parse(storage.getItem(key) || "null");
    if (!v || typeof v !== "object") return {};
    const out: LabelMap = {};
    for (const [kind, m] of Object.entries(v as Record<string, unknown>)) {
      if (!isHistoryKind(kind) || !m || typeof m !== "object") continue;
      const labels: Record<string, string> = {};
      for (const [k, l] of Object.entries(m as Record<string, unknown>)) if (typeof l === "string" && l) labels[k] = l;
      out[kind] = labels;
    }
    return out;
  } catch {
    return {};
  }
}

export function writeLabelCache(storage: Pick<Storage, "setItem">, key: string, labels: LabelMap): void {
  try {
    storage.setItem(key, JSON.stringify(labels));
  } catch {
    /* storage unavailable: the labels are simply not cached */
  }
}
