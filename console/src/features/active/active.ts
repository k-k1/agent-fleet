// What the Active view of the left pane lists, in which group and in what order (ADR 0145) —
// pure functions only (no store, no clock), so the node vitest project pins them.
//
// The Sessions view answers "where": every working copy, running or not. This one answers
// "what is going on now", so a group exists only while it holds a listed session.
//
//   SCOPE  … running sessions; stopped ones that still need the member (stopped on an
//            unanswered exchange, or holding a handoff nobody took); sessions that stopped in the
//            last 24 hours (stoppedRecently); and every descendant of
//            a listed session, stopped or not, so a family is never shown with holes. Shells and
//            SSM logins are the Terminal view's; unattended runs are listed in the trailing groups
//            (unattendedScope).
//   GROUP  … projects first (ADR 0158): a session of a known project is listed there and nowhere
//            else, and the project's coordinator is listed even when it stopped long ago. Then
//            the tree's three sections in the tree's order: repositories (by remote, as the
//            sessions overview groups them), spaces, other. Running unattended families follow,
//            by queue category for auto-run and in one group for schedules (unattendedScope).
//   FOLD   … a parent hides its descendants until the member opens it. The stored value is
//            the OPENED parents, not the folded ones: a parent that gains its first child
//            must start folded without anybody having recorded it.
import { childrenIndex, descendantNames } from "../sessions/family.ts";
import { isWaiting } from "../sessions/waiting.ts";
import { foldFamilies, orderByFamily, repoGroupId } from "../overview/overview.ts";
import type { FoldInfo } from "../overview/overview.ts";
import { placeByWorkingCopy, storedSession, sessionAutoKind, sessionAutoRoot, sessionFolder, listedSpace, withoutTerminals, withoutUnattended } from "../../lib/project.ts";
import { sessionInWorkingSet } from "../../lib/workingSets.ts";
import { compareText } from "../../lib/intl.ts";
import type { Space } from "../spaces/store.ts";
import type { Repo } from "../repos/store.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";
import type { MemoQueue } from "../../types/memo.ts";
import type { Session } from "../../types/session.ts";

export type ActiveGroupKind = "project" | "repo" | "space" | "other" | "autorun" | "schedule";

/** The groups of unattended runs: folded until the member opens them, and their waiting
 *  sessions are not counted on the rail icon (waitingSessions leaves unattended runs out). */
export const isUnattendedKind = (k: ActiveGroupKind): boolean => k === "autorun" || k === "schedule";

export const AUTORUN_GROUP = "u:autorun";
export const SCHEDULE_GROUP = "u:schedule";

/** One heading of the view. */
export interface ActiveGroup {
  /** Identity and React key. Never empty: "o:" is the trailing "other" group. */
  key: string;
  kind: ActiveGroupKind;
  /** Heading text or queue name. Empty when the view supplies the whole heading. */
  label: string;
  /** Tooltip context for an ordinary group, the repository name for a queue heading, or the
   *  project's id for a project heading. */
  hint: string;
  /** Cards in order, after the fold has taken its rows out. */
  sessions: Session[];
  /** Running sessions in the group, counted before the fold: folding a family must not read
   *  as sessions having ended. */
  alive: number;
  /** Every session the group lists, also counted before the fold. */
  total: number;
  /** Sessions in the group that wait for the member's answer, counted before the fold: a
   *  folded heading must still say that something under it needs an answer. */
  waiting: number;
  /** Stopped sessions of this group that left the 24-hour window, counted in one line at the
   *  foot (not listed). Only a group that lists something exists, so none stands alone for them. */
  older: number;
  /** What each card's fold control says. Only names still in `sessions` have an entry. */
  fold: Map<string, FoldInfo>;
  /** Per folded parent, how many of the rows it hides wait for the member's answer. A fold
   *  that kept this to itself would hide the one row the view exists to surface. */
  hiddenWaiting: Map<string, number>;
  /** How deep each card sits under its family's root (0 = a root). One column cannot show
   *  lineage by position alone, so the view indents by this. */
  depth: Map<string, number>;
}

export const OTHER_GROUP = "o:";

/** Resolve the heading's launch targets from the working-copy list, independently of which
 *  sessions are visible. A linked worktree can be the only session's folder in a group. */
export function activeLaunchCopies(repos: Repo[]): Map<string, Repo[]> {
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  const copies = new Map<string, Repo[]>();
  for (const repo of repos) {
    if (repo.worktree || !repo.path?.trim()) continue;
    const { key } = repoGroupId(repo.name, byFolder);
    const group = copies.get(key) ?? [];
    group.push(repo);
    copies.set(key, group);
  }
  for (const group of copies.values()) group.sort((a, b) => compareText(a.name, b.name));
  return copies;
}

/** How long a stopped session stays in the view after the Agent first saw it stopped (ADR 0145
 *  decision 8). Fixed, not a setting. */
export const RECENT_STOP_MS = 24 * 60 * 60 * 1000;

/** How far ahead of the browser's clock a stop may be and still count: the Workspace's clock is
 *  not the browser's, but a stamp further ahead than this is not a stop that just happened. */
export const STOP_SKEW_MS = 60 * 60 * 1000;

// The shape Go's time.RFC3339 parses (the mirror keeps only such a value): a "T" separator and a zone.
const RFC3339 = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/i;

/** Stopped within RECENT_STOP_MS of `now`. A session with no `stoppedAt` (an older Agent, or one
 *  stopped before the Agent stamped it) is never recent: the instant is unknown, and listing it
 *  would make every old stopped session look like it stopped just now. The instant is on the
 *  Workspace's clock and `now` on the browser's, so a small lead (STOP_SKEW_MS) counts as recent and a larger one as unknown. */
export function stoppedRecently(s: Session, now: number): boolean {
  if (s.alive || !s.stoppedAt) return false;
  // RFC3339 names its zone. Date.parse would read a zone-less string in the browser's zone, while
  // the Control Plane's mirror drops it as not a time: the two must agree on "unknown".
  if (!RFC3339.test(s.stoppedAt)) return false;
  const at = Date.parse(s.stoppedAt);
  return Number.isFinite(at) && at - now <= STOP_SKEW_MS && now - at <= RECENT_STOP_MS;
}

/** A stopped session the member still owes something: it stopped on an unanswered exchange,
 *  or it proposed a handoff that has not been taken. */
export const needsMember = (s: Session): boolean => !s.alive && (!!s.carried || !!s.handoffPending);

/** The id of the listed project a session belongs to, "" for none. A project that is not in the
 *  list (deleted, not loaded yet) leaves its sessions where they are listed without one. */
const projectOf = (s: Session, projects: ReadonlySet<string>): string =>
  s.projectId && projects.has(s.projectId) ? s.projectId : "";

const NO_PROJECTS: ReadonlySet<string> = new Set();

/** The sessions the view lists. `shown` is the schedules whose runs the member's own views
 *  list (withoutUnattended); `repos` places a session in the working set the way the tree
 *  does (sessionInWorkingSet). */
export function activeScope(sessions: Session[], set: WorkingSet | null, shown?: ReadonlySet<string>, repos: Repo[] = [], now: number = Date.now(), projects: ReadonlySet<string> = NO_PROJECTS): Session[] {
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  const inSet = (s: Session) => !set || sessionInWorkingSet(set, s, byFolder);
  // Unattended is decided against the whole list: a run's child is unattended through a
  // parent the working set may have filtered out.
  const mine = withoutTerminals(withoutUnattended(sessions, shown));
  const keep = new Set(mine.filter((s) => (s.alive || needsMember(s) || stoppedRecently(s, now)) && inSet(s)).map((s) => s.name));
  // Descendants are walked through every session, the ones outside the set included, and the
  // set is applied to the result: a generation the set leaves out must not cut off the ones
  // below it that the set holds.
  for (const n of descendantNames([...keep], mine)) keep.add(n);
  // The way into the project: its coordinator stays listed however long ago it stopped. Added
  // after the walk, so it does not drag its stale children back in with it.
  for (const s of mine) if (s.coordinator && projectOf(s, projects) && inSet(s)) keep.add(s.name);
  return mine.filter((s) => keep.has(s.name) && inSet(s));
}

/** The stopped sessions the view does not list because they left the window (or carry no
 *  `stoppedAt`): the ones each group's footer counts. */
export function olderStopped(sessions: Session[], set: WorkingSet | null, shown?: ReadonlySet<string>, repos: Repo[] = [], now: number = Date.now(), projects: ReadonlySet<string> = NO_PROJECTS): Session[] {
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  const listed = new Set(activeScope(sessions, set, shown, repos, now, projects).map((s) => s.name));
  return withoutTerminals(withoutUnattended(sessions, shown)).filter(
    (s) => !s.alive && !listed.has(s.name) && (!set || sessionInWorkingSet(set, s, byFolder)),
  );
}

/** The running unattended sessions and every descendant of one, for the two trailing groups. A
 *  stopped run whose child still runs is not listed itself, as activeScope does not list a
 *  stopped parent: the child is then a root of its group. Nothing stopped is listed for the
 *  member's attention. What `shown` hands back to the member's own views
 *  is not unattended (sessionAutoKind answers "") and is listed in its repository, never twice. */
export function unattendedScope(sessions: Session[], set: WorkingSet | null, shown?: ReadonlySet<string>, repos: Repo[] = []): Session[] {
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  const inSet = (s: Session) => !set || sessionInWorkingSet(set, s, byFolder);
  const byName = new Map(sessions.map((s) => [s.name, s] as const));
  const mine = withoutTerminals(sessions).filter((s) => sessionAutoKind(s, byName, shown) !== "");
  const keep = new Set(mine.filter((s) => s.alive && inSet(s)).map((s) => s.name));
  for (const n of descendantNames([...keep], mine)) keep.add(n);
  return mine.filter((s) => keep.has(s.name) && inSet(s));
}

/** The members whose parent link is cut so that the group's lineage is a forest. A corrupted
 *  originSession cycle has no root: left alone, every member is a folded child of another and
 *  the whole family is off screen with nothing to open. One link per cycle is cut, at the
 *  member with the smallest name, so the choice does not move between polls. */
export function cycleCuts(sessions: Session[]): Set<string> {
  const byName = new Map(sessions.map((s) => [s.name, s] as const));
  const parentOf = (name: string): string | undefined => {
    const p = byName.get(name)?.originSession;
    return p && p !== name && byName.has(p) ? p : undefined;
  };
  const cuts = new Set<string>();
  const done = new Set<string>();
  for (const s of sessions) {
    const path: string[] = [];
    const at = new Map<string, number>();
    let cur: string | undefined = s.name;
    while (cur !== undefined && !done.has(cur) && !at.has(cur)) {
      at.set(cur, path.length);
      path.push(cur);
      cur = parentOf(cur);
    }
    if (cur !== undefined && at.has(cur)) {
      const cycle = path.slice(at.get(cur));
      cuts.add(cycle.reduce((a, b) => (b < a ? b : a)));
    }
    for (const n of path) done.add(n);
  }
  return cuts;
}

interface GroupId {
  key: string;
  kind: ActiveGroupKind;
  label: string;
  hint: string;
}

/** The known working copy a "<parent>@<slug>" folder without a row of its own was made from, or
 *  "" when it cannot be shown to belong to one. A name alone proves nothing (a clone may be
 *  called "app@notes"), so when the session records its dir, that dir must sit beside the
 *  parent's own; when it records none, the name is all there is. */
function knownParent(s: Session, folder: string, byFolder: Map<string, Repo>): string {
  for (let at = folder.lastIndexOf("@"); at > 0; at = folder.lastIndexOf("@", at - 1)) {
    const parent = folder.slice(0, at);
    const row = byFolder.get(parent);
    if (!row) continue;
    const dir = (s.dir || "").replace(/\/+$/, "");
    if (dir && row.path) {
      const parentOf = (p: string) => p.slice(0, p.lastIndexOf("/"));
      if (dir !== parentOf(row.path.replace(/\/+$/, "")) + "/" + folder) return "";
    }
    return parent;
  }
  return "";
}

/** The main working copy a worktree's stored place names, "" for anything else. */
const storedParentName = (s: Session): string => (s.place?.kind === "worktree" && s.place.parent) || "";

/** The listed working copy a worktree's stored place names as its parent, or "". */
function storedParent(s: Session, byFolder: Map<string, Repo>): string {
  const parent = storedParentName(s);
  return parent && byFolder.has(parent) ? parent : "";
}

const cutAtLastAt = (folder: string): string => (folder.includes("@") ? folder.slice(0, folder.lastIndexOf("@")) : folder);

/** The folders that some place-less session's folder names, cut at its last "@", as its parent.
 *  Only used while no working-copy list is known: such a folder is a base working copy (a clone
 *  may be called "app@team" and have worktrees "app@team@wip-x"), so it keeps its own name
 *  instead of being cut again. Rows with a stored place say their own parent and are no
 *  evidence; with no evidence the last "@" is cut, so a lone "app@team" reads as a worktree of
 *  "app". Built once per render, not per row. */
function guessedBases(sessions: Session[]): ReadonlySet<string> {
  const out = new Set<string>();
  const worktrees = new Set<string>();
  for (const s of sessions) {
    if (s.place) continue;
    const folder = sessionFolder(s);
    if (s.worktree) worktrees.add(folder);
    if (folder.includes("@")) out.add(cutAtLastAt(folder));
  }
  // A row that says it is a worktree is never a base, whatever its name; a stopped mirror omits
  // the flag, so the rows that carry it are what is used.
  for (const w of worktrees) out.delete(w);
  return out;
}

/** The base working copy a place-less folder belongs to while no list is known. */
const guessedBase = (folder: string, bases: ReadonlySet<string>): string => (bases.has(folder) ? folder : cutAtLastAt(folder));

// The space's name is looked up here rather than through the spaces store's helper: that
// module reaches the api client, and this file has to stay loadable without a browser.
function groupId(s: Session, byFolder: Map<string, Repo>, spaces: Space[], reposKnown: boolean, bases: ReadonlySet<string>, projects: ReadonlyMap<string, string>): GroupId {
  // Membership comes first: a project's session is listed under the project and not again under
  // its repository.
  const project = s.projectId ? projects.get(s.projectId) : undefined;
  if (project !== undefined) return { key: "p:" + s.projectId, kind: "project", label: project, hint: s.projectId! };
  const space = listedSpace(s);
  if (space) return { key: "s:" + space, kind: "space", label: spaces.find((x) => x.folder === space)?.name || space, hint: space };
  const folder = sessionFolder(s);
  // A folder the working-copy list does not know is "other", as it is in the tree: a heading
  // made of a folder that no longer exists would name a place nobody can go to.
  if (folder && byFolder.has(folder)) return { ...repoGroupId(folder, byFolder), kind: "repo" };
  // A worktree folder is "<parent>@<slug>", and the parent can itself contain "@" (a worktree
  // made from a worktree), so the longest known prefix wins. The list can lag behind a session
  // that just started in a new worktree (or behind a tab that was hidden): the parent stands in
  // for the missing row, and the session stays under its repository's heading, not "Other".
  // A row with a stored place says itself whether it is a worktree and of which copy, so the
  // name is guessed only on a row without one: "app@notes" may be a clone of its own.
  const parent = s.place ? storedParent(s, byFolder) : knownParent(s, folder, byFolder);
  if (parent) return { ...repoGroupId(parent, byFolder), kind: "repo" };
  // No list at all (the first load failed or has not answered): nothing can be called "other"
  // yet, so the folder's base names the heading; it moves to the repository's own key once the
  // list arrives.
  if (!reposKnown && folder) {
    const base = s.place ? storedParentName(s) || folder : guessedBase(folder, bases);
    return { key: "c:" + base, kind: "repo", label: base, hint: base };
  }
  return { key: OTHER_GROUP, kind: "other", label: "", hint: "" };
}

type QueueHeading = Pick<MemoQueue, "categoryId" | "category" | "repo" | "categoryPosition">;

const KIND_ORDER: Record<ActiveGroupKind, number> = { project: 0, repo: 1, space: 2, other: 3, autorun: 4, schedule: 5 };

/** The coordinator's family at the head of the group, the rest in the order they came in. A
 *  family is contiguous in orderByFamily's output: the root, then everything below it. */
function coordinatorFirst(ordered: Session[]): Session[] {
  const at = ordered.findIndex((s) => s.coordinator);
  if (at <= 0) return ordered;
  const below = descendantNames([ordered[at].name], ordered);
  let end = at + 1;
  while (end < ordered.length && below.has(ordered[end].name)) end++;
  return [...ordered.slice(at, end), ...ordered.slice(0, at), ...ordered.slice(end)];
}

/** The view, grouped. `expanded` holds the parents the member opened; set=null means no
 *  working set narrows the view. `projects` is the listed projects' labels by id (empty while
 *  they are not known). */
export function activeGroups(
  rawSessions: Session[],
  repos: Repo[],
  spaces: Space[],
  set: WorkingSet | null,
  expanded: ReadonlySet<string> = new Set(),
  shown?: ReadonlySet<string>,
  reposKnown = repos.length > 0,
  now: number = Date.now(),
  queues: readonly QueueHeading[] = [],
  projects: ReadonlyMap<string, string> = new Map(),
): ActiveGroup[] {
  // A session started through a link is placed by its working-copy id where the list is known.
  const sessions = placeByWorkingCopy(rawSessions, repos, set);
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  const bases = reposKnown ? new Set<string>() : guessedBases(sessions);
  const members = new Map<string, { id: GroupId; sessions: Session[] }>();
  const known = new Set(projects.keys());
  for (const s of activeScope(sessions, set, shown, repos, now, known)) {
    const id = groupId(s, byFolder, spaces, reposKnown, bases, projects);
    const g = members.get(id.key) || { id, sessions: [] };
    g.sessions.push(s);
    members.set(id.key, g);
  }
  const allByName = new Map(sessions.map((s) => [s.name, s] as const));
  const queueOrder = new Map([...queues].sort((a, b) =>
    compareText(a.repo, b.repo) ||
    (a.categoryPosition ?? Infinity) - (b.categoryPosition ?? Infinity) ||
    compareText(a.categoryId, b.categoryId),
  ).map((q, i) => [AUTORUN_GROUP + ":" + q.categoryId, { q, i }]));
  for (const s of unattendedScope(sessions, set, shown, repos)) {
    const root = sessionAutoRoot(s, allByName, shown);
    if (!root) continue;
    const autorun = root.origin === "queue";
    // A category the queue list does not name (deleted settings, list not loaded, no category)
    // joins the one generic group, as "Other runs" does in the Auto-run view.
    const named = autorun && root.queueCategoryId ? AUTORUN_GROUP + ":" + root.queueCategoryId : "";
    const key = autorun ? (queueOrder.has(named) ? named : AUTORUN_GROUP) : SCHEDULE_GROUP;
    const q = queueOrder.get(key)?.q;
    const id: GroupId = { key, kind: autorun ? "autorun" : "schedule", label: q?.category || "", hint: q?.repo || "" };
    const g = members.get(id.key) || { id, sessions: [] };
    g.sessions.push(s);
    members.set(id.key, g);
  }
  const olderBy = new Map<string, number>();
  for (const s of olderStopped(sessions, set, shown, repos, now, known)) {
    const key = groupId(s, byFolder, spaces, reposKnown, bases, projects).key;
    olderBy.set(key, (olderBy.get(key) || 0) + 1);
  }
  const out: ActiveGroup[] = [];
  for (const { id, sessions: list } of members.values()) {
    // Everything below reads lineage from these copies, in which a cycle has been opened, and
    // hands the member's own objects back: order, fold, the waiting count and the depth must
    // all see the same forest.
    const cuts = cycleCuts(list);
    // The coordinator leads its group as a root, whatever its own lineage says.
    if (id.kind === "project") for (const s of list) if (s.coordinator) cuts.add(s.name);
    const real = new Map(list.map((s) => [s.name, s] as const));
    const byFamily = orderByFamily(cuts.size ? list.map((s) => (cuts.has(s.name) ? { ...s, originSession: undefined } : s)) : list);
    const ordered = id.kind === "project" ? coordinatorFirst(byFamily) : byFamily;
    // A parent is a parent only inside its group, as in the overview: a child started in
    // another repository is a root under its own heading.
    const { childrenOf } = childrenIndex(ordered);
    const collapsed = new Set([...childrenOf.keys()].filter((name) => !expanded.has(name)));
    const folded = foldFamilies(ordered, collapsed);
    const hiddenWaiting = new Map<string, number>();
    for (const s of folded.sessions) {
      if (!folded.fold.get(s.name)?.hidden) continue;
      const below = descendantNames([s.name], ordered);
      const n = ordered.filter((x) => below.has(x.name) && isWaiting(x)).length;
      if (n > 0) hiddenWaiting.set(s.name, n);
    }
    const byName = new Map(ordered.map((s) => [s.name, s] as const));
    const depth = new Map<string, number>();
    for (const s of folded.sessions) {
      // The cycles are cut, and a self-reference is no parent; the bound is for a list that
      // changes shape in some way nobody thought of.
      let d = 0;
      for (let cur = s; d < ordered.length; d++) {
        const p = cur.originSession;
        const parent = p && p !== cur.name ? byName.get(p) : undefined;
        if (!parent) break;
        cur = parent;
      }
      depth.set(s.name, d);
    }
    out.push({
      ...id,
      sessions: folded.sessions.map((s) => storedSession(real.get(s.name) ?? s)),
      alive: ordered.filter((s) => !!s.alive).length,
      total: ordered.length,
      waiting: ordered.filter((s) => isWaiting(s)).length,
      older: olderBy.get(id.key) || 0,
      fold: folded.fold,
      hiddenWaiting,
      depth,
    });
  }
  // Headings in name order inside each kind, stable while sessions come and go: a list that
  // is watched must not reorder its sections every time something starts.
  out.sort((a, b) => KIND_ORDER[a.kind] - KIND_ORDER[b.kind] ||
    (queueOrder.get(a.key)?.i ?? Infinity) - (queueOrder.get(b.key)?.i ?? Infinity) ||
    compareText(a.label, b.label) || compareText(a.key, b.key));
  return out;
}

/** Which auto-run heading each card on screen sits under (`opened` = the unattended headings
 *  that show their cards): what a later re-filing of the runs is compared with. */
export function visibleRuns(groups: ActiveGroup[], opened: ReadonlySet<string>): Map<string, string> {
  const at = new Map<string, string>();
  for (const g of groups) {
    if (g.kind !== "autorun" || !opened.has(g.key)) continue;
    for (const s of g.sessions) at.set(s.name, g.key);
  }
  return at;
}

/** The auto-run headings that now list a run which `seen` had under another one. */
export function runsMovedInto(seen: ReadonlyMap<string, string>, groups: ActiveGroup[]): string[] {
  return groups
    .filter((g) => g.kind === "autorun" && g.sessions.some((s) => (seen.get(s.name) ?? g.key) !== g.key))
    .map((g) => g.key);
}
