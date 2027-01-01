// What a project is called where several can be on screen at once. Names are free text and not
// unique, so two projects of one name are told apart by their repositories, and by the end of the
// id when those are the same too.
import type { Project } from "./api.ts";

export function projectLabels(projects: readonly Project[]): Map<string, string> {
  const count = <T,>(list: T[]): Map<T, number> => {
    const m = new Map<T, number>();
    for (const x of list) m.set(x, (m.get(x) || 0) + 1);
    return m;
  };
  const names = count(projects.map((p) => p.name));
  const first = projects.map((p) => {
    const repos = p.repos.map((r) => r.folder).join(", ");
    return (names.get(p.name)! > 1 && repos ? `${p.name} (${repos})` : p.name);
  });
  const again = count(first);
  return new Map(projects.map((p, i) => [p.id, names.get(p.name)! > 1 && again.get(first[i])! > 1 ? `${first[i]} #${p.id.slice(-4)}` : first[i]]));
}
