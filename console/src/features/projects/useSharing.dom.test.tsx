import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";

const api = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => ({ ...((await orig()) as object), api: (...a: unknown[]) => api(...a) }));
const { useSharing } = await import("./useSharing.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useMySharesStore } = await import("../sharing/store.ts");
const { useScopeSwitches } = await import("../../core/store/tenant.ts");

const copy = (workingCopyId: string, more = {}) => ({ name: "api", workingCopyId, ...more });
const ids = (...repos: object[]) => ({ repos });
const share = (key: string) => ({ shares: [{ id: key, recipientUserKey: "x", scope: { type: "repo", key }, permission: "ro" }] });

let root: Root;
let now!: ReturnType<typeof useSharing>;
let renders: string[] = [];
const Probe = () => ((now = useSharing()), renders.push(now.sharing), null);
/** The reads out, by path, in the order they were asked. */
let out: Record<string, ((v: unknown) => void)[]>;
const IDS = "api/repos?view=ids";
const SHARES = "api/session-shares";
const show = () => act(async () => root.render(<Probe />));
const answer = (path: string, v: unknown) => act(async () => out[path].shift()!(v));
const waiting = (path: string) => out[path]?.length ?? 0;
const seen = () => [now.sharing, [...now.shared]];

beforeEach(() => {
  out = {};
  api.mockReset();
  api.mockImplementation((url: string) => new Promise((r) => (out[url] ??= []).push(r)));
  useReposStore.setState({ repos: [copy("wc_1")] as never, loadState: "ok" });
  useMySharesStore.setState({ shares: [] });
  root = createRoot(document.createElement("div"));
});
afterEach(async () => {
  await act(async () => root.unmount());
  vi.useRealTimers();
});

it("reads the ids only, and leaves the repository list alone while it is right", async () => {
  await show();
  await answer(SHARES, share("wc_1"));
  expect(now.sharing).toBe("checking");
  await answer(IDS, ids(copy("wc_1")));
  expect(seen()).toEqual(["known", ["api"]]);
  expect(api.mock.calls.map((c) => c[0])).toEqual([SHARES, IDS]);
});

it("asks for the ids after the shares, so a copy made again and shared meanwhile is seen", async () => {
  await show();
  expect(waiting(IDS)).toBe(0);
  await answer(SHARES, share("wc_2"));
  await answer(IDS, ids(copy("wc_2")));
  expect(seen()).toEqual(["known", ["api"]]);
  // The list to pick and launch from still has the old copy.
  expect(waiting("api/repos")).toBe(1);
});

it("asks again when a share or a base copy changes", async () => {
  await show();
  await answer(SHARES, { shares: [] });
  await answer(IDS, ids(copy("wc_1")));
  expect(seen()).toEqual(["known", []]);
  await act(async () => useMySharesStore.setState(share("wc_2") as never));
  expect(now.sharing).toBe("checking");
  await answer(SHARES, share("wc_2"));
  await answer(IDS, ids(copy("wc_2")));
  expect(seen()).toEqual(["known", ["api"]]);
  await act(async () => useReposStore.setState({ repos: [copy("wc_3")] as never }));
  expect(now.sharing).toBe("checking");
  await answer(SHARES, share("wc_2"));
  await answer(IDS, ids(copy("wc_3")));
  expect(seen()).toEqual(["known", []]);
});

it("forgets its answer at a switch of tenant or account, also one away and back", async () => {
  await show();
  await answer(SHARES, share("wc_1"));
  await act(async () => useScopeSwitches.setState((s) => ({ n: s.n + 2 })));
  expect(now.sharing).toBe("checking");
  await answer(IDS, ids(copy("wc_1"))); // asked before the switch
  expect(now.sharing).toBe("checking");
  await answer(SHARES, share("wc_1"));
  await answer(IDS, ids(copy("wc_1")));
  expect(seen()).toEqual(["known", ["api"]]);
  renders = [];
  await act(async () => useScopeSwitches.setState((s) => ({ n: s.n + 2 })));
  expect(new Set(renders)).toEqual(new Set(["checking"])); // not for one render either
});

it("does not warn for a shared copy that the folder no longer holds", async () => {
  await show();
  await answer(SHARES, share("wc_1"));
  await answer(IDS, ids(copy("wc_2")));
  expect(seen()).toEqual(["known", []]);
});

it("does not know while a share names no copy and a copy has no id", async () => {
  await show();
  await answer(SHARES, share("wc_1"));
  await answer(IDS, ids(copy("")));
  expect(now.sharing).toBe("failed");
  await act(async () => now.checkSharing());
  await answer(SHARES, { shares: [] });
  await answer(IDS, ids(copy("")));
  expect(now.sharing).toBe("known");
});

it("does not take a shared worktree for the base folder it replaced", async () => {
  useReposStore.setState({ repos: [copy("wc_wt", { worktree: true })] as never });
  await show();
  await answer(SHARES, share("wc_wt"));
  await answer(IDS, ids(copy("wc_wt")));
  expect(seen()).toEqual(["known", []]);
});

it("says so when a list cannot be read, and a second check settles it", async () => {
  await show();
  await answer(SHARES, share("wc_1"));
  await answer(IDS, { error: { code: "http_502" } });
  expect(seen()).toEqual(["failed", ["api"]]);
  await act(async () => now.checkSharing());
  await answer(SHARES, { error: { code: "http_502" } });
  expect(now.sharing).toBe("failed");
  await act(async () => now.checkSharing());
  expect(now.sharing).toBe("checking");
  await answer(SHARES, share("wc_1"));
  await answer(IDS, ids(copy("wc_1")));
  expect(now.sharing).toBe("known");
});

it("stops waiting after 15 s, and still takes the answer when it comes", async () => {
  vi.useFakeTimers();
  await show();
  await answer(SHARES, share("wc_1"));
  await act(async () => vi.advanceTimersByTime(15_000));
  expect(now.sharing).toBe("failed");
  await answer(IDS, ids(copy("wc_1")));
  expect(seen()).toEqual(["known", ["api"]]);
});

it("drops the answer of a check that a later one replaced", async () => {
  await show();
  await answer(SHARES, share("wc_1"));
  await act(async () => now.checkSharing());
  await answer(SHARES, share("wc_1"));
  await answer(IDS, ids(copy("wc_other"))); // the first check's
  expect(now.sharing).toBe("checking");
  await answer(IDS, ids(copy("wc_1")));
  expect(seen()).toEqual(["known", ["api"]]);
});
