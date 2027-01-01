// rotateRunningSession against the real layout store: with several panes open, only the active one
// may change, in both layout modes.
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../terminal/service.ts", async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  reconnectSession: () => {},
}));

import { rotateRunningSession } from "./open.ts";
import { useSessionsStore } from "./store.ts";
import { useLayoutStore } from "../../layout/store.ts";
import type { Layout, View } from "../../layout/types.ts";
import type { Session } from "../../types/session.ts";

const view = (id: string, session: string): View => ({ id, session, content: { kind: "terminal", chat: true }, wrap: null }) as View;
const running = (...names: string[]) => useSessionsStore.setState({ sessions: names.map((name) => ({ name, kind: "claude", alive: true }) as Session) });
const shown = () =>
  useLayoutStore.getState().layout.cols.flatMap((c) => c.cells.map((x) => x.views.find((v) => v.id === x.selectedViewId)?.session));

/** Left: a, active. Right: the given views, the last one selected. */
function seed(mode: "split" | "tabs", right: View[]) {
  useLayoutStore.setState({
    layout: {
      mode,
      cols: [
        { id: "c0", rowRatio: 0.5, cells: [{ id: "g0", selectedViewId: "p0", views: [view("p0", "a")] }] },
        { id: "c1", rowRatio: 0.5, cells: [{ id: "g1", selectedViewId: right.at(-1)!.id, views: right }] },
      ],
      colRatios: [0.5, 0.5],
      activeCellId: "g0",
    } as unknown as Layout,
  });
}

beforeEach(() => running("a", "b", "c", "d"));

describe("rotateRunningSession with several panes", () => {
  it("split: steps over the session the other pane shows", () => {
    seed("split", [view("p1", "b")]);
    expect(rotateRunningSession(1)?.session.name).toBe("c");
    expect(shown()).toEqual(["c", "b"]);
    expect(useLayoutStore.getState().layout.activeCellId).toBe("g0");
  });

  it("tabs: steps over a background tab of the other pane too", () => {
    seed("tabs", [view("p1", "b"), view("p2", "c")]);
    expect(rotateRunningSession(1)?.session.name).toBe("d");
    expect(shown()).toEqual(["d", "c"]);
  });

  it("split: a pane that moved on to Home no longer holds the session it showed before", () => {
    running("a", "b");
    seed("split", [view("p1", "b")]);
    useLayoutStore.getState().setActive("g1");
    useLayoutStore.getState().openTarget({ content: { kind: "home" } });
    useLayoutStore.getState().setActive("g0");
    const right = useLayoutStore.getState().layout.cols[1]!.cells[0]!.views[0]!;
    expect([right.content.kind, right.session]).toEqual(["home", "b"]);
    expect(rotateRunningSession(1)?.session.name).toBe("b");
    expect(useLayoutStore.getState().layout.activeCellId).toBe("g0");
  });

  it("does nothing when every other running session is open in another pane", () => {
    running("a", "b");
    seed("split", [view("p1", "b")]);
    expect(rotateRunningSession(1)).toBeNull();
    expect(shown()).toEqual(["a", "b"]);
  });
});
