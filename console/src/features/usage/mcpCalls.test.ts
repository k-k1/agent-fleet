// A date the Control Plane never collected is drawn as "not collected", never as zero calls
// (ADR 0149 decision 4), and the shown range follows the metering dates, which run ahead of UTC.
import { describe, expect, it } from "vitest";
import { collectedIn, daysDesc, memberRows, memberTotals, pendingLimits, queryRange, serverLabel, shiftDay, shownDays } from "./mcpCalls.ts";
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

  it("asks a day past each end and draws n dates ending at the newest one collected", () => {
    const now = new Date("2027-01-10T20:00:00Z");
    expect(queryRange(7, now)).toEqual({ from: "2027-01-03", to: "2027-01-11" });
    // Nothing collected: end at the day before UTC's today, the earliest the metering today can be.
    expect(shownDays(3, null, now)).toEqual(["2027-01-09", "2027-01-08", "2027-01-07"]);
    const on = (day: string) => ({ members: [{ ...member, days: [{ ...member.days[0], day }] }] }) as McpCallsResponse;
    // A zone ahead of UTC: the metering today is UTC's tomorrow.
    expect(shownDays(3, on("2027-01-11"), now)).toEqual(["2027-01-11", "2027-01-10", "2027-01-09"]);
    // A zone behind UTC (the default, America/Los_Angeles): at 02:00 UTC it is still yesterday
    // there, and the week drawn reaches back to a date the query still covers.
    const early = new Date("2027-01-10T02:00:00Z");
    const week = shownDays(7, on("2027-01-09"), early);
    expect(week[0]).toBe("2027-01-09");
    expect(week[6]).toBe("2027-01-03");
    expect(week[6] >= queryRange(7, early).from).toBe(true);
  });

  it("lists a member only with a date collected among those drawn", () => {
    expect(collectedIn(member, ["2027-01-03", "2027-01-02"])).toBe(true);
    expect(collectedIn(member, ["2027-01-05", "2027-01-04"])).toBe(false);
  });

  it("names a definition by label, name, or its id once removed", () => {
    const servers = [{ id: "a", name: "gmail", label: "Gmail" }, { id: "b", name: "drive" }];
    expect(serverLabel(servers, "a")).toEqual({ text: "Gmail", removed: false });
    expect(serverLabel(servers, "b")).toEqual({ text: "drive", removed: false });
    expect(serverLabel(servers, "gone")).toEqual({ text: "gone", removed: true });
  });
  it("lists the definitions whose current limit the member's Agent has not taken", () => {
    const servers = [
      { id: "a", name: "a", limit_revision: 3, daily_call_limit: 5 }, // adopted at 3: applied
      { id: "b", name: "b", limit_revision: 4, daily_call_limit: 5 }, // adopted at 2: pending
      { id: "c", name: "c", limit_revision: 1, daily_call_limit: 9 }, // never reported: pending
      { id: "d", name: "d" }, // never limited (or disabled): never pending
      { id: "e", name: "e", limit_revision: 6 }, // limit removed at 6, adopted at 5: pending
      { id: "f", name: "f", limit_revision: 6 }, // limit removed, never reported: nothing to lift
    ];
    const m = { ...member, adopted: [{ server_id: "a", revision: 3, reported_at: "" }, { server_id: "b", revision: 2, reported_at: "" }, { server_id: "d", revision: 1, reported_at: "" }, { server_id: "e", revision: 5, reported_at: "" }] };
    expect(pendingLimits(m, servers).map((s) => s.id)).toEqual(["b", "c", "e"]);
    expect(pendingLimits({ ...member, adopted: undefined }, servers).map((s) => s.id)).toEqual(["a", "b", "c"]);
  });
});
