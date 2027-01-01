// Which sessions a schedule's bulk archive covers (#7634): finished runs only, the latest five kept
// by run, a run with anything still going left whole, and reused sessions never sent.
import { describe, expect, it } from "vitest";
import type { Session } from "../../types/session.ts";
import { KEEP_LATEST, finishedRoots, planArchiveFinished, reusedSessions } from "./archiveFinished.ts";
import { buildScheduledRuns } from "./scheduledSessions.ts";
import type { ScheduleDTO } from "./read.ts";

const s = (name: string, extra: Partial<Session> = {}): Session => ({
  name, kind: "claude", alive: false, origin: "schedule", createdAt: "2026-12-01T00:00:00Z", ...extra,
});
const child = (name: string, of: string, extra: Partial<Session> = {}) => s(name, { origin: "session", originSession: of, ...extra });
const day = (n: number) => "2026-12-" + String(n).padStart(2, "0") + "T00:00:00Z";

const plan = (all: Session[], reused: string[] = [], shownNames?: string[], keep = 0) => {
  const every = buildScheduledRuns(all);
  const shown = shownNames ? buildScheduledRuns(all, { id: "w", name: "w", repos: [], sessions: shownNames, convs: [], schedules: [] }) : every;
  const out = planArchiveFinished(new Set(finishedRoots(shown, every, keep)), shown, every, new Set(reused));
  return { eligible: out.eligible.map((x) => x.name).sort(), skipped: Object.fromEntries(out.skipped.map((k) => [k.session.name, k.reason])) };
};

describe("finished runs of a schedule", () => {
  it("keeps the five newest finished runs, counting a run and what it started as one", () => {
    const list = Array.from({ length: 7 }, (_, i) => s("r" + (i + 1), { createdAt: day(i + 1) }));
    list.push(s("busy", { createdAt: day(20), alive: true }), child("c1", "r1"), child("c7", "r7"));
    expect(KEEP_LATEST).toBe(5);
    expect(plan(list, [], undefined, KEEP_LATEST).eligible).toEqual(["c1", "r1", "r2"]);
    const five = buildScheduledRuns(list.slice(2, 7));
    expect(finishedRoots(five, five, KEEP_LATEST)).toEqual([]);
  });

  it("leaves a run whole while anything of it runs or waits", () => {
    const list = [s("r1"), child("c1", "r1", { alive: true }), s("r2"), child("c2", "r2", { handoffPending: true })];
    const every = buildScheduledRuns(list);
    const out = planArchiveFinished(new Set(["r1", "r2"]), every, every, new Set());
    expect(out.eligible).toEqual([]);
    expect(out.skipped.map((k) => [k.session.name, k.reason]).sort()).toEqual([
      ["c1", "live"], ["c2", "needs_member"], ["r1", "run_live"], ["r2", "run_waits"],
    ]);
  });

  it("counts only what the working set shows, and a hidden running session still holds its run", () => {
    const list = [s("r1"), child("c1", "r1"), child("hidden", "r1", { alive: true }), s("r2"), child("c2", "r2")];
    expect(plan(list, [], ["r1", "c1", "c2"])).toEqual({ eligible: ["c2"], skipped: { r1: "run_live", c1: "run_live" } });
  });

  it("skips a reused session, a locked one and one whose stop cannot be proven", () => {
    const list = [s("r1"), child("c1", "r1"), child("locked", "r1", { locked: true }), child("managed", "r1", { driver: "managed" })];
    expect(plan(list, ["r1"])).toEqual({ eligible: [], skipped: { r1: "reused", c1: "run_blocked", locked: "locked", managed: "unverified" } });
  });

  it("leaves only a reused root, and the whole run of a reused session something else started", () => {
    expect(plan([s("r1"), child("c1", "r1")], ["r1"])).toEqual({ eligible: ["c1"], skipped: { r1: "reused" } });
    expect(plan([s("r1"), child("c1", "r1")], ["c1"])).toEqual({ eligible: [], skipped: { r1: "run_blocked", c1: "reused" } });
  });

  it("gives no kept place to a run a hidden session keeps going", () => {
    const list = Array.from({ length: 6 }, (_, i) => s("r" + (i + 1), { createdAt: day(i + 1) }));
    list.push(child("hidden", "r6", { alive: true }));
    const every = buildScheduledRuns(list);
    const names = list.filter((x) => x.name !== "hidden").map((x) => x.name);
    const shown = buildScheduledRuns(list, { id: "w", name: "w", repos: [], sessions: names, convs: [], schedules: [] });
    expect(finishedRoots(shown, every, KEEP_LATEST)).toEqual([]);
    expect(finishedRoots(shown, every)).toContain("r6");
  });

  it("sends the newest of a run first, the root last", () => {
    const every = buildScheduledRuns([s("r1"), child("c1", "r1", { createdAt: day(2) }), child("c2", "c1", { createdAt: day(3) })]);
    expect(planArchiveFinished(new Set(["r1"]), every, every, new Set()).eligible.map((x) => x.name)).toEqual(["c2", "c1", "r1"]);
  });

  it("leaves a run too large for one request whole", () => {
    const list = [s("r1"), ...Array.from({ length: 100 }, (_, i) => child("c" + i, "r1"))];
    const every = buildScheduledRuns(list);
    const out = planArchiveFinished(new Set(["r1"]), every, every, new Set());
    expect([out.eligible, out.skipped.length, out.skipped[0].reason]).toEqual([[], 101, "run_too_large"]);
    const fits = buildScheduledRuns(list.slice(0, 100));
    expect(planArchiveFinished(new Set(["r1"]), fits, fits, new Set()).eligible).toHaveLength(100);
  });

  it("reads the reused sessions of the schedules, not a conversation's", () => {
    const row = (extra: Partial<ScheduleDTO>) => ({ id: "x", spec_kind: "cron", spec: "", enabled: false, ...extra });
    expect([...reusedSessions([
      row({ session_mode: "reuse", reuse_target: "old", reuse_session: "now" }),
      row({ session_mode: "reuse", reuse_target: "pinned" }),
      row({ session_mode: "assistant", reuse_target: "aaaaaaa" }),
      row({ session_mode: "new" }),
    ])].sort()).toEqual(["now", "pinned"]);
  });
});
