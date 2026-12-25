// deleteTree — what "delete this working copy" takes with it, graded.
//
// The everyday leftover is a finished spawn: a worktree whose session is stopped, its work
// already in the parent, and three more like it hanging underneath. Removing that by hand is
// one archive plus one delete per copy, in the right order, so it does not get done. This
// turns the subtree the rail ALREADY draws (lib/project.ts repoTree, which nests a worktree
// under the copy whose session spawned it) into a plan the modal can list and run in one go.
//
// The lineage is derived here rather than asked of the Agent for the reason repoTree gives:
// worktree parentage exists nowhere on disk — the folder and branch slugs are random and the
// branch is renamed afterwards — so session metadata is the only link. Listing and deleting
// from the same derivation is what keeps "what the rail shows below this row" and "what the
// run deletes" the same set.
import type { Repo } from "./store.ts";
import type { Session } from "../../types/session.ts";
import type { MsgKey } from "../../lib/i18n/index.ts";
import { childNodes, preselector, sessionsActedOnInFolder, type RepoTreeNode } from "../../lib/project.ts";
import { agentOf } from "../../agents/registry.ts";
import { compareText } from "../../lib/intl.ts";

/** A session the Agent says a copy's delete settles or is refused for
 *  (GET api/repos/{name}/delete-sessions). The Agent follows a link into the folder; the spelt
 *  paths the rail groups by cannot (#7042). */
export interface DeleteSession {
  name: string;
  label: string;
  kind: string;
  /** The delete takes it along. False for one that only may run here, or is archived: the delete
   *  can neither stop nor settle it. */
  settles: boolean;
  running: boolean;
  locked: boolean;
}

/**
 * safe    — nothing is lost by removing it: clean, nobody working in it, and its commits are in the
 *           parent or on a remote.
 * review  — removable, but something goes with it (uncommitted, unpushed, or kept nowhere else).
 * blocked — the Agent will refuse it (a lock, a live session), and no force flag gets past that.
 */
export type CopyGrade = "safe" | "review" | "blocked";

/** One working copy's row in the plan. */
export interface CopyPlan {
  repo: Repo;
  /** True when the rail shows this copy elsewhere: it was started from a copy in this subtree
   *  but sits outside the subtree's group. It is still part of what this action covers. */
  detached: boolean;
  /** The rail filter keeps this row out of the initial selection (preselector), whatever its
   *  grade; the member can still tick it. */
  unmatched: boolean;
  /** 0 = the copy that was right-clicked; each nested worktree adds one. */
  depth: number;
  /** Sessions the delete acts on or is refused for, as the Agent lists them; without that list,
   *  the ones the rail holds as living in this copy. */
  sessions: Session[];
  /** Stopped sessions to archive (the shelf keeps the conversation). */
  archive: Session[];
  /** Stopped shell/ssm sessions to forget — no conversation worth shelving. */
  forget: Session[];
  /** Live sessions holding this copy open. They are what the "stop them first" tick acts
   *  on: the copy's DELETE is asked to stop them (sessionsToStop) and settles them with the
   *  stopped ones. */
  alive: Session[];
  grade: CopyGrade;
  /** Live sessions are the ONLY thing blocking this row, so the "stop them first" tick makes
   *  it actionable. A deletion lock — on the copy or on one of its sessions — never yields to
   *  a flag, and a row held by one is false here however many sessions are running. */
  aliveOnlyBlock: boolean;
  /** The grade and why this row takes once its live sessions are stopped: what deleting
   *  costs with the sessions set aside. Equal to grade/whyKey when nothing is alive. */
  stoppedGrade: CopyGrade;
  stoppedWhyKey: MsgKey | "";
  stoppedWhyCount: number;
  /** i18n key of the one-line "why" under the row; "" when it is plainly safe. Typed so a
   *  key that does not exist in the catalogue fails tsc here rather than printing itself. */
  whyKey: MsgKey | "";
  /** The number that `why` interpolates (sessions, or commits). */
  whyCount: number;
  /** The DELETE needs ?force=true: the Agent refuses a dirty or unpushed worktree without it. */
  force: boolean;
  /** Branch that can go with this copy: a worktree branch already contained in its parent. */
  branch: string;
  /** Working copy the branch delete runs in (the base clone) — the branch is checked out here. */
  branchIn: string;
}

/** Sessions that hold a copy open whatever flags are passed: running, or deletion-locked. */
const blockers = (sessions: Session[]) => ({
  alive: sessions.filter((s) => s.alive),
  locked: sessions.filter((s) => s.locked),
});

type Graded = Pick<CopyPlan, "grade" | "whyKey" | "whyCount">;

/** What deleting this copy would COST, sessions aside — most immediate first: work never
 *  committed cannot be recovered from anywhere, commits the parent does not have are
 *  recoverable only by reflog, and unpushed commits at least exist in the parent's history.
 *
 *  Commits a remote has (`pushed`) are not lost with the folder either. A squash-merged branch
 *  never enters the parent's history, so without this every finished run's worktree would ask
 *  for review, and a hundred of them is a hundred ticks nobody gives. A merged PR alone is no
 *  evidence: the branch can have moved past the PR's head. */
function gradeWork(r: Repo): Graded {
  // Before everything below: a failed read leaves dirty and ahead at zero, which reads as clean,
  // and a base clone's delete has no uncommitted-work check of its own behind this grade.
  if (r.statusOk === false) return { grade: "review", whyKey: "rp.del.why_status_unread", whyCount: 0 };
  if (r.dirty) return { grade: "review", whyKey: "rp.del.why_dirty", whyCount: 0 };
  const rel = r.integration?.relation;
  const ahead = r.ahead || 0;
  if (rel !== "same" && rel !== "contained" && ahead === 0 && r.pushed) {
    return { grade: "safe", whyKey: "rp.del.why_pushed", whyCount: 0 };
  }
  if (rel === "unmerged" || rel === "diverged") {
    return { grade: "review", whyKey: "rp.del.why_unmerged", whyCount: r.integration?.worktreeUnique || 0 };
  }
  if (ahead > 0) return { grade: "review", whyKey: "rp.del.why_unpushed", whyCount: ahead };
  // "unknown" is not "fine": it is the answer when the comparison could not be made at all.
  // A worktree listed without a comparison is one whose parent the Agent could not confirm
  // (a main copy outside ~/repos, a bare or separate git dir): what it holds beyond its own
  // branch is unknown, which is not "nothing".
  if (rel === "unknown" || (r.worktree && !r.integration)) return { grade: "review", whyKey: "rp.del.why_unknown", whyCount: 0 };
  return { grade: "safe", whyKey: "", whyCount: 0 };
}

function gradeCopy(
  r: Repo,
  sessions: Session[],
  /** A live session the delete cannot stop: the "stop them first" tick must not offer the row. */
  unstoppable: boolean,
): Graded & Pick<CopyPlan, "aliveOnlyBlock" | "stoppedGrade" | "stoppedWhyKey" | "stoppedWhyCount"> {
  const { alive, locked } = blockers(sessions);
  const work = gradeWork(r);
  // What the row becomes once its sessions are out of the way is the same question either
  // way, so it is carried on every row: the modal reads it when the "stop them first" tick
  // is on, and it is simply the row's own grade when nothing is running.
  const stopped = {
    stoppedGrade: work.grade,
    stoppedWhyKey: work.whyKey,
    stoppedWhyCount: work.whyCount,
  };
  // Blocked first, and in the order the Agent checks: a locked copy answers 403 before
  // anything else is looked at, so naming a different reason would send the user to fix
  // the wrong thing.
  if (r.locked) return { grade: "blocked", whyKey: "rp.del.why_locked", whyCount: 0, aliveOnlyBlock: false, ...stopped };
  if (alive.length) {
    // A lock on one of the sessions outlives stopping the others, so a row holding both is
    // blocked for good — the tick must not offer to unblock what it cannot.
    return {
      grade: "blocked",
      whyKey: "rp.del.why_alive",
      whyCount: alive.length,
      aliveOnlyBlock: locked.length === 0 && !unstoppable,
      ...stopped,
    };
  }
  if (locked.length) {
    return { grade: "blocked", whyKey: "rp.del.why_session_locked", whyCount: locked.length, aliveOnlyBlock: false, ...stopped };
  }
  return { ...work, aliveOnlyBlock: false, ...stopped };
}

/** Whether this copy's branch may be deleted along with it. */
function branchOf(r: Repo): { branch: string; branchIn: string } {
  const rel = r.integration?.relation;
  // Only a worktree's own branch, only when the parent's history already contains it, and
  // only when we know which copy to run the delete in — the branch is checked out HERE, so
  // it can only be deleted from the parent clone, after this worktree is gone.
  if (!r.worktree || !r.branch || !r.parent) return { branch: "", branchIn: "" };
  if (rel !== "same" && rel !== "contained") return { branch: "", branchIn: "" };
  return { branch: r.branch, branchIn: r.parent };
}

/** An Agent entry as a session row: the rail's own row for the name when it has one, with what the
 *  Agent says about running and lock. */
function listedSession(e: DeleteSession, sessions: Session[]): Session {
  const known = sessions.find((s) => s.name === e.name) ?? { name: e.name, kind: e.kind as Session["kind"], title: e.label };
  return { ...known, alive: e.running, locked: e.locked };
}

/** Flattens the rail's subtree into rows, the right-clicked copy first (pre-order). `listed` holds
 *  the Agent's sessions per copy; a copy it has no entry for falls back to the rail's own match. */
export function planTree(
  node: RepoTreeNode,
  sessions: Session[],
  depth = 0,
  seen: Set<string> = new Set(),
  detached = false,
  listed?: ReadonlyMap<string, DeleteSession[]>,
): CopyPlan[] {
  const r = node.repo;
  // A copy is reachable twice when the rail displays it under the root but its lineage
  // runs through a grouped copy (RepoTreeNode.detached): plan it once, at the first stop.
  if (seen.has(r.name)) return [];
  seen.add(r.name);
  // The delete stops or shelves these, so the Agent's list is the one to show. An Agent without it
  // leaves the rail's match (sessionsActedOnInFolder), less any it now reads another copy's
  // working-copy id for.
  const agentList = listed?.get(r.name);
  const mine = agentList
    ? agentList.map((e) => listedSession(e, sessions)).sort((a, b) => compareText(b.createdAt || "", a.createdAt || ""))
    : sessionsActedOnInFolder(sessions, r.name).filter((s) => !(s.workingCopyId && r.workingCopyId && s.workingCopyId !== r.workingCopyId));
  // One the delete does not settle is listed only for running or a lock, so it is never "stopped".
  const left = new Set(agentList?.filter((e) => !e.settles).map((e) => e.name));
  const stopped = mine.filter((s) => !s.alive && !s.locked);
  const { branch, branchIn } = branchOf(r);
  const row: CopyPlan = {
    repo: r,
    depth,
    sessions: mine,
    // The same split the rail's bulk archive uses: a coding session's conversation goes to
    // the shelf, a shell has none to keep.
    archive: stopped.filter((s) => !agentOf(s.kind).caps.ephemeral),
    forget: stopped.filter((s) => agentOf(s.kind).caps.ephemeral),
    alive: mine.filter((s) => s.alive && !s.locked),
    ...gradeCopy(r, mine, mine.some((s) => s.alive && left.has(s.name))),
    force: !!r.dirty || (r.ahead || 0) > 0,
    branch,
    branchIn,
    detached,
    unmatched: !preselector(node, depth === 0, sessions)(mine),
  };
  return [
    row,
    ...childNodes(node).flatMap((c) => planTree(c, sessions, depth + 1, seen, detached, listed)),
    ...(node.detached ?? []).flatMap((c) => planTree(c, sessions, depth + 1, seen, true, listed)),
  ];
}

/** Ticked when the modal opens: the rows that lose nothing. A row that would take work
 *  with it is left for the user to tick — that tick IS the confirmation the old flow got
 *  from its second "force delete?" dialog. */
export function defaultSelection(plans: CopyPlan[]): Set<string> {
  return new Set(plans.filter((p) => p.grade === "safe" && !p.unmatched).map((p) => p.repo.name));
}

/** The grade a row actually runs at. `withStop` is the modal's "stop the live sessions
 *  first" tick: it is the only thing that moves a row out of blocked, and only for a row
 *  nothing else holds. Everything that reads a grade to DECIDE goes through here, so the
 *  tick cannot half-apply — a row listed as actionable and a row the run skips would be the
 *  worst of both. */
export const effectiveGrade = (p: CopyPlan, withStop: boolean): CopyGrade =>
  withStop && p.aliveOnlyBlock ? p.stoppedGrade : p.grade;

/** The sessions the run settles with this copy, as the footer counts them. Without the tick
 *  that is the stopped ones only (a live session blocks the row anyway); with it, the live
 *  ones join them — the DELETE stops them and settles them the same way. */
export function sessionsToClear(p: CopyPlan, withStop: boolean): { archive: Session[]; forget: Session[] } {
  if (!withStop || p.alive.length === 0) return { archive: p.archive, forget: p.forget };
  const ephemeral = (s: Session) => agentOf(s.kind).caps.ephemeral;
  return {
    archive: [...p.archive, ...p.alive.filter((s) => !ephemeral(s))],
    forget: [...p.forget, ...p.alive.filter(ephemeral)],
  };
}

/** The live sessions the copy's DELETE is asked to stop (?stop=): the row's live ones with the
 *  tick, none without. The dialog clears no session itself. The Agent stops these only once
 *  nothing else refuses the delete, then settles them with the stopped ones (archive for an AI
 *  session, trash for a shell) and records the AI ones on the worktree's tombstone, so restoring
 *  the copy brings them back. Archiving them here first would make a refused DELETE (a locked
 *  session the dialog never listed, say) leave the copy standing with its sessions archived out
 *  of the list, and off the tombstone (#5639). */
export function sessionsToStop(p: CopyPlan, withStop: boolean): Session[] {
  return withStop ? p.alive : [];
}

/** Live sessions the "stop them first" option could stop: every row held ONLY by a running
 *  session, whatever it would cost once stopped. Gates whether the option is offered at all —
 *  a row that would lose work still needs it (that is when the user is stuck), and the
 *  tick on the row afterwards is the confirmation of the loss. A lock keeps a row out. */
export function stoppableSessions(plans: CopyPlan[]): number {
  return plans.filter((p) => p.aliveOnlyBlock).reduce((n, p) => n + p.alive.length, 0);
}

/** Rows to tick when the "stop them first" tick goes on: the ones held ONLY by a running
 *  session and safe once it is gone. A row that would also take work with it stays for the
 *  user to tick, exactly as it does without the option. Not the visibility rule — see
 *  stoppableSessions. */
export function stopUnblocks(plans: CopyPlan[]): CopyPlan[] {
  return plans.filter((p) => p.aliveOnlyBlock && p.stoppedGrade === "safe" && !p.unmatched);
}

/** Run order: deepest first, so a copy is never removed before the ones nested under it,
 *  and the base clone (which git refuses to remove while a worktree of it is registered)
 *  goes last. Ties keep the listed order. */
export function deleteOrder(plans: CopyPlan[], selected: Set<string>, withStop = false): CopyPlan[] {
  return plans
    .filter((p) => selected.has(p.repo.name) && effectiveGrade(p, withStop) !== "blocked")
    .map((p, i) => ({ p, i }))
    .sort((a, b) => b.p.depth - a.p.depth || a.i - b.i)
    .map(({ p }) => p);
}

/** How many rows the run works on at once. Archives and HTTP round trips dominate a row's
 *  time (the Agent's delete gate is a single lock), so a small pool hides them without piling
 *  requests onto the gate. */
export const DELETE_CONCURRENCY = 3;

/** `deleteOrder` cut into waves that may each run concurrently inside, one wave after the
 *  other: a wave starts only once the deeper one has fully settled, so a copy is never removed
 *  while a worktree nested under it still exists. A base clone (not a linked worktree) is a
 *  wave of its own, last: git refuses to remove it while any worktree of it is registered. */
export function deleteWaves(order: CopyPlan[]): CopyPlan[][] {
  const waves: CopyPlan[][] = [];
  const bases: CopyPlan[] = [];
  for (const p of order) {
    if (!p.repo.worktree) {
      bases.push(p);
      continue;
    }
    const last = waves[waves.length - 1];
    if (last && last[0].depth === p.depth) last.push(p);
    else waves.push([p]);
  }
  if (bases.length) waves.push(bases);
  return waves;
}

/** Runs `fn` over `items` with at most `limit` in flight; resolves once all have settled.
 *  `fn` must not throw (a row's failure is its own result). Items start in list order. */
export async function runPool<T>(items: T[], limit: number, fn: (item: T) => Promise<void>): Promise<void> {
  let next = 0;
  const worker = async () => {
    while (next < items.length) await fn(items[next++]);
  };
  await Promise.all(Array.from({ length: Math.max(1, Math.min(limit, items.length)) }, worker));
}

/** Rows that must not go because a row they depend on stays: `holds` maps a copy to the copies
 *  that have to go with it (Clear finished runs: the copies holding sessions a run started from
 *  this one). Deleting the copy archives its sessions, and a session archived while one it started
 *  stays in a kept copy leaves that one unreachable from its run. A dependency stays when it is
 *  not selected, blocked, or itself held, so this runs to a fixpoint. Copies that depend on each
 *  other (a session started into a copy it was itself started from) have no order that keeps the
 *  rule, so they are held outright. Depends on the SELECTION. */
export function heldByDependents(
  plans: CopyPlan[],
  selected: ReadonlySet<string>,
  holds: ReadonlyMap<string, readonly string[]>,
  withStop = false,
): Set<string> {
  const byName = new Map(plans.map((p) => [p.repo.name, p]));
  const goes = (name: string) => {
    const p = byName.get(name);
    return !!p && selected.has(name) && effectiveGrade(p, withStop) !== "blocked";
  };
  const held = new Set<string>();
  const reaches = (from: string, to: string, seen: Set<string>): boolean =>
    (holds.get(from) ?? []).some((d) => d === to || (!seen.has(d) && (seen.add(d), reaches(d, to, seen))));
  for (const name of holds.keys()) if (goes(name) && reaches(name, name, new Set())) held.add(name);
  for (let changed = true; changed; ) {
    changed = false;
    for (const [name, deps] of holds) {
      if (held.has(name) || !goes(name)) continue;
      if (deps.some((d) => !goes(d) || held.has(d))) {
        held.add(name);
        changed = true;
      }
    }
  }
  return held;
}

/** `order` cut into levels by `holds`: a copy comes after every copy it depends on, so its delete
 *  can check that they went first. Rows outside `holds` are level 0. */
export function holdLevels(order: CopyPlan[], holds: ReadonlyMap<string, readonly string[]>): CopyPlan[][] {
  const level = new Map<string, number>();
  const of = (name: string, seen: Set<string>): number => {
    const known = level.get(name);
    if (known !== undefined) return known;
    if (seen.has(name)) return 0;
    seen.add(name);
    const deps = holds.get(name) ?? [];
    const l = deps.length === 0 ? 0 : 1 + Math.max(...deps.map((d) => of(d, seen)));
    level.set(name, l);
    return l;
  };
  const out: CopyPlan[][] = [];
  for (const p of order) {
    const l = of(p.repo.name, new Set());
    (out[l] ??= []).push(p);
  }
  return out.filter((rows) => rows.length > 0);
}

/** A base clone cannot go while any linked worktree of it survives — the Agent answers
 *  has_worktrees, and no force flag passes it. The rail nests a base's whole group under
 *  it, so "every other row in this plan is going too" is exactly the condition. It depends
 *  on the SELECTION, so it is recomputed as the user ticks rather than baked into the grade. */
export function baseBlockedByWorktrees(plans: CopyPlan[], selected: Set<string>, withStop = false): boolean {
  const root = plans[0];
  if (!root || root.repo.worktree) return false;
  if (!selected.has(root.repo.name)) return false;
  return plans.slice(1).some((p) => !selected.has(p.repo.name) || effectiveGrade(p, withStop) === "blocked");
}

export interface RunSummary {
  copies: number;
  archive: number;
  forget: number;
  branches: number;
  /** Rows that need force=true — the count the warning line shows. */
  force: number;
  /** Live sessions the run will stop on its way through (0 without the tick). */
  stop: number;
}

export function summarize(
  plans: CopyPlan[],
  selected: Set<string>,
  withBranches: boolean,
  withStop = false,
): RunSummary {
  const rows = deleteOrder(plans, selected, withStop);
  const cleared = rows.map((p) => sessionsToClear(p, withStop));
  return {
    copies: rows.length,
    archive: cleared.reduce((n, c) => n + c.archive.length, 0),
    forget: cleared.reduce((n, c) => n + c.forget.length, 0),
    branches: withBranches ? rows.filter((p) => p.branch).length : 0,
    force: rows.filter((p) => p.force).length,
    stop: withStop ? rows.reduce((n, p) => n + p.alive.length, 0) : 0,
  };
}
