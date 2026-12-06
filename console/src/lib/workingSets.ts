// Working sets (docs/log/52 + ADR 0036) — named groups of { working
// copies, assistant conversations, repo-less sessions } that scope what the
// left rail shows. This module owns the vocabulary: the pure membership
// predicates plus the settings-backed mutations, shared by the rail sections,
// the row menus and the rail-top switcher.
//
// Membership rules (docs/log/52 §1):
// - a base clone belongs by its FOLDER NAME; its worktrees follow the base. A worktree the
//   Agent lists without a parent (it could not settle the parent copy's folder) is assigned by
//   its own folder name instead;
// - a session inherits its working copy's membership (sessionFolder → base);
//   repo-less sessions (shell/ssm, or one whose repo is gone) are assigned
//   directly by session name;
// - a conversation is assigned explicitly by conversation id.
// Dangling references (deleted repo / conversation) are harmless — predicates
// simply stop matching — and are NOT auto-pruned: at read time "not loaded yet"
// and "deleted" are indistinguishable (docs/log/52 §2).
//
// This module is PURE (unit-testable under the node vitest project) — the
// settings-backed selection/mutations live in workingSetsStore.ts.
import { copyByWorkingCopyId, placedOther, sessionFolder } from "./project.ts";
import type { Session } from "../types/session.ts";
import type { Repo } from "../features/repos/store.ts";

export interface WorkingSet {
  /** Immutable id ("w" + 6 chars), minted at creation — renames don't move members. */
  id: string;
  name: string;
  /** Base-clone folder names (~/repos/<name>). A worktree follows its parent; one listed without
   * a parent is named here by its own folder. */
  repos: string[];
  /** Conversation ids (UUID). */
  convs: string[];
  /** Session names ("s…") — repo-less sessions only; others inherit via repos. */
  sessions: string[];
  /** CP schedule ids — direct assignment only; most schedules DERIVE membership
   * from their repo / owner conversation / reuse target (scheduleInSet). */
  schedules: string[];
}

export type WorkingSetField = "repos" | "convs" | "sessions" | "schedules";

const strings = (v: unknown): string[] =>
  Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];

/** Fold whatever the server/localStorage holds into well-formed sets — the
 * hiddenModels-style fail-safe: a broken entry drops, never throws. */
export function normalizeWorkingSets(v: unknown): WorkingSet[] {
  if (!Array.isArray(v)) return [];
  const out: WorkingSet[] = [];
  for (const e of v) {
    if (!e || typeof e !== "object") continue;
    const o = e as Record<string, unknown>;
    if (typeof o.id !== "string" || !o.id || typeof o.name !== "string") continue;
    out.push({
      id: o.id,
      name: o.name,
      repos: strings(o.repos),
      convs: strings(o.convs),
      sessions: strings(o.sessions),
      schedules: strings(o.schedules),
    });
  }
  return out;
}

// Same alphabet/shape family as session ("s…") and conversation ("a…") slugs.
const ID_ALPHABET = "abcdefghijklmnopqrstuvwxyz234567";
export function newWorkingSetId(): string {
  let id = "w";
  const buf = new Uint8Array(6);
  crypto.getRandomValues(buf);
  for (const b of buf) id += ID_ALPHABET[b % ID_ALPHABET.length];
  return id;
}

/** The base-clone part of a working-copy folder name — a worktree folder is
 * "<base>@<slug>" (git.go), so membership can resolve even after the base repo
 * record (or the repo list itself) is gone. */
export function folderBase(folder: string): string {
  const at = folder.indexOf("@");
  return at > 0 ? folder.slice(0, at) : folder;
}

/** The folder name of a working copy given either a bare folder name or an
 * ABSOLUTE workspace path ("/home/dev/repos/<folder>"). A set stores folder
 * names, but the CP stores a schedule's launch target as the agent path it was
 * given, so the two only meet after this reduction — the same tail-segment step
 * sessionFolder does for a session's dir. */
export function folderNameOf(pathOrName: string): string {
  return pathOrName.split("/").filter((x) => x && x !== ".").pop() || "";
}

/** The folder name a working copy belongs to a set by: a base clone by its own
 * name, a worktree by its parent's. A listed worktree whose parent is empty (the Agent names a
 * parent only when it could settle the parent copy's folder) belongs by its OWN folder name, as sessionInSet
 * judges the same place: the "<base>@" prefix of its folder can name an unrelated clone.
 * The prefix is a guess for a path with no list record at all (folderBase). */
export function repoBaseName(r: Pick<Repo, "name" | "worktree" | "parent">): string {
  return r.worktree ? r.parent || r.name : r.name;
}

/** The repository a note is filed under for a working copy the list knows: its base clone,
 * or "" (left for the member to choose) for a worktree that names no parent. A worktree's own
 * folder is never a repository notes are filed under, and its prefix may name another clone. */
export function noteRepoOf(r: Pick<Repo, "name" | "worktree" | "parent">): string {
  return r.worktree && !r.parent ? "" : repoBaseName(r);
}

/** Is a working-copy folder in the set? A folder the list knows is judged as its row is
 * (repoInSet). `repoOf` answers null for a folder whose name the list has but whose directory is
 * another one (a launch target elsewhere): that is no member by its own name, only by the prefix
 * guess. One the list does not know (the list not loaded or empty while the workspace is stopped,
 * a copy that is gone, a path with no row) is a member by its own name (a parentless worktree
 * assigned from its row menu) or, failing that, by its "<base>@" prefix. */
export function folderInSet(
  set: WorkingSet,
  folder: string,
  repoOf?: (folder: string) => Pick<Repo, "name" | "worktree" | "parent"> | undefined | null,
): boolean {
  const repo = repoOf?.(folder);
  // The folder's own name is the row's: for a directory that is not the row, it names no member.
  if (repo === null) return folderBase(folder) !== folder && set.repos.includes(folderBase(folder));
  return repo ? repoInSet(set, repo) : set.repos.includes(folder) || set.repos.includes(folderBase(folder));
}

/** A path without "." segments, repeated or trailing slashes, so the spellings of one directory
 * compare equal. ".." is left alone: the Agent resolves it against the real tree. */
const cleanPath = (p: string): string => {
  const segs = p.split("/").filter((x) => x && x !== ".");
  return (p.startsWith("/") ? "/" : "") + segs.join("/");
};

/** The list row a schedule's launch target names: the row, undefined when the list has none of
 * that name, or null when the list has a row of that name but the target is a different directory.
 * The CP holds the target as the path it was given, so a path must be the row's own path: a
 * same-named directory elsewhere is not that row and must not inherit its parent. A bare folder
 * name matches by name; a home-relative path ("repos/<folder>"), which the Agent resolves against
 * the home directory, by exactly "repos/<folder>". */
export function repoAtTarget<R extends Pick<Repo, "name" | "path">>(repos: readonly R[], folder: string, target?: string): R | undefined | null {
  const r = repos.find((x) => x.name === folder);
  if (!r || !target || !target.includes("/") || !r.path) return r;
  const t = cleanPath(target);
  const p = cleanPath(r.path);
  // The Agent builds a row from "<home>/repos/<folder>", so a relative target is that row only
  // as "repos/<folder>"; any other relative spelling ("./app@topic") is a directory of its own.
  const same = t.startsWith("/") ? t === p : t === "repos/" + r.name;
  return same ? r : null;
}

export function repoInSet(set: WorkingSet, r: Pick<Repo, "name" | "worktree" | "parent">): boolean {
  return set.repos.includes(repoBaseName(r));
}

/** A session is in the set directly (repo-less assignment) or by inheriting its
 * working copy's membership — resolved without the repo list, so this also works while
 * the list is unavailable (stopped WS) or the repo was deleted: by the stored place (a
 * worktree belongs to the parent it names, any other copy to itself, as repoBaseName
 * judges a listed row), and on a row without one by the folder name (its own, then its "<base>@" prefix). */
export function sessionInSet(set: WorkingSet, s: Session): boolean {
  if (set.sessions.includes(s.name)) return true;
  const folder = sessionFolder(s);
  if (!folder) return false;
  if (s.place) return set.repos.includes((s.place.kind === "worktree" && s.place.parent) || folder);
  return set.repos.includes(folder) || set.repos.includes(folderBase(folder));
}

/** Is a session in the set, judged the way the Sessions tree places its row: a row with a stored
 * place by that place (sessionInSet); otherwise a session in a working copy the list knows goes
 * by that copy (repoInSet), so a worktree whose folder is not named `<base>@…` still follows its
 * parent. The folder-name guess (sessionInSet) is only for a folder the list does not know (the
 * list not loaded yet, or a copy that is gone). A direct assignment always counts. */
export function sessionInWorkingSet(
  set: WorkingSet,
  s: Session,
  byFolder: ReadonlyMap<string, Pick<Repo, "name" | "worktree" | "parent" | "workingCopyId">>,
): boolean {
  if (set.sessions.includes(s.name)) return true;
  // A session started through a link is stored as "other"; where the list is known, the one copy
  // that carries its working-copy id is the copy it is placed in (placeByWorkingCopy).
  if (placedOther(s)) {
    const linked = copyByWorkingCopyId(byFolder.values(), s.workingCopyId);
    if (linked) return repoInSet(set, linked);
  }
  // A stored place names its own parent, which the list's row may leave empty (a worktree whose
  // parent copy the Agent could not name), so it decides before and after the row arrives alike.
  if (s.place) return sessionInSet(set, s);
  const folder = sessionFolder(s);
  const repo = folder ? byFolder.get(folder) : undefined;
  return repo ? repoInSet(set, repo) : sessionInSet(set, s);
}

export function convInSet(set: WorkingSet, convId: string): boolean {
  return set.convs.includes(convId);
}

// --- Schedules (docs/log/52 — CP-persisted, so membership is derived where the
// schedule's own fields give it an unambiguous home, with direct assignment by
// schedule id as the fallback for the rest). The DTO fields involved:
// repo = the working copy a session_mode=new fire launches in, held as the
//   ABSOLUTE agent path (docs/log/38 P2 passes it to create_session as "dir"
//   verbatim, and the operator sources it from list_repos' path) — NOT a folder
//   name, so it needs folderNameOf before it can meet a set's repos;
// worktree = the same thing as a folder name, but no writer sets it today (the
//   operator's create/update tools have no such argument), so repo carries the
//   worktree case too — as its own absolute path;
// owner_conv = the operator conversation that created it (UUID);
// reuse_target = a conversation ("a…" slug or UUID, assistant fires) or a
// session name (session_mode=reuse).

/** The schedule fields membership derivation reads (subset of ScheduleDTO). */
export interface ScheduleLike {
  id: string;
  repo?: string;
  worktree?: string;
  owner_conv?: string;
  reuse_target?: string;
}

/** Lookups only the caller's stores can answer; both optional — a missing
 * resolver just skips that derivation path (fail-safe, never throws). */
export interface ScheduleSetContext {
  /** Conversation slug ("a…") → conversation id (UUID). */
  convIdBySlug?: (slug: string) => string | undefined;
  /** Session name → its working-copy folder (sessionFolder), "" / undefined = none. */
  folderOfSession?: (name: string) => string | undefined;
  /** Working-copy folder (and the launch target it was cut from) → its row in the repo list,
   * undefined when there is none, null when the target is another directory of the same name
   * (repoAtTarget). Without it a launch target goes by its own name, then its "<base>@" prefix. */
  repoOfFolder?: (folder: string, target?: string) => Pick<Repo, "name" | "worktree" | "parent"> | undefined | null;
}

const CONV_SLUG_RE = /^a[a-z2-7]{6}$/;

export function scheduleInSet(set: WorkingSet, s: ScheduleLike, ctx: ScheduleSetContext = {}): boolean {
  if (set.schedules.includes(s.id)) return true;
  // Launch target: the worktree folder when set, else the repo the fire launches
  // in — which the CP holds as an absolute path, so reduce to the folder name and judge it by
  // its list row when the target is that row's directory (a worktree follows its parent, one
  // without a parent is its own member), else by the folder name's own and "<base>@" guess.
  const target = s.worktree || s.repo || "";
  const folder = folderNameOf(target);
  if (folder && folderInSet(set, folder, (f) => ctx.repoOfFolder?.(f, target))) return true;
  // The conversation that authored it — a schedule created from a group's
  // operator chat follows that chat (the schedules' analog of auto-add: there is
  // no Console creation seam to hook, the operator creates them via MCP).
  if (s.owner_conv && set.convs.includes(s.owner_conv)) return true;
  const tgt = (s.reuse_target || "").trim();
  if (tgt) {
    if (CONV_SLUG_RE.test(tgt)) {
      const id = ctx.convIdBySlug?.(tgt);
      if (id && set.convs.includes(id)) return true;
    } else if (set.convs.includes(tgt)) {
      return true; // assistant fires may carry the conversation UUID directly
    }
    if (set.sessions.includes(tgt)) return true;
    const f = ctx.folderOfSession?.(tgt);
    if (f && folderInSet(set, f, ctx.repoOfFolder)) return true;
  }
  return false;
}
