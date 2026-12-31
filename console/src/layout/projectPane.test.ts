import { expect, it } from "vitest";
import { validateStoredContent } from "./migrate.ts";
import { sameTarget } from "./ops.ts";
import type { View } from "./types.ts";

it("restores a project's pane and drops a malformed one", () => {
  expect(validateStoredContent({ kind: "project", projectId: "prj_0a", showList: true })).toEqual({ kind: "project", projectId: "prj_0a", showList: true });
  expect(validateStoredContent({ kind: "project", projectId: "prj_0a", showList: "x" })).toEqual({ kind: "project", projectId: "prj_0a" });
  for (const projectId of [undefined, "", "../x", "prj_"]) expect(validateStoredContent({ kind: "project", projectId })).toEqual({ kind: "terminal", chat: false });
});

it("has one pane per project, whichever half is showing", () => {
  const view = { id: "p0", session: null, wrap: null, content: { kind: "project", projectId: "prj_1", showList: true } } as View;
  expect(sameTarget(view, { content: { kind: "project", projectId: "prj_1" } })).toBe(true);
  expect(sameTarget(view, { content: { kind: "project", projectId: "prj_2" } })).toBe(false);
});
