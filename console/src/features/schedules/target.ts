// Pure helpers for a schedule's target: which session or conversation a row's "Open target session"
// leads to, whether that target can still run, and why an item that cannot open is disabled. No
// React, no fetch — the section reads the lists and passes them in, so every state is table-testable.
import { t } from "../../lib/i18n/index.ts";
import type { ConversationMeta } from "../../types/chat.ts";
import type { Session } from "../../types/session.ts";
import { sessionOpenable } from "../sessions/sessionOpenable.ts";
import type { ScheduleDTO } from "./read.ts";

/** What a reuse or assistant schedule acts on at its next fire. A new-mode schedule has no target of
 * its own; its menu item looks up the newest run's session when it is used. */
export interface ScheduleTarget {
  /** A session name; for an assistant schedule a conversation slug or id. */
  name: string;
  conv: boolean;
}

export function scheduleTarget(s: ScheduleDTO): ScheduleTarget | null {
  if (s.session_mode === "reuse") {
    const name = s.reuse_session || s.reuse_target;
    return name ? { name, conv: false } : null;
  }
  if (s.session_mode === "assistant") {
    // owner_conv is the conversation's id (the operator stamps it on every schedule it creates);
    // reuse_target, when set, is a slug or an id.
    const name = s.reuse_target || s.owner_conv;
    return name ? { name, conv: true } : null;
  }
  return null;
}

/** The conversation a target names, by id or slug. */
export function findConv(convs: ConversationMeta[] | null, name: string): ConversationMeta | undefined {
  return (convs ?? []).find((c) => c.id === name || c.slug === name);
}

/** What a target is now.
 *  live      — on the session list (or the conversation list)
 *  archived  — on the shelf: the next fire skips it or replaces it
 *  handed    — the conversation moved to another agent; `to` is the successor
 *  retired   — stopped with the Agent's retire mark: an automatic start is refused (session_retired)
 *              until a person starts it, so a schedule's run will not resume it
 *  gone      — neither live nor shelved
 *  unknown   — not enough read yet (a list not loaded, the shelf unreadable, the workspace stopped):
 *              nothing is claimed
 *  none      — the schedule names no target */
export type TargetState =
  | { kind: "live" }
  /** `ofProject`: no run starts a new session in its place (ADR 0158 decision 15). */
  | { kind: "archived"; ofProject?: boolean }
  | { kind: "handed"; to: string }
  | { kind: "retired" }
  | { kind: "gone" }
  | { kind: "unknown" }
  | { kind: "none" };

export interface TargetLists {
  /** The live session list, and whether it has arrived. Before that a missing name is "not loaded". */
  sessions: Session[];
  sessionsLoaded: boolean;
  /** The archived shelf; null = not read, or unreadable. */
  archived: Session[] | null;
  /** Whether the workspace is running. The Agent's retire mark rides only the live session list, so a
   * list kept from before a stop must not be read for it (the mirror that replaces it has no mark). */
  running: boolean;
  /** The member's conversations; null = not loaded (or not trusted, e.g. the workspace is stopped). */
  convs: ConversationMeta[] | null;
}

export function deriveTargetState(target: ScheduleTarget | null, l: TargetLists): TargetState {
  if (!target) return { kind: "none" };
  if (target.conv) {
    if (!l.convs) return { kind: "unknown" };
    return findConv(l.convs, target.name) ? { kind: "live" } : { kind: "gone" };
  }
  if (!l.sessionsLoaded) return { kind: "unknown" };
  const live = l.sessions.find((x) => x.name === target.name);
  if (live) {
    if (live.movedTo) return { kind: "handed", to: live.movedTo };
    // A running session carrying the mark has been started by a person already, whatever the mark
    // says for the moment; only a stopped one is a target that will not wake up. While the workspace
    // is stopped the mark is not trusted either (the list may predate the stop).
    return l.running && live.retired && !live.alive ? { kind: "retired" } : { kind: "live" };
  }
  if (!l.archived) return { kind: "unknown" };
  const shelved = l.archived.find((x) => x.name === target.name);
  if (!shelved) return { kind: "gone" };
  // An Agent from before underProject still names the session's own project.
  return shelved.underProject || shelved.projectId ? { kind: "archived", ofProject: true } : { kind: "archived" };
}

/** Does the state deserve a badge? */
export function isWarnState(st: TargetState): boolean {
  return st.kind === "archived" || st.kind === "handed" || st.kind === "retired" || st.kind === "gone";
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

/** The one-click fix for a pinned target that was handed over: point the schedule at the session the
 * conversation moved to. `to` is that session; `blocked` says why it cannot be offered as a click
 * yet (null = it can).
 *
 * Offered only for a reuse schedule with its own pinned `reuse_target`, and only when the successor
 * is a different name than the one stored (the Control Plane restarts the reuse ledger only when
 * the stored target changes). A managed reuse schedule has no pin to move, and an assistant one
 * names a conversation. The successor has to be on the live list. A schedule that names a model
 * route is refused until the successor runs on that route: the next fire would otherwise fail the
 * route check (reuseRouteMismatch) instead of sending. A schedule that names none accepts a
 * successor of any agent kind. */
export interface RetargetOffer {
  to: string;
  blocked: string | null;
}

export function retargetOffer(s: ScheduleDTO, st: TargetState, sessions: Session[], running: boolean): RetargetOffer | null {
  if (st.kind !== "handed" || s.session_mode !== "reuse" || !s.reuse_target || st.to === s.reuse_target) return null;
  return { to: st.to, blocked: successorBlocked(s, st.to, sessions, running) };
}

/** Why the schedule cannot be pointed at `to` right now (null = it can). Judged again after the member
 * confirms, from the lists as they are then. While the workspace is stopped the session list is the
 * Control Plane's last mirror, which cannot say whether the successor still exists or has moved on. A
 * successor that is itself moving or handed over would be refused by the Agent at the next fire. */
export function successorBlocked(s: ScheduleDTO, to: string, sessions: Session[], running: boolean): string | null {
  if (!running) return t("sched.retarget_stopped");
  // The session the schedule runs on now must still be handed over to `to`: "resume here" in another
  // tab clears its movedTo, and the conversation is back on it.
  const origin = sessions.find((x) => x.name === (s.reuse_session || s.reuse_target));
  if (origin && origin.movedTo !== to) return t("sched.retarget_handover_changed", { name: origin.name });
  const succ = sessions.find((x) => x.name === to);
  if (!succ) return t("sched.retarget_not_live", { name: to });
  if (succ.moving || succ.movedTo) return t("sched.retarget_moved_on", { name: to });
  const wantRoute = (s.route || "").trim();
  const wantConn = (s.route_connection || "").trim();
  if (wantRoute || wantConn) {
    const have = succ.route;
    if (!have || have.route !== wantRoute || (wantConn && !routeConnectionMatches(wantConn, have.connection ?? ""))) {
      return t("sched.retarget_route_differs", { name: to });
    }
  }
  return null;
}

/** Does a session's connection satisfy the schedule's? The same rules as reuseRouteMismatch in
 * control-plane/internal/schedsrv/reuse.go, which decides at the next fire: an AWS-profile connection is stored
 * bound to its identity ("<id>@<region>#<fingerprint>"), so a schedule naming the profile and region,
 * or the profile with an empty region ("<id>@"), matches the session it was bound from; a name with
 * "@" must then match whole, and a bare slot name is compared by slot. */
export function routeConnectionMatches(want: string, session: string): boolean {
  let have = session;
  const hash = have.indexOf("#");
  if (hash >= 0 && !want.includes("#")) {
    have = have.slice(0, hash);
    if (want.endsWith("@")) have = have.split("@")[0] + "@";
  }
  if (want.includes("@")) return want === have;
  return have.split("@")[0] === want;
}

/** What a fire does with a target that is gone. The Control Plane applies missing_target_policy=fail
 * only to a schedule with a fixed (pinned) reuse_target; a managed reuse, which adopted its session
 * on the first run, always starts a new one. */
export function missingPolicy(s: ScheduleDTO): "fail" | "recreate" {
  return s.session_mode === "reuse" && s.reuse_target && s.missing_target_policy === "fail" ? "fail" : "recreate";
}

/** Why a target cannot be opened or run, in words, or null when nothing is wrong. */
export function targetReason(st: TargetState, target: ScheduleTarget | null, policy: "fail" | "recreate"): string | null {
  const name = target?.name ?? "";
  switch (st.kind) {
    case "none":
      return t("sched.target_none");
    case "unknown":
      return t("sched.target_unknown");
    case "archived":
      if (st.ofProject) return t("sched.target_archived_project", { name });
      return t(policy === "fail" ? "sched.target_archived_fail" : "sched.target_archived_recreate", { name });
    case "handed":
      return t("sched.target_handed_hint", { name });
    case "retired":
      return t("sched.target_retired_hint", { name });
    case "gone":
      return t(target?.conv ? "sched.target_conv_gone_hint" : "sched.target_gone_hint", { name });
    default:
      return null;
  }
}

/** Why the row menu's item cannot open the target (null = it can). A session on the list is still
 * only openable when openSessionFromList would route it somewhere — a stopped session with no
 * transcript and no working folder is not, nor any stopped one while the workspace is. */
export function openBlockedReason(
  target: ScheduleTarget | null,
  st: TargetState,
  session: Session | undefined,
  running: boolean,
  policy: "fail" | "recreate",
): string | null {
  // A retired session still opens, as history or a terminal; the mark comes off only when a person
  // then resumes it.
  if (st.kind !== "live" && st.kind !== "handed" && st.kind !== "retired") return targetReason(st, target, policy);
  if (target && !target.conv && !(session && sessionOpenable(session, running))) {
    return t("sched.target_not_openable", { name: target.name });
  }
  return null;
}

/** The newest run by fired time (the API's order is not relied on), whether or not it drove a
 * session: an older run's session is not "the latest run's". */
export function latestRun<R extends { fired_at: string }>(runs: R[]): R | undefined {
  let best: R | undefined;
  for (const r of runs) if (!best || Date.parse(r.fired_at) > Date.parse(best.fired_at)) best = r;
  return best;
}

/** What reading a new-mode schedule's run history came to. */
export type LatestRunInfo =
  | { state: "loading" }
  | { state: "error" }
  | { state: "none" }
  | { state: "nosession" }
  | { state: "session"; session: string };

/** The history out of an api() answer, or null when it is not one: api() RESOLVES an error body
 * (a 503 from a stopped workspace) instead of throwing, and that is not an empty history. */
export function readRuns(res: unknown): { fired_at: string; session?: string }[] | null {
  const body = res as { runs?: unknown; error?: unknown } | null;
  if (!body || typeof body !== "object" || body.error || !Array.isArray(body.runs)) return null;
  return body.runs as { fired_at: string; session?: string }[];
}

export function latestRunInfo(res: unknown): LatestRunInfo {
  const runs = readRuns(res);
  if (!runs) return { state: "error" };
  const r = latestRun(runs);
  if (!r) return { state: "none" };
  return r.session ? { state: "session", session: r.session } : { state: "nosession" };
}

/** Why the "Open target session" item of a new-mode schedule cannot open its latest run's session
 * (null = it can). `st` is the state of that session, once it is known. */
export function latestRunBlockedReason(
  info: LatestRunInfo | undefined,
  st: TargetState,
  session: Session | undefined,
  running: boolean,
): string | null {
  if (!info || info.state === "loading") return t("sched.target_checking");
  switch (info.state) {
    case "error":
      return t("sched.target_history_failed");
    case "none":
      return t("sched.target_none");
    case "nosession":
      return t("sched.target_run_no_session");
    default: {
      const tg = { name: info.session, conv: false };
      if (st.kind === "archived") return t("sched.target_run_archived", { name: info.session });
      return openBlockedReason(tg, st, session, running, "recreate");
    }
  }
}
