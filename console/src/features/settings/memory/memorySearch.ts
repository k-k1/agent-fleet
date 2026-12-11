// What Settings > Agent memory > Memories and the command palette's memory mode share: how a
// memory is keyed, which listed memories a query matches, and how the palette names one memory
// to the Settings dialog.
import { t } from "../../../lib/i18n/index.ts";
import { matchesSearchText, usesSearchOperators, type SearchTerm } from "../../../lib/searchQuery.ts";
import type { MemoryListed, MemorySearchHit, MemorySearchKey, MemorySearchResult } from "./memoryTypes.ts";

/** "user" or "project:<id>": one browsable scope. */
export const scopeKey = (m: { scope: string; project?: { id: string } }) =>
  m.scope === "user" ? "user" : "project:" + (m.project?.id ?? "");
export const keyOf = (m: { scope: string; project?: { id: string }; name: string }) => scopeKey(m) + "/" + m.name;

export const emptyMemorySearch: MemorySearchResult = { hits: [], metadataMatches: [] };

export function readMemorySearchResult(data: Record<string, unknown>, query: string): MemorySearchResult {
  if (data.syntax !== "terms" && usesSearchOperators(query)) throw new Error(t("common.search_update_agent"));
  if (data.fallback === "any") return emptyMemorySearch;
  return {
    hits: Array.isArray(data.hits) ? data.hits as MemorySearchHit[] : [],
    metadataMatches: Array.isArray(data.metadataMatches) ? data.metadataMatches as MemorySearchKey[] : [],
    metadataTruncated: data.metadataTruncated === true,
  };
}

/** Rank matching listed fields before body-only matches, preserving each source's order.
 * An exclusion may occur in the body, so a listed row requires Agent confirmation in that case.
 */
export function matchMemories(rows: MemoryListed[], result: MemorySearchResult, terms: readonly SearchTerm[]): MemoryListed[] {
  if (!terms.length) return rows;
  const confirmed = new Set([...result.hits, ...result.metadataMatches].map(keyOf));
  const hasExclusion = terms.some((term) => term.excluded);
  const fieldRows = rows.filter((m) =>
    (!hasExclusion || confirmed.has(keyOf(m))) &&
    matchesSearchText(terms, [m.name, m.description, m.type ?? "", m.authorKind, m.authorSession].join("\n")),
  );
  const seen = new Set(fieldRows.map(keyOf));
  const byKey = new Map(rows.map((m) => [keyOf(m), m]));
  const bodyRows = result.hits.flatMap((h) => {
    const key = keyOf(h);
    const m = byKey.get(key);
    if (!m || seen.has(key)) return [];
    seen.add(key);
    return [m];
  });
  return [...fieldRows, ...bodyRows];
}

/** One memory, named for `openMemoryView("memories", { target })`. */
export interface MemoryTarget {
  scope: "user" | "project";
  /** Project id; "" for the user scope. */
  project: string;
  name: string;
  /** A forgotten memory: the viewer picks it from its forgotten list. */
  gone?: boolean;
}
const TARGET_PREFIX = "memory-entry:";
export const memoryTarget = (m: { scope: string; project?: { id: string }; name: string }, gone = false): string =>
  TARGET_PREFIX +
  JSON.stringify({
    scope: m.scope === "user" ? "user" : "project",
    project: m.scope === "user" ? "" : (m.project?.id ?? ""),
    name: m.name,
    ...(gone ? { gone: true } : {}),
  } satisfies MemoryTarget);
/** The memory a settings target names; null when it names something else (an agent kind, say). */
export function parseMemoryTarget(target: string | null): MemoryTarget | null {
  if (!target || !target.startsWith(TARGET_PREFIX)) return null;
  try {
    const t = JSON.parse(target.slice(TARGET_PREFIX.length));
    const ok = (t?.scope === "user" || t?.scope === "project") && typeof t.project === "string" && typeof t.name === "string";
    return ok ? { scope: t.scope, project: t.project, name: t.name, ...(t.gone === true ? { gone: true } : {}) } : null;
  } catch {
    return null;
  }
}
