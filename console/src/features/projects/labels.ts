// What a project is called where several can be on screen at once. Names are free text and not
// unique, so two projects of one name are told apart by their repositories, and by the end of the
// id when those are the same too.
import type { Project } from "./api.ts";

export function projectLabels(projects: readonly Project[]): Map<string, string> {
  const count = (list: string[]) => {
    const m = new Map<string, number>();
    for (const x of list) m.set(x, (m.get(x) || 0) + 1);
    return m;
  };
  const names = count(projects.map((p) => p.name));
  const first = projects.map((p) => {
    const repos = p.repos.map((r) => r.folder).join(", ");
    return names.get(p.name)! > 1 && repos ? `${p.name} (${repos})` : p.name;
  });
  const again = count(first);
  return new Map(
    projects.map((p, i) => {
      if (names.get(p.name)! < 2 || again.get(first[i])! < 2) return [p.id, first[i]];
      // As much of the end of the id as no other project of this label shares, four at least.
      const others = projects.filter((_, j) => j !== i && first[j] === first[i]).map((o) => o.id);
      let n = 4;
      while (n < p.id.length && others.some((o) => o.endsWith(p.id.slice(-n)))) n++;
      return [p.id, `${first[i]} #${p.id.slice(-n)}`];
    }),
  );
}

const tables = new WeakMap<readonly Project[], Map<string, string>>();

/** projectLabels, worked out once per list as read: every row of the rail asks. */
export function labelsOf(projects: readonly Project[]): Map<string, string> {
  let t = tables.get(projects);
  if (!t) tables.set(projects, (t = projectLabels(projects)));
  return t;
}
