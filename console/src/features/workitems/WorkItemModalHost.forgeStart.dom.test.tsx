// Starting a session from a GitLab or Gitea / Forgejo item (#6351): which working copies the panel
// offers, and what the launch dialog is opened with. The panel and its host are real.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<typeof import("../../core/api/client.ts")>()),
  api: vi.fn(async () => ({ sessions: [] })),
}));
const workItemDetail = vi.fn();
vi.mock("./api.ts", async (orig) => ({
  ...(await orig<typeof import("./api.ts")>()),
  workItemDetail: (...a: unknown[]) => workItemDetail(...a),
  workItemList: vi.fn(async () => ({ items: [], queries: [], sessions: [] })),
}));

const { WorkItemModalHost } = await import("./WorkItemModalHost.tsx");
const { useWorkItemModal } = await import("./modal.ts");
const { useReposStore, useLaunchSeed, useLaunchTarget } = await import("../repos/store.ts");
const { useWorkItemStore } = await import("./store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { t } = await import("../../lib/i18n/index.ts");
type WorkItem = import("./read.ts").WorkItem;
type Repo = import("../repos/store.ts").Repo;

const issue: WorkItem = {
  id: "1",
  queryId: "q1",
  provider: "gitlab",
  kind: "issue",
  key: "git.example/g/web#5",
  title: "Login",
  state: "open",
  url: "https://git.example/g/web/-/issues/5",
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "git.example/g/web",
  updatedAt: "",
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
};
const mr: WorkItem = { ...issue, kind: "pr", key: "git.example/g/web!12", url: "https://git.example/g/web/-/merge_requests/12" };
const mrAnswer = { provider: "gitlab", key: mr.key, kind: "pr", title: "Fix", state: "open", url: mr.url, baseBranch: "main", headBranch: "topic" };

const copy = (name: string, base = "https://git.example", over: Partial<Repo> = {}): Repo => ({
  name,
  path: `/home/dev/repos/${name}`,
  branch: "main",
  forge: { kind: "gitlab", base, repo: "g/web" },
  ...over,
});
const own = copy("site");
const sameName = copy("web", "https://other.example");

let root: Root | null = null;
let host: HTMLDivElement;

const open = async (row: WorkItem, repos: Repo[], reference = false) => {
  await act(async () => {
    useReposStore.setState({ repos });
    useWorkItemModal.getState().openDetail(row, { reference });
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <WorkItemModalHost />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
};
const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);
const press = async (label: string) => {
  await act(async () => button(label)!.click());
};
const selects = () => [...document.querySelectorAll<HTMLSelectElement>(".wi-dstart select")];
const values = (el: HTMLSelectElement) => [...el.options].map((o) => o.value);
const launched = () => useLaunchTarget.getState();

beforeEach(() => {
  workItemDetail.mockReset().mockResolvedValue({ ...mrAnswer, key: issue.key, kind: "issue", url: issue.url });
  useWorkspaceStore.setState({ state: "running" });
  useSessionsStore.setState({ sessions: [], refresh: vi.fn(async () => {}) });
  useWorkItemModal.getState().close();
  useLaunchSeed.getState().clear();
  useLaunchTarget.getState().clear();
  useWorkItemStore.getState().reset();
  localStorage.clear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  useReposStore.setState({ repos: [] });
});

describe("starting from a forge's issue", () => {
  it("starts in the working copy of the item's repository, never in one of the same name elsewhere", async () => {
    await open(issue, [sameName, own, { name: "plain" }]);
    expect(values(selects()[0])).toEqual(["site"]);
    // The panel's main button starts, so the tracker's page is linked in the body.
    expect(document.querySelector<HTMLAnchorElement>("a.wi-dlink")?.href).toBe(issue.url);
    await press(t("wi.start"));
    expect(launched().target?.name).toBe("site");
    expect(launched().existingBranch).toBe("");
    const seed = useLaunchSeed.getState();
    expect(seed.prompt).toContain("glab issue view --comments 5");
    expect(seed.workItem).toMatchObject({ provider: "gitlab", key: issue.key, url: issue.url, branch: "feature/issue-5", base: "", kind: "issue" });
  });

  it("offers nothing when no working copy is of that server's repository", async () => {
    await open(issue, [sameName, { name: "plain" }]);
    expect(document.querySelector(".wi-dstart")).toBeNull();
    expect(button(t("wi.start"))).toBeUndefined();
    expect(document.querySelector<HTMLAnchorElement>("a.wi-dopen")?.href).toBe(issue.url);
  });

  it("lets the member pick between two clones", async () => {
    await open(issue, [own, copy("site2")]);
    expect(button(t("wi.start"))!.disabled).toBe(true);
    expect(values(selects()[0])).toEqual(["", "site", "site2"]);
  });

  it("offers auto-run for a forge issue with a matching clone", async () => {
    await open(issue, [own]);
    expect(button(t("memo.addrun_action"))?.disabled).toBe(false);
  });
});

describe("reviewing a forge's merge request", () => {
  it("checks out a source branch of the repository itself", async () => {
    workItemDetail.mockResolvedValue(mrAnswer);
    await open(mr, [own]);
    await press(t("wi.start_review"));
    expect(launched()).toMatchObject({ existingBranch: "topic", inPlace: false });
    expect(useLaunchSeed.getState().workItem?.base).toBe("");
    expect(useLaunchSeed.getState().prompt).toContain(t("wi.prompt_review_branch", { branch: "topic" }));
  });

  // "main" of a fork: the local main is another branch, and a worktree on it is no review.
  it("starts a new branch at the head ref when the source branch is in another repository", async () => {
    const headRef = "refs/merge-requests/12/head";
    workItemDetail.mockResolvedValue({ ...mrAnswer, headBranch: "main", headRef });
    await open(mr, [own, copy("site@main", undefined, { worktree: true, parent: "site", branch: "main" })]);
    expect(document.querySelector(".wi-dstart")?.textContent).toContain(t("wi.start_new_worktree_hint_fork"));
    await press(t("wi.start_review"));
    expect(launched()).toMatchObject({ existingBranch: "", inPlace: false });
    const seed = useLaunchSeed.getState();
    expect(seed.workItem).toMatchObject({ base: headRef, branch: "mr-12" });
    expect(seed.prompt).toContain(t("wi.prompt_review_head", { ref: headRef }));
    expect(seed.prompt).not.toContain(t("wi.prompt_review_branch", { branch: "main" }));
  });

  it("starts a merged one at its head ref too, for its branch is usually gone", async () => {
    workItemDetail.mockResolvedValue({ ...mrAnswer, state: "done", headRef: "refs/merge-requests/12/head" });
    await open({ ...mr, state: "done" }, [own]);
    await press(t("wi.start_review"));
    expect(launched()).toMatchObject({ existingBranch: "", inPlace: false });
    expect(useLaunchSeed.getState().workItem).toMatchObject({ base: "refs/merge-requests/12/head", branch: "mr-12" });
  });

  it("takes no worktree for this review's by its name, even one a session of the item ran in", async () => {
    workItemDetail.mockResolvedValue({ ...mrAnswer, headBranch: "main", headRef: "refs/merge-requests/12/head" });
    const copies = [own, copy("site@mr-12", undefined, { worktree: true, parent: "site", branch: "mr-12" })];
    await open(mr, copies);
    await press(t("wi.start_review"));
    expect(launched()).toMatchObject({ inPlace: false });
    expect(launched().target?.name).toBe("site");
    expect(useLaunchSeed.getState().workItem).toMatchObject({ base: "refs/merge-requests/12/head", branch: "mr-12-2" });

    const ran = { id: "l1", provider: "gitlab", itemKey: mr.key, sessionName: "sold", repo: "site@mr-12", branch: "mr-12", createdAt: "", server: "https://git.example" };
    useWorkItemStore.setState({ payload: { items: [], queries: [], sessions: [ran], fetchedAt: "", running: true } });
    await open(mr, copies);
    await press(t("wi.start_review"));
    expect(launched().target?.name).toBe("site");
    expect(useLaunchSeed.getState().workItem).toMatchObject({ base: "refs/merge-requests/12/head", branch: "mr-12-2" });
  });

  it("does not say a branch is checked out in a copy that is on another", async () => {
    workItemDetail.mockResolvedValue(mrAnswer);
    await open(mr, [own]);
    const where = selects()[1];
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(where, "site");
      where.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await press(t("wi.start_review"));
    expect(launched()).toMatchObject({ existingBranch: "", inPlace: true });
    expect(useLaunchSeed.getState().prompt).not.toContain(t("wi.prompt_review_branch", { branch: "topic" }));
  });

  it.each([
    ["has not come back", () => new Promise(() => {})],
    ["failed", async () => ({ error: { code: "provider_error", message: "x" } })],
    ["answered for another server", async () => ({ ...mrAnswer, url: "https://git.example/new/g/web/-/merge_requests/12" })],
    ["does not say which server answered", async () => ({ ...mrAnswer, url: "" })],
    ["names no source branch", async () => ({ ...mrAnswer, headBranch: "" })],
  ])("starts no new worktree while the read %s", async (_, read) => {
    workItemDetail.mockImplementation(read);
    await open(mr, [own]);
    expect(button(t("wi.start_review"))!.disabled).toBe(true);
    expect(document.querySelector(".wi-dstart")?.textContent).toContain(t("wi.start_new_worktree_hint_unread", { name: "GitLab" }));
    const where = selects()[1];
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(where, "site");
      where.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await press(t("wi.start_review"));
    expect(launched()).toMatchObject({ existingBranch: "", inPlace: true });
  });
});
