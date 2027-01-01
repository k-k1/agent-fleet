import type { Repo } from "../repos/store.ts";
import type { MyShare } from "../sharing/store.ts";

/** Whether sharedFolders can be relied on: not before both lists it reads have been read. */
export type SharingCheck = "checking" | "known" | "failed";

/** What a folder holds. */
export type Copy = Pick<Repo, "name" | "workingCopyId" | "worktree">;

/** The ids of the working copies the member shares. */
export const copyShares = (shares: MyShare[]): Set<string> =>
  new Set(shares.filter((s) => s.scope.type === "repo" || s.scope.type === "worktree").map((s) => s.scope.key));

/** The base working copies the member shares. Sharing one also shares the sessions started there
 *  later (ADR 0158 decision 11), and the text of a project is part of their conversation. */
export function sharedFolders(copies: Copy[], shares: MyShare[]): Set<string> {
  const ids = copyShares(shares);
  return new Set(copies.filter((r) => !r.worktree && r.workingCopyId && ids.has(r.workingCopyId)).map((r) => r.name));
}
