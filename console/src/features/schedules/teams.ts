// Pure readers for the Teams permission of a schedule and the posting result of its runs. The wire
// shapes are teamsPermissionOut (control-plane/teams_permission.go), teamsRunResultDTO (internal/schedsrv/schedule.go) and
// destination (workspace/agent/internal/teamsx/run.go).
import type { MsgKey } from "../../lib/i18n/index.ts";

export interface TeamsPermission {
  account: string;
  teamId: string;
  channelId: string;
  team: string;
  channel: string;
  rootId: string;
  postsPerRun: number;
  runSeconds: number;
  endsAt: string;
  suspended: string;
  expired: boolean;
}

/** The member's own chat as a destination (store.TeamsSelfTeam and TeamsSelfChannel). It has no names. */
export const TEAMS_SELF = { team: "self", channel: "48:notes", message: "" };
export const isTeamsSelf = (channelId: string): boolean => channelId === TEAMS_SELF.channel;

export interface TeamsPermissionInfo {
  permission: TeamsPermission | null;
  /** Why none can be given now: "teams_unattended_off", "teams_schedule_unfit", or "". */
  unavailable: string;
  /** The member's own chat can be chosen; it has a tenant setting of its own. */
  selfAvailable: boolean;
  runsPerWeek: number;
  maxPostsPerRun: number;
  maxHours: number;
  maxDays: number;
}

export interface TeamsDestination {
  accountId: string;
  account: string;
  teamId: string;
  channelId: string;
  rootId: string;
  team: string;
  channel: string;
  shared: boolean;
  rootFrom: string;
  rootSubject: string;
  rootText: string;
}

/** What a permission is given for: exactly the destination the member was shown. */
export interface TeamsPermissionInput {
  generation: number;
  account_id: string;
  team_id: string;
  channel_id: string;
  root_id: string;
  posts_per_run: number;
  run_seconds: number;
  days: number;
}

export interface TeamsRunResult {
  state: string;
  reason?: string;
  posted?: number;
  unknown?: number;
  failed?: number;
}

const obj = (v: unknown): Record<string, unknown> | null => (v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : null);
const str = (v: unknown): string => (typeof v === "string" ? v : "");
const num = (v: unknown): number => (typeof v === "number" && Number.isFinite(v) ? v : 0);

/** Whether the answer comes from a Control Plane without the feature: no such route, or no JSON. Any
 *  other answer that cannot be read is a failure, and a permission may well exist. */
export function teamsUnsupported(res: unknown): boolean {
  const o = obj(res);
  if (!o) return false;
  const code = obj(o.error)?.code;
  return o.error ? code === "http_404" || code === "http_405" : num(o.max_posts_per_run) < 1;
}

/** null for an error, and for a Control Plane that does not know the feature. */
export function readTeamsPermission(res: unknown): TeamsPermissionInfo | null {
  const o = obj(res);
  if (!o || o.error || num(o.max_posts_per_run) < 1) return null;
  const p = obj(o.permission);
  return {
    permission: p && {
      account: str(p.account),
      teamId: str(p.team_id),
      channelId: str(p.channel_id),
      team: str(p.team),
      channel: str(p.channel),
      rootId: str(p.root_id),
      postsPerRun: num(p.posts_per_run),
      runSeconds: num(p.run_seconds),
      endsAt: str(p.ends_at),
      suspended: str(p.suspended),
      expired: p.expired === true,
    },
    unavailable: str(o.unavailable),
    selfAvailable: o.self_available === true,
    runsPerWeek: num(o.runs_per_week),
    maxPostsPerRun: num(o.max_posts_per_run),
    maxHours: Math.max(1, Math.floor(num(o.max_run_seconds) / 3600)),
    maxDays: num(o.max_days),
  };
}

export function readTeamsDestination(res: unknown): TeamsDestination | null {
  const o = obj(res);
  if (!o || o.error || !str(o.accountId) || !str(o.teamId) || !str(o.channelId)) return null;
  return {
    accountId: str(o.accountId),
    account: str(o.account),
    teamId: str(o.teamId),
    channelId: str(o.channelId),
    rootId: str(o.rootId),
    team: str(o.team),
    channel: str(o.channel),
    shared: o.shared === true,
    rootFrom: str(o.rootFrom),
    rootSubject: str(o.rootSubject),
    rootText: str(o.rootText),
  };
}

const SUSPENDED: Record<string, MsgKey> = {
  edited: "sched.teams_suspended_edited",
  no_access: "sched.teams_suspended_no_access",
  gone: "sched.teams_suspended_gone",
  unknown: "sched.teams_suspended_unknown",
  restored: "sched.teams_suspended_restored",
};

/** The sentence for why a permission is suspended; a reason this build does not know gets the plain one. */
export function teamsSuspendedKey(reason: string): MsgKey {
  return Object.hasOwn(SUSPENDED, reason) ? SUSPENDED[reason]! : "sched.teams_suspended";
}

const STATE: Record<string, { key: MsgKey; tone: "ok" | "warn" | "danger" | "muted" }> = {
  running: { key: "sched.teams_run_running", tone: "muted" },
  posted: { key: "sched.teams_run_posted", tone: "ok" },
  unknown: { key: "sched.teams_run_unknown", tone: "warn" },
  failed: { key: "sched.teams_run_failed", tone: "danger" },
  nothing: { key: "sched.teams_run_nothing", tone: "muted" },
};

const REASON: Record<string, MsgKey> = {
  no_post: "sched.teams_why_no_post",
  no_permission: "sched.teams_why_stopped",
  stopped: "sched.teams_why_stopped",
  suspended: "sched.teams_why_suspended",
  expired: "sched.teams_why_expired",
  switched_off: "sched.teams_why_switched_off",
  account: "sched.teams_why_account",
  disconnected: "sched.teams_why_account",
  run_closed: "sched.teams_why_time_up",
  time_up: "sched.teams_why_time_up",
  destination: "sched.teams_why_destination",
  count: "sched.teams_why_count",
  paused: "sched.teams_why_paused",
  not_started: "sched.teams_why_not_started",
};

/** The sentence for why a run did not post, or null for a reason this build does not know. */
export function teamsReasonKey(reason: unknown): MsgKey | null {
  return typeof reason === "string" && Object.hasOwn(REASON, reason) ? REASON[reason]! : null;
}

/** What the history shows for the posting of one run, or null when it could not post. A failed post
 *  stays visible beside one that arrived. */
export function teamsRunLine(r: TeamsRunResult | undefined): { key: MsgKey; tone: string; why: MsgKey | null } | null {
  if (!r || !Object.hasOwn(STATE, r.state)) return null;
  const partly = r.state === "posted" && (r.failed ?? 0) > 0;
  const s = partly ? ({ key: "sched.teams_run_partly", tone: "warn" } as const) : STATE[r.state]!;
  return { ...s, why: r.state === "failed" || (r.failed ?? 0) > 0 ? teamsReasonKey(r.reason) : null };
}
