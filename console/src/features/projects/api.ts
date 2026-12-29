// The member's projects (ADR 0158), as the Agent's projectx serves them.
import { api, apiJSON } from "../../core/api/client.ts";
import type { ApiError } from "../../core/api/client.ts";

/** What is in a listed repository's folder now. Only "ok" can be launched from. */
export type ProjectRepoState = "ok" | "missing" | "replaced" | "unconfirmed";

export interface ProjectRepo {
  /** The base working copy's folder under ~/repos. */
  folder: string;
  state: ProjectRepoState;
}

export interface Project {
  id: string;
  name: string;
  instructions: string;
  repos: ProjectRepo[];
  /** The save this was read from. An edit and a delete are refused when a later one exists. */
  revision: number;
  createdAt: string;
  updatedAt: string;
}

export interface ProjectDraft {
  name: string;
  instructions: string;
  /** `relink` accepts what is in the folder now for an entry the project already has. */
  repos: { folder: string; relink?: boolean }[];
}

/** Mirrors of projectx.MaxName and MaxInstructions: characters and UTF-8 bytes. */
export const PROJECT_NAME_MAX = 80;
export const PROJECT_INSTRUCTIONS_MAX = 16 * 1024;

export type ProjectError = ApiError & { folder?: string };
type Failed = { error: ProjectError };

export const listProjects = (): Promise<{ projects: Project[]; error?: undefined } | Failed> => api("api/projects");

/** What every write answers: the project's id and the revision stored now (0 after a delete). */
type Written = { id: string; revision: number; error?: undefined } | Failed;

export const createProject = (d: ProjectDraft): Promise<Written> => apiJSON("api/projects/create", "POST", d);

export const updateProject = (p: Project, d: ProjectDraft): Promise<Written> =>
  apiJSON("api/projects/update", "POST", { id: p.id, revision: p.revision, ...d });

export const deleteProject = (p: Project): Promise<Written> =>
  apiJSON("api/projects/delete", "POST", { id: p.id, revision: p.revision });
