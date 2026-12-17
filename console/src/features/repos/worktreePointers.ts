// A new worktree whose Git LFS objects could not all be downloaded is made anyway, and the
// Agent adds a repo-job row naming the pointer files. The idle poll of that list is 60s, so
// whoever made the worktree reads it at once and says so.
import { useRepoJobsStore, type RepoJob } from "./jobs.ts";
import { toast } from "../../ui/toast.ts";
import { t } from "../../lib/i18n/index.ts";

const worktreeRows = (jobs: RepoJob[]) => jobs.filter((j) => j.op === "worktree" && j.state === "incomplete");

/** Call before the request that makes a worktree, and the returned function after it: a row
 *  that was not there before is announced. Rows the poll picked up while the request was
 *  still running count as new too. */
export function watchWorktreePointers(): () => Promise<void> {
  const seen = new Set(worktreeRows(useRepoJobsStore.getState().jobs).map((j) => j.id));
  return async () => {
    const fresh = (jobs: RepoJob[]) => worktreeRows(jobs).filter((j) => !seen.has(j.id));
    let added = fresh(await useRepoJobsStore.getState().refresh());
    // The first answer can be of a read that was already in flight before the worktree existed.
    if (!added.length) added = fresh(await useRepoJobsStore.getState().refresh());
    for (const j of added) toast(t("rp.worktree_incomplete", { name: j.name }), { kind: "warn", persist: true });
  };
}
