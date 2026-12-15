// The detail modal's "Add to auto-run" action (ADR 0061 decision 20: actions live in the detail,
// not on the rows): it opens the picker for THIS item, on the repository a launch would default to.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("./api.ts", async (orig) => ({ ...(await orig<typeof import("./api.ts")>()), workItemDetail: async () => ({}) }));
const memoCreate = vi.fn(async (_i: unknown): Promise<Record<string, unknown>> => ({ id: "n" }));
vi.mock("../memo/api.ts", () => ({
  memoCategoryList: async () => [{ id: "c1", repo: "app", name: "runs", position: 0, createdAt: "", queue: true }],
  memoList: async () => [],
  memoQueueList: async () => ({ tenantEnabled: true, queues: [] }),
  memoCreate: (i: unknown) => memoCreate(i),
}));

const { WorkItemDetailModal } = await import("./WorkItemDetailModal.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { t } = await import("../../lib/i18n/index.ts");
type WorkItem = import("./read.ts").WorkItem;

let root: Root | null = null;
let host: HTMLDivElement;
type Repo = import("../repos/store.ts").Repo;
const item: WorkItem = {
  id: "1",
  queryId: "q1",
  provider: "github",
  kind: "issue",
  key: "acme/app#12",
  title: "Crash",
  state: "open",
  url: "https://github.com/acme/app/issues/12",
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "acme/app",
  updatedAt: "2026-11-01T00:00:00Z",
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
};
const settle = async () => {
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
};
async function draw(workItem: WorkItem, repos: Partial<Repo>[], defaultRepo: string) {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <WorkItemDetailModal
          item={workItem}
          repos={repos as Repo[]}
          defaultRepo={defaultRepo}
          started={[]}
          onClose={() => {}}
          onPick={() => {}}
          onStartHub={() => {}}
          sessionRef={() => ({ state: "live", title: "" })}
          onOpenSession={() => {}}
          onReport={() => {}}
        />
      </ToastProvider>,
    );
  });
  await settle();
}
const addAction = () =>
  [...document.querySelectorAll<HTMLButtonElement>(".ui-modal-foot button")].find((b) => b.textContent === t("memo.addrun_action"));

beforeEach(() => {
  localStorage.clear();
  memoCreate.mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  document.body.querySelectorAll(".ui-confirm-backdrop, .ui-modal-backdrop").forEach((e) => e.remove());
});

describe("Add to auto-run in the detail", () => {
  it("opens the picker for the item, on the parent of the worktree a launch would default to, and files a pointer", async () => {
    await draw(item, [{ name: "app" }, { name: "app@feat", worktree: true, parent: "app" }], "app@feat");
    const action = addAction()!;
    expect(action).toBeDefined();
    expect(document.querySelector(".confirm")).toBeNull();
    await act(async () => action.click());
    await settle();
    const dlg = document.querySelector(".confirm")!;
    expect(dlg.textContent).toContain(t("memo.addrun_title"));
    expect(dlg.textContent).toContain("acme/app#12");
    const repoSel = dlg.querySelector("select") as HTMLSelectElement;
    expect(repoSel.value).toBe("app");
    const catSel = dlg.querySelectorAll("select")[1] as HTMLSelectElement;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(catSel, "c1");
      catSel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => dlg.querySelector<HTMLButtonElement>("button[data-autofocus]")!.click());
    await settle();
    expect(memoCreate).toHaveBeenCalledWith({
      kind: "text",
      repo: "app",
      category: "runs",
      body: "",
      reference: { provider: "github", key: "acme/app#12", url: item.url },
    });
  });

  it.each([
    { provider: "gitlab", key: "git.example/acme/app!12", path: "acme/app/-/merge_requests/12" },
    { provider: "gitea", key: "git.example/acme/app#12", path: "acme/app/pulls/12" },
  ])("offers only clones of the $provider item's repository on its own server", async ({ provider, key, path }) => {
    const base = "https://git.example/team-a";
    const workItem = { ...item, provider, kind: "pr", key, url: base + "/" + path };
    const wrong = { name: "other", forge: { kind: provider, base: "https://git.example/team-b", repo: "acme/app" } };
    await draw(workItem, [wrong], "other");
    expect(addAction()).toBeUndefined();

    const right = { name: "app", forge: { kind: provider, base, repo: "acme/app" } };
    await draw(workItem, [wrong, right], "app");
    expect(addAction()).toBeDefined();
    await act(async () => addAction()!.click());
    await settle();
    const dlg = document.querySelector(".confirm")!;
    const [repoSel, categorySel] = dlg.querySelectorAll("select");
    expect([...repoSel.options].map((o) => o.value)).toEqual(["app"]);
    await act(async () => {
      categorySel.value = "c1";
      categorySel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => dlg.querySelector<HTMLButtonElement>("button[data-autofocus]")!.click());
    expect(memoCreate).toHaveBeenCalledWith({
      kind: "text", repo: "app", category: "runs", body: "",
      reference: { provider, key, url: workItem.url },
    });
  });
});
