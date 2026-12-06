import { describe, expect, it } from "vitest";
import { ARCHIVE_BATCH, addResults, sessionArchiveScope, archiveBatches, archiveSelection, archiveStoppedWorktrees, EMPTY_OUTCOME, resultsOf } from "./archiveStopped.ts";
import type { Repo } from "../repos/store.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";
import type { Session } from "../../types/session.ts";

const KEY = "r:github.com/acme/app";
const base: Repo = { name: "app", path: "/home/dev/repos/app", remote: "github.com", remotePath: "acme/app" };
const wt = (slug: string, over: Partial<Repo> = {}): Repo => ({
  name: "app@" + slug,
  path: "/home/dev/repos/app@" + slug,
  worktree: true,
  parent: "app",
  branch: "feature/" + slug,
  remote: "github.com",
  remotePath: "acme/app",
  createdAt: "2026-11-0" + (slug === "a" ? 1 : 2) + "T00:00:00Z",
  ...over,
});
const inWt = (name: string, slug: string, over: Partial<Session> = {}): Session => ({
  name,
  kind: "claude",
  alive: false,
  repo: "app@" + slug,
  dir: "/home/dev/repos/app@" + slug,
  place: { kind: "worktree", id: "app@" + slug, parent: "app" },
  worktree: true,
  createdAt: "2026-11-01T00:00:00Z",
  ...over,
});
const set = (over: Partial<WorkingSet>): WorkingSet => ({ id: "w1", name: "A", repos: [], convs: [], sessions: [], schedules: [], ...over });
const names = (l: Session[]) => l.map((s) => s.name);

describe("archiveStoppedWorktrees", () => {
  const repos = [base, wt("a"), wt("b")];

  it("lists linked worktrees by folder and branch, with eligible and skipped counts", () => {
    const list = archiveStoppedWorktrees(
      [inWt("s1", "a"), inWt("s2", "a", { alive: true }), inWt("s3", "b")],
      repos, null, KEY,
    );
    expect(list.map((w) => [w.folder, w.branch, names(w.eligible), w.skipped.map((x) => [x.session.name, x.reason])])).toEqual([
      ["app@a", "feature/a", ["s1"], [["s2", "live"]]],
      ["app@b", "feature/b", ["s3"], []],
    ]);
  });

  it("never offers a base checkout's sessions", () => {
    const own: Session = { name: "base", kind: "claude", alive: false, repo: "app", dir: base.path, place: { kind: "repo", id: "app" } };
    expect(archiveStoppedWorktrees([own], repos, null, KEY)).toEqual([]);
  });

  it("excludes live, locked, terminal, awaiting-the-member, moving and unprovable-stop sessions, each for its own reason", () => {
    const list = archiveStoppedWorktrees(
      [
        inWt("live", "a", { alive: true }),
        inWt("lock", "a", { locked: true }),
        inWt("sh", "a", { kind: "shell" }),
        inWt("q", "a", { carried: "question" }),
        inWt("h", "a", { handoffPending: true }),
        inWt("mv", "a", { moving: "codex" }),
        inWt("man", "a", { driver: "managed" }),
        inWt("oc", "a", { kind: "opencode" }),
        inWt("ok", "a"),
      ],
      repos, null, KEY,
    );
    expect(names(list[0]!.eligible)).toEqual(["ok"]);
    expect(Object.fromEntries(list[0]!.skipped.map((x) => [x.session.name, x.reason]))).toEqual({
      live: "live", lock: "locked", sh: "terminal", q: "needs_member", h: "needs_member", mv: "moving", man: "unverified", oc: "unverified",
    });
  });

  it("lets a worktree with mixed states contribute its eligible sessions", () => {
    const list = archiveStoppedWorktrees([inWt("ok", "a"), inWt("live", "a", { alive: true })], repos, null, KEY);
    expect(archiveSelection(list, new Set(["app@a"]))).toEqual(["ok"]);
  });

  it("reads every session of the worktree, however old or folded, but only a verified one", () => {
    const old = inWt("old", "a", { stoppedAt: "2020-01-01T00:00:00Z" });
    const child = inWt("child", "a", { originSession: "p" });
    // A session whose directory is elsewhere, or whose stored place is another folder's, is not this worktree's.
    const elsewhere = inWt("away", "a", { dir: "/home/dev/repos/other" });
    const moved = inWt("moved", "a", { place: { kind: "repo", id: "app@a" } });
    const list = archiveStoppedWorktrees([old, child, elsewhere, moved], repos, null, KEY);
    expect(names(list[0]!.eligible).sort()).toEqual(["child", "old"]);
  });

  it("reads another spelling of the same directory as the same, and a checkout identity as decisive", () => {
    const odd = inWt("odd", "a", { dir: "/home/dev/repos/./app@a//" });
    expect(names(archiveStoppedWorktrees([odd], repos, null, KEY)[0]!.eligible)).toEqual(["odd"]);
    const ids = [base, wt("a", { workingCopyId: "wc1" }), wt("b")];
    // Both sides carry an identity and they differ: not this worktree, whatever the path says.
    expect(archiveStoppedWorktrees([inWt("x", "a", { workingCopyId: "wc2" })], ids, null, KEY)).toEqual([]);
    expect(names(archiveStoppedWorktrees([inWt("y", "a", { workingCopyId: "wc1" })], ids, null, KEY)[0]!.eligible)).toEqual(["y"]);
    // A prefix that is only a longer folder name is not inside the worktree.
    expect(archiveStoppedWorktrees([inWt("z", "a", { dir: "/home/dev/repos/app@ab" })], repos, null, KEY)).toEqual([]);
  });

  it("keeps a session whose recorded folder is a resolved spelling when place and checkout identity agree", () => {
    const ids = [base, wt("a", { workingCopyId: "wc1" }), wt("b")];
    const dot = inWt("dot", "a", { repo: ".", dir: "/home/dev/repos/app@a/.", workingCopyId: "wc1" });
    expect(names(archiveStoppedWorktrees([dot], ids, null, KEY)[0]!.eligible)).toEqual(["dot"]);
    // Without an identity on both sides the old folder match still decides.
    expect(archiveStoppedWorktrees([{ ...dot, workingCopyId: undefined }], ids, null, KEY)).toEqual([]);
  });

  it("does not take a session through a \"..\" spelling for the worktree, even when the identity and place agree (#5268)", () => {
    const ids = [base, wt("a", { workingCopyId: "wc1" }), wt("b")];
    const up = inWt("up", "a", { repo: "..", dir: "/home/dev/repos/app@a/current/..", workingCopyId: "wc1" });
    expect(archiveStoppedWorktrees([up], ids, null, KEY)).toEqual([]);
  });

  it("does not vouch for a \"..\" Dir even when the recorded folder, place and identity all name the worktree", () => {
    const ids = [base, wt("a", { workingCopyId: "wc1" }), wt("b")];
    const alias = inWt("alias", "a", { dir: "/home/dev/repos/alias/../app@a", workingCopyId: "wc1" });
    expect(archiveStoppedWorktrees([alias], ids, null, KEY)).toEqual([]);
    // Without identities the folder match and the path decide, and ".." is refused there too.
    expect(archiveStoppedWorktrees([inWt("p", "a", { dir: "/home/dev/repos/app@a/x/.." })], repos, null, KEY)).toEqual([]);
  });

  it("honours the active working set", () => {
    const sessions = [inWt("in", "a"), inWt("out", "b")];
    expect(archiveStoppedWorktrees(sessions, repos, set({ repos: ["elsewhere"], sessions: ["in"] }), KEY).map((w) => w.folder)).toEqual(["app@a"]);
  });

  it("keeps to the heading's repository and narrows to one worktree on request", () => {
    const other = wt("z", { name: "lib@z", path: "/home/dev/repos/lib@z", parent: "lib", remotePath: "acme/lib" });
    const sessions = [inWt("a1", "a"), inWt("b1", "b"), { ...inWt("z1", "z"), repo: "lib@z", dir: "/home/dev/repos/lib@z", place: { kind: "worktree" as const, id: "lib@z" } }];
    const all = [...repos, other, { name: "lib", path: "/home/dev/repos/lib", remote: "github.com", remotePath: "acme/lib" }];
    expect(archiveStoppedWorktrees(sessions, all, null, KEY).map((w) => w.folder)).toEqual(["app@a", "app@b"]);
    expect(archiveStoppedWorktrees(sessions, all, null, KEY, "app@b").map((w) => w.folder)).toEqual(["app@b"]);
  });

  it("leaves a worktree with no session out and keeps one whose sessions are all skipped", () => {
    const list = archiveStoppedWorktrees([inWt("live", "a", { alive: true })], repos, null, KEY);
    expect(list.map((w) => [w.folder, w.eligible.length, w.skipped.length])).toEqual([["app@a", 0, 1]]);
  });
});

describe("archiveSelection", () => {
  it("is exactly the eligible sessions of the selected worktrees", () => {
    const list = archiveStoppedWorktrees([inWt("a1", "a"), inWt("b1", "b"), inWt("b2", "b", { locked: true })], [base, wt("a"), wt("b")], null, KEY);
    expect(archiveSelection(list, new Set(["app@b"]))).toEqual(["b1"]);
    expect(archiveSelection(list, new Set())).toEqual([]);
  });
});

describe("batches and results", () => {
  it("splits a selection into requests the Agent accepts", () => {
    const n = Array.from({ length: ARCHIVE_BATCH * 2 + 1 }, (_, i) => "s" + i);
    expect(archiveBatches(n).map((b) => b.length)).toEqual([ARCHIVE_BATCH, ARCHIVE_BATCH, 1]);
    expect(archiveBatches([])).toEqual([]);
  });

  it("takes a name the answer does not mention, or a body that is no answer, as failed", () => {
    expect(resultsOf(["a", "b"], { results: [{ name: "a", outcome: "archived" }] })).toEqual([
      { name: "a", outcome: "archived" },
      { name: "b", outcome: "failed", reason: "no_answer" },
    ]);
    expect(resultsOf(["a"], null)).toEqual([{ name: "a", outcome: "failed", reason: "no_answer" }]);
  });

  it("tallies across batches", () => {
    const t = addResults(addResults(EMPTY_OUTCOME, [{ name: "a", outcome: "archived" }]), [{ name: "b", outcome: "skipped", reason: "live" }, { name: "c", outcome: "failed" }]);
    expect([t.archived, t.skipped, t.failed]).toEqual([1, 1, 1]);
  });
});

describe("sessionArchiveScope", () => {
  const repos = [base, wt("a"), wt("b")];
  it("scopes a linked worktree's session to its own folder and the repository's heading", () => {
    const s = inWt("s1", "a");
    expect(sessionArchiveScope(s, [s, inWt("s3", "b")], repos, null)).toEqual({ groupKey: KEY, label: "app", folder: "app@a" });
  });
  it("is offered from a live session of a worktree that has something eligible", () => {
    const live = inWt("live", "a", { alive: true });
    expect(sessionArchiveScope(live, [live, inWt("s1", "a")], repos, null)?.folder).toBe("app@a");
  });
  it("is null when nothing in the worktree is eligible", () => {
    const live = inWt("live", "a", { alive: true });
    expect(sessionArchiveScope(live, [live], repos, null)).toBeNull();
  });
  it("is null for a base checkout's session", () => {
    const own: Session = { name: "base", kind: "claude", alive: false, repo: "app", dir: base.path, place: { kind: "repo", id: "app" } };
    expect(sessionArchiveScope(own, [own], repos, null)).toBeNull();
  });
  it("is null for a session the dialog would not list (a Dir with .., outside the working set)", () => {
    const dotdot = inWt("dd", "a", { dir: "/home/dev/repos/x/../app@a" });
    expect(sessionArchiveScope(dotdot, [dotdot, inWt("s1", "a")], repos, null)).toBeNull();
    const s = inWt("s1", "a");
    expect(sessionArchiveScope(s, [s], repos, set({ repos: ["app@b"] }))).toBeNull();
  });
});
