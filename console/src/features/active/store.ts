// Which parents the member opened in the Active view (ADR 0145). Kept like the left pane's
// other folds (foldStore): per browser, and per signed-in member and tenant, because a session
// name means nothing in another workspace.
import { useMemo, useRef } from "react";
import { useFoldValue } from "../../lib/useFold.ts";
import { readFoldValue } from "../../lib/foldStore.ts";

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

/** The member's choices for the unattended groups: an opened one by its key, one folded by hand
 *  by its key with "u:" swapped for FOLDED_MARK. They start folded, so a group nobody touched is
 *  folded without anything recorded; the mark tells the two apart when a re-filed run would open
 *  a heading. One value holds both, so they are written together and cannot disagree. */
export const ACTIVE_GROUPS_OPENED_KEY = "af-active-groups-opened";
// As long as "u:", so folding never grows the value: a full storage still takes it.
const FOLDED_MARK = "f:";
const isMarked = (entry: string) => entry.startsWith(FOLDED_MARK);
const groupOf = (entry: string) => (isMarked(entry) ? "u:" + entry.slice(FOLDED_MARK.length) : entry);

/** Past the cap the oldest entries go first, opened and folded counted apart so that neither
 *  kind pushes the other out. */
function capped(entries: string[]): string[] {
  const marked = entries.filter(isMarked).length;
  let overFolded = marked - ACTIVE_GROUPS_FOLDED_MAX;
  let overOpened = entries.length - marked - ACTIVE_GROUPS_FOLDED_MAX;
  return entries.filter((e) => (isMarked(e) ? overFolded-- : overOpened--) <= 0);
}

/** The unattended headings. `opened` also carries the marked entries, which match no group key.
 *  Every write starts from the stored value, so one tab does not erase what another chose. */
export function useActiveOpenedGroups(): {
  opened: string[];
  toggle: (key: string) => void;
  openMoved: (keys: string[]) => void;
} {
  const [raw, setRaw] = useFoldValue(ACTIVE_GROUPS_OPENED_KEY);
  const opened = useMemo(() => parse(raw), [raw]);
  // Storage refused the last write (full, or blocked): it is older than what this tab shows.
  const unsaved = useRef(false);
  const latest = () => parse((unsaved.current ? null : readFoldValue(ACTIVE_GROUPS_OPENED_KEY)) ?? raw);
  const write = (next: string[]) => {
    const value = JSON.stringify(next);
    setRaw(value);
    unsaved.current = readFoldValue(ACTIVE_GROUPS_OPENED_KEY) !== value;
  };
  const toggle = (key: string) => {
    const entry = opened.includes(key) ? FOLDED_MARK + key.slice("u:".length) : key;
    write(capped([...latest().filter((e) => groupOf(e) !== key), entry]));
  };
  // Opening for a moved run is no choice of the member's. It must not overrule one (another tab of
  // this browser may have folded the heading since this one last read the list), and it does not
  // apply the cap, which would push a choice out for it.
  const openMoved = (keys: string[]) => {
    const stored = latest();
    const chosen = new Set(stored.map(groupOf));
    write([...stored, ...keys.filter((k) => !chosen.has(k))]);
  };
  return { opened, toggle, openMoved };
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
