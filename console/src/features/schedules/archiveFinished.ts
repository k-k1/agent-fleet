// What "Archive finished sessions…" of a schedule lists and may send (#7634): pure functions. The
// Agent judges every named session again (POST /sessions/archive-stopped), but it knows nothing of
// runs or of reuse targets, so those two rules are decided here alone.
import type { Session } from "../../types/session.ts";
import { needsMember } from "../active/active.ts";
import { skipReason, type ArchiveSkipReason } from "../active/archiveStopped.ts";
import { waitsForMember } from "../autorun/runs.ts";
import type { ScheduleDTO } from "./read.ts";
import type { ScheduledRun } from "./scheduledSessions.ts";
import { scheduleTarget } from "./target.ts";

/** How many finished runs "Archive all but the latest…" keeps. */
export const KEEP_LATEST = 5;

/** The root names of the runs an archive covers: the finished ones of `runs` (newest first, as
 *  built) past the `keep` newest. */
export const finishedRoots = (runs: ScheduledRun[], keep = 0): string[] =>
  runs.filter((r) => !r.live).slice(keep).map((r) => r.root.name);

/** The sessions the schedules are set to send their next run to: archived, those runs are skipped. */
export function reusedSessions(schedules: ScheduleDTO[]): Set<string> {
  const out = new Set<string>();
  for (const s of schedules) {
    const t = scheduleTarget(s);
    if (t && !t.conv) out.add(t.name);
  }
  return out;
}

export type FinishedSkipReason = ArchiveSkipReason | "reused" | "run_live" | "run_waits";

export interface FinishedPlan {
  eligible: Session[];
  skipped: { session: Session; reason: FinishedSkipReason }[];
}

/** `shown` is what the view lists (narrowed by the working set) and decides which sessions are
 *  counted; `all` is every run, and decides whether a run is over: a session the set hides that
 *  still runs or waits keeps its run whole. */
export function planArchiveFinished(
  roots: ReadonlySet<string>,
  shown: ScheduledRun[],
  all: ScheduledRun[],
  reused: ReadonlySet<string>,
): FinishedPlan {
  const plan: FinishedPlan = { eligible: [], skipped: [] };
  const byRoot = new Map(all.map((r) => [r.root.name, r]));
  for (const run of shown) {
    if (!roots.has(run.root.name)) continue;
    const whole = byRoot.get(run.root.name) ?? run;
    const members = [whole.root, ...whole.children];
    const held: FinishedSkipReason | "" = members.some((s) => s.alive)
      ? "run_live"
      : members.some((s) => waitsForMember(s) || needsMember(s)) ? "run_waits" : "";
    for (const s of [...(run.rootShown ? [run.root] : []), ...run.children]) {
      const own = skipReason(s);
      // A session's own reason names more than its run's does.
      const reason = own === "live" || own === "needs_member" ? own : held || own || (reused.has(s.name) ? "reused" : "");
      if (reason) plan.skipped.push({ session: s, reason });
      else plan.eligible.push(s);
    }
  }
  return plan;
}
