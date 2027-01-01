// What an import or a restore would change (ADR 0160 decision 9): the differences between a file and
// what is here now, and the request that writes the ticked ones. The Agent holds the rules and checks
// them again; this decides only what to show and what to offer.
import { isDeviceLocalSetting, isMachineWrittenSetting, type Settings } from "../../../lib/settings/prefs.ts";
import type { RestoreRule } from "../items/agentBackup.ts";
import type { UserNotesEdit } from "../personal/personalApi.ts";
import { normalizeHistory } from "../../../lib/promptHistory.ts";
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
  /** Items of one place that each need their own tick; the row is chosen when all are ticked. */
  boxes?: string[];
}

export interface PrefPlan {
  rows: Row[];
  /** What differs and cannot be brought back here, by preference or place. */
  not: string[];
  /** Places whose value in the file is not one this setting takes. */
  invalid: string[];
}

// Go's unicode.IsSpace, which is not what trim() strips.
const SPACE = "[\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000]";
const EDGES = new RegExp(`^${SPACE}+|${SPACE}+$`, "g");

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

// The Agent's Normalize: a route selection is trimmed once, before any check, and sent that way.
// The ends are cut by Go's idea of a space, which BLANK spells out.
const asRoute = (path: string[], v: unknown): unknown => {
  if (path[0] !== "agentLaunchDefaults" || path[2] !== "route" || !v || typeof v !== "object" || Array.isArray(v)) return v;
  return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, typeof x === "string" ? x.replace(EDGES, "") : x]));
};

// A route on an account's own connection: a file cannot bring the connection along.
const needsConnection = (path: string[], v: unknown): boolean => {
  if (path[0] !== "agentLaunchDefaults" || path[2] !== "route") return false;
  const r = v as { route?: unknown; connection?: unknown } | null;
  return !!r && (!!r.connection || r.route === "bedrock");
};

// What the Agent would refuse for the kinds of value the rules describe in full; one refused change
// refuses the whole restore. Names of models and routes are left to the Agent.
function acceptable(rule: RestoreRule, v: unknown): boolean {
  const kind = Array.isArray(v) ? "array" : v === null ? "null" : typeof v;
  if (rule.json && kind !== rule.json) return false;
  const leaf = rule.path[rule.path.length - 1];
  const { type, of, min, max, step } = rule.values as { type: string; of?: readonly unknown[]; min?: number; max?: number; step?: number };
  if (type === "switch") return kind === "boolean";
  if (type === "text") return kind === "string";
  if (type === "choice") return !!of?.includes(v);
  if (type === "order") return Array.isArray(v) && v.every((e) => !!of?.includes(e));
  if (type === "live") {
    if (leaf === "route") return kind === "object" && Object.keys(v as object).join() === "route" && typeof (v as Bag).route === "string";
    return typeof v === "string" && (leaf === "effort" ? EFFORT_NAME : MODEL_NAME).test(v);
  }
  if (type === "list") return listHolds(rule.path[0], v, of ?? []);
  if (type !== "number") return false;
  if (typeof v !== "number" || (min !== undefined && v < min) || (max !== undefined && v > max)) return false;
  if (min === undefined || !step) return true;
  const steps = (v - min) / step;
  return Math.abs(steps - Math.round(steps)) < 1e-6;
}

// The Agent's modelName and effortName, and its lists by name (settingsbackup/restore.go).
const MODEL_NAME = /^[A-Za-z0-9._:/@[\]+-]{0,200}$/;
const EFFORT_NAME = /^[a-z-]{0,20}$/;

function listHolds(key: string, v: unknown, offered: readonly unknown[]): boolean {
  if (key === "claudeCustomModels") return Array.isArray(v) && v.every((e) => text(e) && MODEL_NAME.test(e));
  if (!v || typeof v !== "object" || Array.isArray(v)) return false;
  const all = Object.values(v);
  if (key === "keybindings" || key === "ssmHostColors") return all.every((e) => typeof e === "string");
  const want: Record<string, string> = { use: "boolean", style: "string", speed: "number" };
  return (
    key === "ttsVoicePool" &&
    all.every(
      (e) =>
        !!e && typeof e === "object" && !Array.isArray(e) &&
        Object.entries(e).every(([k, x]) => typeof x === want[k] && (k !== "speed" || offered.includes(x))),
    )
  );
}

// opencode's one value holds two items; the meaning of a stored one is opencode.CatalogPref's.
function catalogBoxes(rules: readonly RestoreRule[], was: unknown, now: unknown): string[] {
  const legacy: Record<string, string> = { "hide-zen": "go", "go-first": "zen", all: "zen" };
  const s = typeof was === "string" ? (legacy[was] ?? was) : "off";
  const from = ["own", "free", "go", "zen"].includes(s) ? s : "off";
  const out: string[] = [];
  for (const r of rules) {
    if (r.values.type === "switch" && (from === "off") !== (now === "off")) out.push(r.id);
    if (r.values.type === "choice" && now !== "off" && now !== from) out.push(r.id);
  }
  return out;
}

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
  const invalid: string[] = [];
  const present = (path: string[]) => at(stored, path) ?? at(defaults, path);
  for (const [key, here] of places) {
    const { path } = here[0];
    const now = asRoute(path, at(file, path));
    if (now === undefined || same(now, present(path))) continue;
    if (here.some((r) => r.never) || needsConnection(path, now)) {
      not.push(key);
      continue;
    }
    const catalog = key === "opencodeCatalog";
    // The switch and the choice share the value "off", which only the switch's rule names.
    const fits = catalog
      ? now === "off" || here.some((r) => r.values.type === "choice" && acceptable(r, now))
      : here.some((r) => acceptable(r, now));
    if (!fits) {
      invalid.push(key);
      continue;
    }
    const cls: RowClass = here.every((r) => r.class === "ordinary")
      ? "ordinary"
      : here.every((r) => r.class === "ordinary" || r.class === "careful")
        ? "careful"
        : "member";
    const boxes = catalog ? catalogBoxes(here, at(stored, path), now) : [];
    rows.push({
      key,
      ids: here.map((r) => r.id),
      class: cls,
      present: present(path),
      change: { path, was: at(stored, path), now },
      ...(boxes.length && { boxes }),
    });
  }
  // Choosing a model resets its effort, here as in Settings, so the two are one row.
  for (const row of [...rows]) {
    const [pref, kind, field] = row.change.path;
    if (pref !== "agentLaunchDefaults" || field !== "model") continue;
    const path = [pref, kind, "effort"];
    const effort = places.get(path.join("."));
    if (!effort) continue;
    const now = at(file, path) ?? "";
    // One refused change refuses the restore, so the pair is offered only whole.
    if (!effort.some((r) => acceptable(r, now))) {
      rows.splice(rows.indexOf(row), 1);
      if (!invalid.includes(path.join("."))) invalid.push(path.join("."));
      continue;
    }
    row.along = { path, was: at(stored, path), now };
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
  // Places below a preference that no rule names.
  const below = (v: unknown, path: string[]) => {
    const key = path.join(".");
    if (places.has(key)) return;
    if (rules.some((r) => r.path.join(".").startsWith(key + ".")) && v && typeof v === "object" && !Array.isArray(v)) {
      for (const [k, x] of Object.entries(v)) below(x, [...path, k]);
    } else if (!same(v, present(path))) not.push(key);
  };
  for (const pref of ruled) {
    if (file[pref] !== undefined && !places.has(pref)) below(file[pref], [pref]);
  }
  return { rows, not, invalid };
}

const BLANK = new RegExp(`^${SPACE}*$`);

/** What the Agent would store for `text` (userinstr's normalize and stored). */
export function storedText(text: string): string {
  const t = text.replace(/\r\n/g, "\n");
  if (BLANK.test(t)) return "";
  return t.endsWith("\n") ? t : t + "\n";
}

// userinstr.MaxBytes, measured as compareLocked does.
const tooLarge = (raw: string): boolean => {
  const t = raw.replace(/\r\n/g, "\n");
  return new TextEncoder().encode(t && !t.endsWith("\n") ? t + "\n" : t).length > 8 * 1024;
};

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
  // The file's own text is sent, so that the Agent measures it before a body of blanks is none.
  const raw = file.text;
  if (raw !== undefined && storedText(raw) !== seen.text) {
    if (tooLarge(raw)) not.push("instructions.text");
    else rows.push({ key: "instructions.text", field: "text", was: seen.text, now: raw });
  }
  if (file.enabled !== undefined && file.enabled !== seen.enabled) rows.push({ key: "instructions.enabled", field: "enabled", was: seen.enabled, now: file.enabled });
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
    if (r.class === "member") req.confirmed.push(...(r.boxes ?? r.ids));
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

type Bag = Record<string, unknown>;
const bag = (v: unknown): Bag => (v && typeof v === "object" && !Array.isArray(v) ? (v as Bag) : {});
const list = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);
const text = (v: unknown): v is string => typeof v === "string" && v !== "";

/** The learned data of a file that is not here, added to what is. Nothing here is replaced or
 *  removed, as this goes through an ordinary save with no copy before it; an entry of the wrong
 *  shape is dropped, as every reader of these lists trusts them. */
export function learnedPatch(file: Bag, current: Bag): { patch: Bag; added: number; skipped: number } {
  const out: Bag = {};
  let added = 0;
  let skipped = 0;
  const replies: [string, unknown][] = [];
  for (const [k, v] of Object.entries(bag(file.quickReplies))) {
    if (Object.prototype.hasOwnProperty.call(bag(current.quickReplies), k)) continue;
    const e = bag(v);
    if (text(e.text) && Number.isFinite(e.count) && Number.isFinite(e.at)) replies.push([k, v]);
    else skipped++;
  }
  if (replies.length) out.quickReplies = { ...bag(current.quickReplies), ...Object.fromEntries(replies) };
  added += replies.length;
  for (const k of ["quickRepliesPinned", "quickRepliesHidden"] as const) {
    const have = list(current[k]);
    const more = [...new Set(list(file[k]).filter(text))].filter((e) => !have.includes(e));
    skipped += list(file[k]).filter((e) => !text(e)).length;
    if (more.length) out[k] = [...have, ...more];
    added += more.length;
  }
  const items = [...list(bag(current.launchHistory).items)];
  const before = items.length;
  for (const v of list(bag(file.launchHistory).items)) {
    const e = bag(v);
    const entry = text(e.repo) && text(e.text) && Number.isFinite(e.at) ? { repo: e.repo, text: e.text.trim(), at: e.at } : null;
    if (entry && items.some((i) => bag(i).repo === entry.repo && String(bag(i).text).trim() === entry.text)) continue;
    // Only what the picker would keep: it drops an entry over its size, and the end of a full list.
    if (entry && normalizeHistory([...items, entry]).length > normalizeHistory(items).length) items.push(entry);
    else skipped++;
  }
  if (items.length > before) out.launchHistory = { ...bag(current.launchHistory), items };
  added += items.length - before;
  return { patch: out, added, skipped };
}
