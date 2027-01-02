import { describe, expect, it } from "vitest";
import { activeGroups, activeScope, unattendedScope, cycleCuts, needsMember, olderStopped, stoppedRecently, RECENT_STOP_MS, OTHER_GROUP } from "./active.ts";
import { waitingSessions } from "../../app/activity/badges.ts";
import type { Repo } from "../repos/store.ts";
import type { Space } from "../spaces/store.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";
import type { Session } from "../../types/session.ts";

const s = (name: string, over: Partial<Session> = {}): Session => ({ name, kind: "claude", alive: true, state: "idle", ...over });
const repo = (name: string, over: Partial<Repo> = {}): Repo => ({ name, ...over });
const set = (over: Partial<WorkingSet>): WorkingSet => ({ id: "w1", name: "A", repos: [], convs: [], sessions: [], schedules: [], ...over });
const names = (list: Session[]): string[] => list.map((x) => x.name);

describe("activeScope", () => {
  it("lists running sessions and leaves an ordinary stopped one out", () => {
    expect(names(activeScope([s("a"), s("b", { alive: false })], null))).toEqual(["a"]);
  });

  it("keeps a stopped session that still needs the member", () => {
    const list = [s("q", { alive: false, carried: "question" }), s("h", { alive: false, handoffPending: true }), s("x", { alive: false })];
    expect(names(activeScope(list, null))).toEqual(["q", "h"]);
    expect(needsMember(s("live", { carried: "question" }))).toBe(false);
  });

  it("keeps every descendant of a listed session, stopped ones included, at any depth", () => {
    const list = [
      s("p"),
      s("c1", { alive: false, originSession: "p" }),
      s("g1", { alive: false, originSession: "c1" }),
      s("orphan", { alive: false, originSession: "gone" }),
    ];
    expect(names(activeScope(list, null))).toEqual(["p", "c1", "g1"]);
  });

  it("leaves shells and SSM logins to the Terminal view", () => {
    expect(names(activeScope([s("a"), s("sh", { kind: "shell" }), s("m", { kind: "ssm" })], null))).toEqual(["a"]);
  });

  it("leaves unattended runs, and what they started, to their own views", () => {
    const list = [s("a"), s("run", { origin: "queue" }), s("kid", { origin: "session", originSession: "run" })];
    expect(names(activeScope(list, null))).toEqual(["a"]);
  });

  it("is narrowed by the working set", () => {
    const list = [s("a", { repo: "proj" }), s("b", { repo: "other" })];
    expect(names(activeScope(list, set({ repos: ["proj"] })))).toEqual(["a"]);
  });

  it("keeps a descendant the set holds when the generation between is outside the set", () => {
    const list = [
      s("a", { repo: "app" }),
      s("b", { repo: "other", alive: false, originSession: "a" }),
      s("c", { repo: "app", alive: false, originSession: "b" }),
    ];
    expect(names(activeScope(list, set({ repos: ["app"] })))).toEqual(["a", "c"]);
  });

  it("does not list the stopped child of a running session the set leaves out", () => {
    const list = [s("a", { repo: "other" }), s("c", { repo: "app", alive: false, originSession: "a" })];
    expect(names(activeScope(list, set({ repos: ["app"] })))).toEqual([]);
  });

  it("places a worktree in the set by its parent, whatever its folder is called", () => {
    const repos = [repo("app"), repo("nightly", { worktree: true, parent: "app" })];
    const list = [s("n", { repo: "nightly" })];
    expect(names(activeScope(list, set({ repos: ["app"] }), undefined, repos))).toEqual(["n"]);
    // Without the working-copy list only the folder name is left to go by.
    expect(names(activeScope(list, set({ repos: ["app"] })))).toEqual([]);
  });
});

describe("activeGroups", () => {
  const repos = [
    repo("zeta", { remote: "github.com", remotePath: "acme/zeta" }),
    repo("app", { remote: "github.com", remotePath: "acme/app" }),
    repo("app@wip-x", { remote: "github.com", remotePath: "acme/app", worktree: true, parent: "app" }),
  ];
  const spaces: Space[] = [{ folder: "s1", name: "Research", dir: "/home/dev/spaces/s1" }];

  it("groups a running row under the space its process entered, not its stored place", () => {
    const moved = s("mv", { space: "s1", spaceFromRoot: true, place: { kind: "space", id: "old" } });
    const groups = activeGroups([moved], repos, spaces, null);
    expect(groups.map((g) => [g.kind, g.label])).toEqual([["space", "Research"]]);
    // Without the statement the stored place stands.
    const plain = activeGroups([{ ...moved, spaceFromRoot: undefined } as Session], repos, spaces, null);
    expect(plain.map((g) => [g.kind, g.label])).toEqual([["space", "old"]]);
  });

  it("orders repositories, then spaces, then other, and draws no empty group", () => {
    const list = [
      s("home"),
      s("sp", { space: "s1" }),
      s("z", { repo: "zeta" }),
      s("a", { repo: "app" }),
      s("w", { repo: "app@wip-x" }),
      s("gone", { repo: "removed" }),
    ];
    const groups = activeGroups(list, repos, spaces, null);
    expect(groups.map((g) => [g.kind, g.label])).toEqual([
      ["repo", "app"],
      ["repo", "zeta"],
      ["space", "Research"],
      ["other", ""],
    ]);
    expect(names(groups[0].sessions).sort()).toEqual(["a", "w"]);
    expect(groups[3].key).toBe(OTHER_GROUP);
    expect(names(groups[3].sessions).sort()).toEqual(["gone", "home"]);
  });

  it("files a session started through a link under the copy its working-copy id names (#5267)", () => {
    const listed = [
      repo("app", { remote: "github.com", remotePath: "acme/app", workingCopyId: "wc_app" }),
      repo("app@wip-x", { remote: "github.com", remotePath: "acme/app", worktree: true, parent: "app", workingCopyId: "wc_wip" }),
      repo("twin-a", { workingCopyId: "wc_twin" }),
      repo("twin-b", { workingCopyId: "wc_twin" }),
    ];
    const other = { kind: "other" } as const;
    const list = [
      s("link", { repo: "..", place: other, workingCopyId: "wc_app" }),
      s("link-wt", { repo: "wip-x", place: other, workingCopyId: "wc_wip" }),
      s("twin", { repo: "x", place: other, workingCopyId: "wc_twin" }),
      s("gone", { repo: "y", place: other, workingCopyId: "wc_gone" }),
    ];
    const groups = activeGroups(list, listed, spaces, null);
    expect(groups.map((g) => [g.kind, g.label, names(g.sessions).sort()])).toEqual([
      ["repo", "app", ["link", "link-wt"]],
      ["other", "", ["gone", "twin"]],
    ]);
    // the view hands the stored row on, not the placed one
    expect(groups[0].sessions.find((x) => x.name === "link")).toBe(list[0]);
    // the copy's working set holds it, and the badge counts it there
    const w = set({ repos: ["app"] });
    expect(names(activeScope(list, w, undefined, listed))).toEqual(["link", "link-wt"]);
    expect(names(activeGroups(list, listed, spaces, w).flatMap((g) => g.sessions)).sort()).toEqual(["link", "link-wt"]);
  });

  it("files a worktree whose own row is missing under its base repository", () => {
    const list = [s("late", { repo: "app@wip-late" })];
    const groups = activeGroups(list, repos, spaces, null);
    expect(groups.map((g) => [g.kind, g.label])).toEqual([["repo", "app"]]);
    // Same heading key as the base's own sessions, so the two share one group.
    const both = activeGroups([...list, s("a", { repo: "app" })], repos, spaces, null);
    expect(both).toHaveLength(1);
    expect(names(both[0].sessions).sort()).toEqual(["a", "late"]);
  });

  it("resolves the longest known parent when names contain @", () => {
    const nested = [repo("app", { remote: "github.com", remotePath: "acme/app" }), repo("app@team", { remote: "github.com", remotePath: "acme/team", worktree: true, parent: "app" })];
    const groups = activeGroups([s("n", { repo: "app@team@wip-x" })], nested, spaces, null);
    expect(groups.map((g) => g.label)).toEqual(["team"]);
  });

  it("leaves a lookalike folder outside the repos directory in Other", () => {
    const placed = [repo("app", { path: "/home/dev/repos/app", remote: "github.com", remotePath: "acme/app" })];
    const list = [s("odd", { repo: "app@notes", dir: "/tmp/app@notes" }), s("ok", { repo: "app@wip-y", dir: "/home/dev/repos/app@wip-y" })];
    const groups = activeGroups(list, placed, spaces, null);
    expect(groups.map((g) => g.kind)).toEqual(["repo", "other"]);
    expect(names(groups[1].sessions)).toEqual(["odd"]);
  });

  it("does not move repository sessions to Other while no list has loaded", () => {
    const list = [s("late", { repo: "app@wip-late" }), s("a", { repo: "app" }), s("home")];
    const groups = activeGroups(list, [], spaces, null, new Set(), undefined, false);
    expect(groups.map((g) => [g.kind, g.label])).toEqual([["repo", "app"], ["other", ""]]);
    expect(names(groups[1].sessions)).toEqual(["home"]);
  });

  it("keeps a folder that belongs to no known repository in Other once the list is known", () => {
    const groups = activeGroups([s("x", { repo: "ghost@wip-1" }), s("y", { repo: "removed" })], repos, spaces, null);
    expect(groups.map((g) => g.kind)).toEqual(["other"]);
    expect(activeGroups([s("y", { repo: "removed" })], [], spaces, null, new Set(), undefined, true)[0].kind).toBe("other");
  });

  // #5219: a row may carry the place but no `space` (the Control Plane's mirror serves those), and
  // an older Agent still wrote the space's folder into `repo`.
  it("files a space by its stored place, never under the repository of the same name", () => {
    const named = [repo("s1", { remote: "github.com", remotePath: "acme/s1" })];
    const list = [
      s("r", { repo: "s1", place: { kind: "repo", id: "s1" } }),
      s("live", { repo: "", space: "s1", place: { kind: "space", id: "s1" } }),
      s("nospace", { repo: "s1", place: { kind: "space", id: "s1" } }),
      s("home", { repo: "", place: { kind: "home" }, dir: "/home/s1" }),
    ];
    const groups = activeGroups(list, named, spaces, null);
    expect(groups.map((g) => [g.kind, g.label, names(g.sessions).sort()])).toEqual([
      ["repo", "s1", ["r"]],
      ["space", "Research", ["live", "nospace"]],
      ["other", "", ["home"]],
    ]);
  });

  it("trusts a stored place over the folder name while the working-copy list lags (#5219)", () => {
    const lagging = [repo("app", { remote: "github.com", remotePath: "acme/app" })];
    const list = [
      // a clone of its own whose folder happens to read like a worktree of app
      s("clone", { repo: "app@notes", place: { kind: "repo", id: "app@notes" } }),
      // a real worktree of app under a name of its own
      s("qa", { repo: "qa-copy", place: { kind: "worktree", id: "qa-copy", parent: "app" } }),
      // a row without a place is still guessed from its name
      s("legacy", { repo: "app@wip-1" }),
    ];
    const groups = activeGroups(list, lagging, spaces, null);
    expect(groups.map((g) => [g.kind, g.label, names(g.sessions).sort()])).toEqual([
      ["repo", "app", ["legacy", "qa"]],
      ["other", "", ["clone"]],
    ]);
    // The same with app's working set chosen: the stored parent puts qa in it, and the clone
    // named app@notes is no copy of app.
    const scoped = activeGroups(list, lagging, spaces, set({ repos: ["app"] }));
    expect(scoped.map((g) => [g.kind, g.label, names(g.sessions).sort()])).toEqual([["repo", "app", ["legacy", "qa"]]]);
    const unknown = activeGroups(list, [], spaces, null, new Set(), undefined, false);
    expect(unknown.map((g) => [g.key, names(g.sessions).sort()])).toEqual([
      ["c:app", ["legacy", "qa"]],
      ["c:app@notes", ["clone"]],
    ]);
  });

  it("keeps a clone named with @ under one heading with its worktrees while no list loaded (#5200)", () => {
    const list = [s("clone", { repo: "app@team" }), s("wt", { repo: "app@team@wip-x" }), s("lone", { repo: "solo@x" })];
    const groups = activeGroups(list, [], spaces, null, new Set(), undefined, false);
    expect(groups.map((g) => [g.key, names(g.sessions).sort()]).sort()).toEqual([
      ["c:app@team", ["clone", "wt"]],
      ["c:solo", ["lone"]],
    ]);
  });

  it("does not promote a prefix on a clone's or a missing session's say-so while no list loaded (#5200)", () => {
    const noList = (list: Session[]) =>
      activeGroups(list, [], spaces, null, new Set(), undefined, false).map((g) => [g.key, names(g.sessions).sort()]).sort();
    // app is a clone of its own, and app@team has no session: its worktree keeps the old heading
    expect(noList([s("a", { repo: "app" }), s("wt", { repo: "app@team@wip-x" })])).toEqual([["c:app", ["a"]], ["c:app@team", ["wt"]]]);
    // the clone app@team is there too: it joins its worktree, not app
    expect(noList([s("a", { repo: "app" }), s("c", { repo: "app@team" }), s("wt", { repo: "app@team@wip-x" })])).toEqual([
      ["c:app", ["a"]],
      ["c:app@team", ["c", "wt"]],
    ]);
    // an independent clone (stored place) is no evidence that app@wip-x is a base
    const indep = [s("w1", { repo: "app@wip-x" }), s("w2", { repo: "app@wip-y" }), s("k", { repo: "app@wip-x@notes", place: { kind: "repo", id: "app@wip-x@notes" } })];
    expect(noList(indep)).toEqual([["c:app", ["w1", "w2"]], ["c:app@wip-x@notes", ["k"]]]);
  });

  it("never promotes a folder a row flags as a worktree to a base while no list loaded (#5200)", () => {
    const list = [s("a", { repo: "app" }), s("w", { repo: "app@wip-x", worktree: true }), s("k", { repo: "app@wip-x@notes" })];
    const groups = activeGroups(list, [], spaces, null, new Set(), undefined, false);
    expect(groups.map((g) => [g.key, names(g.sessions).sort()]).sort()).toEqual([["c:app", ["a", "w"]], ["c:app@wip-x", ["k"]]]);
  });

  it("names a space by its folder until the list knows it", () => {
    expect(activeGroups([s("sp", { space: "s9" })], [], spaces, null)[0].label).toBe("s9");
  });

  it("folds a parent's descendants until the member opens it, and counts before the fold", () => {
    const list = [s("p", { repo: "app" }), s("c1", { repo: "app", originSession: "p" }), s("c2", { repo: "app", alive: false, originSession: "p" })];
    const folded = activeGroups(list, repos, spaces, null)[0];
    expect(names(folded.sessions)).toEqual(["p"]);
    expect(folded.fold.get("p")).toEqual({ hasChildren: true, hidden: 2 });
    expect([folded.alive, folded.total]).toEqual([2, 3]);
    const open = activeGroups(list, repos, spaces, null, new Set(["p"]))[0];
    expect(names(open.sessions)).toEqual(["p", "c1", "c2"]);
    expect(open.fold.get("p")).toEqual({ hasChildren: true, hidden: 0 });
  });

  it("an opened parent still leaves its child's own children folded", () => {
    const list = [s("p", { repo: "app" }), s("c", { repo: "app", originSession: "p" }), s("g", { repo: "app", originSession: "c" })];
    const g = activeGroups(list, repos, spaces, null, new Set(["p"]))[0];
    expect(names(g.sessions)).toEqual(["p", "c"]);
    expect(g.fold.get("c")?.hidden).toBe(1);
    expect([g.depth.get("p"), g.depth.get("c")]).toEqual([0, 1]);
  });

  it("says how many of the rows a fold hides are waiting for an answer", () => {
    const list = [
      s("p", { repo: "app" }),
      s("c1", { repo: "app", originSession: "p", state: "question" }),
      s("g1", { repo: "app", originSession: "c1", state: "permission" }),
      s("c2", { repo: "app", originSession: "p" }),
      // A stopped session's carried question is not a wait: answering it moves nothing now.
      s("c3", { repo: "app", originSession: "p", alive: false, carried: "question" }),
    ];
    const folded = activeGroups(list, repos, spaces, null)[0];
    expect(folded.hiddenWaiting.get("p")).toBe(2);
    const open = activeGroups(list, repos, spaces, null, new Set(["p"]))[0];
    expect(open.hiddenWaiting.has("p")).toBe(false);
    expect(open.hiddenWaiting.get("c1")).toBe(1);
  });

  it("a child in another repository is a root under its own heading", () => {
    const list = [s("p", { repo: "app" }), s("c", { repo: "zeta", originSession: "p" })];
    const groups = activeGroups(list, repos, spaces, null);
    expect(groups.map((g) => names(g.sessions))).toEqual([["p"], ["c"]]);
    expect(groups[0].fold.get("p")?.hasChildren).toBe(false);
    // Its parent is under another heading, so here it is a root.
    expect(groups[1].depth.get("c")).toBe(0);
  });

  describe("a corrupted originSession cycle", () => {
    const cycle = [s("a", { repo: "app", originSession: "b", state: "question" }), s("b", { repo: "app", originSession: "a" })];

    it("is cut at one member, the same one whatever the order of the list", () => {
      expect([...cycleCuts(cycle)]).toEqual(["a"]);
      expect([...cycleCuts([...cycle].reverse())]).toEqual(["a"]);
      expect(cycleCuts([s("p"), s("c", { originSession: "p" }), s("self", { originSession: "self" })]).size).toBe(0);
    });

    it("still shows a card to open the family from", () => {
      const g = activeGroups(cycle, repos, spaces, null)[0];
      expect(names(g.sessions)).toEqual(["a"]);
      expect(g.total).toBe(2);
      expect(g.fold.get("a")).toEqual({ hasChildren: true, hidden: 1 });
      // The one waiting is the card on screen, not the row it hides.
      expect(g.hiddenWaiting.has("a")).toBe(false);
      // The card handed out is the member's own session, link and all.
      expect(g.sessions[0]).toBe(cycle[0]);
    });

    it("opens into a parent and a child, and opening the child changes nothing", () => {
      for (const opened of [["a"], ["a", "b"]]) {
        const g = activeGroups(cycle, repos, spaces, null, new Set(opened))[0];
        expect(names(g.sessions)).toEqual(["a", "b"]);
        expect([g.depth.get("a"), g.depth.get("b")]).toEqual([0, 1]);
      }
      // Opening only the member that is not the root leaves the family folded.
      expect(names(activeGroups(cycle, repos, spaces, null, new Set(["b"]))[0].sessions)).toEqual(["a"]);
    });

    it("a session that names itself as its parent is a root", () => {
      const g = activeGroups([s("self", { repo: "app", originSession: "self" })], repos, spaces, null)[0];
      expect(g.depth.get("self")).toBe(0);
      expect(g.fold.get("self")?.hasChildren).toBe(false);
    });
  });

  it("puts the family that waits for an answer first inside its group", () => {
    const list = [
      s("calm", { repo: "app", createdAt: "2026-11-02T00:00:00Z" }),
      s("p", { repo: "app", createdAt: "2026-11-01T00:00:00Z" }),
      s("c", { repo: "app", originSession: "p", state: "question" }),
    ];
    expect(names(activeGroups(list, repos, spaces, null)[0].sessions)).toEqual(["p", "calm"]);
  });
});

describe("unattended groups", () => {
  const list = [
    s("a", { repo: "app" }),
    s("run", { origin: "queue" }),
    s("kid", { origin: "session", originSession: "run", alive: false }),
    s("tick", { origin: "schedule", scheduleId: "sc1" }),
    s("wt", { origin: "session", originSession: "tick", worktree: true, repo: "app@wip-x" }),
    s("old", { origin: "queue", alive: false }),
  ];
  const repos = [repo("app", { remote: "github.com", remotePath: "acme/app" }), repo("app@wip-x", { remote: "github.com", remotePath: "acme/app", worktree: true, parent: "app" })];

  it("lists running runs with every descendant, and not a run that has stopped", () => {
    expect(names(unattendedScope(list, null, undefined, repos))).toEqual(["run", "kid", "tick", "wt"]);
  });

  it("follow the three sections, one group per kind", () => {
    const g = activeGroups(list, repos, [], null);
    expect(g.map((x) => x.kind)).toEqual(["repo", "autorun", "schedule"]);
    expect(g.map((x) => x.key).slice(1)).toEqual(["u:autorun", "u:schedule"]);
    expect(g[1].total).toBe(2);
    expect(g[1].alive).toBe(1);
  });

  it("groups by root category and orders headings by category position", () => {
    const queued = [
      ...list,
      s("first", { origin: "queue", queueCategoryId: "first", alive: false }),
      s("helper", { origin: "session", originSession: "first", queueCategoryId: "second" }),
      s("reviewer", { origin: "session", originSession: "helper", alive: false }),
      s("second", { origin: "queue", queueCategoryId: "second" }),
      s("unknown", { origin: "queue", queueCategoryId: "deleted" }),
    ];
    const queues = [
      { categoryId: "second", category: "Alpha", repo: "app", categoryPosition: 2 },
      { categoryId: "first", category: "Zulu", repo: "app", categoryPosition: 1 },
    ];
    const g = activeGroups(queued, repos, [], null, new Set(["helper"]), undefined, true, 0, queues);
    expect(g.map((x) => x.key).slice(1)).toEqual([
      "u:autorun:first", "u:autorun:second", "u:autorun", "u:schedule",
    ]);
    expect(g[1]).toMatchObject({ label: "Zulu", hint: "app", total: 2, alive: 1 });
    expect(names(g[1].sessions)).toEqual(["helper", "reviewer"]);
    expect(names(g[2].sessions)).toEqual(["second"]);
    // The category-less run and the one whose category is gone share one generic group.
    expect(names(g[3].sessions).sort()).toEqual(["run", "unknown"]);
  });

  it("does not list a schedule's worktree child twice when its schedule shows in Sessions", () => {
    const shown = new Set(["sc1"]);
    const g = activeGroups(list, repos, [], null, new Set(), shown);
    const all = g.flatMap((x) => x.sessions.map((y) => y.name));
    expect(all.filter((n) => n === "wt")).toHaveLength(1);
    expect(g.find((x) => x.kind === "repo")!.sessions.map((y) => y.name)).toContain("wt");
  });

  it("counts their waiting sessions in the heading but not on the rail icon", () => {
    const w = [s("run", { origin: "queue", state: "question" }), s("mine", { state: "question" })];
    const g = activeGroups(w, [], [], null);
    expect(g.find((x) => x.kind === "autorun")!.waiting).toBe(1);
    expect(waitingSessions(w)).toBe(1);
  });
});

describe("recently stopped sessions (#5155)", () => {
  const now = Date.parse("2026-11-26T12:00:00Z");
  const ago = (ms: number) => new Date(now - ms).toISOString();
  const H = 3600 * 1000;

  it("lists a session for 24 hours after stoppedAt, then drops it", () => {
    const list = [
      s("fresh", { alive: false, stoppedAt: ago(H) }),
      s("edge", { alive: false, stoppedAt: ago(RECENT_STOP_MS) }),
      s("old", { alive: false, stoppedAt: ago(RECENT_STOP_MS + 1000) }),
    ];
    expect(names(activeScope(list, null, undefined, [], now))).toEqual(["fresh", "edge"]);
  });

  it("does not list a stopped session with no stoppedAt (an older Agent) or an unreadable one", () => {
    const list = [s("none", { alive: false }), s("junk", { alive: false, stoppedAt: "yesterday" }), s("nozone", { alive: false, stoppedAt: "2026-11-26T11:30:00" }), s("space", { alive: false, stoppedAt: "2026-11-26 11:30:00Z" })];
    expect(names(activeScope(list, null, undefined, [], now))).toEqual([]);
    expect(stoppedRecently(list[0], now)).toBe(false);
    expect(stoppedRecently(list[1], now)).toBe(false);
  });

  it("treats a stop far ahead of the browser's clock as unknown", () => {
    expect(stoppedRecently(s("far", { alive: false, stoppedAt: new Date(now + 3 * 24 * H).toISOString() }), now)).toBe(false);
  });

  it("groups a mirrored space session by its place, which the stopped list sends instead of `space`", () => {
    const repos = [repo("app", { remote: "github.com", remotePath: "acme/app" })];
    const spaces = [{ folder: "app", name: "App space", dir: "/h/spaces/app" }] as Space[];
    const list = [
      s("inspace", { dir: "/h/spaces/app", repo: "app", alive: false, stoppedAt: ago(H), place: { kind: "space", id: "app" } }),
      s("inrepo", { dir: "/h/repos/app", repo: "app", alive: false, stoppedAt: ago(H), place: { kind: "repo", id: "app" } }),
    ];
    const groups = activeGroups(list, repos, spaces, null, new Set(), undefined, true, now);
    expect(groups.map((g) => [g.kind, g.label, names(g.sessions)])).toEqual([["repo", "app", ["inrepo"]], ["space", "App space", ["inspace"]]]);
  });

  it("keeps a mirrored space session out of a working set that holds the same-named repository", () => {
    const list = [s("inspace", { dir: "/h/spaces/app", repo: "app", alive: false, stoppedAt: ago(H), place: { kind: "space", id: "app" } })];
    expect(names(activeScope(list, set({ repos: ["app"] }), undefined, [], now))).toEqual([]);
  });

  it("never reads a live session's stoppedAt", () => {
    expect(stoppedRecently(s("live", { stoppedAt: ago(H) }), now)).toBe(false);
  });

  it("counts a stopped instant ahead of the browser's clock as recent", () => {
    expect(stoppedRecently(s("skew", { alive: false, stoppedAt: new Date(now + 5 * 60000).toISOString() }), now)).toBe(true);
  });

  it("still leaves shells and unattended runs out", () => {
    const list = [s("sh", { kind: "shell", alive: false, stoppedAt: ago(H) }), s("run", { origin: "queue", alive: false, stoppedAt: ago(H) })];
    expect(names(activeScope(list, null, undefined, [], now))).toEqual([]);
  });

  it("counts the stopped sessions that left the window at the foot of their group, not as rows", () => {
    const repos = [repo("app", { remote: "github.com", remotePath: "acme/app" })];
    const list = [
      s("live", { dir: "/h/repos/app", repo: "app" }),
      s("recent", { dir: "/h/repos/app", repo: "app", alive: false, stoppedAt: ago(H) }),
      s("old1", { dir: "/h/repos/app", repo: "app", alive: false, stoppedAt: ago(30 * H) }),
      s("old2", { dir: "/h/repos/app", repo: "app", alive: false }),
    ];
    const groups = activeGroups(list, repos, [], null, new Set(), undefined, true, now);
    expect(groups).toHaveLength(1);
    expect(names(groups[0].sessions)).toEqual(["live", "recent"]);
    expect(groups[0].older).toBe(2);
    expect(names(olderStopped(list, null, undefined, repos, now))).toEqual(["old1", "old2"]);
  });

  it("makes no group out of sessions that are only old", () => {
    const list = [s("old", { alive: false, stoppedAt: ago(48 * H) })];
    expect(activeGroups(list, [], [], null, new Set(), undefined, true, now)).toEqual([]);
  });
});

// Projects (ADR 0158): a session of a listed project is grouped under it and nowhere else.
describe("project groups", () => {
  const now = Date.parse("2026-11-26T12:00:00Z");
  const ago = (h: number) => new Date(now - h * 3600_000).toISOString();
  const repos = [repo("app", { remote: "github.com", remotePath: "acme/app" })];
  const names2 = new Map([["prj_b", "Beta"], ["prj_a", "Alpha"], ["prj_c", "Alpha"]]);
  const groupsOf = (list: Session[], over: { set?: WorkingSet; projects?: ReadonlyMap<string, string>; expanded?: string[] } = {}) =>
    activeGroups(list, repos, [], over.set ?? null, new Set(over.expanded ?? list.map((x) => x.name)), undefined, true, now, [], over.projects ?? names2);
  const shape = (list: Session[], over?: Parameters<typeof groupsOf>[1]) => groupsOf(list, over).map((g) => [g.key, names(g.sessions)]);

  it("lists a project's sessions under it, before the repositories, and not again under theirs", () => {
    const list = [s("plain", { repo: "app" }), s("worker", { repo: "app", projectId: "prj_b" })];
    expect(shape(list)).toEqual([["p:prj_b", ["worker"]], ["r:github.com/acme/app", ["plain"]]]);
  });

  it("keeps two projects of one name apart, and orders them by name then id", () => {
    const list = [s("c", { projectId: "prj_c" }), s("b", { projectId: "prj_b" }), s("a", { projectId: "prj_a" })];
    expect(groupsOf(list).map((g) => [g.key, g.label])).toEqual([["p:prj_a", "Alpha"], ["p:prj_c", "Alpha"], ["p:prj_b", "Beta"]]);
  });

  it("leaves a session of an unlisted project where it is listed without one", () => {
    const list = [s("worker", { repo: "app", projectId: "prj_gone" }), s("lead", { projectId: "prj_gone", coordinator: true })];
    expect(shape(list)).toEqual([["r:github.com/acme/app", ["worker"]], ["o:", ["lead"]]]);
    expect(shape(list, { projects: new Map() })).toEqual([["r:github.com/acme/app", ["worker"]], ["o:", ["lead"]]]);
  });

  it("puts the coordinator first, ahead of a family that waits", () => {
    const list = [
      s("asks", { repo: "app", projectId: "prj_b", state: "question", createdAt: ago(1) }),
      s("lead", { projectId: "prj_b", coordinator: true, createdAt: ago(9) }),
      s("kid", { repo: "app", projectId: "prj_b", originSession: "lead" }),
      s("grand", { repo: "app", projectId: "prj_b", originSession: "kid" }),
    ];
    const [g] = groupsOf(list);
    expect(names(g.sessions)).toEqual(["lead", "kid", "grand", "asks"]);
    expect([g.depth.get("kid"), g.depth.get("grand")]).toEqual([1, 2]);
  });

  it("keeps a long-stopped coordinator listed without counting it as running, and drags nothing with it", () => {
    const list = [
      s("lead", { projectId: "prj_b", coordinator: true, alive: false, stoppedAt: ago(90) }),
      s("stale", { repo: "app", projectId: "prj_b", originSession: "lead", alive: false, stoppedAt: ago(80) }),
      s("never", { projectId: "prj_a", coordinator: true, alive: false }),
    ];
    const groups = groupsOf(list);
    expect(groups.map((g) => [g.key, names(g.sessions), g.alive, g.total, g.older])).toEqual([
      ["p:prj_a", ["never"], 0, 1, 0],
      ["p:prj_b", ["lead"], 0, 1, 1],
    ]);
  });

  it("splits a family by each member's own project, every session listed exactly once", () => {
    const list = [
      s("lead", { projectId: "prj_b", coordinator: true }),
      s("outside", { repo: "app", originSession: "lead" }),
      s("other", { repo: "app", projectId: "prj_a", originSession: "outside" }),
      s("back", { repo: "app", projectId: "prj_b", originSession: "other" }),
    ];
    const groups = groupsOf(list);
    expect(groups.map((g) => [g.key, names(g.sessions)])).toEqual([
      ["p:prj_a", ["other"]],
      ["p:prj_b", ["lead", "back"]],
      ["r:github.com/acme/app", ["outside"]],
    ]);
    expect(groups.flatMap((g) => names(g.sessions)).sort()).toEqual(["back", "lead", "other", "outside"]);
  });

  it("is narrowed by the working set like any other session, the coordinator included", () => {
    const list = [
      s("lead", { projectId: "prj_b", coordinator: true, alive: false }),
      s("worker", { repo: "app", projectId: "prj_b" }),
    ];
    expect(shape(list, { set: set({ repos: ["app"] }) })).toEqual([["p:prj_b", ["worker"]]]);
    expect(shape(list, { set: set({ sessions: ["lead"] }) })).toEqual([["p:prj_b", ["lead"]]]);
    expect(shape(list, { set: set({ repos: ["elsewhere"] }) })).toEqual([]);
  });

  it("cuts the coordinator's own parent in the group, and counts what waits three levels down", () => {
    const list = [
      s("opener", { projectId: "prj_b" }),
      s("lead", { projectId: "prj_b", coordinator: true, originSession: "opener" }),
      s("c1", { repo: "app", projectId: "prj_b", originSession: "lead" }),
      s("c2", { repo: "app", projectId: "prj_b", originSession: "c1" }),
      s("c3", { repo: "app", projectId: "prj_b", originSession: "c2", state: "question" }),
    ];
    const [open] = groupsOf(list);
    expect(names(open.sessions)).toEqual(["lead", "c1", "c2", "c3", "opener"]);
    expect(["lead", "c1", "c2", "c3", "opener"].map((n) => open.depth.get(n))).toEqual([0, 1, 2, 3, 0]);
    const [folded] = groupsOf(list, { expanded: [] });
    expect(names(folded.sessions)).toEqual(["lead", "opener"]);
    expect([folded.hiddenWaiting.get("lead"), folded.waiting, folded.total]).toEqual([1, 1, 5]);
  });

  it("lists every session once with unattended runs in the mix", () => {
    const list = [
      s("lead", { projectId: "prj_b", coordinator: true }),
      s("run", { repo: "app", origin: "queue" }),
      s("kid", { repo: "app", origin: "session", originSession: "run", projectId: "prj_b" }),
    ];
    const listed = groupsOf(list).flatMap((g) => g.sessions.map((x) => `${g.key}/${x.name}`));
    expect(listed).toEqual(["p:prj_b/lead", "u:autorun/run", "u:autorun/kid"]);
  });

  it("does not change what the rail icon counts", () => {
    const list = [s("lead", { projectId: "prj_b", coordinator: true, state: "question" }), s("w", { repo: "app", projectId: "prj_b", state: "plan" })];
    expect(waitingSessions(list)).toBe(2);
    expect(groupsOf(list)[0].waiting).toBe(2);
  });
});
