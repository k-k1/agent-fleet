// openSessionFolder — put one of a session's folders on screen in the left rail's Files tree.
// The session menu offers two: the working copy (repos/<folder>) and the throwaway directory
// ($AF_WORK_DIR, .af-work/<name>). Unlike a repo row, a plain folder has nothing that tells the
// reader it is gone: the tree's reveal selects nothing and says nothing. The existence read
// here is what lets the caller report it (a restored session starts with an empty work
// directory, and Settings > Machine can remove one).
import { api } from "../../core/api/client.ts";
import { useLeftRail } from "../../core/store/leftRail.ts";
import { useFilesStore } from "../files/store.ts";
import { sessionWorkDir } from "../viewer/pathref.ts";

/** The home-relative path of a session's $AF_WORK_DIR ("" for a name that cannot be one). */
export function sessionWorkDirRel(name: string): string {
  return sessionWorkDir(name).replace(/^~\//, "");
}

/** Reveal `path` (home-relative) in the Files tree. Resolves false, and opens nothing, when the
 *  folder cannot be read. */
export async function openSessionFolder(path: string): Promise<boolean> {
  if (!path) return false;
  try {
    await api(`api/fs/tree?path=${encodeURIComponent(path)}`);
  } catch {
    return false;
  }
  useLeftRail.getState().ensureOpen();
  useFilesStore.getState().revealInFiles(path, { focus: true });
  return true;
}
