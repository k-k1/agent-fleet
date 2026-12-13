// What the Auto-run view's actions act on. They reuse the repository tree's stop and delete
// plans (features/repos), so a run is handed to them as the same RepoTreeNode shape the rail
// builds, plus a filter that keeps a member's own session in a shared copy out of the scope.
import type { Repo } from "../repos/store.ts";
import type { Session } from "../../types/session.ts";
import { sessionFolder, sessionPlaceKey, sessionsInFolder, worktreeOwners, type RepoTreeNode } from "../../lib/project.ts";
import { runRootName, type RunRow } from "./runs.ts";

const node = (repo: Repo, children: RepoTreeNode[] = []): RepoTreeNode => ({ repo, children, spine: "" });

/** The run's own sessions: the run and what it started. */
export const runSessions = (run: RunRow): Session[] => [run.root, ...run.children];

/** The copy a run works in. A copy the repository list does not name (already deleted) yields a
 *  bare stand-in so the plan still finds the sessions by folder. */
const repoOf = (folder: string, repos: Repo[]): Repo => repos.find((r) => r.name === folder) ?? { name: folder };

/** The live sessions of a run and where they run, for the stop plan; null when none is alive. The
 *  head is the run's own place, any other a reviewer uses hangs under it. A place that is no
 *  working copy (home, where the shared queue bucket starts a run; a space) is a group of its own
 *  (sessionPlaceKey), so a run there can be stopped and never takes a same-named copy's sessions:
 *  the plan is limited to the run's own sessions by name. */
export function runStopScope(run: RunRow, repos: Repo[]): { node: RepoTreeNode; only: Set<string> } | null {
  const live = runSessions(run).filter((s) => s.alive);
  if (live.length === 0) return null;
  const only = new Set(live.map((s) => s.name));
  const rootFolder = sessionPlaceKey(run.root);
  const folders = [...new Set(live.map(sessionPlaceKey))].filter(Boolean);
  const head = folders.includes(rootFolder) ? rootFolder : folders[0];
  if (!head) return null;
  return { node: node(repoOf(head, repos), folders.filter((f) => f !== head).map((f) => node(repoOf(f, repos)))), only };
}

/** The run's own worktree for the delete plan; null when it runs in a base clone, its copy is
 *  unknown, or the run did not create it (see createdWorktree for how that is decided). A member's
 *  worktree a run was later pointed at is not the run's to delete. The dialog archives every
 *  session in the copy, so the row protects manual sessions and other runs when the timestamps
 *  tie or cannot be compared. */
export function runWorktreeNode(run: RunRow, repos: Repo[], sessions: Session[]): RepoTreeNode | null {
  const wt = createdWorktree(run, repos, sessions);
  if (!wt) return null;
  const folder = wt.repo.name;
  const byName = new Map(sessions.map((s) => [s.name, s]));
  const rootSecond = creationSecond(byName.get(run.root.name));
  const hasProtectedSession = sessionsInFolder(sessions, folder).some((s) => {
    const root = runRootName(s, byName);
    if (!root) return true;
    if (root === run.root.name) return false;
    // A name-based tie-break can widen the offer to another run despite the recorded creator.
    const second = creationSecond(s);
    return Number.isNaN(rootSecond) || Number.isNaN(second) || second === rootSecond;
  });
  return hasProtectedSession || leavesRunSessions(folder, sessions) ? null : wt;
}

const creationSecond = (s: Session | undefined): number => Math.floor(Date.parse(s?.createdAt || "") / 1000);

/** Worktrees the run's other sessions created for themselves (a reviewer started in a worktree of
 *  its own). Only the Agent's record counts here: the first-session guess is for the root alone. */
function childWorktrees(run: RunRow, repos: Repo[]): RepoTreeNode[] {
  const out: RepoTreeNode[] = [];
  for (const c of run.children) {
    const repo = repos.find((r) => r.name === sessionFolder(c));
    if (repo?.worktree === true && !repo.createdByState && repo.createdBy === c.name) out.push(node(repo));
  }
  return out;
}

/** The copy the run created, whatever else of the run lives elsewhere. When the Agent recorded the
 *  creating session (`createdBy`) that is the proof: only the run's root counts. A copy without the
 *  record (made before it existed) falls back to the first session still listed there, which is a
 *  guess (the creator may have been archived), so the delete dialog's confirmation stays the check. */
function createdWorktree(run: RunRow, repos: Repo[], sessions: Session[]): RepoTreeNode | null {
  const folder = sessionFolder(run.root);
  const repo = repos.find((r) => r.name === folder);
  if (repo?.worktree !== true) return null;
  // A record that says no session owns the copy, or that cannot be read, is not the missing-record
  // case: the guess below must not stand in for it.
  if (repo.createdByState) return null;
  if (repo.createdBy) {
    if (repo.createdBy !== run.root.name) return null;
    // The record can offer a copy the guess would not (a member's session that sorts first at the
    // same timestamp). The delete dialog archives every session in the copy, so then a session of
    // no run keeps the copy out of the offer rather than being swept up by it.
    if (worktreeOwners(sessions).get(folder)?.name !== run.root.name) {
      const byName = new Map(sessions.map((s) => [s.name, s]));
      if (sessionsInFolder(sessions, folder).some((s) => runRootName(s, byName) === "")) return null;
    }
  } else if (worktreeOwners(sessions).get(folder)?.name !== run.root.name) return null;
  return node(repo);
}

/** Whether deleting `folder` would archive a run's session while another session of the same run
 *  stays listed outside it. Those would be unreachable from any run afterwards. Looks at every run
 *  with a session in the copy, not only the one asking. `gone` names sessions about to be archived
 *  elsewhere, which then do not stay listed. */
function leavesRunSessions(folder: string, sessions: Session[], gone: ReadonlySet<string> = new Set()): boolean {
  const byName = new Map(sessions.map((s) => [s.name, s]));
  const roots = new Set<string>();
  for (const s of sessions) if (sessionFolder(s) === folder) roots.add(runRootName(s, byName));
  roots.delete("");
  return sessions.some((t) => sessionFolder(t) !== folder && !gone.has(t.name) && roots.has(runRootName(t, byName)));
}

/** "Clear finished runs": per ended run, the stopped sessions to archive (what the run started
 *  first, the run itself last, so a failure part-way leaves the run listed and retryable), and one
 *  delete plan over the worktrees the ended runs created: the root's, and those its sessions made
 *  for themselves. Every such worktree is offered, whatever became of its PR: a run whose sessions
 *  are archived while its copy stays leaves a worktree no run lists any more, and dozens of those
 *  pile up. The sessions inside an offered copy are left to the dialog, which archives them only
 *  with the copy, so an unticked row keeps its run listed; the dialog's grade decides what is
 *  ticked. A session in a worktree that is not offered and holds only finished runs' sessions
 *  (one created without the Agent's record, say) is not archived either, nor one in a worktree the
 *  repository list does not know yet: either would strand the copy. A worktree another session
 *  also lives in is not offered, and its sessions are archived like any other copy's. Session state is read from `sessions`, so call it with the
 *  latest list. `settled` says the planned archive has run (or been given up on): nothing is
 *  planned any more, so whatever is still listed stays, and the copies of anything it descends from
 *  are not offered. The dialog is already open when the archive settles, and holds those rows back
 *  (and re-checks them right before it deletes) with this. */
export function planClearFinished(
  runs: RunRow[],
  sessions: Session[],
  repos: Repo[],
  reposLoaded = true,
  settled = false,
): { archive: Session[][]; nodes: RepoTreeNode[]; holds: Map<string, string[]> } {
  // Before the first repository list nothing can tell a session's copy from a base clone, and a
  // session with no place recorded names its copy only by folder: hold everything.
  if (!reposLoaded) return { archive: [], nodes: [], holds: new Map() };
  const fresh = new Map(sessions.map((s) => [s.name, s]));
  const ended = runs.filter((r) => r.state === "ended");
  const ownedBy = (r: RunRow) => runSessions(r).flatMap((s) => fresh.get(s.name) ?? []);
  const mine = new Set(ended.flatMap(ownedBy).map((s) => s.name));
  const known = new Set(repos.map((r) => r.name));
  const worktrees = new Set(repos.filter((r) => r.worktree === true).map((r) => r.name));
  // `offered` holds every candidate copy, so its sessions are left to the delete dialog; `heads`
  // only those whose run has nothing left outside the offered copies once the planned archive is
  // done. A run with a session elsewhere that is not planned for archive (alive, locked, or in a
  // copy that is not deleted) keeps its copies and root until a later clear finds it clear.
  const offeredWts: RepoTreeNode[] = [];
  const offered = new Set<string>();
  for (const r of ended) {
    const root = createdWorktree(r, repos, sessions);
    for (const wt of [...(root ? [root] : []), ...childWorktrees(r, repos)]) {
      if (offered.has(wt.repo.name)) continue;
      if (!sessionsInFolder(sessions, wt.repo.name).every((s) => mine.has(s.name))) continue;
      offered.add(wt.repo.name);
      offeredWts.push(wt);
    }
  }
  // Archiving would strand the copy: a worktree that is not offered and holds nothing but the
  // finished runs' sessions ends up with no session and no run listing it, and one the list does
  // not know cannot be told apart from that.
  const strands = (folder: string, s: Session) =>
    (s.place?.kind === "worktree" && !known.has(folder)) ||
    (worktrees.has(folder) && sessionsInFolder(sessions, folder).every((t) => mine.has(t.name)));
  // A session is archived only when it and everything the run started below it can be: an ancestor
  // archived while a descendant stays would leave that descendant unreachable from its run.
  const archive = ended
    .map((r) => {
      const all = ownedBy(r);
      const kids = new Map<string, string[]>();
      for (const s of all) if (s.originSession) kids.set(s.originSession, [...(kids.get(s.originSession) ?? []), s.name]);
      const byName = new Map(all.map((s) => [s.name, s]));
      const ok = (s: Session) => !s.alive && !s.locked && !offered.has(sessionFolder(s)) && !strands(sessionFolder(s), s);
      const clearable = (name: string, seen = new Set<string>()): boolean => {
        const s = byName.get(name);
        if (!s) return false;
        if (seen.has(name)) return true;
        seen.add(name);
        return ok(s) && (kids.get(name) ?? []).every((k) => clearable(k, seen));
      };
      const depth = (s: Session): number => {
        let d = 0;
        for (let c: Session | undefined = s; c?.originSession && d <= all.length; c = byName.get(c.originSession)) d++;
        return d;
      };
      return all.filter((s) => clearable(s.name)).sort((x, y) => depth(y) - depth(x));
    })
    .filter((g) => g.length > 0);
  // Decided from the plan, not from a re-read after the archive: the dialog opens before the
  // archive of the sessions outside the copies has run. Deleting a copy archives its sessions, so
  // it is offered only when nothing they started would stay listed outside it: a session started
  // from one in the copy, neither planned for archive nor in another offered copy. An ancestor
  // that stays is fine (the next clear takes it). A descendant in another offered copy makes this
  // copy wait for that one in the dialog (`holds`); dropping a copy re-checks the rest.
  const planned = new Set(settled ? [] : archive.flat().map((s) => s.name));
  const byName = new Map(sessions.map((s) => [s.name, s]));
  // The run's own edges only (origin=session, as runRootName follows): a member's handoff records
  // where it came from but is not part of the run.
  const parentOf = (c: Session) => (c.origin === "session" && c.originSession ? byName.get(c.originSession) : undefined);
  const ancestorIn = (s: Session, folder: string): boolean => {
    const seen = new Set<string>();
    for (let c = parentOf(s); c && !seen.has(c.name); c = parentOf(c)) {
      seen.add(c.name);
      if (sessionFolder(c) === folder) return true;
    }
    return false;
  };
  let heads = offeredWts;
  for (;;) {
    const folders = new Set(heads.map((wt) => wt.repo.name));
    const next = heads.filter(
      (wt) =>
        !sessions.some(
          (t) => sessionFolder(t) !== wt.repo.name && !planned.has(t.name) && !folders.has(sessionFolder(t)) && ancestorIn(t, wt.repo.name),
        ),
    );
    if (next.length === heads.length) break;
    heads = next;
  }
  const folders = new Set(heads.map((wt) => wt.repo.name));
  const holds = new Map<string, string[]>();
  for (const wt of heads) {
    const deps = new Set<string>();
    for (const t of sessions) {
      const f = sessionFolder(t);
      if (f !== wt.repo.name && folders.has(f) && ancestorIn(t, wt.repo.name)) deps.add(f);
    }
    if (deps.size > 0) holds.set(wt.repo.name, [...deps]);
  }
  // Siblings, not a tree: the delete dialog plans each at depth 0 rather than nesting them under the first.
  return { archive, nodes: heads, holds };
}

/** The names above `name` in its run (its parent, that one's parent, ...), for skipping the
 *  ancestors of a session whose archive failed. */
export function ancestorNames(name: string, sessions: Session[]): string[] {
  const byName = new Map(sessions.map((s) => [s.name, s]));
  const out: string[] = [];
  for (let c = byName.get(name)?.originSession; c && !out.includes(c) && out.length < sessions.length; c = byName.get(c)?.originSession) out.push(c);
  return out;
}

/** Sessions still listed below `name` (what the run started from it, and what those started: the
 *  run's own edges, origin=session, as runRootName follows; a member's handoff is not part of the
 *  run) that are not in `archived`. A session archived in this batch can stay listed until the next refresh, so it is
 *  passed over, but what it started is still looked at. Read from the latest list right before
 *  `name` is archived: a child restored from the shelf meanwhile was not in the plan, and
 *  archiving its parent would leave it outside any run. */
export function survivingDescendants(name: string, sessions: Session[], archived: ReadonlySet<string>): string[] {
  const out: string[] = [];
  const seen = new Set([name]);
  const walk = (n: string) => {
    for (const c of sessions) {
      if (c.origin !== "session" || c.originSession !== n || seen.has(c.name)) continue;
      seen.add(c.name);
      if (!archived.has(c.name)) out.push(c.name);
      walk(c.name);
    }
  };
  walk(name);
  return out;
}
