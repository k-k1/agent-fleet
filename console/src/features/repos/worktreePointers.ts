// A new worktree whose Git LFS objects could not all be downloaded is made anyway, and the
// Agent adds a repo-job row naming the pointer files. The idle poll of that list is 60s, so
// whoever made the worktree reads it at once and says so.
import { useRepoJobsStore, type RepoJob } from "./jobs.ts";
import { getTenant } from "../../core/api/client.ts";
import { toast } from "../../ui/toast.ts";
import { t } from "../../lib/i18n/index.ts";

/** Says so when the worktree in folder name, just made, holds LFS pointers. The Agent drops
 *  an earlier copy's row as it makes a new one, so a row of that name is about this copy. */
export async function announceWorktreePointers(name: string): Promise<void> {
  if (!name) return;
  const has = (jobs: RepoJob[]) => jobs.some((j) => j.op === "worktree" && j.state === "incomplete" && j.name === name);
  // Callers do not wait, so nothing may be thrown: the row still comes with the next poll.
  try {
    const tenant = getTenant();
    // The first answer can be of a read that was already in flight before the worktree existed.
    if (!has(await useRepoJobsStore.getState().refresh()) && !has(await useRepoJobsStore.getState().refresh())) return;
    if (getTenant() !== tenant) return;
    toast(t("rp.worktree_incomplete", { name }), { kind: "warn", persist: true });
  } catch (e) {
    console.warn("worktree LFS pointers not read", e);
  }
}
