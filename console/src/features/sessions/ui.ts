// Session UI store (zustand): the per-row modal triggers, lifted out of any one
// section so a SessionRow works the same wherever it renders — the flat list, the
// project tree's working-copy nodes, the orphan catch-all. A single app-level
// <SessionModals> host reads this and renders the dialogs; rows just fire the
// openers. (The "new session" signal stays on the sessions store as newSessionTick.)
//
// The session menu's own dialogs live here too, not in the menu's state: a menu belongs to the row
// or card it opens from, and a card that is replaced (a lane view session card that gains a work
// item link becomes a work-item card) would take an open dialog and what was typed in it along.
// Each carries the workspace (spacesOwner) it was opened in: once the row is gone with a tenant
// switch or a sign-in as another member, nothing else would close a dialog that acts on a session
// of the previous one.
import { create } from "zustand";
import { spacesOwner } from "../spaces/store.ts";
import type { RepoTreeNode } from "../../lib/project.ts";
import type { Session } from "../../types/session.ts";

/** A menu dialog's target, with the workspace it belongs to. */
export type Owned<T> = T & { owner: string };

interface SessionUI {
  rename: Session | null; // title-edit modal target
  branchRename: Session | null; // worktree branch-rename modal target
  ssmResume: { name: string; force: boolean } | null; // SSM re-login/resume target
  archivedOpen: boolean; // the archive browser
  archivedDir: string | null; // …scoped to one working copy's folder, when opened from its row
  archivedSession: string | null; // …or narrowed to one session, when opened from a search hit
  cleanupOpen: boolean; // the cleanup panel (docs/log/32)
  reclaimOpen: boolean; // the confirm behind the low-disk notice's "Clean regenerable items…" (#3880)
  budget: Session | null; // spend budget / "raise and resume" target (#1054)
  moveFromLimit: boolean; // …opened from the mirror's limit banner (quota-left kinds first)
  move: Session | null; // move to another agent kind, and its retry / cancel / reopen (ADR 0115)
  share: Owned<{ name: string }> | null; // share the conversation with a member
  memberHandoff: Owned<{ name: string; title: string }> | null; // hand the session off to a member
  recreateWorktree: Owned<{ dir: string }> | null; // put back the worktree folder a session lost
  deleteCopy: Owned<{ node: RepoTreeNode; requireSelection: boolean }> | null;
  ssmLogin: Owned<{ name: string }> | null; // the SSO login of an SSM session the menu duplicated
  openRename(s: Session): void;
  openBranchRename(s: Session): void;
  openSsmResume(name: string, force: boolean): void;
  openArchived(dir?: string, session?: string): void;
  openCleanup(): void;
  openReclaim(): void;
  openBudget(s: Session): void;
  openMove(s: Session, fromLimit?: boolean): void;
  openShare(name: string): void;
  openMemberHandoff(name: string, title: string): void;
  openRecreateWorktree(dir: string): void;
  openDeleteCopy(node: RepoTreeNode, requireSelection?: boolean): void;
  /** owner: the workspace the duplicate was made in, read before the request went out. */
  openSsmLogin(name: string, owner: string): void;
  /** Closes one of the menu's dialogs. They close on their own and never through close(): the
   * duplicate's login can still arrive while another dialog is open. */
  dismiss(which: MenuDialog): void;
  close(): void; // clears every session dialog but the menu's own (see dismiss)
}

export const MENU_DIALOGS = ["share", "memberHandoff", "recreateWorktree", "deleteCopy", "ssmLogin"] as const;
export type MenuDialog = (typeof MENU_DIALOGS)[number];

export const useSessionUI = create<SessionUI>((set) => ({
  rename: null,
  branchRename: null,
  ssmResume: null,
  archivedOpen: false,
  archivedDir: null,
  archivedSession: null,
  cleanupOpen: false,
  reclaimOpen: false,
  budget: null,
  move: null,
  moveFromLimit: false,
  share: null,
  memberHandoff: null,
  recreateWorktree: null,
  deleteCopy: null,
  ssmLogin: null,
  openRename: (s) => set({ rename: s }),
  openBranchRename: (s) => set({ branchRename: s }),
  openSsmResume: (name, force) => set({ ssmResume: { name, force } }),
  openArchived: (dir, session) => set({ archivedOpen: true, archivedDir: dir || null, archivedSession: session || null }),
  openCleanup: () => set({ cleanupOpen: true }),
  openReclaim: () => set({ reclaimOpen: true }),
  openBudget: (s) => set({ budget: s }),
  openMove: (s, fromLimit = false) => set({ move: s, moveFromLimit: fromLimit }),
  openShare: (name) => set({ share: { name, owner: spacesOwner() } }),
  openMemberHandoff: (name, title) => set({ memberHandoff: { name, title, owner: spacesOwner() } }),
  openRecreateWorktree: (dir) => set({ recreateWorktree: { dir, owner: spacesOwner() } }),
  openDeleteCopy: (node, requireSelection = false) => set({ deleteCopy: { node, requireSelection, owner: spacesOwner() } }),
  openSsmLogin: (name, owner) => set({ ssmLogin: { name, owner } }),
  dismiss: (which) => set({ [which]: null }),
  close: () =>
    set({ rename: null, branchRename: null, ssmResume: null, archivedOpen: false, archivedDir: null, archivedSession: null, cleanupOpen: false, reclaimOpen: false, budget: null, move: null, moveFromLimit: false }),
}));
