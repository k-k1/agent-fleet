// What an import or a restore would change (ADR 0160 decision 9): the differences between a file and
// what is here now, and the request that writes the ticked ones. The Agent holds the rules and checks
// them again; this decides only what to show and what to offer.
import { isDeviceLocalSetting, isMachineWrittenSetting, type Settings } from "../../../lib/settings/prefs.ts";
import type { RestoreRule } from "../items/agentBackup.ts";
import type { UserNotesEdit } from "../personal/personalApi.ts";
import { LEARNED_PREFS, type InstructionsSection } from "./settingsBundle.ts";
import type { UserNotes } from "./backupApi.ts";

export type RowClass = "ordinary" | "careful" | "member";

export interface Change {
  path: string[];
  was?: unknown;
  now: unknown;
}

export interface Row {
  key: string;
  /** The items of the settings list this place is; a member-only one is confirmed by these. */
  ids: string[];
  class: RowClass;
  /** What the screen shows as the present value: the stored one, or what an unset one reads as. */
  present: unknown;
  change: Change;
  /** The effort that goes with a default model: one tick writes both. */
  along?: Change;
}

export interface PrefPlan {
  rows: Row[];
  /** What differs and cannot be brought back here, by preference or place. */
  not: string[];
}

const canonical = (v: unknown): string =>
  JSON.stringify(v, (_, x: unknown) =>
    x && typeof x === "object" && !Array.isArray(x)
      ? Object.fromEntries(Object.entries(x).sort(([a], [b]) => (a < b ? -1 : 1)))
      : x,
  ) ?? "";
export const same = (a: unknown, b: unknown): boolean => canonical(a) === canonical(b);

function at(obj: unknown, path: readonly string[]): unknown {
  let v = obj;
  for (const p of path) {
    if (!v || typeof v !== "object" || Array.isArray(v)) return undefined;
    v = Object.prototype.hasOwnProperty.call(v, p) ? (v as Record<string, unknown>)[p] : undefined;
  }
  return v ?? undefined;
}

// A route on an account's own connection: a file cannot bring the connection along.
const needsConnection = (path: string[], v: unknown): boolean => {
  if (path[0] !== "agentLaunchDefaults" || path[2] !== "route") return false;
  const r = v as { route?: unknown; connection?: unknown } | null;
  return !!r && (!!r.connection || String(r.route).startsWith("bedrock"));
};

export function planPrefs(
  file: Record<string, unknown>,
  stored: Record<string, unknown>,
  defaults: Record<string, unknown>,
  rules: readonly RestoreRule[],
): PrefPlan {
  const places = new Map<string, RestoreRule[]>();
  for (const r of rules) {
    const k = r.path.join(".");
    places.set(k, [...(places.get(k) ?? []), r]);
  }
  const rows: Row[] = [];
  const not: string[] = [];
  const present = (path: string[]) => at(stored, path) ?? at(defaults, path);
  for (const [key, here] of places) {
    const { path } = here[0];
    const now = at(file, path);
    if (now === undefined || same(now, present(path))) continue;
    if (here.some((r) => r.never) || needsConnection(path, now)) {
      not.push(key);
      continue;
    }
    const cls: RowClass = here.every((r) => r.class === "ordinary")
      ? "ordinary"
      : here.every((r) => r.class === "ordinary" || r.class === "careful")
        ? "careful"
        : "member";
    rows.push({ key, ids: here.map((r) => r.id), class: cls, present: present(path), change: { path, was: at(stored, path), now } });
  }
  // Choosing a model resets its effort, here as in Settings, so the two are one row.
  for (const row of [...rows]) {
    const [pref, kind, field] = row.change.path;
    if (pref !== "agentLaunchDefaults" || field !== "model") continue;
    const path = [pref, kind, "effort"];
    const effort = places.get(path.join("."));
    if (!effort) continue;
    row.along = { path, was: at(stored, path), now: at(file, path) ?? "" };
    row.ids = [...row.ids, ...effort.map((r) => r.id)];
    const i = rows.findIndex((r) => r.key === path.join("."));
    if (i >= 0) rows.splice(i, 1);
  }
  // A preference with no rule at all: learned data is a part of its own, the rest is said.
  const ruled = new Set(rules.map((r) => r.path[0]));
  for (const [k, v] of Object.entries(file)) {
    const key = k as keyof Settings;
    if (ruled.has(k) || (LEARNED_PREFS as readonly string[]).includes(k)) continue;
    if (!(k in defaults) || isDeviceLocalSetting(key) || isMachineWrittenSetting(k)) continue;
    if (!same(v, present([k]))) not.push(k);
  }
  return { rows, not };
}

// Go's unicode.IsSpace, which is not what trim() strips.
const BLANK = /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]*$/;

/** What the Agent would store for `text` (userinstr's normalize and stored). */
export function storedText(text: string): string {
  const t = text.replace(/\r\n/g, "\n");
  if (BLANK.test(t)) return "";
  return t.endsWith("\n") ? t : t + "\n";
}

export interface InstructionRow {
  key: string;
  field: "text" | "enabled" | "targets";
  kind?: string;
  was: string | boolean;
  now: string | boolean;
}

export function planInstructions(file: InstructionsSection, seen: UserNotes): { rows: InstructionRow[]; not: string[] } {
  const rows: InstructionRow[] = [];
  const not: string[] = [];
  const text = storedText(file.text);
  if (text !== seen.text) rows.push({ key: "instructions.text", field: "text", was: seen.text, now: text });
  if (file.enabled !== seen.enabled) rows.push({ key: "instructions.enabled", field: "enabled", was: seen.enabled, now: file.enabled });
  for (const [kind, on] of Object.entries(file.targets)) {
    if (typeof on !== "boolean") continue;
    const t = seen.targets.find((x) => x.kind === kind);
    if (!t?.supported) not.push(`instructions.targets.${kind}`);
    else if (t.on !== on) rows.push({ key: `instructions.targets.${kind}`, field: "targets", kind, was: t.on, now: on });
  }
  return { rows, not };
}

export interface RestoreRequest {
  prefs: Change[];
  instructions?: UserNotesEdit;
  confirmed: string[];
}

/** The body of POST /settings-restore for the ticked rows. Ticking a member-only row is its
 *  confirmation, as each has a box of its own. */
export function restoreRequest(prefs: readonly Row[], instructions: readonly InstructionRow[]): RestoreRequest {
  const req: RestoreRequest = { prefs: [], confirmed: [] };
  for (const r of prefs) {
    req.prefs.push(r.change, ...(r.along ? [r.along] : []));
    if (r.class === "member") req.confirmed.push(...r.ids);
  }
  if (instructions.length === 0) return req;
  const edit: UserNotesEdit = {};
  for (const r of instructions) {
    if (r.field === "text") edit.text = { was: r.was as string, now: r.now as string };
    else if (r.field === "enabled") edit.enabled = { was: r.was as boolean, now: r.now as boolean };
    else edit.targets = { ...edit.targets, [r.kind!]: { was: r.was as boolean, now: r.now as boolean } };
    req.confirmed.push(`instructions.${r.field}`);
  }
  req.instructions = edit;
  return req;
}

/** The learned data of a file that differs from what is here. */
export function learnedPatch(file: Record<string, unknown>, current: Record<string, unknown>): Record<string, unknown> {
  return Object.fromEntries(
    LEARNED_PREFS.filter((k) => file[k] !== undefined && !same(file[k], current[k])).map((k) => [k, file[k]]),
  );
}
