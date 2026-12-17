// The open editor's draft belongs to the section, not to the row: a list refresh that brings another
// device's change, or that moves the note to another category (its row remounts under the new header),
// must leave what the member is typing alone. Only the start of an edit reads the stored note.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Memo, MemoCategory } from "../../types/memo.ts";

let servedMemos: Memo[] = [];
let servedCats: MemoCategory[] = [];
const memoUpdate = vi.fn(async (_id: string, _patch: unknown) => ({}));

vi.mock("./api.ts", () => ({
  memoList: async () => servedMemos,
  memoCategoryList: async () => servedCats,
  memoCreate: async () => ({}),
  memoUpdate: (id: string, patch: unknown) => memoUpdate(id, patch),
  memoDelete: async () => ({ ok: true }),
  memoCategoryCreate: async () => ({}),
  memoCategoryUpdate: async () => ({}),
  memoCategoryDelete: async () => ({ ok: true }),
  memoPasteImage: async () => ({ status: 500 }),
  memoImageGC: async () => ({}),
  memoImageGCClock: async () => 1,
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

// The rendered group whose header name matches.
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

// A save the test settles by hand, to hold the request out while the list refreshes under the editor.
function holdNextSave(): { settle: (answer: object) => void } {
  let settle!: (answer: object) => void;
  memoUpdate.mockImplementationOnce(() => new Promise((r) => (settle = r)) as Promise<object>);
  return { settle: (a: object) => settle(a) };
}
const saveBtn = () => must([...row().querySelectorAll<HTMLButtonElement>("button")].find((b) => b.classList.contains("ui-btn-primary")), "save button");
const lock = () => must(row().querySelector<HTMLFieldSetElement>("fieldset.memo-edit-lock"), "edit lock");

describe("a save out while the note moves to another category", () => {
  const moved = (over: Partial<Memo> = {}) => [aMemo({ id: "m1", category: "beta", body: "stored", ...over })];
  const setup = async () => {
    servedCats = [aCat({ id: "c1", name: "alpha", position: 0 }), aCat({ id: "c2", name: "beta", position: 1 })];
    servedMemos = [aMemo({ id: "m1", category: "alpha", body: "stored" })];
    await render();
    await openEditor("stored");
    await typeInto(area(), "my draft");
  };

  it("keeps the editor locked on the remounted row and closes it when the save goes through", async () => {
    await setup();
    const save = holdNextSave();
    await click(saveBtn());
    expect(lock().disabled).toBe(true);
    const before = row();

    await refreshWith(moved());

    expect(row()).not.toBe(before);
    expect(lock().disabled).toBe(true);
    expect(area().value).toBe("my draft");

    await act(async () => save.settle({}));
    await settle();
    expect(document.querySelector(".memo-row.editing")).toBe(null);
  });

  it("shows the refusal on the remounted row, unlocked and with the draft", async () => {
    await setup();
    const save = holdNextSave();
    await click(saveBtn());
    await refreshWith(moved());

    await act(async () => save.settle({ error: { code: "memo_locked" } }));
    await settle();

    expect(lock().disabled).toBe(false);
    expect(row().querySelector('[role="alert"]')).not.toBeNull();
    expect(area().value).toBe("my draft");
  });

  it("does not close the editor of another note when the save of the first one finishes late", async () => {
    servedMemos = [aMemo({ id: "m1", category: "", body: "first" }), aMemo({ id: "m2", category: "", body: "second", position: 1 })];
    await render();
    await openEditor("first");
    const save = holdNextSave();
    await click(saveBtn());
    // The editor of m1 is locked; the member opens m2 from its row meanwhile.
    const second = [...document.querySelectorAll<HTMLElement>(".memo-body")].find((b) => b.textContent?.includes("second"))!;
    await click(second);
    await click(second);
    expect(row().textContent).toContain("second");
    await typeInto(area(), "second draft");

    await act(async () => save.settle({}));
    await settle();

    expect(area().value).toBe("second draft");
  });
});

describe("a save that outlives its edit", () => {
  it("does not stop the next edit of the same note from saving", async () => {
    servedMemos = [aMemo({ id: "m1", body: "first" }), aMemo({ id: "m2", body: "second", position: 1 })];
    await render();
    await openEditor("first");
    const held = holdNextSave();
    await click(saveBtn());
    expect(memoUpdate).toHaveBeenCalledTimes(1);

    // Away to the other note and back, while the first request is still out.
    const bodyOf = (text: string) => [...document.querySelectorAll<HTMLElement>(".memo-body")].find((b) => b.textContent?.includes(text))!;
    for (const text of ["second", "first"]) {
      for (let i = 0; i < 3 && !row().textContent?.includes(text); i++) await click(bodyOf(text));
      expect(row().textContent).toContain(text);
    }
    await typeInto(area(), "first again");
    await click(saveBtn());

    expect(memoUpdate).toHaveBeenCalledTimes(2);
    expect(memoUpdate.mock.calls[1]![1]).toMatchObject({ body: "first again" });
    held.settle({});
  });
});

describe("starting an edit", () => {
  it("builds the draft from the note the context menu was opened for, as the list now stands", async () => {
    servedMemos = [aMemo({ id: "m1", body: "stored" })];
    await render();
    await click(must(document.querySelector<HTMLElement>(".memo-menu-btn"), "row menu button"));
    await refreshWith([aMemo({ id: "m1", body: "changed on another device" })]);
    const edit = [...document.querySelectorAll<HTMLElement>(".ui-menu-item")].find((b) => /編集|Edit/.test(b.textContent ?? ""));
    await click(must(edit, "edit item of the menu"));

    expect(area().value).toBe("changed on another device");
  });

  it("starts the edit of another note from that note, not from the draft of the open one", async () => {
    servedMemos = [aMemo({ id: "m1", body: "first" }), aMemo({ id: "m2", body: "second", position: 1 })];
    await render();
    await openEditor("first");
    await typeInto(area(), "first draft");

    const second = [...document.querySelectorAll<HTMLElement>(".memo-body")].find((b) => b.textContent?.includes("second"))!;
    await click(second);
    await click(second);

    expect(document.querySelectorAll(".memo-row.editing").length).toBe(1);
    expect(area().value).toBe("second");
  });
});

describe("a reference the member removed in the open editor", () => {
  it("stays marked for removal across a refresh that moves the note, and is sent with the save", async () => {
    servedCats = [aCat({ id: "c1", name: "alpha", position: 0 }), aCat({ id: "c2", name: "beta", position: 1 })];
    const reference = { provider: "github", key: "acme/app#12", url: "https://github.com/acme/app/issues/12" };
    servedMemos = [aMemo({ id: "m1", category: "alpha", body: "stored", reference })];
    await render();
    await openEditor("stored");
    const remove = must([...row().querySelectorAll<HTMLButtonElement>(".memo-edit-ref button")].at(-1), "remove reference button");
    await click(remove);
    expect(row().querySelector(".memo-ref-removing")).not.toBeNull();

    await refreshWith([aMemo({ id: "m1", category: "beta", body: "stored", reference })]);

    expect(row().querySelector(".memo-ref-removing")).not.toBeNull();
    await click(saveBtn());
    expect(memoUpdate.mock.calls[0]![1]).toMatchObject({ reference: {}, category: "alpha" });
  });
});
