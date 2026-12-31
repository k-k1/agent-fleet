// The projects as last read, for what shows a project outside its dialog: the project's pane and
// its tab. They belong to one member in one tenant, so a list read for another counts as none.
import { create } from "zustand";
import { errText, getTenant, getUser } from "../../core/api/client.ts";
import { t } from "../../lib/i18n/index.ts";
import { listProjects } from "./api.ts";
import type { Project } from "./api.ts";

/** The workspace requests go to: a project of one must not be shown, or written, in another. */
export const workspaceKey = () => getTenant() + "\n" + getUser();

interface ProjectsState {
  owner: string;
  projects: Project[] | null;
  /** Why the last read failed, "" when it did not. What was read before stays. */
  error: string;
  put: (projects: Project[]) => void;
  load: () => Promise<void>;
}

let reads = 0;

export const useProjectsStore = create<ProjectsState>((set, get) => ({
  owner: "",
  projects: null,
  error: "",
  put: (projects) => {
    reads++; // a read still under way is older than this list
    set({ owner: workspaceKey(), projects, error: "" });
  },
  load: async () => {
    const mine = ++reads;
    const owner = workspaceKey();
    const res = await listProjects();
    if (mine !== reads || owner !== workspaceKey()) return;
    if (!res.error) return set({ owner, projects: res.projects, error: "" });
    set({
      owner,
      projects: get().owner === owner ? get().projects : null,
      error: res.error === "unclear" ? t("pjx.load_failed") : errText(res.error),
    });
  },
}));

/** The projects of the workspace on screen, null while they are not known. */
export const currentProjects = (s: Pick<ProjectsState, "owner" | "projects">): Project[] | null =>
  s.owner === workspaceKey() ? s.projects : null;
