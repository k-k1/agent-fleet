// A date the Control Plane never collected is drawn as "not collected", never as zero calls
// (ADR 0149 decision 4), and the shown range follows the metering dates, which run ahead of UTC.
import { describe, expect, it } from "vitest";
import { daysDesc, memberRows, memberTotals, queryRange, serverLabel, shiftDay, shownDays } from "./mcpCalls.ts";
import type { McpCallMember, McpCallsResponse } from "./mcpCalls.ts";

const member: McpCallMember = {
  membership_id: "m1",
  user_key: "w",
  email: "w@example.com",
  days: [
    { day: "2027-01-03", closed: false, partial: false, collected_at: "", counts: [] },
    {
      day: "2027-01-02",
      closed: true,
      partial: false,
      collected_at: "",
      counts: [
        { server_id: "gmail", sent: 5, assumed: 1, limited: 2, partial: false },
        { server_id: "drive", sent: 3, assumed: 0, limited: 0, partial: true },
      ],
    },
    { day: "2026-12-20", closed: true, partial: true, collected_at: "", counts: [] },
  ],
};

describe("mcpCalls", () => {
  it("moves and lists dates across a month and a year", () => {
    expect(shiftDay("2027-01-01", -1)).toBe("2026-12-31");
    expect(shiftDay("2024-02-28", 1)).toBe("2024-02-29");
    expect(daysDesc("2026-12-30", "2027-01-01")).toEqual(["2027-01-01", "2026-12-31", "2026-12-30"]);
    expect(daysDesc("2027-01-02", "2027-01-01")).toEqual([]);
  });

  it("draws a never-collected date as missing, a collected one without counts as no calls", () => {
    const rows = memberRows(member, ["2027-01-04", "2027-01-03", "2027-01-02", "2027-01-01"]);
    expect(rows.map((r) => [r.day, r.missing, r.count?.server_id ?? null, r.partial])).toEqual([
      ["2027-01-04", true, null, false],
      ["2027-01-03", false, null, false],
      ["2027-01-02", false, "gmail", false],
      // a definition's own partial flag shows even on a complete day
      ["2027-01-02", false, "drive", true],
      ["2027-01-01", true, null, false],
    ]);
    expect(memberRows(undefined, ["2027-01-01"])[0].missing).toBe(true);
  });

  it("sums only the shown dates and counts partial and missing ones", () => {
    const t = memberTotals(member, ["2027-01-04", "2027-01-03", "2027-01-02"]);
    expect(t).toEqual({ sent: 8, assumed: 1, limited: 2, partialDays: 1, missingDays: 1 });
  });

  it("queries a day past UTC's today and shows up to the newest date answered", () => {
    const now = new Date("2027-01-10T20:00:00Z");
    expect(queryRange(7, now)).toEqual({ from: "2027-01-04", to: "2027-01-11" });
    expect(shownDays(3, null, now)).toEqual(["2027-01-10", "2027-01-09", "2027-01-08"]);
    const ahead = { members: [{ ...member, days: [{ ...member.days[0], day: "2027-01-11" }] }] } as McpCallsResponse;
    expect(shownDays(3, ahead, now)).toEqual(["2027-01-11", "2027-01-10", "2027-01-09"]);
  });

  it("names a definition by label, name, or its id once removed", () => {
    const servers = [{ id: "a", name: "gmail", label: "Gmail" }, { id: "b", name: "drive" }];
    expect(serverLabel(servers, "a")).toEqual({ text: "Gmail", removed: false });
    expect(serverLabel(servers, "b")).toEqual({ text: "drive", removed: false });
    expect(serverLabel(servers, "gone")).toEqual({ text: "gone", removed: true });
  });
});
