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

const { useStartWork } = await import("./useStartWork.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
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
});
