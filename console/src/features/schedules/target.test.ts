import { describe, expect, it } from "vitest";
import { t } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";
import type { ScheduleDTO } from "./read.ts";
import type { ConversationMeta } from "../../types/chat.ts";
import {
  deriveTargetState,
  isWarnState,
  latestRunSession,
  missingPolicy,
  openBlockedReason,
  scheduleTarget,
  targetReason,
  targetsToShelve,
  type TargetLists,
} from "./target.ts";

const base: ScheduleDTO = { id: "sch_1", spec_kind: "cron", spec: "0 9 * * *", enabled: true };
const sess = (name: string, extra: Partial<Session> = {}) => ({ name, kind: "claude", alive: false, ...extra }) as Session;
const lists = (over: Partial<TargetLists> = {}): TargetLists => ({
  sessions: [],
  sessionsLoaded: true,
  archived: [],
  convs: [],
  ...over,
});

describe("scheduleTarget", () => {
  it("reuse: the reuse session, falling back to the reuse target", () => {
    const s = { ...base, session_mode: "reuse", reuse_target: "sTarget", reuse_session: "sCurrent" };
    expect(scheduleTarget(s)).toEqual({ name: "sCurrent", conv: false });
    expect(scheduleTarget({ ...s, reuse_session: undefined })).toEqual({ name: "sTarget", conv: false });
    expect(scheduleTarget({ ...s, reuse_session: undefined, reuse_target: undefined })).toBeNull();
  });

  it("assistant: the conversation, reuse target before owner conversation (an id or a slug)", () => {
    const s = { ...base, session_mode: "assistant", reuse_target: "abcdefg", owner_conv: "6f1c0a52-aaaa-bbbb-cccc-000000000001" };
    expect(scheduleTarget(s)).toEqual({ name: "abcdefg", conv: true });
    expect(scheduleTarget({ ...s, reuse_target: undefined })).toEqual({ name: "6f1c0a52-aaaa-bbbb-cccc-000000000001", conv: true });
  });

  it("new and wake have no target of their own", () => {
    expect(scheduleTarget({ ...base, session_mode: "new" })).toBeNull();
    expect(scheduleTarget({ ...base, session_mode: "wake" })).toBeNull();
  });
});

describe("deriveTargetState", () => {
  const tg = { name: "sOne", conv: false };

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

  it("a conversation target comes from the conversation list, by slug or by id", () => {
    const list = [{ id: "6f1c0a52-aaaa", slug: "abcdefg", title: "mine" }, { id: "c2", title: "no slug" }] as ConversationMeta[];
    const bySlug = { name: "abcdefg", conv: true };
    const byId = { name: "6f1c0a52-aaaa", conv: true };
    expect(deriveTargetState(bySlug, lists({ convs: list }))).toEqual({ kind: "live" });
    expect(deriveTargetState(byId, lists({ convs: list }))).toEqual({ kind: "live" });
    expect(deriveTargetState({ name: "azzzzzz", conv: true }, lists({ convs: list }))).toEqual({ kind: "gone" });
    expect(deriveTargetState(bySlug, lists({ convs: null }))).toEqual({ kind: "unknown" });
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
  const tg = (name: string, conv = false) => ({ name, conv });
  it("lists the session targets that are off the live list", () => {
    const live = [sess("sA")];
    expect(targetsToShelve([tg("sA"), tg("sB"), tg("sB"), tg("abcdefg", true), null], live, true)).toEqual(["sB"]);
  });
  it("asks nothing before the list has arrived", () => {
    expect(targetsToShelve([tg("sB")], [], false)).toEqual([]);
  });
});

describe("missingPolicy", () => {
  it("fail applies only to a fixed reuse target; a managed reuse always recreates", () => {
    const pinned = { ...base, session_mode: "reuse", reuse_target: "sOne", missing_target_policy: "fail" };
    expect(missingPolicy(pinned)).toBe("fail");
    expect(missingPolicy({ ...pinned, missing_target_policy: "recreate" })).toBe("recreate");
    expect(missingPolicy({ ...pinned, missing_target_policy: undefined })).toBe("recreate");
    expect(missingPolicy({ ...pinned, reuse_target: undefined, reuse_session: "sAdopted" })).toBe("recreate");
  });
});

describe("targetReason", () => {
  const tg = { name: "sOne", conv: false };
  it("an archived target says what the next run does, by policy", () => {
    expect(targetReason({ kind: "archived" }, tg, "fail")).toBe(t("sched.target_archived_fail", { name: "sOne" }));
    expect(targetReason({ kind: "archived" }, tg, "recreate")).toBe(t("sched.target_archived_recreate", { name: "sOne" }));
  });
  it("a missing conversation talks about the conversation list", () => {
    expect(targetReason({ kind: "gone" }, { name: "abcdefg", conv: true }, "recreate")).toBe(t("sched.target_conv_gone_hint", { name: "abcdefg" }));
  });
  it("nothing for a target that is fine", () => {
    expect(targetReason({ kind: "live" }, tg, "fail")).toBeNull();
  });
});

describe("openBlockedReason", () => {
  const tg = { name: "sOne", conv: false };
  it("a live session that routes somewhere opens; a stopped shell with the workspace stopped does not", () => {
    expect(openBlockedReason(tg, { kind: "live" }, sess("sOne", { alive: true }), true, "recreate")).toBeNull();
    const shell = sess("sOne", { kind: "shell", alive: false });
    expect(openBlockedReason(tg, { kind: "live" }, shell, true, "recreate")).toBeNull();
    expect(openBlockedReason(tg, { kind: "live" }, shell, false, "recreate")).toBe(t("sched.target_not_openable", { name: "sOne" }));
    expect(openBlockedReason(tg, { kind: "live" }, sess("sOne", { kind: "shell", alive: false, resumable: false }), true, "recreate")).toBe(
      t("sched.target_not_openable", { name: "sOne" }),
    );
  });
  it("a handed-over session still opens when it routes somewhere", () => {
    expect(openBlockedReason(tg, { kind: "handed", to: "sTwo" }, sess("sOne"), true, "recreate")).toBeNull();
  });
  it("any other state is blocked with its own reason", () => {
    expect(openBlockedReason(tg, { kind: "archived" }, undefined, true, "fail")).toBe(t("sched.target_archived_fail", { name: "sOne" }));
    expect(openBlockedReason(null, { kind: "none" }, undefined, true, "recreate")).toBe(t("sched.target_none"));
  });
  it("a conversation that is live opens", () => {
    expect(openBlockedReason({ name: "abcdefg", conv: true }, { kind: "live" }, undefined, true, "recreate")).toBeNull();
  });
});

describe("latestRunSession", () => {
  it("picks the newest run that drove a session by fired time, whatever the order", () => {
    const runs = [
      { fired_at: "2026-11-28T09:00:00Z", session: "sA" },
      { fired_at: "2026-11-29T09:00:00Z", session: "sB" },
      { fired_at: "2026-11-29T10:00:00Z" },
    ];
    expect(latestRunSession(runs)).toBe("sB");
    expect(latestRunSession([...runs].reverse())).toBe("sB");
  });
  it("undefined when no run drove one", () => {
    expect(latestRunSession([{ fired_at: "2026-11-29T10:00:00Z" }])).toBeUndefined();
    expect(latestRunSession([])).toBeUndefined();
  });
});
