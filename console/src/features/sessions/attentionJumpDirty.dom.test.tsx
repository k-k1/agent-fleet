// The jump on a phone while the active pane is an editor with unsaved changes in a hidden column:
// the real openers and the real layout, whose question about the changes is answered here.
import { afterEach, beforeEach, expect, it, vi } from "vitest";

let answer: (proceed: boolean) => void;
const confirmDirtyNavigation = vi.fn(() => new Promise<boolean>((r) => (answer = r)));
vi.mock("../editor/dirtyRegistry.ts", async (orig) => ({
  ...(await orig<Record<string, unknown>>()),
  dirtyPanesDestroyedByLayout: (cur: Layout, next: Layout) => (has(cur, "edit") && !has(next, "edit") ? ["edit"] : []),
  confirmDirtyNavigation: () => confirmDirtyNavigation(),
}));
type Layout = import("../../layout/types.ts").Layout;
const has = (l: Layout, path: string) => l.cols.some((c) => c.cells.some((x) => x.views.some((v) => v.content.kind === "file" && v.content.filePath === path)));

const { jumpToNextAttention, resetAttentionWalkForTest } = await import("./attentionJump.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { useSessionsStore } = await import("./store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { visibleActivePane } = await import("../../layout/ops.ts");

const col = (id: string, view: object) => ({ id: "c" + id, rowRatio: 0.5, cells: [{ id, selectedViewId: "v" + id, views: [{ id: "v" + id, session: null, wrap: null, ...view }] }] });
const file = (filePath: string) => ({ content: { kind: "file", filePath } });
const layout = (left: object, right: object) =>
  ({ version: 3, mode: "split", colRatios: [0.5, 0.5], activeCellId: "g1", cols: [col("g0", left), col("g1", right)] }) as unknown as Layout;
const now = () => useLayoutStore.getState().layout;
const settle = () => new Promise((r) => setTimeout(r, 0));

beforeEach(() => {
  confirmDirtyNavigation.mockClear();
  resetAttentionWalkForTest();
  vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener: () => {}, removeEventListener: () => {} }));
  useWorkspaceStore.setState({ state: "running" });
  useSessionsStore.setState({ sessions: [{ name: "asks", kind: "claude", alive: true, state: "question" }] });
});
afterEach(() => vi.unstubAllGlobals());

it("leaves the hidden editor alone and opens the session where it is seen", async () => {
  useLayoutStore.setState({ layout: layout(file("clean"), file("edit")) });
  await jumpToNextAttention();
  expect(confirmDirtyNavigation).not.toHaveBeenCalled();
  expect(has(now(), "edit")).toBe(true);
  expect(visibleActivePane(now(), true)?.session).toBe("asks");
});

it("opens the session after Discard, and moves nothing after Cancel", async () => {
  for (const proceed of [true, false]) {
    resetAttentionWalkForTest();
    useLayoutStore.setState({ layout: layout(file("edit"), file("clean")) });
    await jumpToNextAttention();
    expect(confirmDirtyNavigation).toHaveBeenCalled();
    answer(proceed);
    await settle();
    expect(now().cols.map((c) => c.cells[0].id)).toEqual(["g0", "g1"]);
    expect(visibleActivePane(now(), true)?.session ?? null).toBe(proceed ? "asks" : null);
    expect(has(now(), "edit")).toBe(!proceed);
  }
});
