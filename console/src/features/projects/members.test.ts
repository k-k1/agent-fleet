import { expect, it } from "vitest";
import type { Session } from "../../types/session.ts";
import { projectMembers } from "./members.ts";

const s = (name: string, over: Partial<Session> = {}): Session => ({ name, kind: "claude", projectId: "prj_1", alive: true, state: "idle", createdAt: "2026-01-01", ...over }) as Session;

it("puts each session under the state its chip shows, the newest first", () => {
  const { coordinator, groups } = projectMembers(
    [
      s("idle"),
      s("asks", { state: "question" }),
      s("busy", { state: "working" }),
      s("background", { backgroundBusy: true, createdAt: "2026-01-02" }),
      s("limited", { state: "limited", createdAt: "2026-01-03" }),
      s("stopped", { alive: false }),
      s("stopped-asking", { alive: false, carried: "question", createdAt: "2025-12-01" }),
      s("lead", { coordinator: true, state: "question" }),
      s("other", { projectId: "prj_2" }),
      s("none", { projectId: undefined }),
    ],
    "prj_1",
  );
  expect(coordinator?.name).toBe("lead");
  expect(groups.map((g) => [g.group, g.sessions.map((x) => x.name)])).toEqual([
    ["attention", ["asks", "stopped-asking"]],
    ["working", ["background", "busy"]],
    ["limited", ["limited"]],
    ["idle", ["idle"]],
    ["stopped", ["stopped"]],
  ]);
});

it("lists a former coordinator like any other session", () => {
  expect(projectMembers([s("old")], "prj_1")).toMatchObject({ coordinator: null, groups: [{ group: "idle" }] });
});
