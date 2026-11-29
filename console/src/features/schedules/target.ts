// Pure helpers for a schedule's target session: which session a row's "Open target session"
// leads to, and whether that target can still run. No React, no fetch — the section reads the
// session lists and passes them in, so every state is table-testable.
import type { Session } from "../../types/session.ts";
import { t } from "../../lib/i18n/index.ts";
import type { ScheduleDTO } from "./read.ts";

/** An assistant fire records the CONVERSATION slug ("a" + 6 chars) instead of a session name. */
export const CONV_SLUG_RE = /^a[a-z2-7]{6}$/;

export interface ScheduleTarget {
  /** A session name, or a conversation slug when `conv` is set. */
  name: string;
  conv: boolean;
  /** Whether a bad state of this target is badged on the row. Only a reuse / assistant target is
   * the thing the next fire acts on; a new-mode schedule's latest run is just where to look. */
  watched: boolean;
}

/** The target the row menu opens, or null when there is none to name (a new-mode schedule that has
 * not run yet, or an assistant schedule with no conversation recorded). `latestRun` is the session
 * of the newest run, which only a new-mode schedule uses. */
export function scheduleTarget(s: ScheduleDTO, latestRun?: string): ScheduleTarget | null {
  if (s.session_mode === "reuse") {
    const name = s.reuse_session || s.reuse_target;
    return name ? { name, conv: false, watched: true } : null;
  }
  if (s.session_mode === "assistant") {
    const name = s.reuse_target || s.owner_conv;
    return name ? { name, conv: CONV_SLUG_RE.test(name), watched: true } : null;
  }
  if (s.session_mode === "new" && latestRun) return { name: latestRun, conv: CONV_SLUG_RE.test(latestRun), watched: false };
  return null;
}

/** What a target is now.
 *  live      — on the session list (or the conversation list) and nothing to warn about
 *  archived  — on the shelf: a fire skips it or replaces it, per missing_target_policy
 *  handed    — the conversation moved to another agent; `to` is the successor
 *  gone      — neither live nor shelved
 *  unknown   — not enough read yet (a list not loaded, the shelf unreadable on a stopped
 *              workspace): nothing is claimed
 *  none      — the schedule names no target */
export type TargetState =
  | { kind: "live" }
  | { kind: "archived" }
  | { kind: "handed"; to: string }
  | { kind: "gone" }
  | { kind: "unknown" }
  | { kind: "none" };

export interface TargetLists {
  /** The live session list, and whether it has arrived. Before that a missing name is "not loaded". */
  sessions: Session[];
  sessionsLoaded: boolean;
  /** The archived shelf; null = not read, or unreadable. */
  archived: Session[] | null;
  /** Conversation slugs the member has; null = not loaded. */
  convSlugs: string[] | null;
}

export function deriveTargetState(target: ScheduleTarget | null, l: TargetLists): TargetState {
  if (!target) return { kind: "none" };
  if (target.conv) {
    if (!l.convSlugs) return { kind: "unknown" };
    return l.convSlugs.includes(target.name) ? { kind: "live" } : { kind: "gone" };
  }
  if (!l.sessionsLoaded) return { kind: "unknown" };
  const live = l.sessions.find((x) => x.name === target.name);
  if (live) return live.movedTo ? { kind: "handed", to: live.movedTo } : { kind: "live" };
  if (!l.archived) return { kind: "unknown" };
  return l.archived.some((x) => x.name === target.name) ? { kind: "archived" } : { kind: "gone" };
}

/** Does the state deserve a badge? */
export function isWarnState(st: TargetState): boolean {
  return st.kind === "archived" || st.kind === "handed" || st.kind === "gone";
}

/** The session names the shelf has to be asked about: the targets that are not on the live list.
 * Nothing before the list has arrived, and no conversation (they are not on the shelf). */
export function targetsToShelve(targets: (ScheduleTarget | null)[], sessions: Session[], sessionsLoaded: boolean): string[] {
  if (!sessionsLoaded) return [];
  const live = new Set(sessions.map((x) => x.name));
  const out = new Set<string>();
  for (const tg of targets) if (tg && !tg.conv && !live.has(tg.name)) out.add(tg.name);
  return [...out];
}

/** Why a target cannot be opened or run, in words, or null when nothing is wrong. `policy` is the
 * schedule's missing_target_policy: it decides what a fire does with an archived target (the
 * Control Plane's default is recreate). */
export function targetReason(st: TargetState, target: ScheduleTarget | null, policy: string | undefined): string | null {
  const name = target?.name ?? "";
  switch (st.kind) {
    case "none":
      return t("sched.target_none");
    case "unknown":
      return t("sched.target_unknown");
    case "archived":
      if (target && !target.watched) return t("sched.target_run_archived", { name });
      return t(policy === "fail" ? "sched.target_archived_fail" : "sched.target_archived_recreate", { name });
    case "handed":
      return t("sched.target_handed_hint", { name });
    case "gone":
      return t("sched.target_gone_hint", { name });
    default:
      return null;
  }
}
