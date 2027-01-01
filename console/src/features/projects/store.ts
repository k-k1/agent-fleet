// The projects as last read, for every place that shows one: the dialog, a project's pane and its
// tab. They belong to one member in one tenant, so a list read for another counts as none.
import { useSyncExternalStore } from "react";
import { create } from "zustand";
import { errText } from "../../core/api/client.ts";
import { foldScopeKey, subscribeFoldScope } from "../../lib/foldStore.ts";
import { t } from "../../lib/i18n/index.ts";
import { listProjects } from "./api.ts";
import type { Project } from "./api.ts";

interface ProjectsState {
  /** The scope (foldScopeKey) that `projects` and `error` were read in. */
  owner: string | null;
  projects: Project[] | null;
  /** Why the newest read failed, "" when it did not. What was read before stays. */
  error: string;
  /** Reads that failed in a row in that scope: what a bounded retry goes by. */
  failures: number;
  load: () => Promise<void>;
}

let started = 0;
let applied = 0;

export const useProjectsStore = create<ProjectsState>((set, get) => ({
  owner: null,
  projects: null,
  error: "",
  failures: 0,
  load: async () => {
    const mine = ++started;
    const owner = foldScopeKey();
    const res = await listProjects();
    if (owner !== foldScopeKey()) return;
    if (!res.error) {
      // A read that a later one overtook still counts until that one brings a list: it may fail.
      if (mine < applied) return;
      applied = mine;
      return set({ owner, projects: res.projects, failures: 0, error: mine === started || get().owner !== owner ? "" : get().error });
    }
    if (mine !== started) return;
    set({
      owner,
      failures: get().owner === owner ? get().failures + 1 : 1,
      projects: get().owner === owner ? get().projects : null,
      error: res.error === "unclear" ? t("pjx.load_failed") : errText(res.error),
    });
  },
}));

const NONE = { projects: null, error: "" };

/** The projects of the member and tenant on screen; null while they are not known. */
export function useProjects(): { projects: Project[] | null; error: string; scope: string } {
  const scope = useSyncExternalStore(subscribeFoldScope, foldScopeKey);
  const { owner, projects, error } = useProjectsStore();
  return { scope, ...(owner === scope ? { projects, error } : NONE) };
}
