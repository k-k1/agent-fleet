// A new worktree whose Git LFS objects could not all be downloaded is made anyway, and the
// Agent adds a repo-job row naming the pointer files. The idle poll of that list is 60s, so
// whoever made the worktree reads it at once and says so.
import { useRepoJobsStore } from "./jobs.ts";
import { getTenant } from "../../core/api/client.ts";
import { toast } from "../../ui/toast.ts";
import { t } from "../../lib/i18n/index.ts";

/** Call before the request that makes a worktree, which fixes the tenant it is for. The result
 *  says so when the worktree in folder name holds LFS pointers: the Agent drops an earlier
 *  copy's row as it makes a new one, so a row of that name read afterwards is about this one. */
export function watchWorktreePointers(): (name: string) => Promise<void> {
  // Callers do not wait, so nothing may be thrown: the row still comes with the next poll.
  const failed = (e: unknown) => console.warn("worktree LFS pointers not read", e);
  let tenant: string | undefined;
  try {
    tenant = getTenant();
  } catch (e) {
    failed(e);
  }
  return async (name) => {
    if (!name || tenant === undefined) return;
    try {
      // The first call can join a read begun before the worktree existed; only the next one
      // is certain to have started after it.
      await useRepoJobsStore.getState().refresh();
      const jobs = await useRepoJobsStore.getState().refresh();
      if (getTenant() !== tenant) return;
      if (!jobs.some((j) => j.op === "worktree" && j.state === "incomplete" && j.name === name)) return;
      toast(t("rp.worktree_incomplete", { name }), { kind: "warn", persist: true });
    } catch (e) {
      failed(e);
    }
  };
}
