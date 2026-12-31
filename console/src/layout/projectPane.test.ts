import { expect, it } from "vitest";
import { normalizeStored, validateStoredContent } from "./migrate.ts";
import { allViews, sameTarget, visiblePanes } from "./ops.ts";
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

const project = (id: string, projectId: string) => ({ id, session: null, wrap: null, content: { kind: "project", projectId } });
const stored = (...views: ReturnType<typeof project>[]) =>
  normalizeStored({
    version: 3, mode: "tabs", activeCellId: "g0", colRatios: views.map(() => 1 / views.length),
    cols: views.map((v, i) => ({ id: "c" + i, rowRatio: 0.5, cells: [{ id: "g" + i, selectedViewId: v.id, views: [v] }] })),
  })!;

it("restores one pane of a project that was stored twice", () => {
  const l = stored(project("p0", "prj_1"), project("p1", "prj_1"), project("p2", "prj_2"));
  expect(allViews(l).map((v) => v.id)).toEqual(["p0", "p2"]);
  expect(l.cols[1].cells[0]).toMatchObject({ selectedViewId: null, views: [] });
});

it("counts the first column alone as visible on a phone", () => {
  const l = stored(project("p0", "prj_1"), project("p1", "prj_2"));
  expect(visiblePanes(l, false).map((v) => v.id)).toEqual(["p0", "p1"]);
  expect(visiblePanes(l, true).map((v) => v.id)).toEqual(["p0"]);
});

it("does not count a project's tab that split mode drops", () => {
  const term = { id: "t", session: "s", wrap: null, content: { kind: "terminal", chat: false } };
  const cell = (id: string, views: { id: string }[]) => ({ id, selectedViewId: views[0].id, views });
  const l = normalizeStored({
    version: 3, mode: "split", activeCellId: "g0", colRatios: [0.5, 0.5],
    cols: [
      { id: "c0", rowRatio: 0.5, cells: [cell("g0", [term, project("p0", "prj_1")])] },
      { id: "c1", rowRatio: 0.5, cells: [cell("g1", [project("p1", "prj_1")])] },
    ],
  })!;
  expect(allViews(l).map((v) => v.id)).toEqual(["t", "p1"]);
});
