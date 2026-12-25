import { describe, expect, it } from "vitest";
import { busySpaces, cleanPath, runningInSpace, sessionInSpace, foldersInSpace } from "./running.ts";
import type { Session } from "../../types/session.ts";

const ses = (name: string, kind: string, space: string | undefined, alive: boolean): Session => ({ name, kind, space, alive }) as Session;

describe("runningInSpace / busySpaces", () => {
  const sessions = [
    ses("term", "shell", "a", true), // a person's terminal: not a second agent
    ses("old", "claude", "a", false), // stopped
    ses("repo", "codex", undefined, true), // not in a space
    ses("live", "codex", "b", true),
  ];

  it("finds a live AI session in the space and nothing else", () => {
    expect(runningInSpace(sessions, "a")).toBeUndefined();
    expect(runningInSpace(sessions, "b")?.name).toBe("live");
    expect(runningInSpace(sessions, "")).toBeUndefined();
    expect(runningInSpace(sessions, "c")).toBeUndefined();
  });

  it("goes by the stored place, on a row that carries no space (#5219)", () => {
    const placed = [
      { name: "p", kind: "codex", alive: true, repo: "c", place: { kind: "space", id: "c" } } as Session,
      { name: "r", kind: "codex", alive: true, repo: "d", space: "d", place: { kind: "repo", id: "d" } } as Session,
    ];
    expect(runningInSpace(placed, "c")?.name).toBe("p");
    expect([...busySpaces(placed)]).toEqual(["c"]);
  });

  it("counts a session started through an alias of a space: the Agent's space, over a stored `other` place", () => {
    const alias = [
      { name: "a1", kind: "claude", alive: true, space: "c", place: { kind: "other" } } as Session,
      { name: "a2", kind: "claude", alive: false, space: "e", place: { kind: "other" } } as Session, // stopped
      { name: "a3", kind: "shell", alive: true, space: "f", place: { kind: "other" } } as Session, // a terminal
      { name: "a4", kind: "claude", alive: true, space: "g", place: { kind: "repo", id: "app" } } as Session, // a stored repo stands
      { name: "a5", kind: "claude", alive: true, place: { kind: "other" } } as Session, // an alias of something else
    ];
    expect(runningInSpace(alias, "c")?.name).toBe("a1");
    expect([...busySpaces(alias)]).toEqual(["c"]);
  });

  it("lists the spaces with one", () => {
    expect([...busySpaces(sessions)]).toEqual(["b"]);
    expect(busySpaces([...sessions, ses("ssh", "ssm", "c", true)]).has("c")).toBe(false);
  });
});

describe("sessionInSpace", () => {
  const dir = "/home/dev/spaces/c";
  it("takes the stored place, the Agent's space, or a directory at or under the space's", () => {
    // a stored place alone, with a directory spelt another way than the space's own
    expect(sessionInSpace({ name: "p", place: { kind: "space", id: "c" }, dir: "/data/dev/spaces/c" } as Session, "c", dir)).toBe(true);
    expect(sessionInSpace({ name: "o", space: "c" } as Session, "c", dir)).toBe(true);
    expect(sessionInSpace({ name: "u", dir: dir + "/sub" } as Session, "c", dir)).toBe(true);
    expect(sessionInSpace({ name: "x", dir: dir + "x" } as Session, "c", dir)).toBe(false);
    // started at home with its subdir in the space: the Agent settles it with the space
    expect(sessionInSpace({ name: "h", dir: "/home/dev", subdir: "spaces/c/notes" } as Session, "c", dir)).toBe(true);
    expect(sessionInSpace({ name: "s", dir: "/home/dev/", subdir: "spaces/c" } as Session, "c", dir)).toBe(true);
    expect(sessionInSpace({ name: "n", dir: "/home/dev", subdir: "spaces/cx" } as Session, "c", dir)).toBe(false);
    // joined and cleaned the way the Agent's filepath.Join does
    expect(sessionInSpace({ name: "d", dir: "/home/dev/.", subdir: "spaces/c/sub" } as Session, "c", dir)).toBe(true);
    expect(sessionInSpace({ name: "e", dir: "/home/dev/x/..", subdir: "spaces/c" } as Session, "c", dir)).toBe(true);
    // a repository named like the space is not in it
    expect(sessionInSpace({ name: "r", repo: "c", place: { kind: "repo", id: "c" }, dir: "/home/dev/repos/c" } as Session, "c", dir)).toBe(false);
  });

  it("goes by the Agent's current space over a stale stored place (#5278)", () => {
    const row = { name: "m", space: "b", place: { kind: "space", id: "a" }, dir: "/home/dev/links/current/..", alive: false } as Session;
    expect(sessionInSpace(row, "a", "/home/dev/spaces/a")).toBe(false);
    // the Agent's current space is where the directory resolves now, which the Agent's delete of b settles
    expect(sessionInSpace(row, "b", "/home/dev/spaces/b")).toBe(true);
    // a running row keeps its stored space: its process still sits there, and the delete must stay blocked
    expect(sessionInSpace({ ...row, alive: true } as Session, "a", "/home/dev/spaces/a")).toBe(true);
    // A session started in a subdir keeps its stored place (a) and is also in the space its `space`
    // names (b): the Agent's delete holds such a row to both its Joined path and its raw dir, so each
    // confirmation has to list it or the first delete meets space_sessions_changed (#5303).
    const sub = { ...row, subdir: "src" } as Session;
    expect(sessionInSpace(sub, "a", "/home/dev/spaces/a")).toBe(true);
    expect(sessionInSpace(sub, "b", "/home/dev/spaces/b")).toBe(true);
  });

  it("drops a stopped row whose Agent states no space, and keeps one that says nothing (#5303)", () => {
    const row = { name: "g", place: { kind: "space", id: "a" }, dir: "/home/dev/links/current", alive: false } as Session;
    // The link now leaves every space: the Agent states "" and the stored place is stale.
    expect(sessionInSpace({ ...row, space: "" } as Session, "a", "/home/dev/spaces/a")).toBe(false);
    // No `space` at all (an older Agent, the stopped mirror): nothing contradicts the stored place.
    expect(sessionInSpace(row, "a", "/home/dev/spaces/a")).toBe(true);
    // A running row keeps its stored space, as for a re-pointed link.
    expect(sessionInSpace({ ...row, space: "", alive: true } as Session, "a", "/home/dev/spaces/a")).toBe(true);
  });

  it("trusts the space of a running row the Agent judged on its process's own root", () => {
    const row = { name: "r", space: "b", spaceFromRoot: true, place: { kind: "space", id: "a" }, dir: "/home/dev/links/current", alive: true } as Session;
    // The process entered b: the link was re-pointed before it started, so a's delete need not wait for it.
    expect(sessionInSpace(row, "a", "/home/dev/spaces/a")).toBe(false);
    expect(sessionInSpace(row, "b", "/home/dev/spaces/b")).toBe(true);
    // Stated "no space": the process is in none, whatever place was stored.
    expect(sessionInSpace({ ...row, space: "" } as Session, "a", "/home/dev/spaces/a")).toBe(false);
    // The same row without the statement (an older Agent) keeps its stored space.
    expect(sessionInSpace({ ...row, spaceFromRoot: undefined } as Session, "a", "/home/dev/spaces/a")).toBe(true);
    // The process is in a and the stored place names a: listed in a.
    expect(sessionInSpace({ ...row, space: "a" } as Session, "a", "/home/dev/spaces/a")).toBe(true);
    // A directory at or under a's own still settles by the Agent's dir rule, which the process's root does not change.
    expect(sessionInSpace({ ...row, dir: "/home/dev/spaces/a/link" } as Session, "a", "/home/dev/spaces/a")).toBe(true);
  });

  it("marks the space a running row's process is in, not the one its stored place names", () => {
    const row = { name: "r", kind: "claude", alive: true, space: "b", spaceFromRoot: true, place: { kind: "space", id: "a" } } as Session;
    expect(runningInSpace([row], "b")).toBe(row);
    expect(runningInSpace([row], "a")).toBeUndefined();
    expect([...busySpaces([row])]).toEqual(["b"]);
    // Stated none: busy nowhere.
    expect(busySpaces([{ ...row, space: "" } as Session]).size).toBe(0);
    // Without the statement the stored place stands, as before.
    expect([...busySpaces([{ ...row, spaceFromRoot: undefined } as Session])]).toEqual(["a"]);
    // A statement without a `space` key says nothing (a mixed-version list): the stored place stands.
    expect([...busySpaces([{ ...row, space: undefined } as Session])]).toEqual(["a"]);
    expect(sessionInSpace({ ...row, space: undefined } as Session, "a", "/home/dev/spaces/a")).toBe(true);
  });
});

describe("cleanPath", () => {
  it("cleans like Go's filepath.Clean", () => {
    expect(cleanPath("/a/./b//c/")).toBe("/a/b/c");
    expect(cleanPath("/a/b/../c")).toBe("/a/c");
    expect(cleanPath("/../a")).toBe("/a");
    expect(cleanPath("/")).toBe("/");
    expect(cleanPath("a/../..")).toBe("..");
  });
});

describe("foldersInSpace", () => {
  it("lists each folder below the space once, and nothing for the root or another place", () => {
    const dir = "/h/spaces/a";
    const at = (d: string, subdir?: string) => ({ name: d + subdir, dir: d, subdir }) as Session;
    expect(
      foldersInSpace(
        [at(dir), at(dir, "b"), at(dir, "b"), at(dir + "/a"), at("/h/spaces/ab", "x"), at("/h", "spaces/a/c/d")],
        dir,
      ),
    ).toEqual(["a", "b", "c/d"]);
    expect(foldersInSpace([at(dir, "b")], "")).toEqual([]);
  });
});
