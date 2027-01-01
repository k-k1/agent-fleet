// What "Archive finished sessions…" of a schedule lists and may send (#7634): pure functions. The
// Agent judges every named session again (POST /sessions/archive-stopped), but it knows nothing of
// runs or of reuse targets, so those two rules are decided here alone.
import type { Session } from "../../types/session.ts";
import { needsMember } from "../active/active.ts";
import { ARCHIVE_BATCH, skipReason, type ArchiveSkipReason } from "../active/archiveStopped.ts";
import { waitsForMember } from "../autorun/runs.ts";
import type { ScheduleDTO } from "./read.ts";
import type { ScheduledRun } from "./scheduledSessions.ts";
import { scheduleTarget } from "./target.ts";

/** How many finished runs "Archive all but the latest…" keeps. */
export const KEEP_LATEST = 5;

/** What of a whole run is still going: its root and everything it started, hidden or not. */
const going = (members: Session[]): "run_live" | "run_waits" | "" =>
  members.some((s) => s.alive) ? "run_live" : members.some((s) => waitsForMember(s) || needsMember(s)) ? "run_waits" : "";

const membersOf = (r: ScheduledRun) => [r.root, ...r.children];

/** The root names an archive covers. `shown` is the view's runs, newest first; `all` every run.
 *  With nothing to keep, every run the view lists as finished, so that one held by a hidden session
 *  is still named with its reason. With `keep`, only runs that are over as a whole are counted: one
 *  that still goes must not take a kept place. */
export function finishedRoots(shown: ScheduledRun[], all: ScheduledRun[], keep = 0): string[] {
  const byRoot = new Map(all.map((r) => [r.root.name, r]));
  const listed = shown.filter((r) => !r.live);
  const counted = keep ? listed.filter((r) => !going(membersOf(byRoot.get(r.root.name) ?? r))).slice(keep) : listed;
  return counted.map((r) => r.root.name);
}

/** The sessions the schedules are set to send their next run to: archived, those runs are skipped. */
export function reusedSessions(schedules: ScheduleDTO[]): Set<string> {
  const out = new Set<string>();
  for (const s of schedules) {
    const t = scheduleTarget(s);
    if (t && !t.conv) out.add(t.name);
  }
  return out;
}

export type FinishedSkipReason = ArchiveSkipReason | "reused" | "run_live" | "run_waits" | "run_blocked" | "run_too_large" | "run_kept" | "run_changed" | "no_schedules";

export interface FinishedPlan {
  /** The eligible sessions by run: a run is never split over two requests. */
  runs: { root: string; sessions: Session[] }[];
  eligible: Session[];
  skipped: { session: Session; reason: FinishedSkipReason }[];
}

/** `shown` is what the view lists (narrowed by the working set) and decides which sessions are
 *  counted; `all` is every run, and decides what holds a run. A run is archived or left as one: a
 *  session of it that runs, waits or cannot be archived keeps all of it, since a run whose root is
 *  gone drops the rest from the view. The one exception is a reused root, which stays while what it
 *  started goes. */
export function planArchiveFinished(
  roots: ReadonlySet<string>,
  shown: ScheduledRun[],
  all: ScheduledRun[],
  reused: ReadonlySet<string>,
): FinishedPlan {
  const plan: FinishedPlan = { runs: [], eligible: [], skipped: [] };
  const byRoot = new Map(all.map((r) => [r.root.name, r]));
  for (const run of shown) {
    if (!roots.has(run.root.name)) continue;
    const whole = byRoot.get(run.root.name) ?? run;
    const members = membersOf(whole);
    const blocked = members.some((s) => !!skipReason(s) || (s !== whole.root && reused.has(s.name)));
    const held: FinishedSkipReason | "" = going(members) || (blocked ? "run_blocked" : "");
    const eligible: Session[] = [];
    for (const s of [...(run.rootShown ? [run.root] : []), ...run.children]) {
      // A session's own reason names more than its run's does.
      const reason = skipReason(s) || (reused.has(s.name) ? "reused" : "") || held;
      if (reason) plan.skipped.push({ session: s, reason });
      else eligible.push(s);
    }
    if (!eligible.length) continue;
    // Over one request's bound a run would go in two, and the second could send the root after the
    // first left something behind.
    if (eligible.length > ARCHIVE_BATCH) {
      plan.skipped.push(...eligible.map((session) => ({ session, reason: "run_too_large" as const })));
      continue;
    }
    eligible.reverse();
    plan.runs.push({ root: run.root.name, sessions: eligible });
    plan.eligible.push(...eligible);
  }
  return plan;
}

/** `plan` without the runs outside `allowed`: since the count was made they came to be among the
 *  newest finished runs, which are to be kept. */
export function keepNewest(plan: FinishedPlan, allowed: ReadonlySet<string>): FinishedPlan {
  const runs = plan.runs.filter((r) => allowed.has(r.root));
  if (runs.length === plan.runs.length) return plan;
  const held = plan.runs.filter((r) => !allowed.has(r.root)).flatMap((r) => r.sessions);
  return {
    runs,
    eligible: runs.flatMap((r) => r.sessions),
    skipped: [...plan.skipped, ...held.map((session) => ({ session, reason: "run_kept" as const }))],
  };
}
