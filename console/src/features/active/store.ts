// Which parents the member opened in the Active view (ADR 0145). Kept like the left pane's
// other folds (foldStore): per browser, and per signed-in member and tenant, because a session
// name means nothing in another workspace.
import { useMemo } from "react";
import { useFoldValue } from "../../lib/useFold.ts";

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
 *  so a group that appears for the first time starts open. An unattended group the member folded
 *  is listed here too: ACTIVE_GROUPS_OPENED_KEY alone cannot tell it from one never touched. */
export const ACTIVE_GROUPS_FOLDED_KEY = "af-active-groups-folded";

/** Bound on the stored list: keys of groups that no longer exist are never pruned (the list on
 *  screen can be the previous tenant's for a moment), so the cap alone bounds it. */
export const ACTIVE_GROUPS_FOLDED_MAX = 200;

/** The unattended groups the member OPENED. They start folded, so the
 *  stored value is the opposite of ACTIVE_GROUPS_FOLDED_KEY's: a group nobody touched is
 *  folded without anything recorded. */
export const ACTIVE_GROUPS_OPENED_KEY = "af-active-groups-opened";

/** The opened unattended headings, the toggle, and opening several at once (one call each
 *  would write over the other). Bound the list as queue categories come and go. */
export function useActiveOpenedGroups(): [string[], (key: string) => void, (keys: string[]) => void] {
  const [raw, setRaw] = useFoldValue(ACTIVE_GROUPS_OPENED_KEY);
  const opened = useMemo(() => parse(raw), [raw]);
  const write = (next: string[]) => setRaw(JSON.stringify(next.slice(-ACTIVE_GROUPS_FOLDED_MAX)));
  const toggle = (key: string) => write(opened.includes(key) ? opened.filter((k) => k !== key) : [...opened, key]);
  const open = (keys: string[]) => write([...opened.filter((k) => !keys.includes(k)), ...keys]);
  return [opened, toggle, open];
}

/** The folded group headings, and the toggle. A group key is a remote, a space folder, "o:" or a
 *  queue category, never a session name, so the list is bounded by the groups a member has and a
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
