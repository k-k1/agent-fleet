// Which parents the member opened in the Active view (ADR 0145). Kept like the left pane's
// other folds (foldStore): per browser, and per signed-in member and tenant, because a session
// name means nothing in another workspace.
import { useMemo, useRef } from "react";
import { useFoldValue } from "../../lib/useFold.ts";
import { getFoldScopeRev, readFoldValue } from "../../lib/foldStore.ts";
import { AUTORUN_GROUP } from "./active.ts";

export const ACTIVE_EXPANDED_KEY = "af-active-expanded";

const parse = (raw: string | null): string[] => {
  try {
    const v: unknown = JSON.parse(raw || "[]");
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];
  } catch {
    return [];
  }
};

/** How many opened parents are remembered. Names of sessions that are gone are never
 *  looked for: the session list on screen can still be the previous tenant's for a moment
 *  after a switch, and a list pruned against it would lose this tenant's choices. A session
 *  name is not reused, so a stale entry opens nothing; the cap alone bounds the list. */
export const ACTIVE_EXPANDED_MAX = 200;

/** The groups the member folded. Stored as FOLDED (the rule of every other view, ADR 0096),
 *  so a group that appears for the first time starts open. */
export const ACTIVE_GROUPS_FOLDED_KEY = "af-active-groups-folded";

/** Bound on the stored list: keys of groups that no longer exist are never pruned (the list on
 *  screen can be the previous tenant's for a moment), so the cap alone bounds it. */
export const ACTIVE_GROUPS_FOLDED_MAX = 200;

/** What is known about the unattended groups: a heading the member opened by its key, and, with
 *  the key's "u:" swapped for a mark, one folded by hand (FOLDED_MARK) or one opened for a run
 *  that moved into it (MOVED_MARK). They start folded, so a group nobody touched is folded without
 *  anything recorded. One value holds all three, so they cannot disagree. */
export const ACTIVE_GROUPS_OPENED_KEY = "af-active-groups-opened";
// Both as long as "u:", so folding never grows the value: a full storage still takes it.
const FOLDED_MARK = "f:";
const MOVED_MARK = "a:";
const groupOf = (entry: string) => "u:" + entry.slice("u:".length);
const marked = (mark: string, key: string) => mark + key.slice("u:".length);
const ACTIVE_GROUPS_OPENED_MAX = 200;

type GroupChoices = { entries: string[]; manualOpens: ReadonlySet<string> };

function capManualOpens({ entries, manualOpens }: GroupChoices): string[] {
  // A fold or an automatic open must leave the manual slots alone.
  if (manualOpens.size === 0) return entries;
  const opens = entries.filter((e) => e.startsWith("u:"));
  const overflow = opens.length - ACTIVE_GROUPS_OPENED_MAX;
  if (overflow <= 0) return entries;
  const evicted = new Set(opens.slice(0, overflow));
  return entries.filter((e) => !evicted.has(e));
}

function mergeUnsaved(stored: string[], before: string[], after: GroupChoices): GroupChoices {
  const merged = new Map(stored.map((entry) => [groupOf(entry), entry]));
  const base = new Map(before.map((entry) => [groupOf(entry), entry]));
  const pending = new Map(after.entries.map((entry) => [groupOf(entry), entry]));
  const manualOpens = new Set<string>();
  // Apply only this tab's unsaved changes. If the same heading changed in storage since the
  // failed write, keep that newer choice, including a fold this tab has yet to see.
  for (const [key, previous] of base) {
    if (!pending.has(key) && merged.get(key) === previous) merged.delete(key);
  }
  for (const [key, next] of pending) {
    const previous = base.get(key);
    // Reopening a heading that was provisionally evicted can change its order alone.
    const openedByHand = after.manualOpens.has(key);
    if ((next === previous && !openedByHand) || merged.get(key) !== previous) continue;
    merged.delete(key);
    merged.set(key, next);
    if (openedByHand) manualOpens.add(key);
  }
  return { entries: [...merged.values()], manualOpens };
}

/** The open unattended headings, the toggle, and opening for moved runs. Every write starts from
 *  the stored value, so one tab does not erase what another chose. */
export function useActiveOpenedGroups(): {
  opened: string[];
  toggle: (key: string) => void;
  reconcileMoved: (keys: string[], currentQueues: ReadonlySet<string> | null) => void;
} {
  const [raw, setRaw] = useFoldValue(ACTIVE_GROUPS_OPENED_KEY);
  const opened = useMemo(() => parse(raw).filter((e) => !e.startsWith(FOLDED_MARK)).map(groupOf), [raw]);
  const unsaved = useRef<{ rev: number; before: string | null; after: GroupChoices } | null>(null);
  const latest = (stored: string | null): GroupChoices => {
    const pending = unsaved.current;
    if (pending?.rev !== getFoldScopeRev()) return { entries: parse(stored ?? raw), manualOpens: new Set() };
    return stored === pending.before ? pending.after : mergeUnsaved(parse(stored), parse(pending.before), pending.after);
  };
  const write = (next: GroupChoices, stored: string | null, { persist = true } = {}) => {
    // Keep the uncapped choices on failure so a retry can use capacity freed in another tab.
    const value = JSON.stringify(capManualOpens(next));
    const shouldPersist = persist && value !== stored;
    if (shouldPersist || value !== raw) setRaw(value, { persist: shouldPersist });
    if (persist) unsaved.current = !shouldPersist || readFoldValue(ACTIVE_GROUPS_OPENED_KEY) === value
      ? null : { rev: getFoldScopeRev(), before: stored, after: next };
  };
  const toggle = (key: string) => {
    const entry = opened.includes(key) ? marked(FOLDED_MARK, key) : key;
    const stored = readFoldValue(ACTIVE_GROUPS_OPENED_KEY);
    const { entries, manualOpens } = latest(stored);
    const nextManualOpens = new Set(manualOpens);
    if (entry === key) nextManualOpens.add(key);
    else nextManualOpens.delete(key);
    write({ entries: [...entries.filter((e) => groupOf(e) !== key), entry], manualOpens: nextManualOpens }, stored);
  };
  const reconcileMoved = (keys: string[], currentQueues: ReadonlySet<string> | null) => {
    const stored = readFoldValue(ACTIVE_GROUPS_OPENED_KEY);
    const { entries, manualOpens } = latest(stored);
    // A configured queue can go quiet and return. Its automatic open lasts until its settings
    // disappear from a loaded list. The catch-all heading has no settings to remove.
    const removedAutoOpen = (e: string) => {
      if (currentQueues === null || !e.startsWith(MOVED_MARK)) return false;
      const key = groupOf(e);
      return key !== AUTORUN_GROUP && !currentQueues.has(key);
    };
    const kept = entries.filter((e) => !removedAutoOpen(e));
    const chosen = new Set(capManualOpens({ entries: kept, manualOpens }).map(groupOf));
    const added = new Set(keys.filter((key) => !chosen.has(key)));
    const changed = kept.length !== entries.length || added.size > 0;
    // A move into a heading already open here still has to honor a fold saved in another tab.
    if (changed || keys.length > 0 || (currentQueues !== null && parse(raw).some(removedAutoOpen))) {
      // A moved run can open an evicted heading without taking a manual slot.
      write({
        entries: [...kept.filter((e) => !added.has(groupOf(e))), ...Array.from(added, (key) => marked(MOVED_MARK, key))],
        manualOpens: new Set([...manualOpens].filter((key) => !added.has(key))),
      }, stored, { persist: changed });
    }
  };
  return { opened, toggle, reconcileMoved };
}

/** The folded group headings, and the toggle. A group key is a remote, a space folder or
 *  "o:", never a session name, so the list is bounded by the groups a member has and a
 *  stale key opens nothing. */
export function useActiveFoldedGroups(): [string[], (key: string) => void] {
  const [raw, setRaw] = useFoldValue(ACTIVE_GROUPS_FOLDED_KEY);
  const folded = useMemo(() => parse(raw), [raw]);
  const toggle = (key: string) => setRaw(JSON.stringify((folded.includes(key) ? folded.filter((k) => k !== key) : [...folded, key]).slice(-ACTIVE_GROUPS_FOLDED_MAX)));
  return [folded, toggle];
}

/** The opened parents, and the toggle. */
export function useActiveExpanded(): [string[], (name: string) => void] {
  const [raw, setRaw] = useFoldValue(ACTIVE_EXPANDED_KEY);
  const expanded = useMemo(() => parse(raw), [raw]);
  const toggle = (name: string) => {
    const next = expanded.includes(name) ? expanded.filter((n) => n !== name) : [...expanded, name];
    setRaw(JSON.stringify(next.slice(-ACTIVE_EXPANDED_MAX)));
  };
  return [expanded, toggle];
}
