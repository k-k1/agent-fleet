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
vi.mock("../../lib/launchSeed.ts", () => ({ setLaunchSeed: vi.fn() }));

const { useStartWork } = await import("./useStartWork.ts");
const { t } = await import("../../lib/i18n/index.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { openSessionChat, openSessionTerminal } = await import("../sessions/open.ts");
const { autoAddToActiveWorkingSet } = await import("../../lib/workingSetsStore.ts");
const { writeRepoLast, writeRepoSubdir } = await import("../../lib/repoLast.ts");
const { pushPromptHistory } = await import("../../lib/promptHistory.ts");
const { setLaunchSeed } = await import("../../lib/launchSeed.ts");
const { useReposStore } = await import("./store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useFilesStore } = await import("../files/store.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const refreshRepos = vi.fn();
const refreshSessions = vi.fn();
const bumpFiles = vi.fn();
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
  useTenantStore.setState({ resolved: true }); // booted: a launch waits for the tenant
  apiJSON.mockReset();
  vi.mocked(openSessionChat).mockClear();
  vi.mocked(openSessionTerminal).mockClear();
  vi.mocked(autoAddToActiveWorkingSet).mockClear();
  vi.mocked(writeRepoLast).mockClear();
  vi.mocked(writeRepoSubdir).mockClear();
  vi.mocked(pushPromptHistory).mockClear();
  vi.mocked(setLaunchSeed).mockClear();
  refreshRepos.mockClear();
  refreshSessions.mockClear();
  bumpFiles.mockClear();
  // The hook reads the refreshers when it renders, so they are replaced before the first render.
  useReposStore.setState({ refresh: refreshRepos } as never);
  useSessionsStore.setState({ refresh: refreshSessions } as never);
  useFilesStore.setState({ bump: bumpFiles } as never);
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
    const target = { dir: "/home/dev/repos/some-repo", repo: "some-repo", seedless: true };
    const launch = { ...(opts as object), prompt: "carry on", worktree: true, base: "feature/x", newBranch: "take/x" } as never;
    const switchedDuringCreate = (answer: unknown): Take => {
      let moved = false;
      apiJSON.mockImplementation(async () => {
        moved = true;
        return answer;
      });
      return { offerId: "o", token: "t", sameScope: () => !moved };
    };
    const untouched = () => {
      expect(openSessionChat).not.toHaveBeenCalled();
      expect(openSessionTerminal).not.toHaveBeenCalled();
      expect(autoAddToActiveWorkingSet).not.toHaveBeenCalled();
      expect(writeRepoLast).not.toHaveBeenCalled();
      expect(writeRepoSubdir).not.toHaveBeenCalled();
      expect(pushPromptHistory).not.toHaveBeenCalled();
      expect(setLaunchSeed).not.toHaveBeenCalled();
      expect(refreshRepos).not.toHaveBeenCalled();
      expect(refreshSessions).not.toHaveBeenCalled();
      expect(bumpFiles).not.toHaveBeenCalled();
    };

    it("returns the session but runs none of the success-side effects on the new screen", async () => {
      const r = await start!(target, launch, switchedDuringCreate({ name: "s-there" }));
      expect(r).toMatchObject({ ok: true, name: "s-there" });
      untouched();
    });

    it("does the same for a repo-less launch and a terminal-only kind", async () => {
      const r = await start!({ dir: "", repo: "some-repo", seedless: true }, { ...(launch as object), kind: "shell" } as never, switchedDuringCreate({ name: "s-there" }));
      expect(r).toMatchObject({ ok: true, name: "s-there" });
      untouched();
    });

    it("still runs every one of them when the scope held", async () => {
      apiJSON.mockResolvedValue({ name: "s-here" });
      const take: Take = { offerId: "o", token: "t", sameScope: () => true };
      await start!(target, launch, take);
      expect(autoAddToActiveWorkingSet).not.toHaveBeenCalled(); // a repo launch inherits the repo's set
      expect(writeRepoLast).toHaveBeenCalled();
      expect(pushPromptHistory).toHaveBeenCalledWith("some-repo", "carry on");
      expect(refreshRepos).toHaveBeenCalled();
      expect(refreshSessions).toHaveBeenCalled();
      expect(bumpFiles).toHaveBeenCalled();
      expect(openSessionChat).toHaveBeenCalledWith("s-here");
      await start!({ dir: "", repo: "", seedless: true }, opts, take);
      expect(autoAddToActiveWorkingSet).toHaveBeenCalledWith("sessions", "s-here");
    });

    // A refusal from the tenant the member has left names its worktree, its error text and the
    // lists it would refresh; none of that belongs on the new screen. Only an unknown outcome
    // still has to reach the caller, which keeps the take for the next press.
    it.each([
      ["a launch failure", { error: { code: "worktree_failed", message: "old-scope-detail" } }, { ok: false }],
      ["a worktree conflict", { error: { code: "branch_in_use", worktree: "/old/scope/path" } }, { ok: false }],
      ["a busy space", { error: { code: "space_busy", session: "old-session" } }, { ok: false }],
      ["a gateway error", { error: { code: "http_502", message: "bad gateway" } }, { ok: false, unknown: true }],
      ["an answer that never came", { lost: true }, { ok: false, unknown: true }],
    ])("says nothing about %s once the scope moved", async (_, answer, expected) => {
      const r = await start!(target, launch, switchedDuringCreate(answer));
      expect(r).toEqual(expected);
      await act(async () => undefined);
      expect(document.body.textContent).not.toContain("old-scope-detail");
      untouched();
    });

    it("shows no managed-driver fallback notice for a refusal that came from the tenant it left", async () => {
      const take = switchedDuringCreate({ error: { code: "driver_unsupported", message: "no managed" } });
      const r = await start!(target, { ...(launch as object), driver: "managed" } as never, take);
      expect(r).toEqual({ ok: false });
      await act(async () => undefined);
      expect(apiJSON).toHaveBeenCalledTimes(1);
      expect(document.body.textContent).not.toContain(t("rp.managed_unsupported"));
      untouched();
    });

    it("still reports a refusal while the scope held", async () => {
      apiJSON.mockResolvedValue({ error: { code: "worktree_failed", message: "old-scope-detail" } });
      const take: Take = { offerId: "o", token: "t", sameScope: () => true };
      const r = await start!(target, launch, take);
      expect(r).toEqual({ ok: false, spaceGone: undefined });
      await act(async () => undefined);
      expect(document.body.textContent).toContain("old-scope-detail");
    });
  });
});
