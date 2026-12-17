// The send dialog in the memo panel when the whole selection leaves the list after a send whose
// answer was lost: the dialog stays up, because its note is the only place that says the memo may
// already have reached the session (#5024). With nothing left to send it only offers to close.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Memo, MemoCategory } from "../../types/memo.ts";

let servedMemos: Memo[] = [];
const memoFlush = vi.fn(async (_s: string, _ids: string[], _text: string, _keep?: boolean): Promise<unknown> => ({}));

vi.mock("./api.ts", () => ({
  memoList: async () => servedMemos,
  memoCategoryList: async () => [{ id: "c1", repo: "", name: "work", position: 0, createdAt: "2026-09-09T00:00:00Z" } as MemoCategory],
  memoCreate: async () => ({}),
  memoUpdate: async () => ({}),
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
  memoFlush: (s: string, ids: string[], text: string, keep?: boolean) => memoFlush(s, ids, text, keep),
}));
vi.mock("./share.ts", () => ({ consumeShare: async () => null, registerShareSW: () => {} }));
vi.mock("../chat/api.ts", () => ({ assistantList: async () => ({ assistants: [] }), chatCreate: vi.fn() }));

const { MemoQueueSection } = await import("./MemoQueueSection.tsx");
const { useMemoStore } = await import("./store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");

let root: Root | null = null;
let host: HTMLDivElement;

const aMemo = (over: Partial<Memo>): Memo => ({
  id: "m1", repo: "", category: "work", kind: "text", body: "note", refPath: "", position: 0,
  createdAt: "2026-09-09T00:00:00Z", sentAt: "", ...over,
});

async function settle(): Promise<void> {
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}
async function click(el: Element): Promise<void> {
  await act(async () => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  });
  await settle();
}
const q = <T extends Element>(sel: string): T => {
  const el = document.querySelector<T>(sel);
  if (!el) throw new Error(`not in the DOM: ${sel}`);
  return el;
};
const foot = () => [...document.querySelectorAll<HTMLButtonElement>(".memo-send-modal footer button")];

beforeEach(() => {
  localStorage.clear();
  memoFlush.mockReset();
  servedMemos = [aMemo({ id: "a", body: "one" }), aMemo({ id: "b", body: "two", position: 1 })];
  useSessionsStore.setState({ sessions: [{ name: "s1", kind: "claude", alive: true, state: "idle" } as never] });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

async function openSend(): Promise<void> {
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
  await click(q(".memo-cat-check"));
  await click(q(".memo-selbar .ui-btn-primary"));
}
const reload = async (memos: Memo[]) => {
  servedMemos = memos;
  await act(async () => useMemoStore.getState().bump());
  await settle();
};

describe("send dialog when the whole selection left the list", () => {
  it("stays up after a lost answer, says nothing is left to send, and closes on request", async () => {
    memoFlush.mockImplementation(async () => ({ error: { code: "flush_failed", status: 502 } }));
    await openSend();
    await click(foot().at(-1)!);
    expect(document.querySelector(".memo-send-modal")).not.toBeNull();
    // Both memos are deleted in another tab.
    await reload([]);
    expect(document.querySelector(".memo-send-modal")).not.toBeNull();
    expect(document.querySelector(".memo-send-modal")!.textContent).toMatch(/nothing is left to send|送るものが残っていません/);
    const [close, send] = [foot()[0], foot().at(-1)!];
    expect(send.disabled).toBe(true);
    expect(close.textContent).toMatch(/^(Close|閉じる)$/);
    memoFlush.mockClear();
    await click(close);
    expect(document.querySelector(".memo-send-modal")).toBeNull();
    expect(memoFlush).not.toHaveBeenCalled();
  });

  it("still goes away with the selection when nothing is unknown", async () => {
    memoFlush.mockImplementation(async () => ({ error: { code: "not_running", status: 409 } }));
    await openSend();
    await click(foot().at(-1)!);
    expect(document.querySelector(".memo-send-modal")).not.toBeNull();
    await reload([]);
    expect(document.querySelector(".memo-send-modal")).toBeNull();
  });

  it("stays up when the list empties while the send is still in flight, then holds the lost answer", async () => {
    let answer!: (r: unknown) => void;
    memoFlush.mockImplementation((() => new Promise((r) => (answer = r))) as never);
    await openSend();
    await act(async () => void foot().at(-1)!.click());
    await reload([]);
    expect(document.querySelector(".memo-send-modal")).not.toBeNull();
    await act(async () => answer({ error: { code: "flush_failed", status: 502 } }));
    await settle();
    expect(document.querySelector(".memo-send-modal")).not.toBeNull();
    expect(document.querySelector(".memo-send-modal")!.textContent).toMatch(/nothing is left to send|送るものが残っていません/);
    expect(foot().at(-1)!.disabled).toBe(true);
    await click(foot()[0]);
    expect(document.querySelector(".memo-send-modal")).toBeNull();
  });
});
