// The member's projects (ADR 0158), as the Agent's projectx serves them.
import { api, apiJSONStatus } from "../../core/api/client.ts";
import type { ApiError } from "../../core/api/client.ts";

/** What is in a listed repository's folder now. Only "ok" can be launched from. */
export type ProjectRepoState = "ok" | "missing" | "replaced" | "unconfirmed";

export interface ProjectRepo {
  /** The base working copy's folder under ~/repos. */
  folder: string;
  state: ProjectRepoState;
}

/** The project's last pause (ADR 0158 decision 15). */
export interface ProjectPause {
  at: string;
  /** When it ended, "" while the project is paused. */
  lifted: string;
  /** Some of the sessions may still run. */
  stopping: boolean;
  /** The sessions it stopped, by name. They can be archived or deleted since. */
  stopped: string[];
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
  pause?: ProjectPause;
  /** Repository sessions may merge (the member's own switch). */
  sessionsMayMerge?: boolean;
}

export interface ProjectDraft {
  name: string;
  instructions: string;
  /** `relink` accepts what is in the folder now for an entry the project already has. */
  repos: { folder: string; relink?: boolean }[];
  sessionsMayMerge?: boolean;
}

/** Mirrors of projectx.MaxName and MaxInstructions: characters and UTF-8 bytes. */
export const PROJECT_NAME_MAX = 80;
export const PROJECT_INSTRUCTIONS_MAX = 16 * 1024;

export type ProjectError = ApiError & { folder?: string };
type Failed = { error: ProjectError };

/** The list, or what went wrong. A sign-in page served with a 200 resolves as {}, which is no list. */
export const listProjects = async (): Promise<{ projects: Project[]; error?: undefined } | Failed | { error: "unclear" }> => {
  const res = await api("api/projects").catch(() => null);
  if (res?.error) return res;
  return Array.isArray(res?.projects) ? res : { error: "unclear" };
};

/** What every write answers: the project's id and the revision stored now (0 after a delete). */
type Written = { id: string; revision: number; error?: undefined } | Failed | { error: "unclear" };

/** "unclear" is every answer that leaves open whether the write happened: a gateway's error, a page
 *  that is not the Agent's, no answer at all. Only the Agent's own refusal says that it did not. */
const post = async <T,>(path: string, body: unknown, ok: (r: Partial<T>) => boolean): Promise<(T & { error?: undefined }) | Failed | { error: "unclear" }> => {
  const { status, res } = await apiJSONStatus(path, "POST", body).catch(() => ({ status: 0, res: null }));
  const r = res as (Partial<T> & { error?: ProjectError }) | null;
  if (r?.error) {
    const refused = (status >= 400 && status < 500) || r.error.code === "projects_busy";
    return refused ? { error: r.error } : { error: "unclear" };
  }
  return r && ok(r) ? (r as T & { error?: undefined }) : { error: "unclear" };
};

const write = (path: string, body: unknown): Promise<Written> =>
  post<{ id: string; revision: number }>(path, body, (r) => typeof r.id === "string" && typeof r.revision === "number");

/** Sends a session's stored first prompt: once its files are uploaded, or `again` on the member's
 *  word. `mayDuplicate`: they accept a second copy, without which only one that failed is sent again.
 *  `replaces`: the coordinator they agree to replace, when it is not the one of the launch. */
export const deliverProjectPrompt = (session: string, prompt: string, opts: { files?: string[]; again?: boolean; mayDuplicate?: boolean; replaces?: string }) =>
  post<{ session: string; state: string; mayDuplicate?: boolean; held?: boolean }>(
    "api/projects/deliver",
    { session, prompt, ...opts },
    (r) => r.session === session && typeof r.state === "string",
  );

export const createProject = (d: ProjectDraft): Promise<Written> => write("api/projects/create", d);

export const updateProject = (p: Project, d: ProjectDraft): Promise<Written> =>
  write("api/projects/update", { id: p.id, revision: p.revision, ...d });

export const deleteProject = (p: Project): Promise<Written> =>
  write("api/projects/delete", { id: p.id, revision: p.revision });

export const isPaused = (p: Project | undefined): boolean => !!p?.pause && !p.pause.lifted;

export const pauseProject = (id: string): Promise<Written> => write("api/projects/pause", { id });
export const liftProject = (id: string): Promise<Written> => write("api/projects/lift", { id });

/** Lets go what a pause that has ended still holds back for one session, and starts it for that. */
/** Starts a coordinator's conversation over, or with `check` asks whether it could be now. The Agent
 *  decides, per kind: `outcome` is "ready", "done", "refused" (with `reason`), "unconfirmed" or
 *  "unsupported". `queued` messages wait, and go to the new conversation. */
export interface HandoverNote {
  state: "none" | "writing" | "ready" | "failed";
  text?: string;
  stale?: boolean;
  reason?: string;
}

export const resetConversation = (
  session: string,
  check: boolean,
  extra: { conversation?: string; note?: string; write?: boolean } = {},
) =>
  post<{ session: string; outcome: string; reason?: string; queued?: number; conversation?: string; handoverNote?: HandoverNote }>(
    "api/projects/reset-conversation",
    { session, check, ...extra },
    (r) => r.session === session && typeof r.outcome === "string",
  );

export const takeUpHeld = (session: string) => post<{ session: string }>("api/projects/take-up", { session }, (r) => r.session === session);
