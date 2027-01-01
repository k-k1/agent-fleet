// What the member's MCP sources gave (ADR 0159 decision 7), sorted into what a message shows and
// what "To do" shows. Both are made from the same records and the same `view.hidden`, so that a
// press, another tab and a reload agree.
import type { Found, FoundRecord, Hidden, MainView, Message, SourceProblem, Suggestion } from "./api.ts";

/** The sources' part of a message, undefined where nothing of the sources is shown: an Agent or a
 *  Control Plane from before it. */
export const foundOf = (m: Message, view: Pick<MainView, "drafts">): Found | undefined => (view.drafts ? m.found : undefined);

export const hiddenAs = (r: Pick<FoundRecord, "key" | "version">, view: Pick<MainView, "hidden">): Hidden | undefined =>
  view.hidden?.find((h) => h.key === r.key && h.version === r.version);

const ident = (r: FoundRecord) => `${r.key}\n${r.version}`;

/** What one message shows of it. The rest is "To do"'s: `more` counts it. A lapsed suggestion has no
 *  action left, so only its number is told. */
export function inMessage(f: Found, view: Pick<MainView, "hidden">): { proposals: Suggestion[]; listed: FoundRecord[]; more: number; lapsed: number } {
  const seen = (r: FoundRecord) => !hiddenAs(r, view);
  const live = (f.proposals ?? []).filter((p) => !p.lapsed && seen(p));
  return {
    proposals: live.filter((p) => p.top),
    listed: (f.listed ?? []).filter(seen),
    more: live.filter((p) => !p.top).length + (f.others ?? []).filter(seen).length,
    lapsed: (f.proposals ?? []).filter((p) => p.lapsed && seen(p)).length,
  };
}

export interface SourceItems {
  proposals: { message: string; s: Suggestion }[];
  records: FoundRecord[];
  hidden: FoundRecord[];
  /** Of the newest summary that read the sources: an older reason may no longer hold. */
  problems: SourceProblem[];
}

/** Everything of the sources that waits, the newest of each record. */
export function sourceItems(view: MainView): SourceItems {
  const out: SourceItems = { proposals: [], records: [], hidden: [], problems: [] };
  const parts = [...(view.messages ?? [])].reverse().flatMap((m) => {
    const f = foundOf(m, view);
    return f ? [{ id: m.id, f }] : [];
  });
  out.problems = parts.find((p) => p.f.state !== "writing" && p.f.state !== "dropped")?.f.problems ?? [];
  const had = new Set<string>();
  const first = (r: FoundRecord) => !had.has(ident(r)) && !!had.add(ident(r));
  // Suggestions first: a record that has one is not listed a second time beside it.
  for (const { id, f } of parts) {
    for (const s of f.proposals ?? []) {
      if (!first(s) || s.lapsed) continue;
      if (hiddenAs(s, view)) out.hidden.push(s);
      else out.proposals.push({ message: id, s });
    }
  }
  for (const { f } of parts) {
    for (const r of [...(f.listed ?? []), ...(f.others ?? [])]) {
      if (first(r)) (hiddenAs(r, view) ? out.hidden : out.records).push(r);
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
