// Where a note queued from a file's send dialog lands. A worktree folder is never a bucket
// of its own: the memo is filed under the base repository so a queue set on the base's
// category sees it. A regression is silent — the memo is created, in a bucket nobody set up.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Memo, MemoInput } from "../../types/memo.ts";
import type { Repo } from "../repos/store.ts";

const created: MemoInput[] = [];
vi.mock("./api.ts", () => ({
  memoList: async () => [],
  memoCreate: async (input: MemoInput) => {
    created.push(input);
    return { id: "new", ...input } as unknown as Memo;
  },
}));
vi.mock("../chat/api.ts", () => ({ assistantList: async () => ({ assistants: [] }), chatCreate: vi.fn() }));

const { SendSelectionModal } = await import("./SendSelectionModal.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { useReposStore } = await import("../repos/store.ts");

let root: Root | null = null;
let host: HTMLDivElement;

async function open(filePath: string) {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <SendSelectionModal filePath={filePath} quote="q" startLine={1} endLine={2} onClose={() => {}} />
      </ToastProvider>,
    );
  });
}

async function queue() {
  const btn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => /Add to queue|キュー/.test(b.textContent || ""));
  if (!btn) throw new Error("no queue button: " + document.body.textContent);
  await act(async () => btn.click());
}

beforeEach(() => {
  created.length = 0;
  localStorage.clear();
  useReposStore.setState({ repos: [] });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root?.unmount());
  host.remove();
});

describe("SendSelectionModal filing", () => {
  it("files a note from a worktree's file under the base repository", async () => {
    useReposStore.setState({
      repos: [{ name: "app@one", worktree: true, parent: "app" } as unknown as Repo, { name: "app" } as unknown as Repo],
    });
    await open("repos/app@one/src/a.ts");
    await queue();
    expect(created.map((c) => c.repo)).toEqual(["app"]);
  });

  it("leaves the repository unset for a listed worktree without a parent, even beside an unrelated clone", async () => {
    // the main copy sits outside ~/repos, so the list gives no parent; ~/repos/app is a different clone
    useReposStore.setState({
      repos: [{ name: "app@topic", worktree: true } as unknown as Repo, { name: "app" } as unknown as Repo],
    });
    await open("repos/app@topic/src/a.ts");
    await queue();
    expect(created.map((c) => c.repo)).toEqual([""]);
  });

  it("offers a repository choice for a listed worktree without a parent, and files under the pick", async () => {
    useReposStore.setState({
      repos: [{ name: "app@topic", worktree: true } as unknown as Repo, { name: "app" } as unknown as Repo, { name: "web" } as unknown as Repo],
    });
    await open("repos/app@topic/src/a.ts");
    const sel = document.querySelector<HTMLSelectElement>('select[aria-label*="Repository"], select[aria-label*="リポジトリ"]');
    if (!sel) throw new Error("no repository picker: " + document.body.textContent);
    expect([...sel.options].map((o) => o.value)).toEqual(["", "app", "web"]);
    expect(sel.value).toBe("");
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
      set.call(sel, "web");
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await queue();
    expect(created.map((c) => c.repo)).toEqual(["web"]);
  });

  it("does not file under a pick that left the list once it returns", async () => {
    const rows = [{ name: "app@topic", worktree: true } as unknown as Repo, { name: "app" } as unknown as Repo, { name: "web" } as unknown as Repo];
    useReposStore.setState({ repos: rows });
    await open("repos/app@topic/src/a.ts");
    const sel = document.querySelector<HTMLSelectElement>('select[aria-label*="Repository"], select[aria-label*="リポジトリ"]')!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(sel, "web");
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => useReposStore.setState({ repos: rows.filter((r) => r.name !== "web") }));
    await act(async () => useReposStore.setState({ repos: rows }));
    await queue();
    expect(created.map((c) => c.repo)).toEqual([""]);
  });

  it("shows no repository choice when the working copy names its base", async () => {
    useReposStore.setState({
      repos: [{ name: "app@one", worktree: true, parent: "app" } as unknown as Repo, { name: "app" } as unknown as Repo],
    });
    await open("repos/app@one/src/a.ts");
    expect(document.querySelector('select[aria-label*="Repository"], select[aria-label*="リポジトリ"]')).toBeNull();
  });

  it("falls back to the folder name's base when the repo record is gone", async () => {
    await open("repos/app@one/src/a.ts");
    await queue();
    expect(created.map((c) => c.repo)).toEqual(["app"]);
  });

  it("leaves a base clone and a file outside repos alone", async () => {
    await open("repos/app/src/a.ts");
    await queue();
    await open("notes/a.md");
    await queue();
    expect(created.map((c) => c.repo)).toEqual(["app", ""]);
  });
});
