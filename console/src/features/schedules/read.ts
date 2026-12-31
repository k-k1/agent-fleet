// Pure, DOM-free helpers for the schedules rail section (docs/log/38 P5). Split out from
// the component so the formatting + status classification is unit-testable (the codebase
// tests pure logic, not React rendering — see notifications/read.test.ts). The section
// component owns fetch/poll/state; everything here is a plain function over the DTO.
import type { TeamsRunResult } from "./teams.ts";
import { t, type MsgKey } from "../../lib/i18n/index.ts";
import { fmtDateTime, hasExplicitFormat, zonedDayKey } from "../../lib/intl.ts";

// Wire shape returned by GET /api/schedules — mirrors the CP schedule DTO (internal/schedsrv/schedule.go).
// The list response already carries every field below; the detail/edit modal (P5.2) reads
// the reuse/rotation/target fields for its read-only section and patches the editable ones.
export interface ScheduleDTO {
  id: string;
  spec_kind: "cron" | "interval" | "once" | string;
  spec: string;
  spec_label?: string;
  tz?: string;
  wake_policy?: string;
  session_mode?: "new" | "reuse" | string;
  reuse_target?: string;
  agent_kind?: string;
  model?: string;
  /** The explicit model route the fire's sessions run on (ADR 0128), and its connection. */
  route?: string;
  route_connection?: string;
  repo?: string;
  worktree?: string;
  new_branch?: boolean;
  prompt?: string;
  overlap_policy?: string;
  rotation?: string;
  missing_target_policy?: string;
  reuse_session?: string;
  reuse_run_count?: number;
  owner_conv?: string;
  // Completion-report opt-in: true = the fire's session reports back to the owner
  // (operator/assistant) conversation. Default false = fire silently.
  report?: boolean;
  // Stop-after-run opt-in (docs/log/85): true = the fire's session stops itself once it has
  // finished the prompt (after any report it owes). Default false = it stays running.
  stop_after_run?: boolean;
  // Where the result goes when report is on (#1560): any of DELIVERY_TARGETS. The CP always
  // answers with the resolved list; an older CP omits it, which means the operator alone.
  deliver_to?: string[];
  // The silent sentinel: a run whose final answer is exactly [SILENT] delivers nothing.
  silent?: boolean;
  /** "Also show in the Sessions view": the worktree children this schedule's runs start are listed
   * in the repository tree and the Sessions list too. Absent / false = the Schedules view only. */
  show_in_sessions?: boolean;
  // The gate (ADR 0021 addendum 2026-11-10): absent = clock-only. fired_at / last_eval_at /
  // last_verdict are output only; the CP ignores them on a patch.
  gate?: ScheduleGate;
  enabled: boolean;
  /** A session wrote this schedule (or changed what the member approved): it does not run until the
   * member approves it (#4631). */
  approval_pending?: boolean;
  /** The version of the row; approve and an edit send back the one the member looked at (#4834, #5492). */
  generation?: number;
  next_run?: string;
  next_run_local?: string;
  last_run?: string;
  last_status?: string;
  created_at?: string;
  updated_at?: string;
  // Set by run-now/create when the CP scheduler goroutine is disabled on this deployment —
  // the schedule is stored but will never fire until an operator enables it. Relayed to the
  // user as a warning toast.
  warning?: string;
}

/** The CP refused a write because the schedule moved on from the version it was made from. */
export function isScheduleChanged(res: unknown): boolean {
  const err = (res as { error?: { code?: unknown } } | null)?.error;
  return !!err && typeof err === "object" && err.code === "schedule_changed";
}

// Mirrors the CP scheduleGateDTO (control-plane/internal/schedsrv/gate.go). `kind` is the only required
// member; an unknown kind or verdict is carried as a plain string, never assumed to be known.
export interface ScheduleGate {
  kind: "work_items" | "none" | string;
  query_id?: string;
  fingerprint?: "keys" | "keys+updated" | string;
  max_fires_per_day?: number;
  min_fire_gap_s?: number;
  fired_at?: string;
  last_eval_at?: string;
  last_verdict?: string;
}

// The subset the detail/edit modal patches — the structured fields that need no NL->spec
// translation. Sent to PATCH /api/schedules/{id}; omitted keys are left unchanged (the CP
// schedulePatch treats a missing field as "no change"), so the modal only sends what the
// user actually edited (and never resets next_run by re-submitting an unchanged spec).
export interface ScheduleEditable {
  spec_kind?: string;
  spec?: string;
  tz?: string;
  spec_label?: string;
  prompt?: string;
  wake_policy?: string;
  agent_kind?: string;
  model?: string;
  route?: string;
  route_connection?: string;
  report?: boolean;
  stop_after_run?: boolean;
  /** The pinned session a reuse schedule sends to. Only the retarget action sends it; the CP starts
   * the new target's reuse ledger afresh. */
  reuse_target?: string;
  deliver_to?: string[];
  silent?: boolean;
  /** "Also show in the Sessions view": the worktree children this schedule's runs start are listed
   * in the repository tree and the Sessions list too. Absent / false = the Schedules view only. */
  show_in_sessions?: boolean;
  // Always the whole gate when present: the CP rebuilds the stored spec from it, so a partial
  // object would silently reset the omitted caps to their defaults. kind "none" removes it.
  gate?: Pick<ScheduleGate, "kind" | "query_id" | "fingerprint" | "max_fires_per_day" | "min_fire_gap_s">;
}

// The delivery targets a schedule may name, in the CP's canonical order. A Discord or Slack
// target posts only through the member's own connection, and only while it is bound to them.
export const DELIVERY_TARGETS = ["operator", "notifications", "discord", "slack"] as const;

/** The schedule's targets, with an absent list read as the operator alone (an older CP). */
export function scheduleTargets(s: ScheduleDTO): string[] {
  return s.deliver_to && s.deliver_to.length > 0 ? s.deliver_to : ["operator"];
}

/** The targets in canonical order, so a re-ordered choice does not read as an edit. */
export function canonicalTargets(list: string[]): string[] {
  return DELIVERY_TARGETS.filter((t) => list.includes(t));
}

// One row from GET /api/schedules/{id}/runs.
export interface ScheduleRun {
  fired_at: string;
  status: string;
  detail?: string;
  // The session this fire drove (created for session_mode=new, the reuse target for
  // session_mode=reuse) — the history can open it. Empty for soft skips that ran nothing.
  session?: string;
  // How the fire was initiated: "manual" (a run-now) or "scheduled" (an automatic fire).
  trigger?: string;
  // What came of posting to Teams without a card, for a run that was allowed to.
  teams?: TeamsRunResult;
}

// --- List payload classification -------------------------------------------------
// api() RESOLVES a CP error as { error } instead of throwing, so "not an array" is the
// normal shape of a 401 / 5xx here. Reading that as an empty list is how a failed fetch
// turned into "no scheduled runs yet" — the one message that makes a user believe the
// schedule they just created is gone. Callers keep the rows they already have and show
// the failure instead.
export interface ScheduleListResult {
  /** Rows to adopt, or null when nothing could be read (keep the previous ones). */
  items: ScheduleDTO[] | null;
  /** The CP's error payload when there is one, for the caller to run through errText.
   * null when the payload was neither a list nor an {error} (an old CP / a proxy page)
   * — still a failure, just without a reason to quote. Rendering stays the caller's job
   * so this module keeps its no-DOM, no-api-client contract. */
  error: { code?: string; message?: string } | string | null;
}

export function readScheduleList(res: unknown): ScheduleListResult {
  if (Array.isArray(res)) return { items: res as ScheduleDTO[], error: null };
  const err = (res as { error?: { code?: string; message?: string } | string } | null | undefined)?.error;
  return { items: null, error: err ?? null };
}

// A run/last_status token maps to one of four tones so the dot + label read consistently
// with the rest of the console (--ok / --warn / --err / --muted). The scheduler emits:
// "fired"/"fired_noop" (success), "skipped_*" (a soft skip), "error:*" (a hard failure),
// and "" (never run yet).
export type StatusTone = "ok" | "warn" | "danger" | "muted";

export function statusTone(status?: string): StatusTone {
  const s = (status || "").trim();
  if (s === "") return "muted";
  if (s.startsWith("error")) return "danger";
  if (s.startsWith("skipped")) return "warn";
  if (s.startsWith("fired")) return "ok";
  return "muted";
}

/** One key per schedule whose latest run failed, carrying that run, so the next failure of the
 * same schedule is a new key. The activity bar's failed mark is built from these. */
export function failedScheduleKeys(items: ScheduleDTO[]): string[] {
  return items.filter((s) => statusTone(s.last_status) === "danger").map((s) => `${s.id}@${s.last_run || ""}`);
}

// The codicon for a status tone (matches the tone semantics used across the console).
export function statusIcon(status?: string): string {
  switch (statusTone(status)) {
    case "ok":
      return "pass-filled";
    case "danger":
      return "error";
    case "warn":
      return "circle-slash";
    default:
      return "circle-outline";
  }
}

// The i18n key for a run's outcome, keyed off the same four tones as the status dot so
// history reads "succeeded / failed / skipped / not run" instead of the raw token (which
// stays in the row tooltip). Pure so it is unit-tested alongside statusTone.
export function runStatusLabelKey(status?: string): MsgKey {
  // A run that answered with the silent sentinel succeeded and delivered nothing (#1560).
  if ((status || "").trim() === "fired_silent") return "sched.status_silent";
  // The gate could not be checked (control plane: internal/schedsrv/gate.go). Nothing ran, and the cause
  // is the gate's, not the session's, so it does not read as a plain "Failed".
  if ((status || "").trim().startsWith("error:gate:")) return "sched.status_gate_fail";
  // Skipped because the pinned target is on the archive shelf, not deleted: the history says so.
  if ((status || "").trim() === "skipped_target_archived") return "sched.status_skip_archived";
  if ((status || "").trim() === "skipped_project_paused") return "sched.status_skip_paused";
  switch (statusTone(status)) {
    case "ok":
      return "sched.status_ok";
    case "danger":
      return "sched.status_fail";
    case "warn":
      return "sched.status_skip";
    default:
      return "sched.status_pending";
  }
}

// A run is "manual" when it was triggered by run-now; anything else is an automatic
// scheduled fire. The CP stamps trigger="manual"/"scheduled"; an older row with no
// trigger reads as scheduled (the pre-existing behavior before run-now was tagged).
export function isManualRun(trigger?: string): boolean {
  return trigger === "manual";
}

// A schedule is "paused" when it is disabled; the enabled flag is the single source of
// truth (a paused row also has an empty next_run, but enabled is what the toggle flips).
export function isPaused(s: ScheduleDTO): boolean {
  return !s.enabled;
}

// Human label for a schedule. Prefer the operator's original natural-language label
// (spec_label, e.g. "review every morning at 9"); fall back to a terse spec summary so a row is
// never blank.
export function scheduleTitle(s: ScheduleDTO): string {
  const label = (s.spec_label || "").trim();
  if (label) return label;
  return specSummary(s);
}

// A terse, human-readable summary of the raw spec — used when there is no spec_label and
// for the row's secondary line. interval seconds are rendered as a compact duration.
export function specSummary(s: ScheduleDTO): string {
  switch (s.spec_kind) {
    case "cron":
      return s.spec;
    case "interval":
      // The "every N" phrasing is locale-dependent, so it comes from the catalogue (t() is
      // callable outside React too).
      return t("sched.every", { interval: formatInterval(s.spec) });
    case "once":
      return s.spec;
    default:
      return s.spec || s.spec_kind;
  }
}

// Render an interval given as whole seconds into "90m" / "6h" / "1d 2h" style. Falls back
// to "<n>s" for odd values so a malformed spec still shows something.
export function formatInterval(spec: string): string {
  const secs = Number.parseInt((spec || "").trim(), 10);
  if (!Number.isFinite(secs) || secs <= 0) return spec;
  const d = Math.floor(secs / 86400);
  const h = Math.floor((secs % 86400) / 3600);
  const m = Math.floor((secs % 3600) / 60);
  const s = secs % 60;
  const parts: string[] = [];
  if (d) parts.push(d + "d");
  if (h) parts.push(h + "h");
  if (m) parts.push(m + "m");
  if (s && !d && !h) parts.push(s + "s");
  return parts.join(" ") || secs + "s";
}

// Sort for display: enabled schedules first (paused sink to the bottom), then by the
// soonest next_run. A row with no next_run sorts after ones that have one. Stable on id.
export function sortSchedules(list: ScheduleDTO[]): ScheduleDTO[] {
  return [...list].sort((a, b) => {
    if (a.enabled !== b.enabled) return a.enabled ? -1 : 1;
    const an = a.next_run || "";
    const bn = b.next_run || "";
    if (an && bn && an !== bn) return an < bn ? -1 : 1;
    if (an !== bn) return an ? -1 : 1; // one has a next_run, the other doesn't
    return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
  });
}

// The next fire as the list shows it. The CP renders next_run_local in the schedule's own zone
// ("2026-07-23 09:00 JST"); while the member follows the browser and the display language that
// text is kept as it is. Once they chose a zone or region format the machine field next_run
// (RFC 3339 UTC) is formatted through lib/intl.ts instead, and next_run_local is left to a tooltip.
// Year and zone name are shown: a far one-shot needs its year, and the text sits beside a spec in
// the schedule's zone, so the reader must be able to tell which zone this time is in.
const NEXT_RUN_FMT: Intl.DateTimeFormatOptions = {
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  timeZoneName: "short",
};

export function nextRunText(s: Pick<ScheduleDTO, "next_run" | "next_run_local">): string {
  const local = s.next_run_local ?? "";
  if (!hasExplicitFormat() || !s.next_run) return local;
  const d = new Date(s.next_run);
  return Number.isNaN(d.getTime()) ? local : fmtDateTime(d, NEXT_RUN_FMT);
}

// The detail view: the member's own time first, then the schedule's zone for the confirmation the
// spec ("09:00 JST") is read against, when the two differ.
export function nextRunDetail(s: Pick<ScheduleDTO, "next_run" | "next_run_local">): string {
  const mine = nextRunText(s);
  const local = s.next_run_local ?? "";
  return mine && local && mine !== local ? `${mine} (${local})` : mine;
}

// --- The gate's last evaluation -------------------------------------------------------
// gate.last_verdict values the CP writes (internal/schedsrv/gate.go). Anything else, including a verdict
// a newer CP adds, falls through to its raw text rather than to a wrong sentence.
const GATE_VERDICT_KEYS: Record<string, MsgKey> = {
  clear: "sched.gate_v_clear",
  unchanged: "sched.gate_v_unchanged",
  fire: "sched.gate_v_fire",
  claimed: "sched.gate_v_fire",
  capped_gap: "sched.gate_v_capped",
  capped_day: "sched.gate_v_capped",
  not_running: "sched.gate_v_not_running",
  unreachable: "sched.gate_v_unreachable",
};

export interface GateVerdictLine {
  /** hh:mm of the last check (with the date when it was not today), or "" when never checked. */
  at: string;
  /** The verdict sentence, or "" when there is none yet. */
  text: string;
}

const GATE_TIME_FMT: Intl.DateTimeFormatOptions = { hour: "2-digit", minute: "2-digit" };
const GATE_DATETIME_FMT: Intl.DateTimeFormatOptions = { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" };

/** The read-only "last checked hh:mm: clear / unchanged / fired" line. */
export function gateVerdictLine(g: Pick<ScheduleGate, "last_eval_at" | "last_verdict"> | undefined, now: number = Date.now()): GateVerdictLine {
  const raw = (g?.last_verdict || "").trim();
  let text = "";
  if (raw.startsWith("error:")) text = t("sched.gate_v_error", { detail: raw.slice("error:".length).trim() });
  else if (raw) {
    const key = GATE_VERDICT_KEYS[raw];
    text = key ? t(key) : raw;
  }
  let at = "";
  const evalAt = g?.last_eval_at ? new Date(g.last_eval_at) : null;
  if (evalAt && !Number.isNaN(evalAt.getTime())) {
    at = zonedDayKey(evalAt) === zonedDayKey(now) ? fmtDateTime(evalAt, GATE_TIME_FMT) : fmtDateTime(evalAt, GATE_DATETIME_FMT);
  }
  return { at, text };
}

// --- The gate form ---------------------------------------------------------------------
// The CP bounds (internal/schedsrv/gate.go). Checked here only to keep Save from sending a request the CP
// would refuse; the CP stays the judge.
export const GATE_MAX_FIRES_RANGE = [1, 24] as const;
export const GATE_MIN_GAP_RANGE = [60, 86400] as const;

export interface GateForm {
  on: boolean;
  queryId: string;
  fingerprint: string;
  /** Text of the number input; "" = leave to the CP default. */
  maxFires: string;
  minGap: string;
}

/** The form's initial state for a schedule's gate (none = off with the CP's default mode). */
export function gateFormOf(g: ScheduleGate | undefined): GateForm {
  return {
    on: !!g && g.kind !== "none",
    queryId: g?.query_id ?? "",
    fingerprint: g?.fingerprint || "keys",
    maxFires: g?.max_fires_per_day ? String(g.max_fires_per_day) : "",
    minGap: g?.min_fire_gap_s ? String(g.min_fire_gap_s) : "",
  };
}

function capValue(text: string): number | null {
  const s = text.trim();
  return /^\d+$/.test(s) ? Number(s) : null;
}

/** Why the form cannot be saved, or "" when it can. */
export function gateFormError(f: GateForm): "" | "query" | "caps" {
  if (!f.on) return "";
  if (!f.queryId) return "query";
  const inRange = (text: string, [lo, hi]: readonly [number, number]) => {
    if (text.trim() === "") return true;
    const n = capValue(text);
    return n !== null && n >= lo && n <= hi;
  };
  return inRange(f.maxFires, GATE_MAX_FIRES_RANGE) && inRange(f.minGap, GATE_MIN_GAP_RANGE) ? "" : "caps";
}

/** The `gate` to PATCH, or undefined when the form equals what the schedule already has (the
 * field is then left out, and the CP keeps the gate and its ledger). When sent, it always carries
 * every input field: the CP rebuilds the stored spec from it, so a partial object would reset
 * the omitted caps to their defaults. */
export function gatePatchOf(orig: ScheduleGate | undefined, f: GateForm): ScheduleEditable["gate"] | undefined {
  const before = gateFormOf(orig);
  if (!f.on) return before.on ? { kind: "none" } : undefined;
  if (before.on && before.queryId === f.queryId && before.fingerprint === f.fingerprint &&
      before.maxFires === f.maxFires && before.minGap === f.minGap) return undefined;
  const out: NonNullable<ScheduleEditable["gate"]> = { kind: "work_items", query_id: f.queryId, fingerprint: f.fingerprint };
  const mf = capValue(f.maxFires);
  const mg = capValue(f.minGap);
  if (mf !== null && f.maxFires.trim() !== "") out.max_fires_per_day = mf;
  if (mg !== null && f.minGap.trim() !== "") out.min_fire_gap_s = mg;
  return out;
}
