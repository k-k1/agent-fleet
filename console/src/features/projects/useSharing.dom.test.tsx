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
const FULL = "api/repos";
const show = () => act(async () => root.render(<Probe />));
const answer = (path: string, v: unknown) => act(async () => out[path].shift()!(v));
const waiting = (path: string) => out[path]?.length ?? 0;
const seen = () => [now.sharing, [...now.shared]];

beforeEach(() => {
  out = {};
  api.mockReset();
  api.mockImplementation((url: string) => new Promise((r) => (out[url] ??= []).push(r)));
  useReposStore.getState().clear(); // forgets a refresh that the last test left unanswered
  useReposStore.setState({ repos: [copy("wc_1")] as never, loadState: "ok" });
  useMySharesStore.setState({ shares: [] });
  root = createRoot(document.createElement("div"));
});
afterEach(async () => {
  await act(async () => root.unmount());
  vi.useRealTimers();
});

/** One check from start to end: the ids, the shares, the ids again. */
const whole = async (shares: object, ...repos: object[]) => {
  await answer(IDS, ids(...repos));
  await answer(SHARES, shares);
  await answer(IDS, ids(...repos));
};

it("reads the ids only, and leaves the repository list alone while it is right", async () => {
  await show();
  await answer(IDS, ids(copy("wc_1")));
  await answer(SHARES, share("wc_1"));
  expect(now.sharing).toBe("checking");
  await answer(IDS, ids(copy("wc_1")));
  expect(seen()).toEqual(["known", ["api"]]);
  expect(api.mock.calls.map((c) => c[0])).toEqual([IDS, SHARES, IDS]);
});

it("reads the shares again when a copy was made again meanwhile", async () => {
  await show();
  await answer(IDS, ids(copy("wc_1")));
  await answer(SHARES, { shares: [] }); // before the new copy was shared
  await answer(IDS, ids(copy("wc_2")));
  expect(now.sharing).toBe("checking");
  await answer(SHARES, share("wc_2"));
  await answer(IDS, ids(copy("wc_2")));
  expect(seen()).toEqual(["known", ["api"]]);
});

it("asks again for what the page learned while the last ids were under way", async () => {
  await show();
  await answer(IDS, ids(copy("wc_1")));
  await answer(SHARES, { shares: [] });
  await act(async () => {
    useReposStore.setState({ repos: [copy("wc_2")] as never });
    useMySharesStore.setState(share("wc_2") as never);
  });
  await answer(IDS, ids(copy("wc_1"))); // read before the copy was made again
  expect(now.sharing).toBe("checking");
  await whole(share("wc_2"), copy("wc_2"));
  expect(seen()).toEqual(["known", ["api"]]);
});

it("does not mind worktrees that come and go, and gives up on bases that do", async () => {
  await show();
  await answer(IDS, ids(copy("wc_1"), { name: "api@x", workingCopyId: "wc_x", worktree: true }));
  await answer(SHARES, share("wc_1"));
  await answer(IDS, ids(copy("wc_1"), { name: "api@y", workingCopyId: "wc_y", worktree: true }));
  expect(seen()).toEqual(["known", ["api"]]);
  expect(waiting(FULL)).toBe(0);
  await act(async () => now.checkSharing());
  await answer(IDS, ids(copy("wc_a0")));
  for (let i = 1; waiting(SHARES) && i < 20; i++) {
    await answer(SHARES, { shares: [] });
    await answer(IDS, ids(copy("wc_a" + i)));
  }
  expect(now.sharing).toBe("failed");
  expect([waiting(IDS), waiting(SHARES)]).toEqual([0, 0]);
});

it("brings the list to pick from up to date, by the refresh that is out when there is one", async () => {
  useReposStore.setState({ repos: [copy("wc_1"), { name: "gone", workingCopyId: "wc_g" }] as never });
  await show();
  const other = vi.fn();
  void useReposStore.getState().refresh().then(other);
  await whole({ shares: [] }, copy("wc_1"));
  expect(waiting(FULL)).toBe(1);
  await answer(FULL, ids(copy("wc_1"), { name: "gone", workingCopyId: "wc_g" })); // begun too early
  expect(other).toHaveBeenCalledWith(true);
  expect(waiting(FULL)).toBe(1);
  await answer(FULL, ids(copy("wc_1")));
  expect(useReposStore.getState().repos.map((r) => r.name)).toEqual(["api"]);
  expect(waiting(FULL)).toBe(0);
  expect(now.sharing).toBe("known");
});

it("asks again for a share or a base copy it cannot place", async () => {
  await show();
  await whole({ shares: [] }, copy("wc_1"));
  expect(seen()).toEqual(["known", []]);
  await act(async () => useMySharesStore.setState(share("wc_1") as never));
  expect(seen()).toEqual(["known", ["api"]]); // one it can place
  await act(async () => useMySharesStore.setState(share("wc_2") as never));
  expect(now.sharing).toBe("checking");
  await whole(share("wc_2"), copy("wc_2"));
  expect(seen()).toEqual(["known", ["api"]]);
  await act(async () => useReposStore.setState({ repos: [copy("wc_3")] as never }));
  expect(now.sharing).toBe("checking");
});

it("asks again when a base leaves the list, once", async () => {
  await show();
  await whole(share("wc_1"), copy("wc_1"));
  expect(seen()).toEqual(["known", ["api"]]);
  await act(async () => useReposStore.setState({ repos: [] }));
  expect(now.sharing).toBe("checking");
  await whole(share("wc_1"));
  expect(seen()).toEqual(["known", []]);
  await act(async () => useReposStore.setState({ repos: [copy("wc_1")] as never }));
  await whole(share("wc_1"), copy("wc_1"));
  await act(async () => useReposStore.setState({ repos: [] }));
  await whole(share("wc_1"), copy("wc_1")); // the ids still have it: no third time
  expect(seen()).toEqual(["known", ["api"]]);
  expect(waiting(IDS)).toBe(0);
});

it("does not go round for a share of a copy that is gone", async () => {
  await show();
  await whole(share("wc_deleted"), copy("wc_1"));
  expect(seen()).toEqual(["known", []]);
  expect(api).toHaveBeenCalledTimes(3);
});

it("forgets its answer at a switch of tenant or account, also one away and back", async () => {
  const away = () => act(async () => useScopeSwitches.setState((s) => ({ n: s.n + 2 })));
  await show();
  await answer(IDS, ids(copy("wc_1")));
  await answer(SHARES, share("wc_1"));
  await away();
  await answer(IDS, ids(copy("wc_1"))); // asked before the switch
  expect(now.sharing).toBe("checking");
  await whole(share("wc_1"), copy("wc_1"));
  expect(seen()).toEqual(["known", ["api"]]);
  renders = [];
  await away();
  expect(new Set(renders)).toEqual(new Set(["checking"])); // not for one render either
});

it("warns for a shared copy the folder no longer holds only until the list has caught up", async () => {
  await show();
  await whole(share("wc_1"), copy("wc_2"));
  expect(seen()).toEqual(["known", ["api"]]);
  await answer(FULL, ids(copy("wc_2")));
  expect(seen()).toEqual(["known", []]);
});

it("does not take a shared worktree for the base it replaced", async () => {
  await show();
  await whole(share("wc_2"), copy("wc_2", { worktree: true }));
  expect(seen()).toEqual(["known", []]);
});

it("warns for a shared base that the ids missed and the list has", async () => {
  await show();
  await whole(share("wc_1")); // moved away for a moment
  await answer(FULL, ids(copy("wc_1")));
  await answer(FULL, ids(copy("wc_1")));
  expect(seen()).toEqual(["known", ["api"]]);
  expect(waiting(FULL)).toBe(0);
});

it("does not know while a share names no copy and a copy has no id", async () => {
  await show();
  await whole(share("wc_1"), copy(""));
  expect(now.sharing).toBe("failed");
  await act(async () => now.checkSharing());
  await whole({ shares: [] }, copy(""));
  expect(now.sharing).toBe("known");
});

it("says so when a list cannot be read, and another check settles it", async () => {
  await show();
  useMySharesStore.setState(share("wc_1") as never);
  await answer(IDS, { error: { code: "http_502" } });
  expect(seen()).toEqual(["failed", ["api"]]);
  await act(async () => now.checkSharing());
  await answer(IDS, ids(copy("wc_1")));
  await answer(SHARES, { error: { code: "http_502" } });
  expect(now.sharing).toBe("failed");
  await act(async () => now.checkSharing());
  expect(now.sharing).toBe("checking");
  await whole(share("wc_1"), copy("wc_1"));
  expect(now.sharing).toBe("known");
});

it("stops waiting after 15 s in all, and still takes the answer when it comes", async () => {
  vi.useFakeTimers();
  const pass = (ms: number) => act(async () => vi.advanceTimersByTime(ms));
  await show();
  await pass(8_000);
  useMySharesStore.setState({ shares: [] });
  await whole({ shares: [] }, copy("wc_1"));
  expect(now.sharing).toBe("known");
  await act(async () => useMySharesStore.setState(share("wc_2") as never));
  await pass(8_000);
  await answer(IDS, ids(copy("wc_1")));
  await answer(SHARES, share("wc_2"));
  await answer(IDS, ids(copy("wc_x"))); // it keeps changing
  await pass(6_999);
  expect(now.sharing).toBe("checking");
  await pass(1);
  expect(now.sharing).toBe("failed");
  await act(async () => now.checkSharing());
  expect(now.sharing).toBe("checking");
  await pass(15_000);
  expect(now.sharing).toBe("failed");
  out = { [IDS]: out[IDS].slice(-1) };
  await answer(IDS, ids(copy("wc_2")));
  await answer(SHARES, share("wc_2"));
  await answer(IDS, ids(copy("wc_2")));
  expect(seen()).toEqual(["known", ["api"]]);
});

it("drops the answer of a check that a later one replaced", async () => {
  await show();
  await answer(IDS, ids(copy("wc_1")));
  await answer(SHARES, share("wc_1"));
  await act(async () => now.checkSharing());
  await answer(IDS, ids(copy("wc_1"))); // the first check's last read
  expect(now.sharing).toBe("checking");
  await whole(share("wc_1"), copy("wc_1"));
  expect(seen()).toEqual(["known", ["api"]]);
});
