import { afterEach, beforeEach, expect, it, vi } from "vitest";

const refresh = vi.fn();
vi.mock("../agents/kindCatalogLoad.ts", () => ({ refreshKindCatalog: () => refresh() }));
const { wireKindCatalogFollow } = await import("./kindCatalogFollow.ts");
const { useWorkspaceStore } = await import("../core/store/workspace.ts");

let stop: () => void;
const go = (state: string, stale = false) => useWorkspaceStore.setState({ state, stale });
beforeEach(() => {
  go("…");
  refresh.mockReset();
  stop = wireKindCatalogFollow();
});
afterEach(() => stop());

it("asks again when the workspace comes back, and when only its old build went away", () => {
  go("running");
  go("running", true);
  expect(refresh).not.toHaveBeenCalled();
  go("running");
  expect(refresh).toHaveBeenCalledTimes(1);
  go("stopped");
  go("starting");
  expect(refresh).toHaveBeenCalledTimes(1);
  go("running");
  expect(refresh).toHaveBeenCalledTimes(2);
});
