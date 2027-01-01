// Rotation across running sessions — the selection rule behind the phone's swipe gesture
// (app/App.tsx).
//
// This module is PURE (no store, no DOM) so it can be unit-tested in the node vitest
// project; the side-effecting part that actually opens a pane lives in sessions/open.ts
// (the same split as workingSets.ts vs workingSetsStore.ts).
//
// Candidates and order (respecting the working sets of docs/log/52):
// - Only alive agent sessions. A stopped one is not a switch target; it needs a decision to
//   resume. A shell / ssm session is a terminal, not a conversation to skim through.
// - When a working set is selected, follow the rail's scoping of it (railOrder), so the
//   rotation covers exactly what the left rail shows.
// - The order is the left rail's, top to bottom (railOrder), so a swipe lands on the row
//   next to the current one. The raw GET /api/sessions order (newest first across every
//   folder) stopped matching the rail once worktrees nested by lineage.
import { repoInSet, sessionInSet } from "../../lib/workingSets.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";
import { orphanSessions, placeByWorkingCopy, railNodeSessions, repoTree, spaceGroups, storedSession } from "../../lib/project.ts";
import type { Repo } from "../repos/store.ts";
import type { Session } from "../../types/session.ts";

/** Every session in the order the left rail lists it: the repo tree depth first (a node's own
 *  sessions, then its nested worktrees), then the Spaces section, then the other-sessions
 *  section. Fold state and the
 *  rail's search box are ignored — a folded node still holds its place.
 *
 *  Shells and SSM logins are in it although the Sessions view no longer lists them: this order is
 *  a position for the swipe to step on from, and a shell pane has to keep the place it always had.
 *
 *  A working set scopes it the way the rail does (ProjectTree / OtherSessionsSection): a repo
 *  root is in or out by repoInSet with its whole subtree, and only the repo-less sessions go
 *  through sessionInSet. Filtering every session by sessionInSet instead disagrees with the
 *  rail both ways: a directly assigned session in an out-of-set repo, and a worktree whose
 *  folder carries no "@<base>". set=null means no scope. */
export function railOrder(rawSessions: Session[], repos: Repo[], set: WorkingSet | null, shown?: ReadonlySet<string>): Session[] {
  // Grouped by the placed rows (a session started through a link sits in its copy), listed as stored.
  const sessions = placeByWorkingCopy(rawSessions, repos, set);
  const out: Session[] = [];
  const byName = new Map(sessions.map((s) => [s.name, s]));
  repoTree(repos, rawSessions, shown)
    .filter((t) => !set || repoInSet(set, t.repo))
    .forEach((t) => out.push(...railNodeSessions(t, sessions, byName, true, shown)));
  for (const g of spaceGroups(sessions, true, shown)) out.push(...g.sessions.filter((s) => !set || sessionInSet(set, s)));
  out.push(...orphanSessions(rawSessions, repos, true, shown, set).filter((s) => !set || sessionInSet(set, s)));
  return out.map(storedSession);
}

const terminalKind = (s: Session) => s.kind === "shell" || s.kind === "ssm";

/** The rotation candidates, in rail order (railOrder, already scoped to the working set).
 *
 *  `elsewhere` names the sessions open in other panes. Opening one of those focuses the pane that
 *  has it, so landing on it would change or activate a pane the finger is not on. */
export function rotatableSessions(order: Session[], elsewhere?: ReadonlySet<string>): Session[] {
  return order.filter((s) => !!s.alive && !terminalKind(s) && !elsewhere?.has(s.name));
}

export interface RotateTarget {
  session: Session;
  /** Zero-based position of the destination (the toast renders it as "2/3"). */
  index: number;
  total: number;
}

/** The destination delta steps on from current, wrapping at either end.
 *
 * - When current is not a candidate but sits in `order` (a shell, a stopped session), step
 *   from its place there: forward lands on the first candidate below it, back on the first
 *   above it, as the rail reads. `order` must be scoped like `list` (railOrder with the same
 *   set), or a session outside the set would step from a position the rail does not show.
 * - Otherwise (not a session pane at all, or in another working set) start from the head when
 *   moving forward and from the tail when moving back.
 * - When the destination would be where we already are (only one candidate), return null and
 *   do nothing. */
export function rotateTarget(
  list: Session[],
  current: string | null | undefined,
  delta: number,
  order: Session[] = list,
): RotateTarget | null {
  if (list.length === 0 || delta === 0) return null;
  const at = list.findIndex((s) => s.name === current);
  if (list.length === 1) return at === 0 ? null : { session: list[0], index: 0, total: 1 };
  let base = at;
  if (at < 0) {
    const pos = order.findIndex((s) => s.name === current);
    // Candidates above current: forward starts just before the first one below it.
    const above = pos < 0 ? 0 : list.filter((s) => order.indexOf(s) < pos).length;
    base = delta > 0 ? above - 1 : above;
  }
  // Double mod so a negative |delta| > list.length still cannot produce a negative index
  // (same as layout/nav).
  const i = (((base + delta) % list.length) + list.length) % list.length;
  return { session: list[i], index: i, total: list.length };
}

/** The sessions open in cells other than `activeId`, background tabs included. One that is also
 *  open in the active cell still counts: an open goes to the first pane that has it.
 *
 *  Only the views an open would focus count (sameTarget in layout/ops.ts): a split pane that moved
 *  on to Home or a file keeps the `session` it showed before, and that session is free to open. */
export function sessionsElsewhere(
  cells: readonly { id: string; views: readonly Parameters<typeof rotationCurrent>[0][] }[],
  activeId: string,
  sessions: Session[],
): Set<string> {
  const names = cells.filter((c) => c.id !== activeId).flatMap((c) =>
    c.views.filter((v) => v?.content.kind === "terminal" || v?.content.kind === "imagegen").map((v) => rotationCurrent(v, sessions)),
  );
  return new Set(names.filter((n): n is string => !!n));
}

/** The session a pane stands for in the rotation. An image-studio pane has no session of its
 *  own; it stands for the session bound to its studio, or a swipe from it would start over at
 *  the head of the list — which is usually that same session, so the swipe did nothing. */
export function rotationCurrent(
  pane: { session?: string | null; content: { kind: string; studioId?: string | null } } | null | undefined,
  sessions: Session[],
): string | null {
  if (!pane) return null;
  if (pane.content.kind === "imagegen") {
    const id = pane.content.studioId;
    return (id && sessions.find((s) => s.studio === id)?.name) || null;
  }
  return pane.session || null;
}
