// Which sessions a project's pane shows, and under which heading. Pure, over the session list.
import { needsAttention, stateInfo } from "../../lib/sessionview.ts";
import { compareText } from "../../lib/intl.ts";
import type { Session } from "../../types/session.ts";

/** The headings, in the order they are drawn. They follow the chip each session has everywhere
 *  else. None of them says "finished": nothing records that (ADR 0158 decision 12). */
export const PROJECT_GROUPS = ["attention", "working", "limited", "idle", "stopped"] as const;
export type ProjectGroup = (typeof PROJECT_GROUPS)[number];

export function projectGroup(s: Session): ProjectGroup {
  if (needsAttention(s)) return "attention";
  if (!s.alive) return "stopped";
  const cls = stateInfo(s).cls.split(" ");
  if (cls.includes("limited")) return "limited";
  return cls.includes("working") || cls.includes("bg") ? "working" : "idle";
}

export interface ProjectMembers {
  coordinator: Session | null;
  /** The other sessions, newest first; only headings that have some. */
  groups: { group: ProjectGroup; sessions: Session[] }[];
}

export function projectMembers(sessions: Session[], projectId: string): ProjectMembers {
  const all = sessions.filter((s) => s.projectId === projectId);
  const coordinator = all.find((s) => s.coordinator) ?? null;
  const rest = all.filter((s) => s !== coordinator).sort((a, b) => compareText(b.createdAt || "", a.createdAt || ""));
  return {
    coordinator,
    groups: PROJECT_GROUPS.map((group) => ({ group, sessions: rest.filter((s) => projectGroup(s) === group) })).filter((g) => g.sessions.length > 0),
  };
}
