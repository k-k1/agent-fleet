// What a save sends (ADR 0160 decision 3): the places it changes in the server copy, each with the
// value read there and the new one, and how a copy that changed meanwhile is brought together with
// this tab's changes. Pure: the state and the requests are sync.ts's.

/** One place in the server copy: a key, or a key and an entry of its map. Without `was` nothing was
 *  there, without `now` it is removed. */
export interface PrefsChange {
  path: string[];
  was?: unknown;
  now?: unknown;
}

export type PrefsCopy = Record<string, unknown>;

export const isMap = (v: unknown): v is PrefsCopy => typeof v === "object" && v !== null && !Array.isArray(v);

/** Equal as JSON, whatever the order of the names: the Agent stores maps sorted. */
export function sameJSON(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (Array.isArray(a) && Array.isArray(b)) return a.length === b.length && a.every((v, i) => sameJSON(v, b[i]));
  if (!isMap(a) || !isMap(b)) return false;
  return [...new Set([...Object.keys(a), ...Object.keys(b)])].every((k) => sameJSON(own(a, k), own(b, k)));
}

const own = (o: PrefsCopy, k: string): unknown => (Object.hasOwn(o, k) ? o[k] : undefined);

/** The value at a place. A stored null reads as nothing, as it does for the Agent and the hydrate. */
export function valueAt(copy: unknown, path: readonly string[]): unknown {
  let v: unknown = copy;
  for (const name of path) v = isMap(v) ? own(v, name) : undefined;
  return v ?? undefined;
}

// The Agent takes at most 512 changes in one edit (uiprefs.maxEditChanges).
const MAX_CHANGES = 500;

/** What turns `copy` into `want` for the keys of `want`, and takes `gone` out of it. A map is changed
 *  entry by entry, so two tabs that change different entries of one key both keep theirs; an entry is
 *  changed whole, so a launch row never mixes one tab's route with another's model. */
export function prefsChanges(copy: PrefsCopy, want: PrefsCopy, gone: readonly string[] = []): PrefsChange[] {
  const whole: PrefsChange[] = [];
  const fine: PrefsChange[] = [];
  for (const k of Object.keys(want)) {
    const was = valueAt(copy, [k]);
    const now = valueAt(want, [k]);
    if (sameJSON(was, now)) continue;
    whole.push(change([k], was, now));
    if (isMap(was) && isMap(now)) {
      for (const name of new Set([...Object.keys(was), ...Object.keys(now)])) {
        const a = valueAt(was, [name]);
        const b = valueAt(now, [name]);
        if (!sameJSON(a, b)) fine.push(change([k, name], a, b));
      }
    } else fine.push(change([k], was, now));
  }
  for (const k of gone) {
    const was = valueAt(copy, [k]);
    if (was === undefined) continue;
    whole.push(change([k], was, undefined));
    fine.push(change([k], was, undefined));
  }
  return fine.length > MAX_CHANGES ? whole : fine;
}

function change(path: string[], was: unknown, now: unknown): PrefsChange {
  return { path, ...(was === undefined ? {} : { was }), ...(now === undefined ? {} : { now }) };
}

/** `copy` with each change made whose place still holds what the change saw. The others were
 *  brought by a later read, which is newer. */
export function withChanges(copy: PrefsCopy, changes: readonly PrefsChange[]): PrefsCopy {
  const out = { ...copy };
  for (const c of changes) {
    if (!sameJSON(valueAt(out, c.path), c.was)) continue;
    const [k, name] = c.path;
    let to = out;
    if (name !== undefined) {
      const v = out[k];
      out[k] = to = isMap(v) ? { ...v } : {};
    }
    if (c.now === undefined) delete to[name ?? k];
    else to[name ?? k] = c.now;
  }
  return out;
}

export interface KeyVersions {
  /** The value shown when this tab began to change the key, and the one shown now. */
  before: unknown;
  mine: unknown;
  /** The key in the server copy as this tab last knew it, and as just read; both as stored. */
  oldRaw: unknown;
  newRaw: unknown;
  /** The key as just read, in the form the state holds. */
  server: unknown;
  /** Values this tab sent for the key without learning whether they were stored. */
  sent: readonly PrefsChange[];
  /** False when there is no last known copy to tell another tab's change by. */
  known: boolean;
}

/** One key's just-read value with this tab's unsaved changes on it. Where another tab or device
 *  changed the same place to something else, its value stays and `lost` is true, unless `mineWins`. */
export function rebase(v: KeyVersions, mineWins = false): { value: unknown; kept: boolean; lost: boolean } {
  const perEntry = isMap(v.mine) && isMap(v.server);
  const before = perEntry && !isMap(v.before) ? {} : v.before;
  const paths: string[][] = perEntry
    ? [...new Set([...Object.keys(before as PrefsCopy), ...Object.keys(v.mine as PrefsCopy), ...v.sent.flatMap(sentNames)])].map((n) => [n])
    : [[]];
  let value: unknown = perEntry ? { ...(v.server as PrefsCopy) } : v.server;
  let kept = false;
  let lost = false;
  for (const p of paths) {
    const mine = valueAt(v.mine, p);
    const now = valueAt(v.newRaw, p);
    // What this tab sent without an answer is its own, not another's, also when the member has
    // since gone back to the value from before.
    const ours = v.sent.some((c) => sentAt(c, p) && sameJSON(sentAt(c, p)!.value, now));
    if (!ours) {
      if (sameJSON(valueAt(before, p), mine)) continue; // not changed here
      // A place that now holds what the member saw is no news: another tab stored the default.
      const changedElsewhere = v.known && !sameJSON(valueAt(v.oldRaw, p), now) && !sameJSON(now, mine) && !sameJSON(valueAt(v.server, p), valueAt(before, p));
      if (changedElsewhere && !mineWins) {
        lost = true;
        continue;
      }
    }
    kept = true;
    if (!perEntry) value = v.mine;
    else if (mine === undefined) delete (value as PrefsCopy)[p[0]];
    else (value as PrefsCopy)[p[0]] = v.known ? mine : fieldsChanged(valueAt(before, p), mine, valueAt(v.server, p));
  }
  return { value, kept, lost };
}

// An entry changed before the server copy was read: the fields the member did not touch are not a
// choice of theirs, so they come from the server.
function fieldsChanged(before: unknown, mine: unknown, server: unknown): unknown {
  if (!isMap(before) || !isMap(mine) || !isMap(server)) return mine;
  const out = { ...server };
  for (const name of new Set([...Object.keys(before), ...Object.keys(mine)])) {
    if (sameJSON(before[name], mine[name])) continue;
    if (mine[name] === undefined) delete out[name];
    else out[name] = mine[name];
  }
  return out;
}

// The names of the entries an unanswered change touched.
function sentNames(c: PrefsChange): string[] {
  if (c.path.length > 1) return [c.path[1]];
  return [c.was, c.now].flatMap((x) => (isMap(x) ? Object.keys(x) : []));
}

// What an unanswered change put at a place below its key; null when it did not touch the place.
function sentAt(c: PrefsChange, p: readonly string[]): { value: unknown } | null {
  if (c.path.length === 1) {
    if (p.length && sameJSON(valueAt(c.was, p), valueAt(c.now, p))) return null;
    return { value: valueAt(c.now, p) };
  }
  return p.length && c.path[1] === p[0] ? { value: c.now } : null;
}
