import { refreshKindCatalog } from "../agents/kindCatalogLoad.ts";
import { useWorkspaceStore } from "../core/store/workspace.ts";

/** Reads the kind catalog again when the workspace comes back, whose Agent can then be a newer
 *  build. A restart between two polls shows only as `stale` going away. The first answer after the
 *  page opened ("…") is no return: the boot loads the catalog itself. */
export function wireKindCatalogFollow(): () => void {
  return useWorkspaceStore.subscribe((now, before) => {
    if (now.state !== "running" || before.state === "…") return;
    if (before.state !== "running" || (before.stale && !now.stale)) refreshKindCatalog();
  });
}
