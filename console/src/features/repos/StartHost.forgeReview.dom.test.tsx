// What a launch seeded by a GitLab or Gitea / Forgejo item sends (#6351): the review's branch is asked
// of origin, a review of another repository's branch keeps its own base and name, and the create and
// the ledger both carry the item's page. Only LaunchModal and fetch are stand-ins.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { LaunchOpts } from "./LaunchModal.tsx";

vi.mock("../sessions/open.ts", () => ({ openSessionChat: vi.fn(), openSessionTerminal: vi.fn() }));
vi.mock("./useRepoRail.ts", () => ({ useRepoRailContext: () => ({ access: { kinds: { get: (k: string) => ({ kind: k }), has: () => true }, noRoute: false, allOff: false, refresh: () => {} }, launchKinds: ["claude"], connsSettling: false }) }));
vi.mock("./StartModal.tsx", () => ({ StartModal: () => null }));
interface DialogProps {
  onLaunch: (o: LaunchOpts) => Promise<{ ok: boolean }>;
  initialBase?: string;
  initialNewBranch?: string;
  initialExistingBranch?: string;
  workItem?: unknown;
}
let dialog: DialogProps;
vi.mock("./LaunchModal.tsx", () => ({
  LaunchModal: (p: DialogProps) => {
    dialog = p;
    return null;
  },
}));

const { StartHost } = await import("./StartHost.tsx");
const { useLaunchSeed, useLaunchTarget } = await import("./store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { useTenantStore } = await import("../../core/store/tenant.ts");

let root: Root | null = null;
let host: HTMLDivElement;
const fetchMock = vi.fn();
const posted = (path: string) =>
  fetchMock.mock.calls.filter(([url, init]) => init?.method === "POST" && new URL(String(url), "http://c.test/").pathname.endsWith(path)).map(([, init]) => JSON.parse(String(init.body)));

const item = { provider: "gitlab", key: "git.example/g/web!12", branch: "feature/mr-12", title: "Fix", type: "", labels: [], kind: "pull_request" as const, url: "https://git.example/g/web/-/merge_requests/12", base: "" };

const start = async (workItem: typeof item | (Omit<typeof item, "provider"> & { provider: string }), existing: string, opts: Partial<LaunchOpts>) => {
  await act(async () => {
    useLaunchSeed.getState().set("review", "!12", "", "", "", workItem);
    useLaunchTarget.getState().open({ name: "site", path: "/home/dev/repos/site", branch: "main" }, existing);
  });
  const props = dialog;
  await act(async () => {
    await props.onLaunch({ kind: "claude", driver: "", model: "", effort: "", startMode: "normal", prompt: "review", title: "", images: [], subdir: "", base: "", newBranch: "", worktree: true, ...opts });
  });
  return props;
};

beforeEach(async () => {
  useTenantStore.setState({ resolved: true }); // booted: a launch waits for the tenant
  fetchMock.mockReset().mockImplementation(async (url: string, init?: RequestInit) => {
    const create = init?.method === "POST" && new URL(url, "http://c.test/").pathname.endsWith("/api/sessions");
    return new Response(JSON.stringify(create ? { name: "reviewer" } : {}), { status: create ? 201 : 200, headers: { "Content-Type": "application/json" } });
  });
  vi.stubGlobal("fetch", fetchMock);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <StartHost />
      </ToastProvider>,
    );
  });
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  root = null;
  useLaunchSeed.getState().clear();
  useLaunchTarget.getState().clear();
  vi.unstubAllGlobals();
});

describe("a launch from a forge's merge request", () => {
  it("asks origin for the source branch, and records the item's page", async () => {
    await start(item, "topic", { base: "topic", useExisting: true });
    expect(posted("/api/sessions")).toEqual([
      expect.objectContaining({ branch: "topic", use_existing: true, branch_from_origin: true, work_item: expect.objectContaining({ key: item.key, url: item.url }) }),
    ]);
    expect(posted("/api/work-item-sessions")).toEqual([expect.objectContaining({ itemKey: item.key, sessionName: "reviewer", itemUrl: item.url })]);
  });

  it("asks any remote for a branch picked in the dialog instead, or for another provider's", async () => {
    await start(item, "topic", { base: "other", useExisting: true });
    await start({ ...item, provider: "github", key: "g/web#12", url: "" }, "topic", { base: "topic", useExisting: true });
    const bodies = posted("/api/sessions");
    expect(bodies).toHaveLength(2);
    for (const b of bodies) {
      expect(b.use_existing).toBe(true);
      expect(b).not.toHaveProperty("branch_from_origin");
    }
    expect(bodies[1].work_item).not.toHaveProperty("url");
  });

  it("opens on the review's own base and name, which the naming rules must not replace", async () => {
    const base = "refs/merge-requests/12/head";
    const props = await start({ ...item, base, branch: "mr-12" }, "", { base, newBranch: "mr-12" });
    expect(props).toMatchObject({ initialBase: base, initialNewBranch: "mr-12" });
    expect(props.workItem).toBeUndefined();
    expect(posted("/api/sessions")).toEqual([expect.objectContaining({ branch: base, new_branch: "mr-12", branch_from_origin: true, work_item: expect.objectContaining({ key: item.key }) })]);
    // Another base picked in the dialog is an ordinary one.
    await start({ ...item, base, branch: "mr-12" }, "", { base: "main", newBranch: "mr-12" });
    expect(posted("/api/sessions")[1]).not.toHaveProperty("branch_from_origin");
    // Any other work-item launch is still named by the rules.
    expect((await start(item, "", {})).workItem).toMatchObject({ key: item.key });
  });
});
