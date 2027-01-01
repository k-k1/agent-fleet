import { create } from "zustand";

// Profiles saved with a new workspace name or a new portal, which need a fresh login before
// the Agent's badge means anything: its states come from the last 5-minute poll and its token
// cache is keyed by name alone, so it can show a renamed row nothing and a re-pointed row the
// old portal's "Signed in". Outside the page so that closing and reopening Settings keeps them,
// and the list of connections knows them; cleared by a login from the row, which the Agent
// starts only after re-reading Settings.
const useMarks = create<{ ids: ReadonlySet<string> }>(() => ({ ids: new Set() }));

const change = (ids: readonly string[], on: boolean) =>
  useMarks.setState((s) => {
    const next = new Set(s.ids);
    for (const id of ids) if (on) next.add(id); else next.delete(id);
    return { ids: next };
  });
export const markRelogin = (...ids: string[]): void => change(ids, true);
export const clearRelogin = (...ids: string[]): void => change(ids, false);
export const useReloginMarks = (): ReadonlySet<string> => useMarks((s) => s.ids);

/** Test hook: forget the marks between cases (they outlive a mount on purpose). */
export const resetReloginMarks = (): void => useMarks.setState({ ids: new Set() });
