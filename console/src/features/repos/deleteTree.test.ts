// The grading is what the modal's default tick means, so each rule is pinned with the
// state it stands for. The two that carry real risk are the ones a "simplification" would
// merge: a blocked row is not a review row with a scarier colour (no flag gets past it),
// and the base clone's own block depends on the SELECTION, not on its state.
import { describe, it, expect } from "vitest";
import {
  planTree,
  defaultSelection,
  deleteOrder,
  deleteWaves,
  runPool,
  baseBlockedByWorktrees,
  effectiveGrade,
  heldByDependents,
  holdLevels,
  sessionsToClear,
  sessionsToStop,
  stopUnblocks,
  stoppableSessions,
  summarize,
  type DeleteSession,
} from "./deleteTree.ts";
import type { Repo } from "./store.ts";
import type { RepoTreeNode } from "../../lib/project.ts";
import type { Session } from "../../types/session.ts";

const repo = (name: string, over: Partial<Repo> = {}): Repo => ({
  name,
  worktree: true,
  parent: "app",
  branch: "temp/" + name.split("@")[1],
  integration: { relation: "contained", targetUnique: 47, worktreeUnique: 0 },
  ...over,
});

const node = (r: Repo, children: RepoTreeNode[] = []): RepoTreeNode => ({ repo: r, children, spine: "" });

const sess = (name: string, folder: string, over: Partial<Session> = {}): Session => ({
  name,
  kind: "claude",
  repo: folder,
  ...over,
});

/** The screenshot's shape: a base, a live parent worktree, four finished children. */
const tree = () =>
  node(repo("app@a", { integration: { relation: "contained", targetUnique: 1, worktreeUnique: 0 } }), [
    node(repo("app@b")),
    node(repo("app@c")),
  ]);

describe("削除計画の並べ方", () => {
  it("右クリックした作業コピーが先頭、子はその下（rail と同じ順）", () => {
    const plans = planTree(tree(), []);
    expect(plans.map((p) => p.repo.name)).toEqual(["app@a", "app@b", "app@c"]);
    expect(plans.map((p) => p.depth)).toEqual([0, 1, 1]);
  });

  it("実行順は深い方から（親が先に消えて子が孤児になるのを防ぐ）", () => {
    const deep = node(repo("app@a"), [node(repo("app@b"), [node(repo("app@c"))])]);
    const plans = planTree(deep, []);
    const order = deleteOrder(plans, new Set(["app@a", "app@b", "app@c"]));
    expect(order.map((p) => p.repo.name)).toEqual(["app@c", "app@b", "app@a"]);
  });

  it("止められない行は実行対象から外れる（force でも通らないため）", () => {
    const plans = planTree(node(repo("app@a"), [node(repo("app@b", { locked: true }))]), []);
    const order = deleteOrder(plans, new Set(["app@a", "app@b"]));
    expect(order.map((p) => p.repo.name)).toEqual(["app@a"]);
  });
});

describe("作業コピーの判定", () => {
  it("親に含まれ・未コミット無し・セッションが動いていなければ安全", () => {
    const [p] = planTree(node(repo("app@a")), [sess("s1", "app@a")]);
    expect(p.grade).toBe("safe");
    expect(p.force).toBe(false);
    expect(p.archive.map((s) => s.name)).toEqual(["s1"]);
  });

  it("稼働中のセッションがあれば不可（ロックより後、未コミットより先に見る）", () => {
    const [p] = planTree(node(repo("app@a", { dirty: true })), [sess("s1", "app@a", { alive: true })]);
    expect(p.grade).toBe("blocked");
    expect(p.whyKey).toBe("rp.del.why_alive");
    expect(p.whyCount).toBe(1);
  });

  it("コピー自身のロックが最優先の理由（Agent が真っ先に 403 を返す順）", () => {
    const [p] = planTree(node(repo("app@a", { locked: true })), [sess("s1", "app@a", { alive: true })]);
    expect(p.whyKey).toBe("rp.del.why_locked");
  });

  it("ロックされたセッションが中にいれば不可", () => {
    const [p] = planTree(node(repo("app@a")), [sess("s1", "app@a", { locked: true })]);
    expect(p.grade).toBe("blocked");
    expect(p.whyKey).toBe("rp.del.why_session_locked");
    // A locked session is not archived on the way out either — the row never runs.
    expect(p.archive).toEqual([]);
  });

  it("未コミットは要確認で、削除には force が要る", () => {
    const [p] = planTree(node(repo("app@a", { dirty: true })), []);
    expect(p.grade).toBe("review");
    expect(p.whyKey).toBe("rp.del.why_dirty");
    expect(p.force).toBe(true);
  });

  it("親に無いコミットは要確認（件数つき）", () => {
    const [p] = planTree(
      node(repo("app@a", { integration: { relation: "unmerged", targetUnique: 0, worktreeUnique: 3 } })),
      [],
    );
    expect(p.grade).toBe("review");
    expect(p.whyKey).toBe("rp.del.why_unmerged");
    expect(p.whyCount).toBe(3);
  });

  // A squash-merged branch stays "unmerged" against the parent for good; what decides whether
  // the folder holds anything is whether a remote has its commits.
  it("pushed commits the parent lacks are safe and ticked, unforced", () => {
    const unmerged = { relation: "unmerged" as const, targetUnique: 0, worktreeUnique: 120 };
    for (const integration of [unmerged, { ...unmerged, relation: "diverged" as const, targetUnique: 4 }]) {
      const plans = planTree(node(repo("app@a", { pushed: true, integration })), []);
      expect(plans[0].grade).toBe("safe");
      expect(plans[0].whyKey).toBe("rp.del.why_pushed");
      expect(plans[0].force).toBe(false);
      expect(defaultSelection(plans).has("app@a")).toBe(true);
    }
    // Without the Agent's evidence, ahead 0 alone is not "pushed".
    expect(planTree(node(repo("app@a", { integration: unmerged })), [])[0].grade).toBe("review");
  });

  it("pushed never outranks uncommitted or unpushed work", () => {
    const unmerged = { relation: "unmerged" as const, targetUnique: 0, worktreeUnique: 3 };
    const dirty = planTree(node(repo("app@a", { dirty: true, pushed: true, integration: unmerged })), [])[0];
    expect([dirty.grade, dirty.whyKey]).toEqual(["review", "rp.del.why_dirty"]);
    const ahead = planTree(node(repo("app@a", { ahead: 2, pushed: true, integration: unmerged })), [])[0];
    expect(ahead.grade).toBe("review");
    expect(ahead.force).toBe(true);
  });

  it("未 push も要確認で force 対象（Agent の dirty||ahead ガードと同じ条件）", () => {
    const [p] = planTree(node(repo("app@a", { ahead: 2 })), []);
    expect(p.whyKey).toBe("rp.del.why_unpushed");
    expect(p.force).toBe(true);
  });

  it("shell は棚に上げず忘れる（会話が無いため）", () => {
    const [p] = planTree(node(repo("app@a")), [sess("s1", "app@a", { kind: "shell" }), sess("s2", "app@a")]);
    expect(p.forget.map((s) => s.name)).toEqual(["s1"]);
    expect(p.archive.map((s) => s.name)).toEqual(["s2"]);
  });

  it("親を確認できず比較の無い worktree は要確認で、既定では選ばれない", () => {
    const orphan = repo("stray", { parent: undefined, integration: undefined });
    const [p] = planTree(node(orphan), []);
    expect(p.grade).toBe("review");
    expect(p.whyKey).toBe("rp.del.why_unknown");
    expect([...defaultSelection([p])]).toEqual([]);
    // A plain working copy has no comparison either, and is not made a review row by it.
    expect(planTree(node(repo("app", { worktree: false, parent: undefined, integration: undefined })), [])[0].grade).toBe("safe");
  });

  // A failed `git status` or `svn status` leaves dirty and ahead unset, exactly like a clean
  // copy. Every other piece of evidence here says "safe", and none of it may outrank the
  // failed read.
  it("a copy whose status could not be read is review and unticked, a clean one stays safe", () => {
    const worktree = { pushed: true, integration: { relation: "contained" as const, targetUnique: 1, worktreeUnique: 0 } };
    const base = { worktree: false, parent: undefined, integration: undefined };
    const svn = { ...base, vcs: "svn" as const, branch: undefined };
    for (const over of [worktree, base, svn]) {
      const [unread] = planTree(node(repo("app@a", { ...over, statusOk: false })), []);
      expect([unread.grade, unread.whyKey]).toEqual(["review", "rp.del.why_status_unread"]);
      expect([...defaultSelection([unread])]).toEqual([]);
      // Unforced: the Agent still reads the status before it removes a worktree.
      expect(unread.force).toBe(false);
      const [clean] = planTree(node(repo("app@a", { ...over, statusOk: true })), []);
      expect(clean.grade).toBe("safe");
      expect([...defaultSelection([clean])]).toEqual(["app@a"]);
    }
  });

  it("stopping the sessions does not tick a copy whose status could not be read", () => {
    const plans = planTree(node(repo("app@a", { statusOk: false })), [sess("s1", "app@a", { alive: true })]);
    expect(plans[0].stoppedGrade).toBe("review");
    expect(stopUnblocks(plans)).toEqual([]);
  });

  it("既定でチェックが入るのは安全な行だけ", () => {
    const plans = planTree(node(repo("app@a", { dirty: true }), [node(repo("app@b"))]), []);
    expect([...defaultSelection(plans)]).toEqual(["app@b"]);
  });
});

describe("ブランチを道連れにできる条件", () => {
  it("親に含まれる worktree のブランチだけ、親の作業コピーで消す", () => {
    const [p] = planTree(node(repo("app@a")), []);
    expect(p.branch).toBe("temp/a");
    expect(p.branchIn).toBe("app");
  });

  it("親に無いコミットを持つブランチは対象外", () => {
    const [p] = planTree(
      node(repo("app@a", { integration: { relation: "unmerged", targetUnique: 0, worktreeUnique: 1 } })),
      [],
    );
    expect(p.branch).toBe("");
  });

  it("本体クローンのブランチは対象外（道連れにするのは worktree の使い捨てブランチだけ）", () => {
    const [p] = planTree(node(repo("app", { worktree: false, parent: undefined, branch: "develop" })), []);
    expect(p.branch).toBe("");
  });
});

describe("本体クローンは worktree が残っている限り消せない", () => {
  const base = () =>
    planTree(node(repo("app", { worktree: false, parent: undefined, branch: "develop" }), [node(repo("app@b"))]), []);

  it("worktree を1つでも残すなら本体は今回消せない", () => {
    expect(baseBlockedByWorktrees(base(), new Set(["app"]))).toBe(true);
  });

  it("全部まとめて消すなら本体も消せる", () => {
    expect(baseBlockedByWorktrees(base(), new Set(["app", "app@b"]))).toBe(false);
  });

  it("本体を選んでいなければ関係ない", () => {
    expect(baseBlockedByWorktrees(base(), new Set(["app@b"]))).toBe(false);
  });

  it("worktree を右クリックした場合は関係ない（git の worktree は横並びで、入れ子ではない）", () => {
    const plans = planTree(node(repo("app@a"), [node(repo("app@b"))]), []);
    expect(baseBlockedByWorktrees(plans, new Set(["app@a"]))).toBe(false);
  });
});

describe("実行前の内訳", () => {
  it("選択された行のぶんだけ数える", () => {
    const plans = planTree(node(repo("app@a", { dirty: true }), [node(repo("app@b")), node(repo("app@c"))]), [
      sess("s1", "app@b"),
      sess("s2", "app@c", { kind: "shell" }),
    ]);
    const sum = summarize(plans, new Set(["app@a", "app@b"]), true);
    expect(sum).toEqual({ copies: 2, archive: 1, forget: 0, branches: 2, force: 1, stop: 0 });
  });

  it("ブランチを消さない設定なら 0 件", () => {
    const plans = planTree(node(repo("app@a")), []);
    expect(summarize(plans, new Set(["app@a"]), false).branches).toBe(0);
  });
});

// The "stop the running sessions first" tick. What it must NOT do is the point: a deletion
// lock (on the copy or on one of its sessions) is a 403 no flag gets past, so a row holding
// one has to stay blocked however many sessions could be stopped.
describe("稼働中セッションを先に停止する", () => {
  it("止めれば消せる行だけが、その対象になる", () => {
    const plans = planTree(
      node(repo("app@a"), [
        node(repo("app@b", { locked: true })),
        node(repo("app@c")),
      ]),
      [sess("s1", "app@a", { alive: true }), sess("s2", "app@b", { alive: true })],
    );
    const [a, b, c] = plans;
    expect(a.aliveOnlyBlock).toBe(true);
    expect(b.aliveOnlyBlock).toBe(false); // the copy itself is locked
    expect(c.aliveOnlyBlock).toBe(false); // nothing is running in it
    expect(stopUnblocks(plans).map((p) => p.repo.name)).toEqual(["app@a"]);
  });

  it("ロックされたセッションが同居していれば対象外（止めても残る）", () => {
    const [p] = planTree(node(repo("app@a")), [
      sess("s1", "app@a", { alive: true }),
      sess("s2", "app@a", { locked: true }),
    ]);
    expect(p.aliveOnlyBlock).toBe(false);
    expect(effectiveGrade(p, true)).toBe("blocked");
  });

  it("止めた後の判定は未コミットなどをそのまま引き継ぐ（安全にはならない）", () => {
    const [p] = planTree(node(repo("app@a", { dirty: true })), [sess("s1", "app@a", { alive: true })]);
    expect(effectiveGrade(p, false)).toBe("blocked");
    expect(effectiveGrade(p, true)).toBe("review");
    expect(p.stoppedWhyKey).toBe("rp.del.why_dirty");
    expect(stopUnblocks([p])).toEqual([]); // ticking the option alone must not select it
  });

  it("止めると要確認になる行にも、停止の選択肢は出す（自動では選ばない）", () => {
    const plans = planTree(node(repo("app@a", { ahead: 2 })), [sess("s1", "app@a", { alive: true })]);
    expect(stoppableSessions(plans)).toBe(1);
    expect(stopUnblocks(plans)).toEqual([]);
    const sel = defaultSelection(plans);
    expect(deleteOrder(plans, sel, true)).toEqual([]); // unticked, so nothing runs
    const ticked = new Set(["app@a"]);
    expect(summarize(plans, ticked, false, true)).toMatchObject({ copies: 1, force: 1, stop: 1 });
  });

  it("ロック行は停止の選択肢の対象に数えない", () => {
    const plans = planTree(node(repo("app@a", { ahead: 1 })), [
      sess("s1", "app@a", { alive: true }),
      sess("s2", "app@a", { locked: true }),
    ]);
    expect(stoppableSessions(plans)).toBe(0);
  });

  it("稼働中も停止中と同じ振り分けで片付ける（claude は棚へ、shell は忘れる）", () => {
    const [p] = planTree(node(repo("app@a")), [
      sess("live", "app@a", { alive: true }),
      sess("sh", "app@a", { kind: "shell", alive: true }),
      sess("old", "app@a"),
    ]);
    expect(sessionsToClear(p, false)).toEqual({ archive: [p.archive[0]], forget: [] });
    const cleared = sessionsToClear(p, true);
    expect(cleared.archive.map((s) => s.name).sort()).toEqual(["live", "old"]);
    expect(cleared.forget.map((s) => s.name)).toEqual(["sh"]);
  });

  // #5639: the DELETE stops them itself, once nothing else refuses it; the dialog archives none first.
  it("DELETE に止めさせるのはチェックを入れた時の稼働中のセッションだけ（ロック中・停止中は含めない）", () => {
    const [p] = planTree(node(repo("app@a")), [
      sess("live", "app@a", { alive: true }),
      sess("sh", "app@a", { kind: "shell", alive: true }),
      sess("old", "app@a"),
    ]);
    expect(sessionsToStop(p, false)).toEqual([]);
    expect(sessionsToStop(p, true).map((s) => s.name).sort()).toEqual(["live", "sh"]);
  });

  it("チェックを入れて初めて実行対象に入り、内訳に停止件数が出る", () => {
    const plans = planTree(node(repo("app@a")), [sess("s1", "app@a", { alive: true })]);
    expect(deleteOrder(plans, new Set(["app@a"]))).toEqual([]);
    expect(deleteOrder(plans, new Set(["app@a"]), true).map((p) => p.repo.name)).toEqual(["app@a"]);
    expect(summarize(plans, new Set(["app@a"]), false, true)).toMatchObject({ copies: 1, archive: 1, stop: 1 });
  });

  it("本体クローンの門番も、止めて消える worktree なら残らないと見なす", () => {
    const plans = planTree(node(repo("app", { worktree: false, parent: undefined, branch: "develop" }), [node(repo("app@b"))]), [
      sess("s1", "app@b", { alive: true }),
    ]);
    const sel = new Set(["app", "app@b"]);
    expect(baseBlockedByWorktrees(plans, sel)).toBe(true);
    expect(baseBlockedByWorktrees(plans, sel, true)).toBe(false);
  });
});

describe("削除の並列実行（#4736）", () => {
  const names = (w: ReturnType<typeof deleteWaves>) => w.map((x) => x.map((p) => p.repo.name));

  it("同じ深さは 1 つの wave、深い wave が先、base clone は最後の単独 wave", () => {
    const base = node(repo("app", { worktree: false, parent: undefined, branch: "main" }), [
      node(repo("app@a"), [node(repo("app@c")), node(repo("app@d"))]),
      node(repo("app@b")),
    ]);
    const plans = planTree(base, []);
    const order = deleteOrder(plans, new Set(plans.map((p) => p.repo.name)));
    expect(names(deleteWaves(order))).toEqual([["app@c", "app@d"], ["app@a", "app@b"], ["app"]]);
  });

  it("runPool は同時実行数を超えず、全件が終わってから解決する", async () => {
    let live = 0;
    let peak = 0;
    const done: number[] = [];
    await runPool([1, 2, 3, 4, 5, 6, 7], 3, async (n) => {
      live += 1;
      peak = Math.max(peak, live);
      await new Promise((r) => setTimeout(r, 5));
      live -= 1;
      done.push(n);
    });
    expect(peak).toBe(3);
    expect(done.sort()).toEqual([1, 2, 3, 4, 5, 6, 7]);
  });

  it("runPool は空配列でも解決する", async () => {
    await runPool([], 3, async () => {});
  });
});

// #5219: the stored place can name this copy while the Agent now reads another copy's id for the
// session's directory (a `link/..` dir whose link was pointed elsewhere while it was stopped).
// Stopping or shelving it before this folder goes would act on another copy's session.
describe("a session the Agent now places in another copy", () => {
  it("is not this copy's to stop, shelve or forget", () => {
    const a = repo("app@a", { workingCopyId: "wc_a" });
    const here = sess("here", "app@a", { place: { kind: "worktree", id: "app@a", parent: "app" }, workingCopyId: "wc_a" });
    const moved = sess("moved", "..", { place: { kind: "worktree", id: "app@a", parent: "app" }, workingCopyId: "wc_b", alive: true });
    const unknown = sess("unknown", "app@a", { place: { kind: "worktree", id: "app@a", parent: "app" } });
    const [p] = planTree(node(a), [here, moved, unknown]);
    expect(p.sessions.map((s) => s.name).sort()).toEqual(["here", "unknown"]);
    expect(sessionsToClear(p, true).archive.map((s) => s.name).sort()).toEqual(["here", "unknown"]);
  });
});

describe("copies held by the copies they depend on", () => {
  const plans = () => [
    ...planTree(node(repo("app@a")), []),
    ...planTree(node(repo("app@b", { integration: { relation: "unmerged", targetUnique: 0, worktreeUnique: 2 } })), []),
    ...planTree(node(repo("app@c")), []),
  ];
  const holds = new Map([
    ["app@a", ["app@b"]],
    ["app@b", ["app@c"]],
  ]);

  it("holds a copy whose dependency is unticked, blocked, or held itself", () => {
    const ps = plans();
    // As the dialog opens: b (review) is unticked, so a waits; c is ticked and goes.
    expect([...heldByDependents(ps, defaultSelection(ps), holds)]).toEqual(["app@a"]);
    expect(heldByDependents(ps, new Set(["app@a", "app@b", "app@c"]), holds).size).toBe(0);
    // c unticked holds b, and through b, a.
    expect([...heldByDependents(ps, new Set(["app@a", "app@b"]), holds)].sort()).toEqual(["app@a", "app@b"]);
    const locked = [ps[0], { ...ps[1], grade: "blocked" as const, stoppedGrade: "blocked" as const }, ps[2]];
    expect([...heldByDependents(locked, new Set(["app@a", "app@b", "app@c"]), holds)]).toEqual(["app@a"]);
  });

  // A session started into the copy it was itself started from: a -> b and b -> a. No order
  // deletes one without stranding the other's sessions, so both stay, and so does what waits.
  it("holds copies that depend on each other, and what depends on them", () => {
    const ps = plans();
    const cyc = new Map([
      ["app@a", ["app@b"]],
      ["app@b", ["app@a"]],
      ["app@c", ["app@a"]],
    ]);
    expect([...heldByDependents(ps, new Set(["app@a", "app@b", "app@c"]), cyc)].sort()).toEqual(["app@a", "app@b", "app@c"]);
  });

  it("orders a copy after the copies it depends on", () => {
    const ps = plans();
    expect(holdLevels(ps, holds).map((l) => l.map((p) => p.repo.name))).toEqual([["app@c"], ["app@b"], ["app@a"]]);
    expect(holdLevels(ps, new Map()).map((l) => l.length)).toEqual([3]);
  });
});

// The Agent follows a link into the copy, which the rail's spelt paths cannot (#7042): its list
// decides the rows, and what it cannot settle keeps the copy from being deleted.
describe("Agent の一覧がある作業コピー", () => {
  const entry = (name: string, over: Partial<DeleteSession> = {}): DeleteSession => ({
    name,
    label: "label " + name,
    kind: "shell",
    settles: true,
    running: false,
    locked: false,
    ...over,
  });
  const plan = (entries: DeleteSession[], sessions: Session[] = []) =>
    planTree(node(repo("app@a")), sessions, 0, new Set(), false, new Map([["app@a", entries]]))[0];

  it("rail が持っていないリンク経由のシェルも数え、rail にしかないものは落とす", () => {
    const p = plan([entry("sh1"), entry("sh2")], [sess("sh1", "app@a", { kind: "shell" }), sess("rail", "app@a")]);
    expect(p.sessions.map((s) => s.name).sort()).toEqual(["sh1", "sh2"]);
    expect(p.forget.map((s) => s.name).sort()).toEqual(["sh1", "sh2"]);
    expect(p.sessions.find((s) => s.name === "sh2")?.title).toBe("label sh2");
    expect(p.grade).toBe("safe");
  });

  it("稼働中のリンク経由のシェルは行を止め、止めるチェックで外せる", () => {
    const p = plan([entry("sh1", { running: true })]);
    expect(p.grade).toBe("blocked");
    expect(p.aliveOnlyBlock).toBe(true);
    expect(sessionsToStop(p, true).map((s) => s.name)).toEqual(["sh1"]);
  });

  it("削除が止められない稼働中のセッションがある行は、止めるチェックでも外れない", () => {
    const p = plan([entry("sh1", { running: true }), entry("ai1", { kind: "claude", settles: false, running: true })]);
    expect(p.grade).toBe("blocked");
    expect(p.aliveOnlyBlock).toBe(false);
    expect(stoppableSessions([p])).toBe(0);
  });

  it("片付けない（settles=false の）停止中は棚にもごみ箱にも数えず、ロックは行を止める", () => {
    const p = plan([entry("ai1", { kind: "claude", settles: false, locked: true })]);
    expect([...p.archive, ...p.forget]).toEqual([]);
    expect(p.grade).toBe("blocked");
    expect(p.whyKey).toBe("rp.del.why_session_locked");
  });

  it("稼働とロックは Agent の値を使う", () => {
    const p = plan([entry("s1", { kind: "claude" })], [sess("s1", "app@a", { alive: true, locked: true })]);
    expect(p.alive).toEqual([]);
    expect(p.archive.map((s) => s.name)).toEqual(["s1"]);
  });

  it("一覧の無い作業コピーは rail の一致のまま", () => {
    const [a, b] = planTree(
      node(repo("app@a"), [node(repo("app@b"))]),
      [sess("s1", "app@a"), sess("s2", "app@b")],
      0,
      new Set(),
      false,
      new Map([["app@b", []]]),
    );
    expect(a.sessions.map((s) => s.name)).toEqual(["s1"]);
    expect(b.sessions).toEqual([]);
  });
});
