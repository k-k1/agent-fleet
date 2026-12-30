import { afterEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot } from "react-dom/client";

const api = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => ({ ...((await orig()) as object), api: (...a: unknown[]) => api(...a) }));
const { useSharing } = await import("./useSharing.ts");
const { useReposStore } = await import("../repos/store.ts");

const root = createRoot(document.createElement("div"));
afterEach(async () => await act(async () => root.unmount()));

it("does not trust the old list while a later read of the repositories is out", async () => {
  const copy = (workingCopyId: string) => ({ repos: [{ name: "api", path: "/r/api", workingCopyId }] });
  useReposStore.setState({ repos: copy("wc_old").repos as never, loadState: "ok" });
  const reads: ((v: unknown) => void)[] = [];
  api.mockImplementation((url: string) =>
    url === "api/repos" ? new Promise((r) => reads.push(r)) : Promise.resolve({ shares: [{ id: "sh", scope: { type: "repo", key: "wc_new" } }] }),
  );
  let now!: ReturnType<typeof useSharing>;
  const Probe = () => ((now = useSharing()), null);
  await act(async () => root.render(<Probe />));
  await act(async () => void useReposStore.getState().refresh()); // the poll overtakes the check
  await act(async () => reads[0](copy("wc_new")));
  expect([now.sharing, now.shared.size]).toEqual(["checking", 0]);
  expect(reads).toHaveLength(3);
  await act(async () => reads[2](copy("wc_new")));
  expect([now.sharing, [...now.shared]]).toEqual(["known", ["api"]]);
});
