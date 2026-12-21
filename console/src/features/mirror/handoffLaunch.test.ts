// The bug this pins shut: launching a handoff proposal from a session running in an SVN
// checkout offered the git-only location choice (new worktree / branch name / base
// branch). The target was assembled from the Session, which has no `vcs`, and an absent
// `vcs` reads as git everywhere downstream (StartHost's allowWorktree).
import { describe, it, expect } from "vitest";
import { handoffLaunchTarget } from "./handoffLaunch.ts";
import type { Repo } from "../repos/store.ts";
import type { Session } from "../../types/session.ts";

const sess = (o: Partial<Session>): Session => ({ name: "s1", kind: "claude", ...o }) as Session;

const SVN: Repo = { name: "docs", path: "/home/dev/repos/docs", vcs: "svn", revision: "42", url: "https://svn.example.com/docs/trunk" };
const GIT: Repo = { name: "app", path: "/home/dev/repos/app", branch: "develop" };
const WT: Repo = { name: "app@wip-x", path: "/home/dev/repos/app@wip-x", worktree: true, parent: "app", branch: "temp/x" };

describe("handoffLaunchTarget", () => {
  it("carries vcs for an SVN working copy — the whole point", () => {
    const t = handoffLaunchTarget(sess({ repo: "docs", dir: SVN.path }), [SVN, GIT], false);
    expect(t).toEqual({ repo: { ...SVN, branch: undefined, worktree: undefined } });
    expect("repo" in t && t.repo.vcs).toBe("svn");
  });

  it("carries unborn too (a repo with no commit cannot host a worktree either)", () => {
    const unborn: Repo = { name: "fresh", path: "/home/dev/repos/fresh", branch: "main", unborn: true };
    const t = handoffLaunchTarget(sess({ repo: "fresh", dir: unborn.path }), [unborn], false);
    expect("repo" in t && t.repo.unborn).toBe(true);
  });

  it("matches on the directory, not the folder name (two rows can share a name only by dir)", () => {
    const t = handoffLaunchTarget(sess({ repo: "wrong", dir: SVN.path }), [GIT, SVN], false);
    expect("repo" in t && t.repo.name).toBe("docs");
  });

  it("prefers the session's live branch over the row's", () => {
    const t = handoffLaunchTarget(sess({ repo: "app", dir: GIT.path, branch: "develop", currentBranch: "feature/z" }), [GIT], false);
    expect("repo" in t && t.repo.branch).toBe("feature/z");
  });

  it("new-worktree opt-in targets the PARENT clone, branched off this worktree's branch", () => {
    const t = handoffLaunchTarget(sess({ repo: "app@wip-x", dir: WT.path, worktree: true, branch: "temp/x" }), [GIT, WT], true);
    expect(t).toEqual({ repo: { ...GIT, branch: "temp/x" } });
  });

  it("reports no_parent when the base clone is not in the list", () => {
    const t = handoffLaunchTarget(sess({ repo: "app@wip-x", dir: WT.path, worktree: true }), [WT], true);
    expect(t).toEqual({ error: "no_parent" });
  });

  // #5219: a session started through a link spells another path and stores no repository place.
  // Its working-copy id is not taken alone: a file copy outside the list carries the clone's id,
  // and a link re-pointed under a running session reads the new target's.
  it("does not match a row by the working-copy id alone", () => {
    const a: Repo = { ...WT, workingCopyId: "wc_a" };
    const linked = sess({ repo: "current", dir: "/home/dev/links/current", worktree: true, place: { kind: "other" }, workingCopyId: "wc_a" });
    expect(handoffLaunchTarget(linked, [GIT, a], true)).toEqual({ error: "no_parent" });
    expect(handoffLaunchTarget(linked, [GIT, a], false)).toMatchObject({ repo: { name: "current", path: "/home/dev/links/current" } });
  });

  it("does not pick a parent from a stored place the dir no longer proves", () => {
    // A meta stored while `current/..` led to app@wip-x (an earlier Agent placed it so); the link
    // now leads under a worktree of another repository, whose branch the list reports.
    const other: Repo = { name: "lib", path: "/home/dev/repos/lib", branch: "main" };
    const stale = sess({ repo: "..", dir: "/home/dev/links/current/..", worktree: true, place: { kind: "worktree", id: "app@wip-x", parent: "app" }, currentBranch: "temp/lib" });
    expect(handoffLaunchTarget(stale, [GIT, WT, other], true)).toEqual({ error: "no_parent" });
  });

  it("reports no_dir for a session with no working directory", () => {
    expect(handoffLaunchTarget(sess({}), [GIT], false)).toEqual({ error: "no_dir" });
  });

  it("falls back to the session's own fields when the rail has no row for it", () => {
    const t = handoffLaunchTarget(sess({ repo: "ghost", dir: "/home/dev/repos/ghost", branch: "main" }), [], false);
    expect(t).toEqual({ repo: { name: "ghost", path: "/home/dev/repos/ghost", branch: "main", worktree: undefined } });
  });

  // A space is never a row of the repos rail. Built from the session alone it would pass for a
  // git working copy (no vcs) and the launch dialog would offer a worktree and a branch in it.
  describe("a session running in a space", () => {
    const inSpace = (o: Partial<Session> = {}) => sess({ space: "research-aaa", dir: "/home/dev/spaces/research-aaa", ...o });

    it("targets the space by its folder and carries nothing a repository dialog could read", () => {
      const t = handoffLaunchTarget(inSpace(), [GIT], false);
      expect(t).toEqual({ space: "research-aaa", dir: "/home/dev/spaces/research-aaa" });
      expect("repo" in t).toBe(false);
    });

    it("stays on the space even when a repository row happens to share its folder name or path", () => {
      const clash: Repo = { name: "research-aaa", path: "/home/dev/spaces/research-aaa", branch: "main" };
      expect(handoffLaunchTarget(inSpace({ repo: "research-aaa" }), [clash], false)).toMatchObject({ space: "research-aaa" });
    });

    it("ignores the new-worktree opt-in: a space has no parent clone to branch from", () => {
      expect(handoffLaunchTarget(inSpace({ worktree: true }), [GIT, WT], true)).toMatchObject({ space: "research-aaa" });
    });

    it("prefers the Agent's current space over a stale stored place (#5278)", () => {
      const row = sess({ space: "notes-b", place: { kind: "space", id: "notes-a" }, dir: "/home/dev/links/current/.." });
      expect(handoffLaunchTarget(row, [], false)).toMatchObject({ space: "notes-b" });
    });

    it("leaves the space when the Agent states none, but keeps the stored one when it says nothing (#5303)", () => {
      // The link was re-pointed out of every space: the Agent states "" and the launch must not
      // go back to the stale stored space.
      const gone = sess({ space: "", place: { kind: "space", id: "notes-a" }, dir: "/home/dev/links/current" });
      expect("space" in handoffLaunchTarget(gone, [], false)).toBe(false);
      // An absent `space` (an older Agent, the stopped mirror) is "not judged": the stored place stands.
      const unjudged = sess({ place: { kind: "space", id: "notes-a" }, dir: "/home/dev/links/current" });
      expect(handoffLaunchTarget(unjudged, [], false)).toMatchObject({ space: "notes-a" });
    });

    it("keeps a stored repo place, and follows the Agent's space for a session started in a subdir (#5303)", () => {
      const repo = sess({ space: "x", place: { kind: "repo", id: "r" }, repo: "r", dir: "/home/dev/repos/r" });
      expect("space" in handoffLaunchTarget(repo, [GIT], false)).toBe(false);
      // The Agent reads a subdir row's `space` from the cleaned directory its launch root and stored
      // place come from, so a re-pointed link moves it like any other row.
      const sub = sess({ space: "notes-b", subdir: "src", place: { kind: "space", id: "notes-a" }, dir: "/home/dev/links/current" });
      expect(handoffLaunchTarget(sub, [], false)).toMatchObject({ space: "notes-b" });
      const away = sess({ space: "", subdir: "src", place: { kind: "space", id: "notes-a" }, dir: "/home/dev/links/current" });
      expect("space" in handoffLaunchTarget(away, [], false)).toBe(false);
    });

    it("takes the space from the stored place on a row that carries no space (#5219)", () => {
      const clash: Repo = { name: "research-aaa", path: "/home/dev/repos/research-aaa", branch: "main" };
      const stopped = sess({ repo: "research-aaa", place: { kind: "space", id: "research-aaa" }, dir: "/home/dev/spaces/research-aaa" });
      expect(handoffLaunchTarget(stopped, [clash], false)).toEqual({ space: "research-aaa", dir: "/home/dev/spaces/research-aaa" });
    });

    it("needs no directory to name the space", () => {
      expect(handoffLaunchTarget(inSpace({ dir: undefined }), [], false)).toEqual({ space: "research-aaa", dir: "" });
    });
  });
});
