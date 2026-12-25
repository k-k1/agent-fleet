// Which spaces already have an agent at work (#5230). A space has no branch or worktree to split
// work into, so a second agent started there edits the same files as the first; the Start hub
// marks those spaces and asks before launching into one. The Agent refuses the same launch with
// 409 space_busy, so this is the early, friendly half of the guard, not the guard itself.
import { isTerminalSession, rootSpace, sessionSpace } from "../../lib/project.ts";
import type { Session } from "../../types/session.ts";

/** The space the busy guard counts s in. A stored space place stands as it is. A session stored
 *  as `other`, or one with no place at all, falls back to the Agent's `space`: the Agent marks a
 *  session started through an alias of a space (~/alias -> ~/spaces/<f>) with that space while the
 *  place it stored for it stays `other`, because a link is never filed as a space, and its own
 *  busy check already treats the alias as the space. A stored repo, worktree or home place is none.
 *  A row the Agent judged on its process's own root (`spaceFromRoot`) is in the space it states,
 *  none included, whatever place was stored: a link re-pointed since the launch moved the place,
 *  not the process. */
function busySpaceOf(s: Session): string {
  const root = rootSpace(s);
  if (root !== undefined) return root;
  if (!s.place || s.place.kind === "other") return s.space || "";
  return sessionSpace(s);
}

/** Whether s is an AI session running right now in a space. A terminal is a person's, not a
 *  second agent, and a stopped session writes nothing. */
const runningAgent = (s: Session): boolean => !!busySpaceOf(s) && !!s.alive && !isTerminalSession(s);

/** The first AI session running in the space `folder`, if any. */
export function runningInSpace(sessions: Session[], folder: string): Session | undefined {
  if (!folder) return undefined;
  return sessions.find((s) => busySpaceOf(s) === folder && runningAgent(s));
}

/** The folders of every space an AI session is running in. */
export function busySpaces(sessions: Session[]): Set<string> {
  const out = new Set<string>();
  for (const s of sessions) if (runningAgent(s)) out.add(busySpaceOf(s));
  return out;
}

/** Whether s belongs to the space `folder` whose directory is `dir` ("" when unknown), as near as
 *  the Console can tell the Agent's own rule (gitx.SessionLivesIn), which a delete settles by: its
 *  stored place (or, on an older row, the Agent's `space`) names it; the Agent's current `space`
 *  names it (decided from where the directory resolves now); or its directory, or the folder its
 *  subdir names beneath it, is at or under the space's directory (so a link inside the space keeps
 *  its row here whatever it points at, and a session started at home in a subfolder of the space is
 *  counted). A stored place is judged once, so a link re-pointed since leaves it stale: when the
 *  Agent's current `space` names another space, or states none (""), a STOPPED row is not counted
 *  for the stored one (#5278); an absent `space` leaves it standing. A running row keeps its stored
 *  space unless the Agent says its `space` is the root the process entered (`spaceFromRoot`): then
 *  the process is not in the stored one and only its own space counts. Without that statement the
 *  delete must stay blocked, since the process may still hold the directory it started in. A subdir
 *  session keeps its stored space too, as its launch root is what the place was judged on. A directory reaching into the space through a link below its top
 *  is not seen here: the Agent resolves it, the Console cannot. */
export function sessionInSpace(s: Session, folder: string, dir: string): boolean {
  const stale = s.space !== undefined && s.space !== folder && !s.subdir && (!s.alive || !!s.spaceFromRoot);
  const stored = sessionSpace(s) === folder && !stale;
  if (stored || (!!folder && s.space === folder)) return true;
  if (!dir || !s.dir) return false;
  const under = (p: string) => p === dir || p.startsWith(dir + "/");
  return under(s.dir) || (!!s.subdir && under(cleanPath(`${s.dir}/${s.subdir}`)));
}

/** The folders inside the space at `dir` ("" when unknown) that these sessions work in, relative to
 *  it and sorted, each once. A session at the space's root names none. */
export function foldersInSpace(sessions: Session[], dir: string): string[] {
  if (!dir) return [];
  const out = new Set<string>();
  for (const s of sessions) {
    const at = s.dir ? cleanPath(s.subdir ? `${s.dir}/${s.subdir}` : s.dir) : "";
    if (at.startsWith(dir + "/")) out.add(at.slice(dir.length + 1));
  }
  return [...out].sort();
}

/** A POSIX path cleaned the way Go's filepath.Clean (and so filepath.Join) does it, lexically:
 *  `.` and empty elements dropped, `..` taking the element before it. */
export function cleanPath(p: string): string {
  const abs = p.startsWith("/");
  const out: string[] = [];
  for (const part of p.split("/")) {
    if (part === "" || part === ".") continue;
    if (part === "..") {
      if (out.length > 0 && out[out.length - 1] !== "..") out.pop();
      else if (!abs) out.push("..");
      continue;
    }
    out.push(part);
  }
  const joined = out.join("/");
  return abs ? "/" + joined : joined || ".";
}
