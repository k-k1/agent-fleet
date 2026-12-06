// The open editor's draft belongs to the section, not to the row: a list refresh that brings another
// device's change, or that moves the note to another category (its row remounts under the new header),
// must leave what the member is typing alone. Only the start of an edit reads the stored note.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Memo, MemoCategory, MemoInput } from "../../types/memo.ts";

let servedMemos: Memo[] = [];
let servedCats: MemoCategory[] = [];
const created: MemoInput[] = [];
const memoCreate = vi.fn(async (input: MemoInput) => {
  created.push(input);
  return { id: "new", ...input } as unknown as Memo;
});
const memoCategoryCreate = vi.fn(async (_input: { repo: string; name: string }) => ({ id: "cnew" }) as unknown as MemoCategory);
const memoUpdate = vi.fn(async (_id: string, _patch: unknown) => ({}));

vi.mock("./api.ts", () => ({
  memoList: async () => servedMemos,
  memoCategoryList: async () => servedCats,
  memoCreate: (input: MemoInput) => memoCreate(input),
  memoUpdate: (id: string, patch: unknown) => memoUpdate(id, patch),
  memoDelete: async () => ({ ok: true }),
  memoCategoryCreate: (input: { repo: string; name: string }) => memoCategoryCreate(input),
  memoCategoryUpdate: async () => ({}),
  memoCategoryDelete: async () => ({ ok: true }),
  memoPasteImage: async () => ({ status: 500 }),
  memoImageGC: async () => ({}),
  memoQueueList: async () => ({ tenantEnabled: false, queues: [] }),
  memoRelease: async () => ({}),
  memoQueuePut: async () => ({}),
  memoQueueDelete: async () => ({ ok: true }),
  memoQueueFire: async () => ({}),
  memoQueueDeliveries: async () => [],
}));
// The PWA share stash reads CacheStorage, which jsdom does not have.
vi.mock("./share.ts", () => ({ consumeShare: async () => null, registerShareSW: () => {} }));

const { MemoQueueSection } = await import("./MemoQueueSection.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useMemoStore } = await import("./store.ts");

let root: Root | null = null;
let host: HTMLDivElement;

function must<T>(el: T | undefined | null, what: string): T {
  if (!el) throw new Error(`not in the DOM: ${what}`);
  return el;
}

const aMemo = (over: Partial<Memo>): Memo => ({
  id: "m1",
  repo: "",
  category: "",
  kind: "text",
  body: "note",
  refPath: "",
  position: 0,
  createdAt: "2026-09-09T00:00:00Z",
  sentAt: "",
  ...over,
});
const aCat = (over: Partial<MemoCategory>): MemoCategory => ({
  id: "c1",
  repo: "",
  name: "cat",
  position: 0,
  createdAt: "2026-09-09T00:00:00Z",
  ...over,
});

// The rendered group whose header name matches — the block the composer must move into.
const groupFor = (name: string) =>
  must(
    [...document.querySelectorAll<HTMLElement>(".memo-cat")].find(
      (el) => el.querySelector(".memo-cat-name")?.textContent === name,
    ),
    `category group "${name}"`,
  );

async function render(): Promise<void> {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <MemoQueueSection />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await settle();
}

async function settle(): Promise<void> {
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}

async function click(el: Element): Promise<void> {
  await act(async () => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  });
  await settle();
}

beforeEach(() => {
  localStorage.clear();
  created.length = 0;
  memoCreate.mockClear();
  memoCategoryCreate.mockClear();
  memoUpdate.mockClear();
  servedMemos = [];
  servedCats = [];
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  vi.useRealTimers();
});


const row = () => must(document.querySelector<HTMLElement>(".memo-row.editing"), "the open editor");
const area = () => must(row().querySelector<HTMLTextAreaElement>(".memo-edit-text"), "edit text area");
const catField = () => must(row().querySelector<HTMLInputElement>(".memo-edit-cat"), "edit category field");

async function typeInto(el: HTMLTextAreaElement | HTMLInputElement, text: string): Promise<void> {
  await act(async () => {
    const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, text);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

// What the Control Plane serves after the refresh, then one tick of the store that makes the section re-read.
async function refreshWith(memos: Memo[]): Promise<void> {
  servedMemos = memos;
  await act(async () => useMemoStore.getState().bump());
  await settle();
}

// The first click expands a row, the next one edits it.
async function openEditor(text: string): Promise<void> {
  for (let i = 0; i < 2 && !document.querySelector(".memo-row.editing"); i++) {
    const body = [...document.querySelectorAll<HTMLElement>(".memo-body")].find((b) => b.textContent?.includes(text));
    await click(must(body, `row "${text}"`));
  }
  await act(async () => void (await new Promise((r) => requestAnimationFrame(() => r(null)))));
}

describe("the editor's draft across a list refresh", () => {
  it("keeps the typed text when the refresh brings another body for the note", async () => {
    servedMemos = [aMemo({ id: "m1", body: "stored" })];
    await render();
    await openEditor("stored");
    await typeInto(area(), "my draft");

    await refreshWith([aMemo({ id: "m1", body: "changed on another device" })]);

    expect(area().value).toBe("my draft");
    expect(row()).toBeTruthy();
  });

  it("keeps the draft when the note moves to another category and its row remounts", async () => {
    servedCats = [aCat({ id: "c1", name: "alpha", position: 0 }), aCat({ id: "c2", name: "beta", position: 1 })];
    servedMemos = [aMemo({ id: "m1", category: "alpha", body: "stored" })];
    await render();
    await openEditor("stored");
    await typeInto(area(), "my draft");
    await typeInto(catField(), "alpha-edited");
    const before = row();

    await refreshWith([aMemo({ id: "m1", category: "beta", body: "stored" })]);

    // The row did remount (another group's list), and still holds the draft.
    expect(row()).not.toBe(before);
    expect(groupFor("beta").contains(row())).toBe(true);
    expect(area().value).toBe("my draft");
    expect(catField().value).toBe("alpha-edited");
  });

  it("saves the draft after a refresh, not the stored body", async () => {
    servedMemos = [aMemo({ id: "m1", body: "stored" })];
    await render();
    await openEditor("stored");
    await typeInto(area(), "my draft");
    await refreshWith([aMemo({ id: "m1", body: "changed on another device" })]);

    const save = [...row().querySelectorAll<HTMLButtonElement>("button")].find((b) => b.classList.contains("ui-btn-primary"));
    await click(must(save, "save button"));

    expect(memoUpdate).toHaveBeenCalledTimes(1);
    expect(memoUpdate.mock.calls[0]![1]).toMatchObject({ body: "my draft", category: "" });
  });

  it("starts a new edit from the stored note, not from the draft of an earlier one", async () => {
    servedMemos = [aMemo({ id: "m1", body: "stored" })];
    await render();
    await openEditor("stored");
    await typeInto(area(), "abandoned");
    await click(must([...row().querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "キャンセル" || b.textContent === "Cancel"), "cancel"));
    expect(document.querySelector(".memo-row.editing")).toBe(null);

    await openEditor("stored");
    expect(area().value).toBe("stored");
  });
});
