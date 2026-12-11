import { matchesSearch, type SearchTerm } from "../../lib/searchQuery.ts";
import { sessionSearchText } from "../project/filter.ts";
import { matchesSessionTermText, matchesRefKey, matchSessionRef, refQuery, type RefIndex } from "../sessions/refSearch.ts";
import type { RunRow } from "./runs.ts";

export function runMatches(run: RunRow, categoryLabel: string, terms: readonly SearchTerm[], refs: RefIndex): boolean {
  if (!terms.length) return true;
  const sessions = [run.root, ...run.children];
  const text = [categoryLabel, run.item?.key ?? "", run.item?.label ?? "", run.item?.title ?? "", ...sessions.map(sessionSearchText)]
    .join("\n").toLowerCase();
  return matchesSearch(terms, (term) => {
    const ref = refQuery(term.text);
    return (ref && !!run.item && matchesRefKey(ref, run.item.key)) ||
      sessions.some((s) => !!matchSessionRef(s, refs, ref)) ||
      matchesSessionTermText(text, term, ref);
  });
}
