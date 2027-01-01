// What the "Archive stopped sessions in worktrees…" dialog lists and may send (#5354) — pure
// functions only, so the node vitest project pins them.
//
// The dialog's list is a preview. The Agent judges every named session again under its
// lifecycle gate (POST /sessions/archive-stopped), so what is decided here is only what is worth
// offering: a session this function calls eligible can still be skipped there, never the other
// way round. The reasons below mirror the Agent's skip codes so the two read alike.
import { agentOf } from "../../agents/registry.ts";
import { compareText } from "../../lib/intl.ts";
import { sessionFolder, sessionsActedOnInFolder, sessionsInFolder } from "../../lib/project.ts";
import { sessionInWorkingSet } from "../../lib/workingSets.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";
import { repoGroupId } from "../overview/overview.ts";
import type { Repo } from "../repos/store.ts";
import type { Session } from "../../types/session.ts";
import { needsMember } from "./active.ts";

/** Why a session in a worktree is not offered. The Agent's skip code of the same name, so the
 *  dialog words a client-side skip and a server-side one with the same string. */
export type ArchiveSkipReason = "live" | "locked" | "terminal" | "needs_member" | "moving" | "unverified";

export interface ArchiveWorktreeSkip {
  session: Session;
  reason: ArchiveSkipReason;
}

/** One linked worktree and the sessions that were verified to run in it. */
export interface ArchiveWorktree {
  /** The worktree's folder under ~/repos: the identity, never the branch (a branch is renamed
   *  while the folder stays). */
  folder: string;
  branch: string;
  /** Stopped sessions that may be archived, newest first. */
  eligible: Session[];
  skipped: ArchiveWorktreeSkip[];
}

/** The slot's stop cannot be proven from the Console either: the Agent leaves every Managed slot
 *  and every OpenCode Terminal slot alone (its `unverified`), and the member archives those one by
 *  one. Listing them as eligible would only offer what is skipped. */
const stopUnprovable = (s: Session): boolean => s.driver === "managed" || (s.driver !== "managed" && agentOf(s.kind).caps.runsWithoutPane);

export function skipReason(s: Session): ArchiveSkipReason | "" {
  if (s.kind === "shell" || s.kind === "ssm") return "terminal";
  if (s.alive) return "live";
  if (s.locked) return "locked";
  if (s.moving || s.movedTo || s.retired) return "moving";
  if (needsMember(s)) return "needs_member";
  if (stopUnprovable(s)) return "unverified";
  return "";
}

/** A path as one spelling: duplicate slashes and "." segments gone, no trailing slash. Enough for
 *  the Agent's own spellings of one directory; symlinks are not resolved here. */
const cleanPath = (p: string): string => {
  const out = p.split("/").filter((seg, i) => seg !== "." && (seg !== "" || i === 0));
  return out.join("/").replace(/\/+$/, "");
};

/** Both rows name the same current path and checkout ID. The session's checkout ID is read
 *  from that path, so this cannot establish which checkout the session started in. */
export function matchesWorktreePathAndId(s: Session, r: Repo): boolean {
  const dir = s.dir || "";
  return !!s.workingCopyId && s.workingCopyId === r.workingCopyId && !!dir && !!r.path &&
    !dir.split("/").includes("..") && cleanPath(dir) === cleanPath(r.path);
}

/** The session runs in this worktree's checkout and nowhere else. The folder name alone proves
 *  nothing (a clone may be called "app@notes"), so the recorded place, the folder match that
 *  predates places (sessionsActedOnInFolder) and the directory must all agree. */
export function runsInWorktree(s: Session, r: Repo): boolean {
  if (s.place && (s.place.kind !== "worktree" || s.place.id !== r.name)) return false;
  // A Dir with a ".." in it is never vouched for, by identity or by folder name: the identity is
  // computed from the spelling (it drops "x/.." lexically) while the directory may since point
  // elsewhere through a link on "x" (#5268), and nothing here can resolve it.
  if ((s.dir || "").split("/").includes("..")) return false;
  // A checkout identity both sides carry decides alone; the path is for rows that have none.
  if (s.workingCopyId && r.workingCopyId) return s.workingCopyId === r.workingCopyId;
  const dir = cleanPath(s.dir || "");
  const path = cleanPath(r.path || "");
  if (dir && path && dir !== path && !dir.startsWith(path + "/")) return false;
  return true;
}

/** The linked worktrees of one Active repository heading with their stopped sessions.
 *
 *  - Only a linked worktree's own row counts: a base checkout's sessions are never offered.
 *  - `groupKey` is the heading's key (the group a worktree falls in is repoGroupId's); a
 *    `folder` narrows to that worktree alone.
 *  - Every session of the worktree is read, not the Active view's scope: one folded under its
 *    parent or older than the recent-stop window is eligible all the same. The active working set
 *    does narrow it, as it narrows every list.
 *  - A worktree with no session at all is left out; one with only skipped sessions stays, with
 *    nothing to select, so the member sees why it offers nothing. */
export function archiveStoppedWorktrees(
  sessions: Session[],
  repos: Repo[],
  set: WorkingSet | null,
  groupKey: string,
  folder = "",
): ArchiveWorktree[] {
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  const out: ArchiveWorktree[] = [];
  for (const r of repos) {
    if (!r.worktree || (folder && r.name !== folder)) continue;
    if (repoGroupId(r.name, byFolder).key !== groupKey) continue;
    // The recorded folder name can be a spelling the Agent resolved anyway (a Dir ending in "/." gives
    // "."), so a session whose stored place and checkout identity both name this worktree counts too.
    const acted = new Set(sessionsActedOnInFolder(sessions, r.name).map((s) => s.name));
    // The identity is computed from the directory's spelling, so it can agree where the directory
    // itself points elsewhere (a link swapped in under a ".." spelling, #5268). It counts only for
    // a Dir that is this worktree's own path once "." and duplicate slashes are gone.
    const mine = sessionsInFolder(sessions, r.name).filter((s) => acted.has(s.name) || matchesWorktreePathAndId(s, r)).filter((s) => runsInWorktree(s, r) && (!set || sessionInWorkingSet(set, s, byFolder)));
    if (mine.length === 0) continue;
    const wt: ArchiveWorktree = { folder: r.name, branch: r.branch || "", eligible: [], skipped: [] };
    for (const s of mine) {
      const reason = skipReason(s);
      if (reason) wt.skipped.push({ session: s, reason });
      else wt.eligible.push(s);
    }
    out.push(wt);
  }
  // By creation time like the tree's worktrees (a folder's slug is random), the name breaking ties.
  const created = new Map(repos.map((r) => [r.name, r.createdAt || ""]));
  out.sort((a, b) => compareText(created.get(a.folder) || "", created.get(b.folder) || "") || compareText(a.folder, b.folder));
  return out;
}

/** The dialog scope a session's own menu may open: the session's linked worktree, and only when
 *  the same check the dialog runs lists this session in it and offers something to archive.
 *  Null for a base checkout, a folder the list does not know, or a session the dialog would not
 *  show (outside the working set, a Dir the identity cannot vouch for). */
export function sessionArchiveScope(
  s: Session,
  sessions: Session[],
  repos: Repo[],
  set: WorkingSet | null,
): { groupKey: string; label: string; folder: string } | null {
  const folder = sessionFolder(s);
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  const r = byFolder.get(folder);
  if (!r || !r.worktree) return null;
  const g = repoGroupId(folder, byFolder);
  const wt = archiveStoppedWorktrees(sessions, repos, set, g.key, folder)[0];
  if (!wt || wt.eligible.length === 0) return null;
  if (!wt.eligible.some((e) => e.name === s.name) && !wt.skipped.some((k) => k.session.name === s.name)) return null;
  return { groupKey: g.key, label: g.label, folder };
}

/** The names to send for the selected worktrees: the eligible sessions of those worktrees, each
 *  once. Nothing outside the selection, and nothing the preview did not offer. */
export function archiveSelection(worktrees: ArchiveWorktree[], selected: ReadonlySet<string>): string[] {
  const names = new Set<string>();
  for (const w of worktrees) if (selected.has(w.folder)) for (const s of w.eligible) names.add(s.name);
  return [...names];
}

/** The Agent bounds one request (archiveStoppedMaxNames). */
export const ARCHIVE_BATCH = 100;

export function archiveBatches(names: string[], size = ARCHIVE_BATCH): string[][] {
  const out: string[][] = [];
  for (let i = 0; i < names.length; i += size) out.push(names.slice(i, i + size));
  return out;
}

/** One session's outcome, as the Agent answers it. */
export interface ArchiveResult {
  name: string;
  outcome: "archived" | "skipped" | "failed";
  /** A skip code, or for a failure the error text. */
  reason?: string;
}

/** The tally the dialog shows. `results` keeps the order of the request. */
export interface ArchiveOutcome {
  results: ArchiveResult[];
  archived: number;
  skipped: number;
  failed: number;
}

export const EMPTY_OUTCOME: ArchiveOutcome = { results: [], archived: 0, skipped: 0, failed: 0 };

export function addResults(into: ArchiveOutcome, results: ArchiveResult[]): ArchiveOutcome {
  const all = [...into.results, ...results];
  return {
    results: all,
    archived: all.filter((r) => r.outcome === "archived").length,
    skipped: all.filter((r) => r.outcome === "skipped").length,
    failed: all.filter((r) => r.outcome !== "archived" && r.outcome !== "skipped").length,
  };
}

/** What the request's answer says about each name sent. A name the answer does not mention, or a
 *  body that is not an answer at all, is a failure: nothing is known to have been archived. */
export function resultsOf(sent: string[], body: unknown): ArchiveResult[] {
  const list = (body as { results?: unknown } | null)?.results;
  const said = new Map<string, ArchiveResult>();
  if (Array.isArray(list)) {
    for (const r of list as ArchiveResult[]) {
      if (r && typeof r.name === "string" && (r.outcome === "archived" || r.outcome === "skipped" || r.outcome === "failed")) said.set(r.name, r);
    }
  }
  return sent.map((name) => said.get(name) ?? { name, outcome: "failed", reason: "no_answer" });
}
