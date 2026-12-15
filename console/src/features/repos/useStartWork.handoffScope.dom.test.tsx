// A launch from another member's handoff offer is bound to the tenant and account its take was
// made under (#5254). The API client stamps each request with the tenant active when it is SENT,
// so useStartWork itself refuses to send a create once the take says its scope is gone, whoever
// called it and however many awaits sit between the take and this point.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const apiJSON = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => {
  const real = (await orig()) as Record<string, unknown>;
  return { ...real, apiJSON: (...a: unknown[]) => apiJSON(...a) };
});
vi.mock("../sessions/open.ts", () => ({ openSessionChat: vi.fn(), openSessionTerminal: vi.fn() }));
vi.mock("../../lib/workingSetsStore.ts", () => ({ autoAddToActiveWorkingSet: vi.fn() }));
vi.mock("../../lib/repoLast.ts", () => ({ writeRepoLast: vi.fn(), writeRepoSubdir: vi.fn() }));
vi.mock("../../lib/promptHistory.ts", () => ({ pushPromptHistory: vi.fn() }));

const { useStartWork } = await import("./useStartWork.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { openSessionChat, openSessionTerminal } = await import("../sessions/open.ts");
const { autoAddToActiveWorkingSet } = await import("../../lib/workingSetsStore.ts");
const { writeRepoLast, writeRepoSubdir } = await import("../../lib/repoLast.ts");
type Take = NonNullable<Parameters<ReturnType<typeof useStartWork>>[2]>;

let root: Root | null = null;
let host: HTMLDivElement;
let start: ReturnType<typeof useStartWork> | null = null;
function Probe() {
  start = useStartWork();
  return null;
}
const opts = { kind: "claude", driver: "", model: "", effort: "", startMode: "normal", prompt: "", title: "", images: [], subdir: "", base: "", newBranch: "", worktree: false } as never;

beforeEach(async () => {
  apiJSON.mockReset();
  vi.mocked(openSessionChat).mockClear();
  vi.mocked(openSessionTerminal).mockClear();
  vi.mocked(autoAddToActiveWorkingSet).mockClear();
  vi.mocked(writeRepoLast).mockClear();
  vi.mocked(writeRepoSubdir).mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <Probe />
      </ToastProvider>,
    );
  });
});
afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
});

describe("useStartWork with a handoff take", () => {
  it("sends no create when the take's scope is gone", async () => {
    const take: Take = { offerId: "o", token: "t", sameScope: () => false };
    const r = await start!({ dir: "", repo: "", seedless: true }, opts, take);
    expect(r).toEqual({ ok: false });
    expect(apiJSON).not.toHaveBeenCalled();
  });

  it("creates when the scope is still the take's", async () => {
    apiJSON.mockResolvedValue({ name: "s1" });
    const take: Take = { offerId: "o", token: "t", sameScope: () => true };
    const r = await start!({ dir: "", repo: "", seedless: true }, opts, take);
    expect(r).toMatchObject({ ok: true, name: "s1" });
    expect(apiJSON).toHaveBeenCalledTimes(1);
  });

  it("sends no second create when the scope is gone after the driver fallback renewed the take", async () => {
    apiJSON.mockResolvedValue({ error: { code: "driver_unsupported", message: "no managed" } });
    const renewed: Take = { offerId: "o", token: "t2", sameScope: () => false };
    const take: Take = { offerId: "o", token: "t1", sameScope: () => true, renew: async () => renewed };
    const r = await start!({ dir: "", repo: "", seedless: true }, { ...(opts as object), driver: "managed" } as never, take);
    expect(r).toEqual({ ok: false });
    expect(apiJSON).toHaveBeenCalledTimes(1);
  });

  // A create that finishes after a switch still made its session in the tenant it began in, so
  // the name is returned for the accept; what acts on the screen now belongs to the other tenant.
  describe("when the scope switches while the create is out", () => {
    const switchedDuringCreate = (): Take => {
      let moved = false;
      apiJSON.mockImplementation(async () => {
        moved = true;
        return { name: "s-there" };
      });
      return { offerId: "o", token: "t", sameScope: () => !moved };
    };
    const untouched = () => {
      expect(openSessionChat).not.toHaveBeenCalled();
      expect(openSessionTerminal).not.toHaveBeenCalled();
      expect(autoAddToActiveWorkingSet).not.toHaveBeenCalled();
      expect(writeRepoLast).not.toHaveBeenCalled();
      expect(writeRepoSubdir).not.toHaveBeenCalled();
    };

    it("returns the session but opens no pane and touches no working set or last-used memory", async () => {
      const r = await start!({ dir: "", repo: "some-repo", seedless: true }, opts, switchedDuringCreate());
      expect(r).toMatchObject({ ok: true, name: "s-there" });
      untouched();
    });

    it("does the same for a terminal-only agent kind", async () => {
      const r = await start!({ dir: "", repo: "some-repo", seedless: true }, { ...(opts as object), kind: "shell" } as never, switchedDuringCreate());
      expect(r).toMatchObject({ ok: true, name: "s-there" });
      untouched();
    });

    it("still runs them when the scope held", async () => {
      apiJSON.mockResolvedValue({ name: "s-here" });
      const take: Take = { offerId: "o", token: "t", sameScope: () => true };
      await start!({ dir: "", repo: "some-repo", seedless: true }, opts, take);
      expect(autoAddToActiveWorkingSet).toHaveBeenCalledWith("sessions", "s-here");
      expect(writeRepoLast).toHaveBeenCalled();
      expect(openSessionChat).toHaveBeenCalledWith("s-here");
    });
  });
});
