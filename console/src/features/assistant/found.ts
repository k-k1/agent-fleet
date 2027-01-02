// What the member's MCP sources gave (ADR 0159 decision 7), sorted into what a message shows and
// what "To do" shows. Both are made from the same records and the same `view.hidden`, so that a
// press, another tab and a reload agree.
import type { Found, FoundRecord, Hidden, MainView, Message, SourceProblem, Suggestion } from "./api.ts";

/** The sources' part of a message, undefined where nothing of the sources is shown: an Agent or a
 *  Control Plane from before it. */
export function foundOf(m: Message, view: Pick<MainView, "drafts">): Found | undefined {
  const f = view.drafts ? m.found : undefined;
  if (!f) return undefined;
  // One message read again by itself passes no shape check of the Control Plane's. A row that
  // cannot be drawn is left out alone.
  const rows = <T extends object>(list: T[] | undefined, whole: (x: Row) => boolean): T[] =>
    Array.isArray(list) ? list.filter((x) => !!x && typeof x === "object" && whole(x as Row)) : [];
  return {
    state: f.state,
    problems: rows(f.problems, (p) => text(p.status) && optional(p, "server", "tool", "reason")),
    listed: rows(f.listed, record),
    proposals: rows(f.proposals, (p) => named(p) && text(p.title) && optional(p, "server", "tool", "link", "sourceId", "quote", "opinion", "result", "prompt")),
    others: rows(f.others, record),
  };
}

type Row = Record<string, unknown>;
const text = (v: unknown) => typeof v === "string";
const optional = (row: Row, ...fields: string[]) => fields.every((k) => row[k] === undefined || text(row[k]));
const named = (r: Row) => text(r.key) && text(r.version) && !!r.key && !!r.version;
const record = (r: Row) => named(r) && text(r.quote) && optional(r, "server", "tool", "link", "sourceId");

/** Whether a record says what it is about. One that does not never has a card of its own. */
export const readable = (r: FoundRecord) => !!(r.line || r.plain?.title || r.plain?.text);

/** A record in one line, "" when only where and when it came from are known. */
export function oneLine(r: FoundRecord): string {
  if (r.line) return r.line;
  if (!readable(r)) return "";
  return [r.plain?.title || r.plain?.text, r.plain?.who, r.plain?.when].filter(Boolean).join(" · ");
}

export const hiddenAs = (r: Pick<FoundRecord, "key" | "version">, view: Pick<MainView, "hidden">): Hidden | undefined =>
  view.hidden?.find((h) => h.key === r.key && h.version === r.version);

/** What stays of a record from one version to the next. A result without ids is one record whole,
 *  keyed by its content, so its source is all that stays. */
const stable = (r: FoundRecord) => (r.byResult ? r.sourceId : `${r.sourceId}\n${r.key}`);

/** What one message shows of it. The rest is "To do"'s: `more` counts it. A lapsed suggestion has no
 *  action left, so only its number is told. */
export function inMessage(f: Found, view: Pick<MainView, "hidden">): { proposals: Suggestion[]; listed: FoundRecord[]; others: FoundRecord[]; more: number; lapsed: number } {
  const seen = (r: FoundRecord) => !hiddenAs(r, view);
  const live = (f.proposals ?? []).filter((p) => !p.lapsed && seen(p));
  return {
    proposals: live.filter((p) => p.top),
    listed: (f.listed ?? []).filter((r) => seen(r) && readable(r)),
    // A record with only where it came from is no row, and is not counted.
    others: (f.others ?? []).filter((r) => seen(r) && readable(r)),
    more: live.filter((p) => !p.top).length,
    lapsed: (f.proposals ?? []).filter((p) => p.lapsed && seen(p)).length,
  };
}

export interface SourceItems {
  proposals: { message: string; s: Suggestion }[];
  /** Shown as cards. */
  records: FoundRecord[];
  /** Folded into one line. */
  others: FoundRecord[];
  hidden: FoundRecord[];
  /** Of the newest summary that read the sources: an older reason may no longer hold. */
  problems: SourceProblem[];
}

/** Everything of the sources that waits, the newest of each record. */
export function sourceItems(view: MainView): SourceItems {
  const out: SourceItems = { proposals: [], records: [], others: [], hidden: [], problems: [] };
  const parts = [...(view.messages ?? [])].reverse().flatMap((m) => {
    const f = foundOf(m, view);
    return f ? [{ id: m.id, f }] : [];
  });
  out.problems = parts.find((p) => p.f.state !== "writing" && p.f.state !== "dropped")?.f.problems ?? [];
  // The newest version of each record alone: an earlier summary keeps the one it was told of.
  const had = new Set<string>();
  // A source can change how it names its records, with ids or without. The newest way stands, and
  // what was named the other way is an older version of the same things.
  const byResult = new Map<string, boolean>();
  const first = (r: FoundRecord) => {
    if (!byResult.has(r.sourceId)) byResult.set(r.sourceId, !!r.byResult);
    return byResult.get(r.sourceId) === !!r.byResult && !had.has(stable(r)) && !!had.add(stable(r));
  };
  for (const { id, f } of parts) {
    // Suggestions first: a record that has one is not listed a second time beside it.
    for (const s of f.proposals ?? []) {
      if (!first(s) || s.lapsed) continue;
      if (hiddenAs(s, view)) out.hidden.push(s);
      else out.proposals.push({ message: id, s });
    }
    for (const r of f.listed ?? []) {
      if (first(r) && readable(r)) (hiddenAs(r, view) ? out.hidden : out.records).push(r);
    }
    for (const r of f.others ?? []) {
      if (first(r) && readable(r)) (hiddenAs(r, view) ? out.hidden : out.others).push(r);
    }
  }
  return out;
}

/** The host of a link that may be followed, "" for any other. */
export function linkHost(link: string | undefined): string {
  try {
    const u = new URL(link ?? "");
    return u.protocol === "http:" || u.protocol === "https:" ? u.host : "";
  } catch {
    return "";
  }
}
