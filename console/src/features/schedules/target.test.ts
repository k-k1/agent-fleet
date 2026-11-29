import { describe, expect, it } from "vitest";
import { t } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";
import type { ScheduleDTO } from "./read.ts";
import { deriveTargetState, isWarnState, scheduleTarget, targetReason, targetsToShelve, type TargetLists } from "./target.ts";

const base: ScheduleDTO = { id: "sch_1", spec_kind: "cron", spec: "0 9 * * *", enabled: true };
const sess = (name: string, extra: Partial<Session> = {}) => ({ name, kind: "claude", alive: false, ...extra }) as Session;
const lists = (over: Partial<TargetLists> = {}): TargetLists => ({
  sessions: [],
  sessionsLoaded: true,
  archived: [],
  convSlugs: [],
  ...over,
});

describe("scheduleTarget", () => {
  it("reuse: the reuse session, falling back to the reuse target", () => {
    const s = { ...base, session_mode: "reuse", reuse_target: "sTarget", reuse_session: "sCurrent" };
    expect(scheduleTarget(s)).toEqual({ name: "sCurrent", conv: false, watched: true });
    expect(scheduleTarget({ ...s, reuse_session: undefined })).toEqual({ name: "sTarget", conv: false, watched: true });
    expect(scheduleTarget({ ...s, reuse_session: undefined, reuse_target: undefined })).toBeNull();
  });

  it("assistant: the conversation, reuse target before owner conversation", () => {
    const s = { ...base, session_mode: "assistant", reuse_target: "abcdefg", owner_conv: "azzzzzz" };
    expect(scheduleTarget(s)).toEqual({ name: "abcdefg", conv: true, watched: true });
    expect(scheduleTarget({ ...s, reuse_target: undefined })).toEqual({ name: "azzzzzz", conv: true, watched: true });
  });

  it("new: the latest run's session if any, and never watched", () => {
    const s = { ...base, session_mode: "new" };
    expect(scheduleTarget(s)).toBeNull();
    expect(scheduleTarget(s, "sRun")).toEqual({ name: "sRun", conv: false, watched: false });
  });

  it("a mode with nothing to open gives no target", () => {
    expect(scheduleTarget({ ...base, session_mode: "wake" }, "sRun")).toBeNull();
  });
});

describe("deriveTargetState", () => {
  const tg = { name: "sOne", conv: false, watched: true };

  it("no target", () => {
    expect(deriveTargetState(null, lists())).toEqual({ kind: "none" });
  });

  it("live, handed over and archived", () => {
    expect(deriveTargetState(tg, lists({ sessions: [sess("sOne")] }))).toEqual({ kind: "live" });
    expect(deriveTargetState(tg, lists({ sessions: [sess("sOne", { movedTo: "sTwo" })] }))).toEqual({ kind: "handed", to: "sTwo" });
    expect(deriveTargetState(tg, lists({ archived: [sess("sOne")] }))).toEqual({ kind: "archived" });
  });

  it("gone only when the shelf was read and does not have it either", () => {
    expect(deriveTargetState(tg, lists({ archived: [sess("sOther")] }))).toEqual({ kind: "gone" });
  });

  it("claims nothing while a list is missing", () => {
    expect(deriveTargetState(tg, lists({ archived: null }))).toEqual({ kind: "unknown" });
    expect(deriveTargetState(tg, lists({ sessionsLoaded: false }))).toEqual({ kind: "unknown" });
    // A live target needs no shelf.
    expect(deriveTargetState(tg, lists({ sessions: [sess("sOne")], archived: null }))).toEqual({ kind: "live" });
  });

  it("a conversation target comes from the conversation list", () => {
    const conv = { name: "abcdefg", conv: true, watched: true };
    expect(deriveTargetState(conv, lists({ convSlugs: ["abcdefg"] }))).toEqual({ kind: "live" });
    expect(deriveTargetState(conv, lists({ convSlugs: ["azzzzzz"] }))).toEqual({ kind: "gone" });
    expect(deriveTargetState(conv, lists({ convSlugs: null }))).toEqual({ kind: "unknown" });
  });
});

describe("isWarnState", () => {
  it("warns on archived, handed over and gone only", () => {
    expect(isWarnState({ kind: "archived" })).toBe(true);
    expect(isWarnState({ kind: "handed", to: "x" })).toBe(true);
    expect(isWarnState({ kind: "gone" })).toBe(true);
    expect(isWarnState({ kind: "live" })).toBe(false);
    expect(isWarnState({ kind: "unknown" })).toBe(false);
    expect(isWarnState({ kind: "none" })).toBe(false);
  });
});

describe("targetsToShelve", () => {
  const tg = (name: string, conv = false) => ({ name, conv, watched: true });
  it("lists the session targets that are off the live list", () => {
    const live = [sess("sA")];
    expect(targetsToShelve([tg("sA"), tg("sB"), tg("sB"), tg("abcdefg", true), null], live, true)).toEqual(["sB"]);
  });
  it("asks nothing before the list has arrived", () => {
    expect(targetsToShelve([tg("sB")], [], false)).toEqual([]);
  });
});

describe("targetReason", () => {
  const tg = { name: "sOne", conv: false, watched: true };
  it("an archived target says what the next run does, by policy", () => {
    expect(targetReason({ kind: "archived" }, tg, "fail")).toBe(t("sched.target_archived_fail", { name: "sOne" }));
    expect(targetReason({ kind: "archived" }, tg, "recreate")).toBe(t("sched.target_archived_recreate", { name: "sOne" }));
    expect(targetReason({ kind: "archived" }, tg, undefined)).toBe(t("sched.target_archived_recreate", { name: "sOne" }));
  });
  it("an archived latest-run session makes no claim about the next run", () => {
    expect(targetReason({ kind: "archived" }, { ...tg, watched: false }, "fail")).toBe(t("sched.target_run_archived", { name: "sOne" }));
  });
  it("nothing for a target that is fine", () => {
    expect(targetReason({ kind: "live" }, tg, "fail")).toBeNull();
  });
});
