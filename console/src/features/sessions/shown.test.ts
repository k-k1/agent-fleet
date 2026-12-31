import { describe, expect, it } from "vitest";
import type { Layout } from "../../layout/types.ts";
import { shownSession } from "./shown.ts";

const sessions = [{ name: "painter", studio: "st-1" }, { name: "plain" }];

describe("shownSession", () => {
  it("reads a session pane's own session", () => {
    expect(shownSession({ session: "plain", content: { kind: "terminal", chat: true } }, sessions)).toBe("plain");
  });

  it("resolves a studio pane to the session bound to that studio", () => {
    expect(shownSession({ session: null, content: { kind: "imagegen", studioId: "st-1" } }, sessions)).toBe("painter");
  });

  it("finds nothing for a studio-less, unbound or non-session pane", () => {
    expect(shownSession({ session: null, content: { kind: "imagegen", studioId: null } }, sessions)).toBe("");
    expect(shownSession({ session: null, content: { kind: "imagegen", studioId: "st-9" } }, sessions)).toBe("");
    expect(shownSession({ content: { kind: "sessions", showStopped: false } }, sessions)).toBe("");
    expect(shownSession(undefined, sessions)).toBe("");
  });
});

describe("shownSession: a project's pane", () => {
  const members = [{ name: "child", projectId: "prj_1" }, { name: "lead", projectId: "prj_1", coordinator: true }];
  it("shows the coordinator, and nobody while the list is up or there is none", () => {
    expect(shownSession({ session: "child", content: { kind: "project", projectId: "prj_1" } }, members)).toBe("lead");
    expect(shownSession({ content: { kind: "project", projectId: "prj_1", showList: true } }, members)).toBe("");
    expect(shownSession({ content: { kind: "project", projectId: "prj_2" } }, members)).toBe("");
  });
  it("shows nobody while the coordinator has a view of its own", () => {
    const own = { id: "p2", session: "lead", wrap: null, content: { kind: "terminal", chat: true } } as const;
    const layout: Layout = { version: 3, mode: "split", colRatios: [1], activeCellId: "g", cols: [{ id: "c", rowRatio: 0.5, cells: [{ id: "g", selectedViewId: "p2", views: [own] }] }] };
    expect(shownSession({ content: { kind: "project", projectId: "prj_1" } }, members, layout)).toBe("");
    expect(shownSession(own, members, layout)).toBe("lead");
  });
});

describe("shownSession: the terminal binding is not what is shown", () => {
  it("ignores the binding a studio or file pane keeps from the session it replaced", () => {
    expect(shownSession({ session: "plain", content: { kind: "imagegen", studioId: "st-1" } }, sessions)).toBe("painter");
    expect(shownSession({ session: "plain", content: { kind: "file", filePath: "a.md" } }, sessions)).toBe("");
  });
});
