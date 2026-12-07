// What the lane view (ADR 0143 decision 8) draws around the board's cards: lane order, the order
// inside a lane, what the pane's two filters leave out, the links a card may show and the "as of"
// wording. Pure, so the node vitest project pins it. The lanes themselves are board.ts's.
import { compareText, fmtDateTime } from "../../lib/intl.ts";
import { needsAttention } from "../../lib/sessionview.ts";
import { placeByWorkingCopy } from "../../lib/project.ts";
import { sessionInWorkingSet } from "../../lib/workingSets.ts";
import { prItemOf, safePRURL, sameWorkItem } from "../sessions/sessionLinks.ts";
import { resolveWorkItemRef } from "../workitems/refs.ts";
import { boardCards, laneOf } from "./board.ts";
import type { BoardCard, Lane, LaneVerdict } from "./board.ts";
import type { Repo } from "../repos/store.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";
import type { WorkItem } from "../workitems/read.ts";
import type { Session } from "../../types/session.ts";

/** The order the lanes are drawn in: what waits for the member first. This is not the precedence
 * of ADR 0143 decision 2, which laneOf owns. */
export const LANE_ORDER: readonly Lane[] = ["needs_you", "ready", "in_review", "in_progress", "todo", "done"];

export interface LaneEntry {
  card: BoardCard;
  verdict: LaneVerdict;
}

export interface LaneGroup {
  lane: Lane;
  entries: LaneEntry[];
}

export interface LaneFilter {
  /** The active working set; null = no filter. */
  set: WorkingSet | null;
  repos: Repo[];
  showStopped: boolean;
}

/** The non-empty lanes with their cards.
 *
 * Both filters run on the assembled cards, never on the session list: a card that lost a session
 * before assembly would change lane (a ticket someone works on would read To do). */
export function laneGroups(sessions: Session[], items: WorkItem[], { set, repos, showStopped }: LaneFilter): LaneGroup[] {
  let inSet: Set<string> | null = null;
  if (set) {
    const byFolder = new Map(repos.map((r) => [r.name, r]));
    inSet = new Set(
      placeByWorkingCopy(sessions, repos, set)
        .filter((s) => sessionInWorkingSet(set, s, byFolder))
        .map((s) => s.name),
    );
  }
  const lanes = new Map<Lane, LaneEntry[]>();
  for (const card of boardCards(sessions, items)) {
    // A card nobody drives belongs to no working copy, so a working set does not narrow it.
    if (inSet && card.sessions.length && !card.sessions.some((s) => inSet.has(s.name))) continue;
    // A stopped session with no work item is only a session, so it follows the grid's toggle;
    // one that still holds a question stays.
    if (!showStopped && card.type === "session" && card.sessions.every((s) => !s.alive && !needsAttention(s))) continue;
    const verdict = laneOf(card);
    const list = lanes.get(verdict.lane);
    if (list) list.push({ card, verdict });
    else lanes.set(verdict.lane, [{ card, verdict }]);
  }
  // By identity: age never orders cards (ADR 0143 decision 6), and the session list's order must
  // not move them either.
  return LANE_ORDER.flatMap((lane) => {
    const entries = lanes.get(lane);
    return entries ? [{ lane, entries: entries.sort((a, b) => compareText(a.card.id, b.card.id)) }] : [];
  });
}

/** The URL a pull request of the board may link to: a PR page of that very pull request. The value
 * is as received from a tracker or an Agent, so anything else gives no link. */
export function boardPRURL(pr: { provider: string; key: string; url: string }): string | null {
  const safe = safePRURL(pr.url);
  const named = safe ? prItemOf(safe) : null;
  return named && sameWorkItem(named, pr.provider, pr.key) ? safe : null;
}

function httpsURL(url: string): string | null {
  try {
    const u = new URL(url);
    return u.protocol === "https:" && !u.username && !u.password ? u.href : null;
  } catch {
    return null;
  }
}

/** The tracker page a card's head may link to. An inbox row's URL is the tracker's own; without a
 * row the address is built from the provider and key, because a session link's URL can be written
 * by an agent. */
export function boardItemURL(card: BoardCard, items: WorkItem[]): string | null {
  if (card.type === "session") return null;
  if (card.type === "pr") return boardPRURL(card);
  if (card.item) return httpsURL(card.item.url);
  return httpsURL(resolveWorkItemRef({ provider: card.provider, key: card.key }, items).item.url);
}

/** "hh:mm" for today, with the date for any other day: a stale fact must not read as this
 * morning's. */
export function asOfText(at: number, now: number = Date.now()): string {
  const d = new Date(at);
  const hm = { hour: "2-digit", minute: "2-digit" } as const;
  return fmtDateTime(d, d.toDateString() === new Date(now).toDateString() ? hm : { month: "2-digit", day: "2-digit", ...hm });
}
