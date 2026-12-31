import { describe, expect, it } from "vitest";
import { t } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";
import type { ScheduleDTO } from "./read.ts";
import type { ConversationMeta } from "../../types/chat.ts";
import {
  deriveTargetState,
  isWarnState,
  latestRun,
  latestRunBlockedReason,
  latestRunInfo,
  missingPolicy,
  openBlockedReason,
  retargetOffer,
  routeConnectionMatches,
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
  running: true,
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

  it("retired: a stopped session with the retire mark, unless it has been handed over or is running", () => {
    expect(deriveTargetState(tg, lists({ sessions: [sess("sOne", { retired: true })] }))).toEqual({ kind: "retired" });
    expect(deriveTargetState(tg, lists({ sessions: [sess("sOne", { retired: true, movedTo: "sTwo" })] }))).toEqual({ kind: "handed", to: "sTwo" });
    expect(deriveTargetState(tg, lists({ sessions: [sess("sOne", { retired: true, alive: true })] }))).toEqual({ kind: "live" });
    expect(deriveTargetState(tg, lists({ sessions: [sess("sOne", { retired: false })] }))).toEqual({ kind: "live" });
  });

  it("retired is not claimed while the workspace is stopped: the list may predate the stop", () => {
    expect(deriveTargetState(tg, lists({ running: false, sessions: [sess("sOne", { retired: true })] }))).toEqual({ kind: "live" });
    expect(deriveTargetState(tg, lists({ running: false, sessions: [sess("sOne", { retired: true, movedTo: "sTwo" })] }))).toEqual({ kind: "handed", to: "sTwo" });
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
  it("warns on archived, handed over, retired and gone only", () => {
    expect(isWarnState({ kind: "archived" })).toBe(true);
    expect(isWarnState({ kind: "handed", to: "x" })).toBe(true);
    expect(isWarnState({ kind: "retired" })).toBe(true);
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
  it("an archived target of a project gets no new session, whatever the policy", () => {
    for (const of of [{ underProject: true }, { projectId: "prj_1" }]) {
      const row = { name: "sOne", ...of } as Session;
      const st = deriveTargetState(tg, { sessions: [], sessionsLoaded: true, archived: [row], running: true, convs: null });
      for (const policy of ["fail", "recreate"] as const) expect(targetReason(st, tg, policy)).toBe(t("sched.target_archived_project", { name: "sOne" }));
    }
  });
  it("a retired target says it will not be started by a run", () => {
    expect(targetReason({ kind: "retired" }, tg, "recreate")).toBe(t("sched.target_retired_hint", { name: "sOne" }));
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
  it("a retired session still opens (history or terminal); it is resumed from there", () => {
    expect(openBlockedReason(tg, { kind: "retired" }, sess("sOne"), true, "recreate")).toBeNull();
    expect(openBlockedReason(tg, { kind: "retired" }, sess("sOne", { kind: "shell", resumable: false }), true, "recreate")).toBe(
      t("sched.target_not_openable", { name: "sOne" }),
    );
  });
  it("any other state is blocked with its own reason", () => {
    expect(openBlockedReason(tg, { kind: "archived" }, undefined, true, "fail")).toBe(t("sched.target_archived_fail", { name: "sOne" }));
    expect(openBlockedReason(null, { kind: "none" }, undefined, true, "recreate")).toBe(t("sched.target_none"));
  });
  it("a conversation that is live opens", () => {
    expect(openBlockedReason({ name: "abcdefg", conv: true }, { kind: "live" }, undefined, true, "recreate")).toBeNull();
  });
});

describe("latestRun and latestRunInfo", () => {
  const runs = [
    { fired_at: "2026-11-28T09:00:00Z", session: "sA" },
    { fired_at: "2026-11-29T09:00:00Z", session: "sB" },
  ];
  it("the newest run by fired time, whatever the order", () => {
    expect(latestRun(runs)?.session).toBe("sB");
    expect(latestRun([...runs].reverse())?.session).toBe("sB");
    expect(latestRun([])).toBeUndefined();
  });
  it("a newest run that started no session is not replaced by an older one's", () => {
    expect(latestRunInfo({ runs: [...runs, { fired_at: "2026-11-30T09:00:00Z", status: "skipped" }] })).toEqual({ state: "nosession" });
  });
  it("a history that names a session, none, or no runs at all", () => {
    expect(latestRunInfo({ runs })).toEqual({ state: "session", session: "sB" });
    expect(latestRunInfo({ runs: [] })).toEqual({ state: "none" });
  });
  it("an error body (api() resolves a 503 instead of throwing) or a malformed answer is an error, not 'no runs'", () => {
    expect(latestRunInfo({ error: { code: "http_503" } })).toEqual({ state: "error" });
    expect(latestRunInfo({ error: { code: "http_503" }, runs: [] })).toEqual({ state: "error" });
    expect(latestRunInfo(null)).toEqual({ state: "error" });
    expect(latestRunInfo({ runs: "x" })).toEqual({ state: "error" });
    expect(latestRunInfo([])).toEqual({ state: "error" });
  });
});

describe("latestRunBlockedReason", () => {
  const live = sess("sB", { alive: true });
  it("each way the latest run's session cannot be opened has its own reason", () => {
    expect(latestRunBlockedReason(undefined, { kind: "unknown" }, undefined, true)).toBe(t("sched.target_checking"));
    expect(latestRunBlockedReason({ state: "loading" }, { kind: "unknown" }, undefined, true)).toBe(t("sched.target_checking"));
    expect(latestRunBlockedReason({ state: "error" }, { kind: "unknown" }, undefined, true)).toBe(t("sched.target_history_failed"));
    expect(latestRunBlockedReason({ state: "none" }, { kind: "none" }, undefined, true)).toBe(t("sched.target_none"));
    expect(latestRunBlockedReason({ state: "nosession" }, { kind: "none" }, undefined, true)).toBe(t("sched.target_run_no_session"));
    const info = { state: "session", session: "sB" } as const;
    expect(latestRunBlockedReason(info, { kind: "archived" }, undefined, true)).toBe(t("sched.target_run_archived", { name: "sB" }));
    expect(latestRunBlockedReason(info, { kind: "gone" }, undefined, true)).toBe(t("sched.target_gone_hint", { name: "sB" }));
    expect(latestRunBlockedReason(info, { kind: "live" }, sess("sB", { kind: "shell" }), false)).toBe(t("sched.target_not_openable", { name: "sB" }));
  });
  it("a live, openable session is not blocked", () => {
    expect(latestRunBlockedReason({ state: "session", session: "sB" }, { kind: "live" }, live, true)).toBeNull();
  });
});

describe("retargetOffer", () => {
  const pinned: ScheduleDTO = { ...base, session_mode: "reuse", reuse_target: "sOne" };
  const handed = { kind: "handed", to: "sTwo" } as const;
  const live = [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")];

  it("offers the successor of a handed-over pinned target", () => {
    expect(retargetOffer(pinned, handed, live, true)).toEqual({ to: "sTwo", blocked: null });
  });

  it("offers nothing unless the target was handed over", () => {
    for (const st of [{ kind: "live" }, { kind: "archived" }, { kind: "gone" }, { kind: "unknown" }, { kind: "none" }] as const) {
      expect(retargetOffer(pinned, st, live, true)).toBeNull();
    }
  });

  it("offers nothing without a pin to move, or when the pin already is the successor", () => {
    expect(retargetOffer({ ...pinned, reuse_target: undefined, reuse_session: "sOne" }, handed, live, true)).toBeNull();
    expect(retargetOffer({ ...pinned, session_mode: "assistant" }, handed, live, true)).toBeNull();
    expect(retargetOffer({ ...pinned, session_mode: "new" }, handed, live, true)).toBeNull();
    expect(retargetOffer({ ...pinned, reuse_target: "sTwo", reuse_session: "sOne" }, handed, live, true)).toBeNull();
  });

  it("is blocked while the successor is not on the live list", () => {
    expect(retargetOffer(pinned, handed, [sess("sOne", { movedTo: "sTwo" })], true)?.blocked).toBe(t("sched.retarget_not_live", { name: "sTwo" }));
  });

  it("is blocked while the workspace is stopped, and while the successor has itself moved on", () => {
    expect(retargetOffer(pinned, handed, live, false)?.blocked).toBe(t("sched.retarget_stopped"));
    const moved = t("sched.retarget_moved_on", { name: "sTwo" });
    expect(retargetOffer(pinned, handed, [sess("sTwo", { movedTo: "sThree" })], true)?.blocked).toBe(moved);
    expect(retargetOffer(pinned, handed, [sess("sTwo", { moving: "sThree" })], true)?.blocked).toBe(moved);
  });

  it("accepts a successor of another agent kind when the schedule names no route", () => {
    expect(retargetOffer(pinned, handed, [sess("sTwo", { kind: "codex" })], true)?.blocked).toBeNull();
  });

  it("holds a schedule that names a route to a successor on that route and connection", () => {
    const routed = { ...pinned, route: "bedrock", route_connection: "prof@us" };
    const reason = t("sched.retarget_route_differs", { name: "sTwo" });
    expect(retargetOffer(routed, handed, [sess("sTwo")], true)?.blocked).toBe(reason);
    expect(retargetOffer(routed, handed, [sess("sTwo", { route: { route: "anthropic-subscription" } })], true)?.blocked).toBe(reason);
    expect(retargetOffer(routed, handed, [sess("sTwo", { route: { route: "bedrock", connection: "other@us" } })], true)?.blocked).toBe(reason);
    expect(retargetOffer(routed, handed, [sess("sTwo", { route: { route: "bedrock", connection: "prof@us" } })], true)?.blocked).toBeNull();
    expect(retargetOffer({ ...pinned, route: "bedrock" }, handed, [sess("sTwo", { route: { route: "bedrock" } })], true)?.blocked).toBeNull();
    // A profile-bound session satisfies the schedule that names the profile and region.
    expect(retargetOffer(routed, handed, [sess("sTwo", { route: { route: "bedrock", connection: "prof@us#abc123" } })], true)?.blocked).toBeNull();
  });
});

// The same cases as reuseRouteMismatch in control-plane/internal/schedsrv/reuse.go, which decides at the fire.
describe("routeConnectionMatches", () => {
  it("compares a whole name when it carries an @", () => {
    expect(routeConnectionMatches("prof@us", "prof@us")).toBe(true);
    expect(routeConnectionMatches("prof@us", "prof@eu")).toBe(false);
  });

  it("matches a profile-bound session by its profile and region, or the profile with an empty region", () => {
    expect(routeConnectionMatches("prof@us", "prof@us#abc123")).toBe(true);
    expect(routeConnectionMatches("prof@", "prof@us#abc123")).toBe(true);
    expect(routeConnectionMatches("prof@", "other@us#abc123")).toBe(false);
    expect(routeConnectionMatches("prof@eu", "prof@us#abc123")).toBe(false);
  });

  it("requires a bound reference to match exactly, fingerprint included", () => {
    expect(routeConnectionMatches("prof@us#abc123", "prof@us#abc123")).toBe(true);
    expect(routeConnectionMatches("prof@us#abc123", "prof@us#zzz999")).toBe(false);
  });

  it("compares a bare slot name by slot", () => {
    expect(routeConnectionMatches("slot", "slot@abc123")).toBe(true);
    expect(routeConnectionMatches("slot", "slot")).toBe(true);
    expect(routeConnectionMatches("slot", "other@abc123")).toBe(false);
  });
});
