// Rail filter — the ProjectTree search box's state (zustand, so the repo tree
// and the other-sessions section follow the same query) plus the pure match
// helpers. Matching is a case-insensitive substring test over what identifies a
// row, displayed or not: for a working copy its folder name, current branch and
// (SVN) URL; for a session its display name, slug, label, working-copy folder,
// branch (launch-time and current) and working-dir basename — so a slug, a
// branch or a directory name finds both the repo node and the session rows in
// it, even when every session carries a hand-written title. A query shaped like a ticket
// reference (`#1662`, `PROJ-123`) also finds the session tied to it (sessions/refSearch).
import { filterRepoTree, placeByWorkingCopy, repoTree, sessionsInFolder, withoutTerminals, withoutUnattended } from "../../lib/project.ts";
import { matchesSearch, matchesSearchText, type SearchTerm } from "../../lib/searchQuery.ts";
import { repoInSet, type WorkingSet } from "../../lib/workingSets.ts";
import { create } from "zustand";
import { displayName } from "../../lib/sessionview.ts";
import { matchesSessionTermText, matchSessionRef, refQuery, type RefIndex } from "../sessions/refSearch.ts";
import type { Session } from "../../types/session.ts";
import type { Repo } from "../repos/store.ts";

interface ProjectFilterStore {
  q: string;
  setQ(q: string): void;
}

export const useProjectFilter = create<ProjectFilterStore>((set) => ({
  q: "",
  setQ: (q) => set({ q }),
}));

/** Last path segment — full paths would make every row match "repos" or "home". */
const pathTail = (p: string | null | undefined) => (p || "").split("/").filter(Boolean).pop() || "";

export function sessionSearchText(s: Session): string {
  return [
    displayName(s),
    s.name,
    s.label || "",
    s.repo || "",
    s.branch || "",
    s.currentBranch || "",
    pathTail(s.dir || s.path),
  ]
    .join("\n")
    .toLowerCase();
}

export function sessionMatches(s: Session, terms: readonly SearchTerm[], refs: RefIndex, context = ""): boolean {
  if (!terms.length) return true;
  const text = sessionSearchText(s) + "\n" + context.toLowerCase();
  return matchesSearch(terms, (term) => {
    const ref = refQuery(term.text);
    return !!matchSessionRef(s, refs, ref) || matchesSessionTermText(text, term, ref);
  });
}

export function repoMatches(r: Repo, terms: readonly SearchTerm[]): boolean {
  return matchesSearchText(terms, [r.name, r.branch || "", r.url || ""].join("\n"));
}

export function projectRepoTrees(repos: Repo[], sessions: Session[], options: {
  set: WorkingSet | null;
  shown: ReadonlySet<string>;
  terms: readonly SearchTerm[];
  refs: RefIndex;
}) {
  const { set, shown, terms, refs } = options;
  const scoped = repoTree(repos, sessions, shown).filter((t) => !set || repoInSet(set, t.repo));
  if (!terms.length) return { scoped, roots: scoped };

  const displayed = withoutTerminals(withoutUnattended(placeByWorkingCopy(sessions, repos, set), shown));
  const visible = (r: Repo) =>
    repoMatches(r, terms) || sessionsInFolder(displayed, r.name).some((s) => sessionMatches(s, terms, refs));
  // Bulk actions also reach matches among stored sessions, including unattended runs.
  // Rows placed by checkout ID for display list their copy but tick nothing in it (#5729).
  const matched = (r: Repo) =>
    repoMatches(r, terms) || sessionsInFolder(sessions, r.name).some((s) => sessionMatches(s, terms, refs));
  const reaches = (r: Repo) => visible(r) || matched(r);
  return { scoped, roots: filterRepoTree(scoped, visible, reaches, { matched, shown }) };
}
