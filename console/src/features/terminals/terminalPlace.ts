import { placeRepos, shellPlaceOf } from "../../lib/project.ts";
import type { ShellPlace } from "../../lib/project.ts";
import type { Session } from "../../types/session.ts";
import type { Repo } from "../repos/store.ts";
import type { Space } from "../spaces/store.ts";

// The launch API takes paths relative to the workspace home.
export const shellDirOf = (place: ShellPlace): string =>
  place.kind === "home" ? "" : place.kind === "repo" ? `repos/${place.folder}` : `spaces/${place.folder}`;

export function shellRoot(s: Session, place: ShellPlace, repos: readonly Repo[], spaces: readonly Space[]): string {
  if (place.kind === "repo") return repos.find((repo) => repo.name === place.folder)?.path || s.dir || "";
  if (place.kind === "space") {
    const listed = spaces.find((space) => space.folder === place.folder);
    const marker = "/spaces/" + place.folder;
    const dir = s.dir || "";
    const match = dir.lastIndexOf(marker);
    const end = match + marker.length;
    return listed?.dir || (match >= 0 && (dir[end] === "/" || end === dir.length) ? dir.slice(0, end) : "");
  }
  return s.place?.kind === "home" ? s.dir || "" : "";
}

export function relativeTerminalPath(path: string, root: string): string | undefined {
  const clean = (value: string) => value.replace(/\/{2,}/g, "/").replace(/\/$/, "");
  if (!root.startsWith("/") || !path.startsWith("/")) return undefined;
  if ([path, root].some((value) => value.includes("\\") || value.split("/").some((part) => part === "." || part === ".."))) return undefined;
  const base = clean(root);
  const current = clean(path);
  if (current === base) return "";
  if (current.startsWith(base + "/")) return current.slice(base.length + 1);
  return undefined;
}

export function shellDuplicatePlace(s: Session, repos: readonly Repo[], spaces: readonly Space[]) {
  const grouped = shellPlaceOf(s, placeRepos(repos));
  const storedCopy = s.place?.kind === "repo" || s.place?.kind === "worktree" ? s.place.id : undefined;
  const place: ShellPlace = grouped.kind === "home" && storedCopy
    ? { kind: "repo", folder: storedCopy }
    : grouped;
  const relative = relativeTerminalPath((s.alive && s.currentPath) || "", shellRoot(s, place, repos, spaces));
  // The Agent trims the field, rejects a leading tilde, and treats backslash as a separator.
  const subdir = relative && relative === relative.trim() && !relative.startsWith("~") ? relative : "";
  return { place, dir: shellDirOf(place), subdir };
}
