import { describe, expect, it } from "vitest";
import type { Session } from "../../types/session.ts";
import type { Repo } from "../repos/store.ts";
import { buildRuns, type RunDelivery } from "./runs.ts";
import { ancestorNames, planClearFinished, survivingDescendants, runStopScope, runWorktreeNode } from "./runActions.ts";
import { planStopTree } from "../repos/stopTree.ts";
import { defaultSelection, planTree } from "../repos/deleteTree.ts";

const sess = (name: string, extra: Partial<Session>): Session => ({ name, kind: "claude", alive: true, ...extra });
const closed: RunDelivery = { id: "d", categoryId: "c", state: "closed", outcome: "clean", turnOutcome: "clean", sentAt: "", createdAt: "", closedAt: "", heldBy: "" };
const repos: Repo[] = [
  { name: "base" },
  { name: "base@wip-a", worktree: true, parent: "base" },
  { name: "base@wip-b", worktree: true, parent: "base" },
  { name: "base@wip-c", worktree: true, parent: "base" },
];
const runsOf = (sessions: Session[], names: string[]) => buildRuns(sessions, new Map(names.map((n) => [n, closed])));

describe("runStopScope", () => {
  const sessions = [
    sess("run", { origin: "queue", repo: "base@wip-a" }),
    sess("rev", { origin: "session", originSession: "run", repo: "base@wip-b" }),
    sess("mine", { origin: "user", repo: "base@wip-a" }),
  ];
  const [run] = buildRuns(sessions, new Map());

  it("names only the run's live sessions, however many copies they use", () => {
    const s = runStopScope(run, repos)!;
    expect([...s.only].sort()).toEqual(["rev", "run"]);
    expect(s.node.repo.name).toBe("base@wip-a");
    expect(s.node.children.map((c) => c.repo.name)).toEqual(["base@wip-b"]);
  });

  it("is null once nothing of the run is alive", () => {
    const [stopped] = buildRuns(sessions.map((x) => ({ ...x, alive: false })), new Map());
    expect(runStopScope(stopped, repos)).toBeNull();
  });
});

// #5277: the shared queue bucket starts a run in home, and a home session has no folder since the
// stored place decides. The run still gets a head of its own, and never a same-named copy's.
describe("runStopScope outside a working copy", () => {
  const home = { kind: "home" as const };
  const withDev: Repo[] = [...repos, { name: "dev" }, { name: "notes" }];
  const plan = (sessions: Session[]) => {
    const [run] = buildRuns(sessions, new Map());
    const scope = runStopScope(run, withDev)!;
    return planStopTree(scope.node, sessions, 0, new Set(), false, scope.only).map((g) => [g.repo.name, g.rows.map((r) => r.session.name)]);
  };

  it("stops a run that only works in home, and not a session of the repository named like home", () => {
    const sessions = [
      sess("run", { origin: "queue", repo: "", dir: "/home/dev", place: home }),
      sess("mine", { origin: "user", repo: "dev", dir: "/home/dev/repos/dev", place: { kind: "repo", id: "dev" } }),
    ];
    expect(plan(sessions)).toEqual([["~", ["run"]]]);
  });

  it("stops a home parent with its children in a repository, each under its own place", () => {
    const sessions = [
      sess("run", { origin: "queue", repo: "", dir: "/home/dev", place: home }),
      sess("rev", { origin: "session", originSession: "run", repo: "base@wip-b", place: { kind: "worktree", id: "base@wip-b", parent: "base" } }),
    ];
    expect(plan(sessions)).toEqual([["~", ["run"]], ["base@wip-b", ["rev"]]]);
  });

  it("keeps a run in a space apart from the repository of the same name", () => {
    const sessions = [
      sess("run", { origin: "queue", repo: "", space: "notes", place: { kind: "space", id: "notes" } }),
      sess("mine", { origin: "user", repo: "notes", place: { kind: "repo", id: "notes" } }),
    ];
    expect(plan(sessions)).toEqual([["~/spaces/notes", ["run"]]]);
  });
});

describe("runWorktreeNode", () => {
  it("offers a worktree and never a base clone", () => {
    const a = [sess("r", { origin: "queue", repo: "base@wip-a" })];
    const b = [sess("r", { origin: "queue", repo: "base" })];
    expect(runWorktreeNode(buildRuns(a, new Map())[0], repos, a)!.repo.name).toBe("base@wip-a");
    expect(runWorktreeNode(buildRuns(b, new Map())[0], repos, b)).toBeNull();
  });

  it("does not offer a worktree the run did not create (the member's session ran there first)", () => {
    const sessions = [
      sess("mine", { origin: "user", repo: "base@wip-a", createdAt: "2026-11-01T00:00:00Z" }),
      sess("r", { origin: "queue", repo: "base@wip-a", createdAt: "2026-11-02T00:00:00Z" }),
    ];
    expect(runWorktreeNode(buildRuns(sessions, new Map())[0], repos, sessions)).toBeNull();
  });

  it("does not offer a worktree a member's session joined after the run made it", () => {
    const sessions = [
      sess("r", { origin: "queue", alive: false, repo: "base@wip-a", createdAt: "2026-11-01T00:00:00Z" }),
      sess("mine", { origin: "user", alive: false, repo: "base@wip-a", createdAt: "2026-11-02T00:00:00Z" }),
    ];
    const rec: Repo[] = [{ name: "base" }, { name: "base@wip-a", worktree: true, parent: "base", createdBy: "r" }];
    for (const rp of [repos, rec]) expect(runWorktreeNode(buildRuns(sessions, new Map())[0], rp, sessions)).toBeNull();
  });
});

describe("a worktree whose creator the Agent recorded", () => {
  const rec = (createdBy: string): Repo[] => [{ name: "base" }, { name: "base@wip-a", worktree: true, parent: "base", createdBy }];
  // The member's session created the copy and was archived, so the run is the first one listed.
  const sessions = [sess("r", { origin: "queue", repo: "base@wip-a", createdAt: "2026-11-02T00:00:00Z", alive: false })];

  it("is not offered when another session created it, even if the run is the first one listed", () => {
    const run = buildRuns(sessions, new Map())[0];
    expect(runWorktreeNode(run, rec("mine"), sessions)).toBeNull();
    expect(runWorktreeNode(run, rec("r"), sessions)!.repo.name).toBe("base@wip-a");
  });

  it("is not offered when a member's session sorts before the run at the same timestamp", () => {
    const tie = [
      sess("saaaaaa", { origin: "user", repo: "base@wip-a", createdAt: "2026-11-02T00:00:00Z", alive: false }),
      sess("szzzzzz", { origin: "queue", repo: "base@wip-a", createdAt: "2026-11-02T00:00:00Z", alive: false }),
    ];
    const run = buildRuns(tie, new Map())[0];
    expect(runWorktreeNode(run, rec("szzzzzz"), tie)).toBeNull();
    expect(runWorktreeNode(run, rec("szzzzzz"), [tie[1]])!.repo.name).toBe("base@wip-a");
  });

  it("is not offered when the record says no session owns the copy, or cannot be read", () => {
    const run = buildRuns(sessions, new Map())[0];
    for (const createdByState of ["none", "unreadable"] as const) {
      const repos: Repo[] = [{ name: "base" }, { name: "base@wip-a", worktree: true, parent: "base", createdByState }];
      expect(runWorktreeNode(run, repos, sessions)).toBeNull();
    }
  });

  it("is not cleared with the finished runs either", () => {
    const merged = sess("r", { origin: "queue", repo: "base@wip-a", alive: false, pr: { state: "merged" } as Session["pr"] });
    const runs = runsOf([merged], ["r"]);
    expect(planClearFinished(runs, [merged], rec("mine")).nodes).toEqual([]);
    expect(planClearFinished(runs, [merged], rec("r")).nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
  });
});

describe("planClearFinished", () => {
  const merged = { number: 1, state: "merged" as const, url: "u" };
  const sessions = [
    sess("r1", { origin: "queue", alive: false, repo: "base@wip-a", pr: merged, createdAt: "2026-11-01T00:00:00Z" }),
    sess("k1", { origin: "session", originSession: "r1", alive: false, repo: "base@wip-a", createdAt: "2026-11-01T01:00:00Z" }),
    sess("r2", { origin: "queue", alive: false, repo: "base@wip-b", pr: { number: 2, state: "open", url: "u" } }),
    sess("r3", { origin: "queue", alive: false, repo: "base@wip-c", pr: merged, createdAt: "2026-11-01T00:00:00Z" }),
    sess("mine", { origin: "user", alive: false, repo: "base@wip-c", createdAt: "2026-11-02T00:00:00Z" }),
    sess("r4", { origin: "queue", alive: true, repo: "base" }),
  ];
  const runs = runsOf(sessions, ["r1", "r2", "r3"]);

  it("offers every finished run's worktree, merged or not, and archives the sessions outside them", () => {
    const p = planClearFinished(runs, sessions, repos);
    expect(p.nodes.map((n) => n.repo.name)).toEqual(["base@wip-a", "base@wip-b"]);
    expect(p.nodes[0].children).toEqual([]);
    // r1/k1 and r2 go with their worktrees, so neither run loses its sessions while its copy
    // stays; r3's copy holds a session of the member's, so it is not offered.
    expect(p.archive.flat().map((s) => s.name)).toEqual(["r3"]);
  });

  it("never touches a run that has not ended, nor a member's session", () => {
    const p = planClearFinished(runs, sessions, repos);
    expect(p.archive.flat().map((s) => s.name)).not.toContain("r4");
    expect(p.archive.flat().map((s) => s.name)).not.toContain("mine");
  });

  it("lists the run last, after what it started, and reads state from the latest list", () => {
    const base = [
      sess("r", { origin: "queue", alive: false, repo: "base" }),
      sess("k1", { origin: "session", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z" }),
      sess("k2", { origin: "session", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-02T00:00:00Z" }),
    ];
    const rs = runsOf(base, ["r"]);
    expect(planClearFinished(rs, base, repos).archive[0].map((s) => s.name)).toEqual(["k1", "k2", "r"]);
    const resumed = base.map((s) => (s.name === "k1" ? { ...s, alive: true } : s));
    // k1 is alive again: the run keeps it, so the run itself is kept too.
    expect(planClearFinished(rs, resumed, repos).archive[0].map((s) => s.name)).toEqual(["k2"]);
  });

  it("keeps every ancestor of a session that cannot be archived (locked grandchild)", () => {
    const tree = [
      sess("r", { origin: "queue", alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z" }),
      sess("c", { origin: "session", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-02T00:00:00Z" }),
      sess("g", { origin: "session", originSession: "c", alive: false, locked: true, repo: "base", createdAt: "2026-11-03T00:00:00Z" }),
      sess("c2", { origin: "session", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-04T00:00:00Z" }),
    ];
    expect(planClearFinished(runsOf(tree, ["r"]), tree, repos).archive[0].map((s) => s.name)).toEqual(["c2"]);
  });

  it("lists a deeper session before its parent", () => {
    const tree = [
      sess("r", { origin: "queue", alive: false, repo: "base", createdAt: "2026-11-01T00:00:00Z" }),
      sess("c", { origin: "session", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-02T00:00:00Z" }),
      sess("g", { origin: "session", originSession: "c", alive: false, repo: "base", createdAt: "2026-11-03T00:00:00Z" }),
    ];
    expect(planClearFinished(runsOf(tree, ["r"]), tree, repos).archive[0].map((s) => s.name)).toEqual(["g", "c", "r"]);
  });

  it("keeps a merged run's worktree while a session of the run lives elsewhere", () => {
    const tree = [
      sess("r", { origin: "queue", alive: false, repo: "base@wip-a", pr: { number: 1, state: "merged", url: "u" }, createdAt: "2026-11-01T00:00:00Z" }),
      sess("c", { origin: "session", originSession: "r", alive: true, repo: "base", createdAt: "2026-11-02T00:00:00Z" }),
    ];
    const rs = runsOf(tree, ["r"]);
    const p = planClearFinished(rs, tree, repos);
    expect(p.nodes).toEqual([]);
    expect(p.archive).toEqual([]); // the root stays too: its worktree is a candidate, its child is alive
    expect(runWorktreeNode(rs[0], repos, tree)).toBeNull();
    // Once the child is gone from the list the copy is offered.
    const after = planClearFinished(rs, tree.filter((s) => s.name !== "c"), repos);
    expect(after.nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
  });

  it("keeps a worktree two finished runs share while the other run has a session elsewhere", () => {
    const merged = { number: 1, state: "merged" as const, url: "u" };
    const tree = [
      sess("a", { origin: "queue", alive: false, repo: "base@wip-a", pr: merged, createdAt: "2026-11-01T00:00:00Z" }),
      sess("b", { origin: "queue", alive: false, repo: "base@wip-a", createdAt: "2026-11-02T00:00:00Z" }),
      sess("bc", { origin: "session", originSession: "b", alive: true, repo: "base", createdAt: "2026-11-03T00:00:00Z" }),
    ];
    const rs = runsOf(tree, ["a", "b"]);
    expect(planClearFinished(rs, tree, repos).nodes).toEqual([]);
    expect(planClearFinished(rs, tree.filter((s) => s.name !== "bc"), repos).nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
    // The row menu of run A refuses the same copy for the same reason.
    expect(runWorktreeNode(rs.find((r) => r.root.name === "a")!, repos, tree)).toBeNull();
    expect(runWorktreeNode(rs.find((r) => r.root.name === "a")!, repos, tree.filter((s) => s.name !== "bc"))!.repo.name).toBe("base@wip-a");
  });

  it("offers the worktree at once when the run's other sessions elsewhere are planned for archive", () => {
    const tree = [
      sess("r", { origin: "queue", alive: false, repo: "base@wip-a", pr: { number: 1, state: "merged", url: "u" }, createdAt: "2026-11-01T00:00:00Z" }),
      sess("c", { origin: "session", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-02T00:00:00Z" }),
    ];
    const p = planClearFinished(runsOf(tree, ["r"]), tree, repos);
    expect(p.archive.map((g) => g.map((s) => s.name))).toEqual([["c"]]);
    expect(p.nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
    // A locked child stays listed, so it is not planned and the copy is not offered.
    const locked = tree.map((s) => (s.name === "c" ? { ...s, locked: true } : s));
    expect(planClearFinished(runsOf(locked, ["r"]), locked, repos).nodes).toEqual([]);
  });

  it("does not offer the copy again once a session started from it stays listed after the archive", () => {
    const tree = [
      sess("r", { origin: "queue", alive: false, repo: "base@wip-a", pr: { number: 1, state: "merged", url: "u" }, createdAt: "2026-11-01T00:00:00Z" }),
      sess("c", { origin: "session", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-02T00:00:00Z" }),
    ];
    const rs = runsOf(tree, ["r"]);
    expect(planClearFinished(rs, tree, repos).nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
    // `c` stayed listed: deleting the copy would archive the root and leave `c` outside any run.
    const after = planClearFinished(rs, tree, repos, true, true);
    expect(after.nodes).toEqual([]);
    expect(after.holds.size).toBe(0);
  });

  it("settled: a stopped child that appeared outside the copy after the plan keeps the copy too", () => {
    const root = sess("r", { origin: "queue", alive: false, repo: "base@wip-a", pr: { number: 1, state: "merged", url: "u" }, createdAt: "2026-11-01T00:00:00Z" });
    const planTime = [root];
    const later = [...planTime, sess("y", { origin: "session", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-03T00:00:00Z" })];
    expect(planClearFinished(runsOf(planTime, ["r"]), planTime, repos).nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
    // Unsettled, y is a session the plan would archive; settled, nothing is planned, so it stays.
    expect(planClearFinished(runsOf(later, ["r"]), later, repos, true, true).nodes).toEqual([]);
  });

  describe("runs that ended without a PR", () => {
    const integ = (relation: "same" | "contained" | "unmerged", worktreeUnique = 0) => ({ targetUnique: 0, worktreeUnique, relation });
    const wt = (extra: Partial<Repo>): Repo[] => [{ name: "base" }, { name: "base@wip-a", worktree: true, parent: "base", createdBy: "r", ...extra }];
    const tree = [sess("r", { origin: "queue", alive: false, repo: "base@wip-a", createdAt: "2026-11-01T00:00:00Z" })];
    const plan = (rp: Repo[]) => planClearFinished(runsOf(tree, ["r"]), tree, rp);

    it("offers a clean, fully contained worktree", () => {
      for (const relation of ["same", "contained"] as const) {
        expect(plan(wt({ integration: integ(relation) })).nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
      }
    });

    // Archiving the run while its copy stays is what left worktrees no run lists any more: the
    // copy is offered whatever it holds, and the dialog's grade decides whether it is ticked.
    it("offers a dirty tree, unique commits, an unpushed-ahead branch or unknown state, and archives nothing of the run", () => {
      for (const extra of [
        { dirty: true, integration: integ("same") },
        { integration: integ("unmerged", 2) },
        { integration: integ("contained", 1) },
        { ahead: 1, integration: integ("same") },
        { integration: undefined },
      ] as Partial<Repo>[]) {
        const p = plan(wt(extra));
        expect(p.nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
        expect(p.archive).toEqual([]);
      }
    });

    // The copy is still offered (or no run would list it any more), but the dialog's default
    // tick is the part that needs a clean copy.
    it("ticks an offered clean copy and not one whose status could not be read", () => {
      for (const [statusOk, ticked] of [[true, ["base@wip-a"]], [false, []]] as const) {
        const p = plan(wt({ integration: integ("same"), statusOk }));
        expect(p.nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
        expect([...defaultSelection(p.nodes.flatMap((n) => planTree(n, tree)))]).toEqual(ticked);
      }
    });

    it("offers the worktree of a run whose PR is open, closed or merged", () => {
      for (const state of ["open", "closed", "merged"] as const) {
        const withPr = tree.map((s) => ({ ...s, pr: { number: 3, state, url: "u" } }));
        const p = planClearFinished(runsOf(withPr, ["r"]), withPr, wt({ integration: integ("unmerged", 5) }));
        expect(p.nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
        expect(p.archive).toEqual([]);
      }
    });

    // A reviewer the run started in a worktree of its own: archiving it while the root's copy
    // is offered would leave that worktree with no session and no run.
    it("offers a worktree a session of the run created for itself, together with the root's", () => {
      const t = [...tree, sess("rv", { origin: "session", originSession: "r", alive: false, repo: "base@wip-b", createdAt: "2026-11-02T00:00:00Z" })];
      const rp = [...wt({ integration: integ("unmerged", 4) }), { name: "base@wip-b", worktree: true, parent: "base", createdBy: "rv" }];
      const p = planClearFinished(runsOf(t, ["r"]), t, rp);
      expect(p.nodes.map((n) => n.repo.name).sort()).toEqual(["base@wip-a", "base@wip-b"]);
      expect(p.archive).toEqual([]);
      // The child's copy without the Agent's record is not guessed at: it stays, with its
      // session, and so does the root (the root's copy cannot go while its reviewer stays).
      const guess = planClearFinished(runsOf(t, ["r"]), t, [...wt({}), { name: "base@wip-b", worktree: true, parent: "base" }]);
      expect(guess.nodes).toEqual([]);
      expect(guess.archive).toEqual([]);
    });

    it("makes the root's copy wait for a reviewer's copy that needs review", () => {
      const t = [...tree, sess("rv", { origin: "session", originSession: "r", alive: false, repo: "base@wip-b", createdAt: "2026-11-02T00:00:00Z" })];
      const rp = [...wt({ integration: integ("unmerged", 4) }), { name: "base@wip-b", worktree: true, parent: "base", createdBy: "rv", dirty: true }];
      const p = planClearFinished(runsOf(t, ["r"]), t, rp);
      expect([...p.holds]).toEqual([["base@wip-a", ["base@wip-b"]]]);
    });

    // The reviewer's copy can go while the root stays in a base clone or home: archiving a
    // descendant leaves its ancestor listed, and the next clear takes the root.
    it("offers a reviewer's copy while the root lives outside any worktree", () => {
      for (const where of [{ repo: "base" }, { repo: undefined, dir: "/home/dev", place: { kind: "home" as const } }]) {
        const t = [
          sess("r", { origin: "queue", alive: false, createdAt: "2026-11-01T00:00:00Z", ...where }),
          sess("rv", { origin: "session", originSession: "r", alive: false, repo: "base@wip-b", createdAt: "2026-11-02T00:00:00Z" }),
        ];
        const rp: Repo[] = [{ name: "base" }, { name: "base@wip-b", worktree: true, parent: "base", createdBy: "rv" }];
        const p = planClearFinished(runsOf(t, ["r"]), t, rp);
        expect(p.nodes.map((n) => n.repo.name)).toEqual(["base@wip-b"]);
        expect(p.archive).toEqual([]);
        expect(p.holds.size).toBe(0);
      }
    });

    // A handoff the member opened records the run's session as its origin, but is no part of the
    // run: it must not keep the run's copy from being offered.
    it("offers the copy while a member's handoff from the run goes on elsewhere", () => {
      const t = [...tree, sess("h", { origin: "user", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-02T00:00:00Z" })];
      const p = planClearFinished(runsOf(t, ["r"]), t, wt({ integration: integ("unmerged", 2) }));
      expect(p.nodes.map((n) => n.repo.name)).toEqual(["base@wip-a"]);
    });

    it("plans nothing before the repository list has loaded, place or no place", () => {
      const p = planClearFinished(runsOf(tree, ["r"]), tree, [], false);
      expect(p.nodes).toEqual([]);
      expect(p.archive).toEqual([]);
    });

    it("archives nothing in a worktree the repository list does not know yet", () => {
      const inWt = tree.map((s) => ({ ...s, place: { kind: "worktree" as const, id: "base@wip-a", parent: "base" } }));
      for (const rp of [[], [{ name: "base" }]] as Repo[][]) {
        const p = planClearFinished(runsOf(inWt, ["r"]), inWt, rp);
        expect(p.nodes).toEqual([]);
        expect(p.archive).toEqual([]);
      }
    });

    it("keeps the existing ownership checks: another creator, an unreadable record, a member's session in the copy", () => {
      const clean = { integration: integ("same") };
      expect(plan(wt({ ...clean, createdBy: "mine" })).nodes).toEqual([]);
      expect(plan(wt({ ...clean, createdBy: undefined, createdByState: "unreadable" })).nodes).toEqual([]);
      const shared = [...tree, sess("mine", { origin: "user", alive: false, repo: "base@wip-a", createdAt: "2026-11-02T00:00:00Z" })];
      const p = planClearFinished(runsOf(shared, ["r"]), shared, wt(clean));
      expect(p.nodes).toEqual([]);
      expect(p.archive.flat().map((s) => s.name)).not.toContain("mine");
    });

    it("keeps the copy while a session of the run lives or is locked elsewhere", () => {
      const clean = wt({ integration: integ("same") });
      for (const extra of [{ alive: true }, { locked: true }]) {
        const t = [...tree, sess("c", { origin: "session", originSession: "r", alive: false, repo: "base", createdAt: "2026-11-02T00:00:00Z", ...extra })];
        const p = planClearFinished(runsOf(t, ["r"]), t, clean);
        expect(p.nodes).toEqual([]);
        expect(p.archive.flat().map((s) => s.name)).not.toContain("r");
      }
    });
  });

  it("names the ancestors of a session, for keeping them after a failure", () => {
    const tree = [sess("r", { origin: "queue" }), sess("c", { origin: "session", originSession: "r" }), sess("g", { origin: "session", originSession: "c" })];
    expect(ancestorNames("g", tree)).toEqual(["c", "r"]);
  });

  it("offers several worktrees as siblings, none nested under another", () => {
    const more = sessions.filter((s) => s.name !== "mine");
    const p = planClearFinished(runsOf(more, ["r1", "r2", "r3"]), more, repos);
    expect(p.nodes.map((n) => n.repo.name).sort()).toEqual(["base@wip-a", "base@wip-b", "base@wip-c"]);
    expect(p.nodes.every((n) => n.children.length === 0)).toBe(true);
  });
});

describe("survivingDescendants", () => {
  const child = (name: string, parent: string) => sess(name, { origin: "session", originSession: parent });
  const tree = [
    sess("x", {}),
    child("c", "x"),
    child("g", "c"),
    child("y", "x"),
    child("other", "z"),
    // A member's own handoff from x is not part of the run, so it never holds x back.
    sess("h", { origin: "user", originSession: "x" }),
  ];
  it("lists what is still listed below a session, except what this batch archived", () => {
    expect(survivingDescendants("x", tree, new Set()).sort()).toEqual(["c", "g", "y"]);
    expect(survivingDescendants("x", tree, new Set(["c", "g", "y"]))).toEqual([]);
    // c is archived but still listed: what it started is still looked at.
    expect(survivingDescendants("x", tree, new Set(["c", "y"]))).toEqual(["g"]);
  });
  it("does not follow a member's manual handoff", () => {
    expect(survivingDescendants("x", tree, new Set(["c", "g", "y"]))).not.toContain("h");
  });
});
