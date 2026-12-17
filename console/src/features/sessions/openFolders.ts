// openSessionFolder — put one of a session's folders on screen in the left rail's Files tree.
// The session menu offers two: the working copy (repos/<folder>) and the throwaway directory
// ($AF_WORK_DIR, .af-work/<name>). Unlike a repo row, a plain folder has nothing that tells the
// reader it is gone: the tree's reveal selects nothing and says nothing. The existence read
// here is what lets the caller report it (a restored session starts with an empty work
// directory, and Settings > Machine can remove one).
import { api } from "../../core/api/client.ts";
import { spacesOwner } from "../spaces/store.ts";
import { useLeftRail } from "../../core/store/leftRail.ts";
import { useFilesStore } from "../files/store.ts";
import { sessionWorkDir } from "../viewer/pathref.ts";

/** The home-relative path of a session's $AF_WORK_DIR ("" for a name that cannot be one). */
export function sessionWorkDirRel(name: string): string {
  return sessionWorkDir(name).replace(/^~\//, "");
}

/** Reveal `path` (home-relative) in the Files tree. Resolves false, and opens nothing, when the
 *  folder cannot be read. Resolves true without opening anything when the tenant changed
 *  meanwhile: there is nothing to report to a reader who has moved on. */
export async function openSessionFolder(path: string): Promise<boolean> {
  if (!path) return false;
  const owner = spacesOwner();
  let d: { error?: unknown; entries?: unknown } | undefined;
  try {
    d = await api(`api/fs/tree?path=${encodeURIComponent(path)}`);
  } catch {
    d = undefined;
  }
  // A folder name means nothing across workspaces: after a tenant switch the answer, success or
  // failure, belongs to the one the reader left. Revealing its path would select another
  // workspace's folder, and its failure would be reported on the wrong screen.
  if (owner !== spacesOwner()) return true;
  // api() resolves HTTP errors as { error } instead of rejecting: a missing or unreadable folder
  // is a 404 answered that way, so the body has to be checked, not just the call.
  if (!d || d.error || !Array.isArray(d.entries)) return false;
  useLeftRail.getState().ensureOpen();
  useFilesStore.getState().revealInFiles(path, { focus: true });
  return true;
}
