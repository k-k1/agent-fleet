// The rows of the Sessions view's Projects section. "Other sessions" reads the same answer, so a
// coordinator leaves it only when its project's row really stands in for it (a search or a working
// set can take that row away).
import { parseSearchQuery, matchesSearchText } from "../../lib/searchQuery.ts";
import { sessionInWorkingSet } from "../../lib/workingSets.ts";
import { useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { compareText } from "../../lib/intl.ts";
import { sessionMatches, useProjectFilter } from "../project/filter.ts";
import { useRefIndex } from "../sessions/useRefIndex.ts";
import { useReposStore } from "../repos/store.ts";
import { useSessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { useLeftProjects } from "./useLeftProjects.ts";
import type { Project } from "./api.ts";
import type { Session } from "../../types/session.ts";

export interface ProjectRow {
  p: Project;
  label: string;
  coordinator: Session | undefined;
}

export function useProjectRows(): ProjectRow[] {
  const { projects, labels } = useLeftProjects();
  const listCurrent = useSessionListIsCurrent();
  const all = useSessionsStore((s) => s.sessions);
  const sessions = listCurrent ? all : [];
  const repos = useReposStore((s) => s.repos);
  const wset = useActiveWorkingSet();
  const terms = parseSearchQuery(useProjectFilter((f) => f.q));
  const refs = useRefIndex();
  // A working set holds a project by one of its repositories or by one of its sessions.
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  return projects
    .filter((p) => !wset || p.repos.some((r) => wset.repos.includes(r.folder)) || sessions.some((s) => s.projectId === p.id && sessionInWorkingSet(wset, s, byFolder)))
    .map((p) => ({ p, label: labels.get(p.id) ?? p.name, coordinator: sessions.find((s) => s.coordinator && s.projectId === p.id) }))
    // Found by the project's name, or by whatever finds the coordinator as a session.
    // One match over the session and the name together, so an excluding term reaches both.
    .filter((r) => (r.coordinator ? sessionMatches(r.coordinator, terms, refs, r.label) : matchesSearchText(terms, r.label)))
    .sort((a, b) => compareText(a.label, b.label) || compareText(a.p.id, b.p.id));
}
