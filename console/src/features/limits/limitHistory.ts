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
  /** the widest and narrowest remaining at each end, for the shaded band */
  band?: { tEnd: number; remLow: number; remHigh: number };
  runOutFrom?: number;
  runOutTo?: number;
  observedAt?: number;
}
export interface UnitModel {
  unit: string;
  t0: number;
  t1: number;
  series: SeriesModel[];
  gaps: Gap[];
  forecast: ForecastModel;
}

const ms = (iso: string | undefined): number => (iso ? Date.parse(iso) : NaN);
const clamp = (v: number) => Math.max(0, Math.min(100, v));
export const remaining = (usedPct: number): number => clamp(100 - usedPct);

/** The levels, dotted risers and reset marks of one account's runs in [t0, t1]. */
export function seriesModel(s: HistorySeries, t0: number, t1: number): SeriesModel {
  const runs = [...s.runs].sort((a, b) => ms(a.first) - ms(b.first));
  const out: SeriesModel = { key: s.key, levels: [], risers: [], resets: [] };
  const seenReset = new Set<number>();
  let prev: HistoryRun | undefined;
  for (const r of runs) {
    const a = ms(r.first);
    const b = ms(r.last);
    if (Number.isNaN(a) || Number.isNaN(b)) continue;
    const reset = ms(r.windowReset);
    if (!Number.isNaN(reset) && reset >= t0 && reset <= t1 && !seenReset.has(reset)) {
      seenReset.add(reset);
      out.resets.push({ t: reset, approx: r.resetApprox });
    }
    if (b >= t0 && a <= t1) {
      out.levels.push({ t0: Math.max(a, t0), t1: Math.min(b, t1), rem: remaining(r.usedPct), windowId: r.windowId, point: a === b });
    }
    // The step between two runs of one window and period is dotted: nothing was observed between.
    // A new window or period never gets one (a reset breaks the line, and the board was off).
    if (prev && prev.windowId === r.windowId && prev.period === r.period) {
      const p1 = ms(prev.last);
      if (p1 < a && a >= t0 && p1 <= t1) {
        out.risers.push({ t0: Math.max(p1, t0), t1: Math.min(a, t1), rem0: remaining(prev.usedPct), rem1: remaining(r.usedPct) });
      }
    }
    prev = r;
  }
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
    // The band spans the lines' ends: a line that runs out ends earlier at 0, so the band reaches
    // the later end and is read against that time.
    const tEnd = Math.max(...lines.map((l) => l.end.t));
    const rems = lines.map((l) => l.end.rem);
    m.band = { tEnd, remLow: clamp(Math.min(...rems) - widen), remHigh: clamp(Math.max(...rems) + widen) };
  }
  if (f.runOutFrom) m.runOutFrom = ms(f.runOutFrom);
  if (f.runOutTo) m.runOutTo = ms(f.runOutTo);
  return m;
}

export function unitModel(u: HistoryUnit, nowMs: number): UnitModel {
  const t1 = nowMs;
  const t0 = nowMs - spanMsOf(u.unit);
  return {
    unit: u.unit,
    t0,
    t1,
    series: u.series.map((s) => seriesModel(s, t0, t1)),
    gaps: offGaps(u.series, t0, t1),
    forecast: forecastModel(u.forecast, nowMs),
  };
}

// ---- wording -------------------------------------------------------------------------------

type Tr = (key: MsgKey, vars?: Record<string, string | number>) => string;

export const panelTitle = (tr: Tr, kind: string, unit: string): string => unitLabel(tr, kind, { unit, status: "current" });

/** One colour per account, by ordinal, from the chart palette. The class names are in limits.css. */
export const accountColorClass = (ordinal: number): string => "lh-c" + (((ordinal - 1) % 6) + 1);

/** The run-out sentence under a panel: an interval, "from", the exhausted state, or nothing. */
export function forecastText(tr: Tr, f: ForecastModel, fmt: (t: number) => string): string {
  if (f.state === "exhausted" && f.observedAt) return tr("limits.history.exhausted", { time: fmt(f.observedAt) });
  if (f.state !== "forecast") return "";
  if (f.runOutFrom && f.runOutTo) return tr("limits.history.runout_between", { from: fmt(f.runOutFrom), to: fmt(f.runOutTo) });
  if (f.runOutFrom) return tr("limits.history.runout_from", { from: fmt(f.runOutFrom) });
  return tr("limits.history.no_runout");
}

// ---- the label cache -----------------------------------------------------------------------

/** The masked identities are cached per signed-in user and tenant (membership), so a stopped
 *  workspace still names its lines. The key carries the af prefix, which logout's clearLocalState
 *  removes; a 403 clears it too. */
export const labelCacheKey = (user: string, tenant: string): string => `af-limit-labels:${user}|${tenant}`;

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
