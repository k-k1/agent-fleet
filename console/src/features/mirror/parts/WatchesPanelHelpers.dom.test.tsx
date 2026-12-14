import { describe, expect, it } from "vitest";
import { parseWatches, safeWatchUrl, watchChips, sameWatches, sourceIcon, timeLeftMs, typeLabel } from "./WatchesPanel.tsx";
import { t } from "../../../lib/i18n/index.ts";

describe("safeWatchUrl", () => {
  it("passes only https on github.com and bitbucket.org", () => {
    expect(safeWatchUrl("https://github.com/o/r/pull/1")).toBe("https://github.com/o/r/pull/1");
    expect(safeWatchUrl("https://bitbucket.org/o/r/pull-requests/2")).toBe("https://bitbucket.org/o/r/pull-requests/2");
    for (const bad of [
      "http://github.com/o/r",
      "javascript:alert(1)",
      "https://evil.example/github.com",
      "https://github.com.evil.example/x",
      "https://github.com@evil.example/x",
      "https://user:pw@github.com/x",
      "https://github.com:8443/x",
      "//github.com/x",
      "not a url",
      "",
      undefined,
    ]) {
      expect(safeWatchUrl(bad), String(bad)).toBeUndefined();
    }
  });
});

describe("safeWatchUrl for a forge source", () => {
  it("passes a MR / PR page of the source's kind on any https host, and nothing else", () => {
    expect(safeWatchUrl("https://git.example:8443/forge/grp/sub/proj/-/merge_requests/7", "gitlab"))
      .toBe("https://git.example:8443/forge/grp/sub/proj/-/merge_requests/7");
    expect(safeWatchUrl("https://tea.example/own/demo/pulls/7", "gitea")).toBe("https://tea.example/own/demo/pulls/7");
    for (const [bad, src] of [
      ["https://tea.example/own/demo/pulls/7", "gitlab"],
      ["https://git.example/grp/proj/-/merge_requests/7", "gitea"],
      ["https://git.example/grp/proj/-/issues/7", "gitlab"],
      ["http://git.example/grp/proj/-/merge_requests/7", "gitlab"],
      ["https://u:p@git.example/grp/proj/-/merge_requests/7", "gitlab"],
      ["https://git.example/grp/%2e%2e/proj/-/merge_requests/7", "gitlab"],
      ["javascript:alert(1)", "gitea"],
    ] as const) {
      expect(safeWatchUrl(bad, src), bad).toBeUndefined();
    }
    // A forge page is not trusted under the github / bitbucket rule.
    expect(safeWatchUrl("https://tea.example/own/demo/pulls/7", "github")).toBeUndefined();
  });
  it("shows a forge watch as a pull request", () => {
    expect(sourceIcon("gitlab")).toBe("git-pull-request");
    expect(sourceIcon("gitea")).toBe("git-pull-request");
  });
});

describe("parseWatches", () => {
  it("keeps well-formed rows and drops the rest", () => {
    const got = parseWatches([
      { id: "w1", source: "github", ref: "o/r#1", types: ["pr.merged", 3], url: "https://github.com/o/r/pull/1", extra: 1 },
      { id: "", source: "time" },
      { source: "time" },
      null,
      "x",
      { id: "w2", source: "ext.jira", ref: 5, error: "boom", due: "" },
    ]);
    expect(got).toEqual([
      { id: "w1", source: "github", ref: "o/r#1", types: ["pr.merged"], url: "https://github.com/o/r/pull/1" },
      { id: "w2", source: "ext.jira", ref: "", types: [], error: "boom" },
    ]);
    expect(parseWatches(undefined)).toEqual([]);
  });

  it("keeps a well-formed PR view and leaves out unknown or malformed values", () => {
    const got = parseWatches([
      {
        id: "w1", source: "github", ref: "o/r#1", types: [], title: "A title", state: "open", merge: "conflict",
        checks: { state: "failed", total: 12, pending: 0, failed: 2 }, polledAt: "2026-11-12T09:55:00Z",
      },
      { id: "w2", source: "github", ref: "o/r#2", types: [], title: 7, state: "weird", merge: "yes", checks: { state: "green", total: 3 } },
      { id: "w3", source: "github", ref: "o/r#3", types: [], checks: { state: "running", total: -1, pending: 1.5, failed: "2" } },
      { id: "w4", source: "github", ref: "o/r#4", types: [], checks: "passed" },
    ]);
    expect(got[0]).toMatchObject({
      title: "A title", state: "open", merge: "conflict", polledAt: "2026-11-12T09:55:00Z",
      checks: { state: "failed", total: 12, failed: 2 },
    });
    expect(got[1]).toEqual({ id: "w2", source: "github", ref: "o/r#2", types: [] });
    expect(got[2].checks).toEqual({ state: "running" });
    expect(got[3]).toEqual({ id: "w4", source: "github", ref: "o/r#4", types: [] });
  });

  it("drops a read time that is not an RFC 3339 instant, and counts that contradict the total", () => {
    const got = parseWatches([
      { id: "a", source: "github", types: [], polledAt: "1" },
      { id: "b", source: "github", types: [], polledAt: "2026-13-45T25:00:00Z" },
      { id: "c", source: "github", types: [], polledAt: "2026-11-12T09:55:00+09:00", stale: true },
      { id: "d", source: "github", types: [], checks: { state: "running", total: 2, pending: 9 } },
      { id: "e", source: "github", types: [], checks: { state: "running", total: 12, pending: 9, failed: 1 } },
      { id: "f", source: "github", types: [], polledAt: "2026-02-30T09:00:00Z" },
      { id: "g", source: "github", types: [], checks: { state: "running", total: 2, pending: 2, failed: 1 } },
      { id: "h", source: "github", types: [], checks: { state: "partial", total: 9007199254740993, partial: true } },
    ]);
    expect(got[5].polledAt).toBeUndefined();
    expect(got[6].checks).toEqual({ state: "running" });
    expect(got[7].checks).toEqual({ state: "partial", partial: true });
    // Unread checks are never a pass, whatever state the sender gave.
    expect(parseWatches([{ id: "i", source: "github", types: [], checks: { state: "passed", partial: true } }])[0].checks)
      .toEqual({ state: "partial", partial: true });
    expect(got[0].polledAt).toBeUndefined();
    expect(got[1].polledAt).toBeUndefined();
    expect(got[2]).toMatchObject({ polledAt: "2026-11-12T09:55:00+09:00", stale: true });
    expect(got[3].checks).toEqual({ state: "running" });
    expect(got[4].checks).toEqual({ state: "running", total: 12, pending: 9, failed: 1 });
  });

  it("watchChips says nothing for a row without a view", () => {
    expect(watchChips({ id: "w", source: "github", ref: "o/r#1", types: [] })).toEqual([]);
    expect(watchChips({ id: "w", source: "github", ref: "o/r#1", types: [], merge: "unknown" })).toEqual([]);
  });

  it("sameWatches keeps the old array for an unchanged poll", () => {
    const a = parseWatches([{ id: "w1", source: "time", types: [] }]);
    expect(sameWatches(a, parseWatches([{ id: "w1", source: "time", types: [] }]))).toBe(a);
    expect(sameWatches(a, [])).toEqual([]);
  });
});

describe("watch words", () => {
  it("words the built-in types and leaves an ext type as text", () => {
    expect(typeLabel("pr.checks.completed")).toBe(t("mirror.watch_type_checks_completed"));
    expect(typeLabel("pr.merged")).toBe(t("mirror.watch_type_merged"));
    expect(typeLabel("ext.jira.done")).toBe("ext.jira.done");
  });
  it("picks an icon per source", () => {
    expect(sourceIcon("github")).toBe("git-pull-request");
    expect(sourceIcon("time")).toBe("clock");
    expect(sourceIcon("github_actions")).toBe("play-circle");
    expect(sourceIcon("ext.x")).toBe("plug");
  });
  it("counts down to a due time and never goes negative", () => {
    const now = Date.parse("2026-11-12T10:00:00Z");
    expect(timeLeftMs({ id: "a", source: "time", ref: "", types: [], due: "2026-11-12T10:05:00Z" }, now)).toBe(300_000);
    expect(timeLeftMs({ id: "a", source: "time", ref: "", types: [], due: "2026-11-12T09:00:00Z" }, now)).toBe(0);
    expect(timeLeftMs({ id: "a", source: "github", ref: "", types: [] }, now)).toBeNull();
  });
});
