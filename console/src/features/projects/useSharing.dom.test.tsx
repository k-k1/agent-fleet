import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Root } from "react-dom/client";

const api = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => ({ ...((await orig()) as object), api: (...a: unknown[]) => api(...a) }));
const { useSharing } = await import("./useSharing.ts");
const { useReposStore } = await import("../repos/store.ts");

const copy = (workingCopyId: string) => ({ repos: [{ name: "api", workingCopyId }] });
let root: Root;
let now!: ReturnType<typeof useSharing>;
const Probe = () => ((now = useSharing()), null);
let reads: ((v: unknown) => void)[];
const show = () => act(async () => root.render(<Probe />));

beforeEach(() => {
  reads = [];
  api.mockReset();
  api.mockImplementation((url: string) =>
    url === "api/session-shares"
      ? Promise.resolve({ shares: [{ id: "sh", scope: { type: "repo", key: "wc_new" } }] })
      : new Promise((r) => reads.push(r)),
  );
  useReposStore.setState({ repos: copy("wc_old").repos as never, loadState: "ok" });
  root = createRoot(document.createElement("div"));
});
afterEach(async () => {
  await act(async () => root.unmount());
  vi.useRealTimers();
});

it("reads the ids only, and is not held up by a refresh of the repositories", async () => {
  await show();
  expect(api.mock.calls.map((c) => c[0]).sort()).toEqual(["api/repos?view=ids", "api/session-shares"]);
  void useReposStore.getState().refresh(); // the poll, never answered here
  expect([now.sharing, now.shared.size]).toEqual(["checking", 0]);
  await act(async () => reads[0](copy("wc_new")));
  expect([now.sharing, [...now.shared]]).toEqual(["known", ["api"]]);
});

it("says so when the ids cannot be read, and a second check settles it", async () => {
  await show();
  await act(async () => reads[0]({ error: { code: "http_502" } }));
  expect(now.sharing).toBe("failed");
  await act(async () => now.checkSharing());
  expect(now.sharing).toBe("checking");
  await act(async () => reads[1](copy("wc_new")));
  expect(now.sharing).toBe("known");
});

it("stops waiting after 15 s, and still takes the answer when it comes", async () => {
  vi.useFakeTimers();
  await show();
  await act(async () => vi.advanceTimersByTime(15_000));
  expect(now.sharing).toBe("failed");
  await act(async () => reads[0](copy("wc_new")));
  expect([now.sharing, [...now.shared]]).toEqual(["known", ["api"]]);
});

it("drops the answer of a check that a later one replaced", async () => {
  vi.useFakeTimers();
  await show();
  await act(async () => vi.advanceTimersByTime(15_000));
  await act(async () => now.checkSharing());
  await act(async () => reads[0]({ error: { code: "http_502" } }));
  expect(now.sharing).toBe("checking");
});
