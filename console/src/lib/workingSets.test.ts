// Working sets (docs/log/52) — membership predicates + the normalize fail-safe.
// Pure derivation only: the settings-backed mutations are thin setSetting wrappers.
import { describe, expect, it } from "vitest";
import {
  normalizeWorkingSets,
  folderBase,
  repoBaseName,
  noteRepoOf,
  repoInSet,
  folderInSet,
  folderNameOf,
  repoAtTarget,
  sessionInSet,
  convInSet,
  scheduleInSet,
} from "./workingSets.ts";
import type { WorkingSet } from "./workingSets.ts";
import type { Session } from "../types/session.ts";

const set = (over: Partial<WorkingSet> = {}): WorkingSet => ({
  id: "w111111",
  name: "案件X",
  repos: [],
  convs: [],
  sessions: [],
  schedules: [],
  ...over,
});

const sess = (over: Partial<Session>): Session => ({ name: "s111111", kind: "claude", ...over }) as Session;

describe("normalizeWorkingSets", () => {
  it("drops non-arrays and malformed entries instead of throwing", () => {
    expect(normalizeWorkingSets(undefined)).toEqual([]);
    expect(normalizeWorkingSets("x")).toEqual([]);
    expect(normalizeWorkingSets({})).toEqual([]);
    expect(
      normalizeWorkingSets([
        null,
        "junk",
        { name: "no id" },
        { id: "", name: "empty id" },
        { id: "wabcdef", name: "ok" },
      ]),
    ).toEqual([{ id: "wabcdef", name: "ok", repos: [], convs: [], sessions: [], schedules: [] }]);
  });

  it("keeps only string members inside the id arrays", () => {
    const [w] = normalizeWorkingSets([
      { id: "wabcdef", name: "n", repos: ["a", 1, null], convs: "junk", sessions: ["s1"] },
    ]);
    expect(w.repos).toEqual(["a"]);
    expect(w.convs).toEqual([]);
    expect(w.sessions).toEqual(["s1"]);
  });
});

describe("folderBase / repoBaseName", () => {
  it("resolves the base part of a worktree folder", () => {
    expect(folderBase("app@slug")).toBe("app");
    expect(folderBase("app")).toBe("app");
    expect(folderBase("")).toBe("");
  });

  it("a worktree belongs by its parent; a listed one without a parent by its own folder name", () => {
    expect(repoBaseName({ name: "app", worktree: false })).toBe("app");
    expect(repoBaseName({ name: "app@x", worktree: true, parent: "app" })).toBe("app");
    // main copy outside ~/repos: the "<base>@" prefix may name an unrelated clone, so it is not used
    expect(repoBaseName({ name: "app@x", worktree: true })).toBe("app@x");
  });

  it("noteRepoOf files a note under the base clone, and leaves a parentless worktree unset", () => {
    expect(noteRepoOf({ name: "app", worktree: false })).toBe("app");
    expect(noteRepoOf({ name: "vendor@x", worktree: true, parent: "vendor" })).toBe("vendor");
    expect(noteRepoOf({ name: "app@topic", worktree: true })).toBe("");
  });
});

describe("repoInSet", () => {
  const w = set({ repos: ["app"] });
  it("a listed worktree without a parent follows its own folder name, not the prefix", () => {
    // ~/elsewhere/vendor has a linked worktree at ~/repos/app@topic; an unrelated ~/repos/app exists
    expect(repoInSet(w, { name: "app@topic", worktree: true })).toBe(false);
    expect(repoInSet(set({ repos: ["app@topic"] }), { name: "app@topic", worktree: true })).toBe(true);
  });
  it("matches the base clone and lets its worktrees follow", () => {
    expect(repoInSet(w, { name: "app", worktree: false })).toBe(true);
    expect(repoInSet(w, { name: "app@t1", worktree: true, parent: "app" })).toBe(true);
    expect(repoInSet(w, { name: "other", worktree: false })).toBe(false);
  });
});

describe("sessionInSet", () => {
  const w = set({ repos: ["app"], sessions: ["sdirect"] });
  it("inherits membership from the working copy (base and worktree folders)", () => {
    expect(sessionInSet(w, sess({ repo: "app" }))).toBe(true);
    // worktree session: repo = "<base>@<slug>" resolves via the base prefix —
    // this also covers a session whose repo record was deleted.
    expect(sessionInSet(w, sess({ repo: "app@t1" }))).toBe(true);
    expect(sessionInSet(w, sess({ repo: "other" }))).toBe(false);
  });
  it("falls back to the working dir's basename like sessionFolder does", () => {
    expect(sessionInSet(w, sess({ dir: "/home/dev/repos/app@t2" }))).toBe(true);
  });
  it("matches direct (repo-less) assignment by session name", () => {
    expect(sessionInSet(w, sess({ name: "sdirect" }))).toBe(true);
    expect(sessionInSet(w, sess({ name: "sother" }))).toBe(false);
  });
});

describe("convInSet", () => {
  it("matches by conversation id only", () => {
    const w = set({ convs: ["c-1"] });
    expect(convInSet(w, "c-1")).toBe(true);
    expect(convInSet(w, "c-2")).toBe(false);
  });
});

describe("scheduleInSet", () => {
  const w = set({
    repos: ["app"],
    convs: ["conv-uuid-1"],
    sessions: ["sdirect"],
    schedules: ["sch_direct"],
  });

  it("matches direct assignment by schedule id", () => {
    expect(scheduleInSet(w, { id: "sch_direct" })).toBe(true);
    expect(scheduleInSet(w, { id: "sch_other" })).toBe(false);
  });

  // repo arrives as the ABSOLUTE agent path (docs/log/38 P2 "dir" passthrough / the
  // operator copies list_repos' path), never as a folder name — asserting the
  // bare-name form here is what let the mismatch ship.
  it("derives from the launch repo, which the CP holds as an absolute path", () => {
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/app" })).toBe(true);
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/app/" })).toBe(true);
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/other" })).toBe(false);
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/appendix" })).toBe(false);
  });

  it("derives a worktree target from its base clone (the repos hold base names)", () => {
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/app@wip-t1" })).toBe(true);
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/other@wip-t1" })).toBe(false);
  });

  it("still derives from a bare folder name / the worktree field", () => {
    expect(scheduleInSet(w, { id: "x", repo: "app" })).toBe(true);
    expect(scheduleInSet(w, { id: "x", repo: "other", worktree: "app@t1" })).toBe(true);
    expect(scheduleInSet(w, { id: "x", repo: "other" })).toBe(false);
  });

  it("derives from the owner conversation (UUID)", () => {
    expect(scheduleInSet(w, { id: "x", owner_conv: "conv-uuid-1" })).toBe(true);
    expect(scheduleInSet(w, { id: "x", owner_conv: "conv-uuid-9" })).toBe(false);
  });

  it("derives from reuse_target: conv slug via resolver, conv UUID directly", () => {
    const ctx = { convIdBySlug: (slug: string) => (slug === "a3k7f2q" ? "conv-uuid-1" : undefined) };
    expect(scheduleInSet(w, { id: "x", reuse_target: "a3k7f2q" }, ctx)).toBe(true);
    expect(scheduleInSet(w, { id: "x", reuse_target: "a3k7f2q" })).toBe(false); // no resolver → skip, fail-safe
    expect(scheduleInSet(w, { id: "x", reuse_target: "conv-uuid-1" })).toBe(true);
  });

  it("derives from reuse_target as a session: direct name or its folder", () => {
    expect(scheduleInSet(w, { id: "x", reuse_target: "sdirect" })).toBe(true);
    const ctx = { folderOfSession: (name: string) => (name === "s777777" ? "app@t1" : undefined) };
    expect(scheduleInSet(w, { id: "x", reuse_target: "s777777" }, ctx)).toBe(true);
    expect(scheduleInSet(w, { id: "x", reuse_target: "s888888" }, ctx)).toBe(false);
  });
});

describe("folderInSet / a listed worktree without a parent", () => {
  // ~/elsewhere/vendor has a linked worktree at ~/repos/app@topic (listed, no parent);
  // ~/repos/app is an unrelated clone.
  const rows = new Map([
    ["app", { name: "app", worktree: false }],
    ["app@topic", { name: "app@topic", worktree: true }],
  ]);
  const lookup = (f: string) => rows.get(f);

  it("judges a known folder by its row and an unknown one by its prefix", () => {
    const w = set({ repos: ["app"] });
    expect(folderInSet(w, "app@topic", lookup)).toBe(false);
    expect(folderInSet(set({ repos: ["app@topic"] }), "app@topic", lookup)).toBe(true);
    expect(folderInSet(w, "app@gone", lookup)).toBe(true);
    expect(folderInSet(w, "app@topic")).toBe(true); // no list at all
  });

  it("derives a schedule's launch target and reuse target by the same row", () => {
    const w = set({ repos: ["app"] });
    const ctx = { repoOfFolder: lookup, folderOfSession: (n: string) => (n === "s1" ? "app@topic" : undefined) };
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/app@topic" }, ctx)).toBe(false);
    expect(scheduleInSet(w, { id: "x", reuse_target: "s1" }, ctx)).toBe(false);
    expect(scheduleInSet(set({ repos: ["app@topic"] }), { id: "x", repo: "/home/dev/repos/app@topic" }, ctx)).toBe(true);
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/app@topic" })).toBe(true); // no list: prefix guess
  });
});

describe("a parentless worktree assigned by its own name without the list", () => {
  const w = set({ repos: ["app@topic"] });

  it("keeps a member by its exact folder name when no row is known, with the prefix as the fallback", () => {
    expect(folderInSet(w, "app@topic")).toBe(true);
    expect(folderInSet(w, "app@other")).toBe(false);
    expect(folderInSet(set({ repos: ["app"] }), "app@topic")).toBe(true);
    // a session with no stored place and no list (stopped workspace history)
    expect(sessionInSet(w, sess({ repo: "app@topic" }))).toBe(true);
    expect(sessionInSet(set({ repos: ["app"] }), sess({ repo: "app@topic" }))).toBe(true);
    expect(sessionInSet(w, sess({ repo: "app@other" }))).toBe(false);
    // a schedule's launch target with an empty list
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/app@topic" }, { repoOfFolder: () => undefined })).toBe(true);
  });
});

describe("repoAtTarget", () => {
  const repos = [
    { name: "app@topic", path: "/home/dev/repos/app@topic", worktree: true, parent: "vendor" },
    { name: "vendor", path: "/home/dev/repos/vendor" },
  ];
  it("takes a row by name for a bare folder and by its own path for an absolute target", () => {
    expect(repoAtTarget(repos, "app@topic")?.parent).toBe("vendor");
    expect(repoAtTarget(repos, "app@topic", "app@topic")?.parent).toBe("vendor");
    expect(repoAtTarget(repos, "app@topic", "/home/dev/repos/app@topic/")?.parent).toBe("vendor");
    expect(repoAtTarget(repos, "app@topic", "/home/dev/elsewhere/app@topic")).toBeNull(); // same name, another directory
    expect(repoAtTarget(repos, "nope", "/x/nope")).toBeUndefined();
  });

  it("does not hand a same-named directory elsewhere the row's parent", () => {
    const w = set({ repos: ["vendor"] });
    const ctx = { repoOfFolder: (f: string, t?: string) => repoAtTarget(repos, f, t) };
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/repos/app@topic" }, ctx)).toBe(true);
    expect(scheduleInSet(w, { id: "x", repo: "/home/dev/elsewhere/app@topic" }, ctx)).toBe(false);
  });
});

describe("a schedule target's spelling and a same-named directory elsewhere", () => {
  const repos = [{ name: "app@topic", path: "/home/dev/repos/app@topic", worktree: true }, { name: "app", path: "/home/dev/repos/app" }];
  const ctx = { repoOfFolder: (f: string, t?: string) => repoAtTarget(repos, f, t) };
  const own = set({ repos: ["app@topic"] });
  const prefix = set({ repos: ["app"] });

  it("reads every spelling of the listed directory as that row", () => {
    for (const repo of [
      "/home/dev/repos/app@topic",
      "/home/dev/repos/app@topic/",
      "/home/dev/repos/./app@topic",
      "/home/dev/repos//app@topic",
      "repos/app@topic", // home-relative, as the Agent resolves it
      "app@topic",
    ]) {
      expect(scheduleInSet(own, { id: "x", repo }, ctx), repo).toBe(true);
      expect(scheduleInSet(prefix, { id: "x", repo }, ctx), repo).toBe(false);
    }
  });

  it("reads a relative target as the row only when it is repos/<folder>", () => {
    // ./app@topic is ~/app@topic for the Agent: a directory of its own, not the listed row
    expect(repoAtTarget(repos, "app@topic", "./app@topic")).toBeNull();
    expect(repoAtTarget(repos, "app@topic", "./repos/app@topic")?.name).toBe("app@topic");
    expect(repoAtTarget(repos, "app@topic", "other/app@topic")).toBeNull();
    const vendor = set({ repos: ["vendor"] });
    const listed = [{ name: "app@topic", path: "/home/dev/repos/app@topic", worktree: true, parent: "vendor" }];
    const c = { repoOfFolder: (f: string, t?: string) => repoAtTarget(listed, f, t) };
    expect(scheduleInSet(vendor, { id: "x", repo: "./app@topic" }, c)).toBe(false);
    expect(scheduleInSet(vendor, { id: "x", repo: "./repos/app@topic" }, c)).toBe(true);
  });

  it("does not take a same-named directory elsewhere as a member by that name", () => {
    expect(scheduleInSet(own, { id: "x", repo: "/home/dev/elsewhere/app@topic" }, ctx)).toBe(false);
    // the prefix guess stays as it was
    expect(scheduleInSet(prefix, { id: "x", repo: "/home/dev/elsewhere/app@topic" }, ctx)).toBe(true);
    // with no list the real worktree's own name still counts
    expect(scheduleInSet(own, { id: "x", repo: "/home/dev/repos/app@topic" }, { repoOfFolder: () => undefined })).toBe(true);
  });
});

describe("a launch target without an '@' in its folder name, and a target ending in '/.'", () => {
  const repos = [{ name: "topic", path: "/home/dev/repos/topic", worktree: true }];
  const ctx = { repoOfFolder: (f: string, t?: string) => repoAtTarget(repos, f, t) };
  const own = set({ repos: ["topic"] });

  it("takes the folder name from the cleaned path", () => {
    expect(folderNameOf("/home/dev/repos/topic/.")).toBe("topic");
    expect(folderNameOf("/home/dev/repos/topic/./")).toBe("topic");
    expect(folderNameOf("repos/./topic")).toBe("topic");
    expect(scheduleInSet(own, { id: "x", repo: "/home/dev/repos/topic/." }, ctx)).toBe(true);
  });

  it("does not make a same-named directory elsewhere a member through the prefix guess", () => {
    // folderBase("topic") is "topic", so the guess named the very set entry the row is judged by
    expect(scheduleInSet(own, { id: "x", repo: "/home/dev/repos/topic" }, ctx)).toBe(true);
    expect(scheduleInSet(own, { id: "x", repo: "/home/dev/elsewhere/topic" }, ctx)).toBe(false);
    expect(folderInSet(own, "topic", () => null)).toBe(false);
    // a folder with a real "<base>@" prefix keeps the guess
    expect(folderInSet(set({ repos: ["app"] }), "app@topic", () => null)).toBe(true);
  });
});
