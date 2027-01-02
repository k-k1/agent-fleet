// A project's cells follow the ordinary ones until set, and its finished turns below the coordinator
// start off.
import { describe, expect, it } from "vitest";
import { cellKey, notifyCell, notifyCellPatch, notifyRowOf } from "./prefs.ts";

const none = { notifyUnread: {}, notifyDevice: {}, childIdleNotify: true, usageResetNotify: true };

describe("a project's notification cells", () => {
  it("follow the saved ordinary choice", () => {
    const s = { ...none, notifyUnread: { "turn-own": false }, notifyDevice: { "needs-input.os": false } };
    expect(notifyCell(s, "turn-own", "unread", "project")).toBe(false);
    expect(notifyCell(s, "needs-input", "os", "project")).toBe(false);
    expect(notifyCell(s, "needs-input", "voice", "project")).toBe(true);
    expect(notifyCell(s, "needs-input", "unread", "project")).toBe(true);
  });

  it("start a finished turn below the coordinator off, whatever the child row says", () => {
    for (const e of ["unread", "os", "voice"] as const) expect(notifyCell(none, "turn-child", e, "project")).toBe(false);
    expect(notifyRowOf("answer-ready", true)).toBe("turn-child");
  });

  it("are set apart from the ordinary ones", () => {
    const on = { ...none, ...notifyCellPatch(none, "turn-child", "os", true, "project") };
    expect(on.notifyDevice).toEqual({ "project-turn-child.os": true });
    const off = { ...on, ...notifyCellPatch(on, "turn-own", "unread", false, "project") };
    expect([notifyCell(off, "turn-own", "unread", "project"), notifyCell(off, "turn-own", "unread")]).toEqual([false, true]);
  });

  it("are none for a row no session's notification falls in", () => {
    expect(cellKey("assistant", "project")).toBe("assistant");
  });
});
