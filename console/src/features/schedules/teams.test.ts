import { describe, expect, it } from "vitest";
import { readTeamsDestination, readTeamsPermission, teamsReasonKey, teamsRunLine, teamsSuspendedKey } from "./teams.ts";

describe("readTeamsPermission", () => {
  it("offers nothing for an error or a Control Plane without the feature", () => {
    for (const res of [null, {}, { error: { code: "not_found" } }, "x", []]) expect(readTeamsPermission(res)).toBeNull();
  });
  it("reads the limits and the permission", () => {
    const got = readTeamsPermission({
      permission: { account: "a", team: "T", channel: "C", root_id: "1", posts_per_run: 2, ends_at: "2027-01-01T00:00:00Z", suspended: "edited" },
      runs_per_week: 7, max_posts_per_run: 5, max_run_seconds: 21600, max_days: 90,
    });
    expect(got).toMatchObject({ unavailable: "", runsPerWeek: 7, maxHours: 6, permission: { rootId: "1", postsPerRun: 2, suspended: "edited", expired: false } });
  });
});

it("a destination needs its ids", () => {
  expect(readTeamsDestination({ accountId: "a", teamId: "t" })).toBeNull();
  expect(readTeamsDestination({ accountId: "a", teamId: "t", channelId: "c" })).toMatchObject({ rootId: "", shared: false });
});

describe("teamsRunLine", () => {
  it("is empty for a run that could not post", () => {
    expect(teamsRunLine(undefined)).toBeNull();
    expect(teamsRunLine({ state: "from_a_newer_server" })).toBeNull();
  });
  it("keeps a failed post visible beside one that arrived", () => {
    expect(teamsRunLine({ state: "posted", posted: 1 })).toEqual({ key: "sched.teams_run_posted", tone: "ok", why: null });
    expect(teamsRunLine({ state: "posted", posted: 1, failed: 1, reason: "count" })).toEqual({ key: "sched.teams_run_partly", tone: "warn", why: "sched.teams_why_count" });
  });
  it("names a reason only when it knows one", () => {
    expect(teamsRunLine({ state: "failed", reason: "no_post" })?.why).toBe("sched.teams_why_no_post");
    expect(teamsRunLine({ state: "failed", reason: "constructor" })?.why).toBeNull();
    expect(teamsReasonKey(3)).toBeNull();
    expect(teamsSuspendedKey("toString")).toBe("sched.teams_suspended");
  });
});
