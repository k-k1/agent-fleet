// The notification settings table (Settings › Notifications): rows are groups of notification
// kinds, columns are what a notification does on arrival. Every decision about whether a
// notification raises the unread dot, an OS notification or a spoken announcement reads its cell
// through notifyCell, so the table and the delivery code cannot disagree.
//
// Storage is resolved at read time, never migrated on write: a cell is its explicit override, else
// the legacy switch that governed it before the table (childIdleNotify, usageResetNotify), else
// ON. Seeding the overrides from the legacy keys at load would read DEFAULTS on a fresh device
// before the ui-prefs hydrate delivers the real childIdleNotify, and turn child notifications back
// on for someone who had them off.
import type { MsgKey } from "../../lib/i18n/index.ts";
import type { Settings } from "../../lib/settings.ts";

export type NotifyRow =
  | "turn-own"
  | "turn-child"
  | "needs-input"
  | "usage-reset"
  | "session-report"
  | "pull-request"
  | "rate-limit"
  | "schedule"
  | "handoff"
  | "cloud-login"
  | "terminal"
  | "spend-budget"
  | "auto-run"
  | "assistant"
  | "other";

export type NotifyEffect = "unread" | "os" | "voice";

export interface NotifyRowDef {
  row: NotifyRow;
  label: MsgKey;
  hint: MsgKey;
  // The unread dot cannot be muted: the row asks a person to act, and a notification marked read
  // on arrival is one nobody answers.
  unreadFixed?: boolean;
}

export const NOTIFY_ROWS: NotifyRowDef[] = [
  { row: "turn-own", label: "noti.row_turn_own", hint: "noti.row_turn_own_hint" },
  { row: "turn-child", label: "noti.row_turn_child", hint: "noti.row_turn_child_hint" },
  { row: "needs-input", label: "noti.row_needs_input", hint: "noti.row_needs_input_hint", unreadFixed: true },
  { row: "usage-reset", label: "noti.row_usage_reset", hint: "noti.row_usage_reset_hint" },
  { row: "session-report", label: "noti.row_session_report", hint: "noti.row_session_report_hint" },
  { row: "pull-request", label: "noti.row_pull_request", hint: "noti.row_pull_request_hint" },
  { row: "rate-limit", label: "noti.row_rate_limit", hint: "noti.row_rate_limit_hint" },
  { row: "schedule", label: "noti.row_schedule", hint: "noti.row_schedule_hint" },
  { row: "handoff", label: "noti.row_handoff", hint: "noti.row_handoff_hint", unreadFixed: true },
  { row: "cloud-login", label: "noti.row_cloud_login", hint: "noti.row_cloud_login_hint", unreadFixed: true },
  { row: "terminal", label: "noti.row_terminal", hint: "noti.row_terminal_hint" },
  // A budget stop waits on a person to raise the cap, so its dot cannot be muted either.
  { row: "spend-budget", label: "noti.row_spend_budget", hint: "noti.row_spend_budget_hint", unreadFixed: true },
  // A paused or waiting auto-run asks a person to act, and an overdue or unconfirmed run needs a look,
  // so the dot cannot be muted.
  { row: "auto-run", label: "noti.row_auto_run", hint: "noti.row_auto_run_hint", unreadFixed: true },
  { row: "assistant", label: "noti.row_assistant", hint: "noti.row_assistant_hint" },
  { row: "other", label: "noti.row_other", hint: "noti.row_other_hint" },
];

const KIND_ROW: Record<string, NotifyRow> = {
  question: "needs-input",
  "plan-approval": "needs-input",
  "permission-request": "needs-input",
  "mcp-elicitation": "needs-input",
  "teams-post-unknown": "needs-input",
  "teams-signin-ended": "needs-input",
  "carried-interaction": "needs-input",
  "usage-reset": "usage-reset",
  "session-report": "session-report",
  "pr-ready": "pull-request",
  "pr-merged": "pull-request",
  "pr-closed": "pull-request",
  "pr-feedback": "pull-request",
  "pr-conflict": "pull-request",
  "rate-limit-reached": "rate-limit",
  "rate-limit-resumed": "rate-limit",
  "schedule-failed": "schedule",
  "schedule-skipped": "schedule",
  "schedule-result": "schedule",
  "teams-schedule-posted": "schedule",
  "teams-schedule-problem": "schedule",
  "handoff-offer": "handoff",
  "handoff-accepted": "handoff",
  "handoff-expired": "handoff",
  "handoff-late-session": "handoff",
  "aws-login-required": "cloud-login",
  "aws-sso-expiring": "cloud-login",
  "aws-use-confirm": "cloud-login",
  "gcp-login-required": "cloud-login",
  "terminal-notification": "terminal",
  "spend-budget": "spend-budget",
  "assistant-message": "assistant",
  "memo-delivery-overdue": "auto-run",
  "turn-failed": "auto-run",
  "memo-queue-paused": "auto-run",
  "memo-queue-waiting": "auto-run",
  "memo-queue-blocked": "auto-run",
  "memo-queue-pr-stale": "auto-run",
  "memo-delivery-unconfirmed": "auto-run",
};

/** The row a notification kind belongs to. A kind this Console does not know (a newer CP) lands
 *  in "other", whose cells default ON — when in doubt, notify. `child` is whether the target is a
 *  session another session spawned; it only splits answer-ready. */
export function notifyRowOf(kind: string, child: boolean): NotifyRow {
  if (kind === "answer-ready") return child ? "turn-child" : "turn-own";
  return KIND_ROW[kind] ?? "other";
}

type CellSettings = Pick<Settings, "notifyUnread" | "notifyDevice" | "childIdleNotify" | "usageResetNotify">;

const unreadFixed = (row: NotifyRow) => !!NOTIFY_ROWS.find((r) => r.row === row)?.unreadFixed;

// A map read from localStorage, the server or an imported bundle can hold anything; a cell takes
// only a boolean and falls through otherwise.
function override(map: unknown, key: string): boolean | undefined {
  if (!map || typeof map !== "object" || Array.isArray(map)) return undefined;
  const v = (map as Record<string, unknown>)[key];
  return typeof v === "boolean" ? v : undefined;
}

// legacy is the switch that governed the cell before the table. The child row's dot is stored in
// childIdleNotify itself, so an older Console still reads it.
function legacy(s: CellSettings, row: NotifyRow): boolean {
  if (row === "turn-child") return s.childIdleNotify !== false;
  if (row === "usage-reset") return s.usageResetNotify !== false;
  return true;
}

// A project's sessions have their own cells for the rows their notifications fall in, stored beside
// the others under "project-<row>". A cell the member has not set reads as the ordinary one, so the
// saved choices keep holding, except a finished turn of a session below the coordinator: the
// coordinator collects those, so they start off.
const NOT_IN_PROJECTS: NotifyRow[] = ["usage-reset", "handoff", "assistant"];
export const PROJECT_ROWS: NotifyRowDef[] = NOTIFY_ROWS.filter((r) => !NOT_IN_PROJECTS.includes(r.row)).map((r) =>
  r.row === "turn-own"
    ? { ...r, label: "noti.row_turn_coordinator", hint: "noti.row_turn_coordinator_hint" }
    : r.row === "turn-child"
      ? { ...r, label: "noti.row_turn_below", hint: "noti.row_turn_below_hint" }
      : r,
);

export type CellGroup = "project" | undefined;

/** The name a cell is stored and linked under. */
export const cellKey = (row: NotifyRow, group?: CellGroup): string =>
  group === "project" && !NOT_IN_PROJECTS.includes(row) ? `project-${row}` : row;

/** Whether the cell is on. The read-aloud cell is further gated by its column master
 *  (ttsSessionNotify, or ttsEnabled for usage-reset) at the delivery site. */
export function notifyCell(s: CellSettings, row: NotifyRow, effect: NotifyEffect, group?: CellGroup): boolean {
  const key = cellKey(row, group);
  if (key !== row) {
    if (effect === "unread" && unreadFixed(row)) return true;
    const own = effect === "unread" ? override(s.notifyUnread, key) : override(s.notifyDevice, `${key}.${effect}`);
    return own ?? (row === "turn-child" ? false : notifyCell(s, row, effect));
  }
  if (effect === "unread") {
    if (unreadFixed(row)) return true;
    if (row === "turn-child") return s.childIdleNotify !== false;
    return override(s.notifyUnread, row) ?? true;
  }
  return override(s.notifyDevice, `${row}.${effect}`) ?? legacy(s, row);
}

function cleanMap(map: unknown): Record<string, boolean> {
  const out: Record<string, boolean> = {};
  if (!map || typeof map !== "object" || Array.isArray(map)) return out;
  for (const [k, v] of Object.entries(map as Record<string, unknown>)) if (typeof v === "boolean") out[k] = v;
  return out;
}

/** The settings patch that turns one cell on or off, leaving every other cell where it reads now.
 *  The legacy keys stay written so an older Console tab behaves the same: the child row's dot IS
 *  childIdleNotify, and usageResetNotify follows "either usage cell is on" (an older tab gates
 *  both by it). Siblings that still fall back to a legacy key are pinned first, or flipping that
 *  key would flip them too. */
export function notifyCellPatch(s: CellSettings, row: NotifyRow, effect: NotifyEffect, on: boolean, group?: CellGroup): Partial<Settings> {
  const key = cellKey(row, group);
  if (key !== row) {
    // Stored either way: "on" is not what an unset project cell means.
    if (effect !== "unread") return { notifyDevice: { ...cleanMap(s.notifyDevice), [`${key}.${effect}`]: on } };
    return unreadFixed(row) ? {} : { notifyUnread: { ...cleanMap(s.notifyUnread), [key]: on } };
  }
  if (effect === "unread") {
    if (unreadFixed(row)) return {};
    if (row === "turn-child") {
      const device = cleanMap(s.notifyDevice);
      for (const e of ["os", "voice"] as const) device[`${row}.${e}`] = notifyCell(s, row, e);
      return { childIdleNotify: on, notifyDevice: device };
    }
    const unread = cleanMap(s.notifyUnread);
    if (on) delete unread[row];
    else unread[row] = false;
    return { notifyUnread: unread };
  }
  const device = cleanMap(s.notifyDevice);
  if (row === "turn-child" || row === "usage-reset") {
    for (const e of ["os", "voice"] as const) device[`${row}.${e}`] = notifyCell(s, row, e);
  }
  device[`${row}.${effect}`] = on;
  const patch: Partial<Settings> = { notifyDevice: device };
  if (row === "usage-reset") patch.usageResetNotify = device["usage-reset.os"] || device["usage-reset.voice"];
  return patch;
}

/** The child row's OS and read-aloud cells, pinned to what they read now, or null when both are
 *  pinned already. Called on every ui-prefs hydrate: childIdleNotify is synced, so a cell still
 *  falling back to it would follow another device's change of the child dot — and those cells
 *  are this device's alone. The first hydrate pins them to the server's value, which is how a
 *  device inherits the switch it had before the table. */
export function pinSyncedFallbacks(s: CellSettings): Record<string, boolean> | null {
  const device = cleanMap(s.notifyDevice);
  let changed = false;
  for (const e of ["os", "voice"] as const) {
    const k = `turn-child.${e}`;
    if (k in device) continue;
    device[k] = notifyCell(s, "turn-child", e);
    changed = true;
  }
  return changed ? device : null;
}
