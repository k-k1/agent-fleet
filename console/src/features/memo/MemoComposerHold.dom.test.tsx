// The composer's wiring to the holds (#5013): its uploads ask to be stored held, adding the memo
// releases them only once the memo exists, and an upload that outlives the composer is released.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

type Upload = { status: number; path?: string; name?: string };
const uploaded: Upload = { status: 201, path: "/x/paste-1.png", name: "paste-1.png" };
const memoPasteImage = vi.fn(async (_f: File, _o?: { hold?: boolean; tenant?: string }): Promise<Upload> => uploaded);
const memoImageHold = vi.fn(async (_names: string[], _tenant: string, _release?: boolean) => ({ ok: true }));
const memoCreate = vi.fn(async (_in: unknown): Promise<object> => ({ id: "m1" }));

vi.mock("./api.ts", () => ({
  memoList: async () => [],
  memoCategoryList: async () => [],
  memoCreate: (i: unknown) => memoCreate(i),
  memoPasteImage: (f: File, o?: { hold?: boolean }) => memoPasteImage(f, o),
  memoImageHold: (n: string[], t: string, r?: boolean) => memoImageHold(n, t, r),
  memoImageGC: async () => ({}),
  memoImageGCClock: async () => 1,
  memoImageURL: (n: string) => n,
  memoQueueList: async () => ({ tenantEnabled: false, queues: [] }),
}));
vi.mock("./share.ts", () => ({ consumeShare: async () => null, registerShareSW: () => {} }));
vi.mock("./MemoImageThumb.tsx", () => ({ MemoImageThumb: () => null }));

const { MemoQueueSection } = await import("./MemoQueueSection.tsx");
const { useMemoStore } = await import("./store.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");

let root: Root;
let host: HTMLDivElement;

async function settle(): Promise<void> {
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}
const releases = () => memoImageHold.mock.calls.filter((c) => c[2]).map((c) => c[0]);

async function pasteImage(): Promise<void> {
  const input = host.querySelector<HTMLInputElement>('input[type="file"]')!;
  Object.defineProperty(input, "files", { configurable: true, value: [new File(["x"], "a.png", { type: "image/png" })] });
  await act(async () => void input.dispatchEvent(new Event("change", { bubbles: true })));
  await settle();
}

beforeEach(async () => {
  // A deployment without tenant slugs: resolved, and the slug stays "".
  useTenantStore.setState({ tenant: "", resolved: true });
  localStorage.clear();
  memoPasteImage.mockClear();
  memoImageHold.mockClear();
  memoCreate.mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root.render(
      <ToastProvider>
        <ConfirmProvider>
          <MemoQueueSection />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await act(async () => useMemoStore.getState().requestCompose());
  await settle();
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("the memo composer's image holds", () => {
  it("uploads held, keeps the hold through a failed add, and releases after a successful one", async () => {
    await pasteImage();
    expect(memoPasteImage.mock.calls[0][1]).toMatchObject({ hold: true });
    const add = host.querySelector<HTMLButtonElement>(".memo-add-row .ui-btn-primary")!;

    memoCreate.mockImplementationOnce(async () => ({ error: { code: "x" } }));
    await act(async () => add.click());
    await settle();
    expect(memoCreate).toHaveBeenCalledTimes(1);
    expect(releases()).toEqual([]);

    // While the memo is not there yet, nothing else would save the image.
    let created: (r: object) => void = () => {};
    memoCreate.mockImplementationOnce(() => new Promise((r) => (created = r)));
    await act(async () => add.click());
    await settle();
    expect(memoCreate).toHaveBeenCalledTimes(2);
    expect(releases()).toEqual([]);
    created({ id: "m1" });
    await settle();
    expect(releases()).toEqual([["paste-1.png"]]);
  });

  it("keeps an upload that finishes while the memo is being saved in the draft", async () => {
    await pasteImage();
    let finish: (u: Upload) => void = () => {};
    memoPasteImage.mockImplementationOnce(() => new Promise<Upload>((r) => (finish = r)));
    await pasteImage();
    let created: (r: object) => void = () => {};
    memoCreate.mockImplementationOnce(() => new Promise((r) => (created = r)));
    const add = () => host.querySelector<HTMLButtonElement>(".memo-add-row .ui-btn-primary")!;
    await act(async () => add().click());
    // Both answers land before the composer is drawn again.
    await act(async () => {
      finish({ status: 201, path: "/x/paste-2.png", name: "paste-2.png" });
      created({ id: "m1" });
    });
    await settle();
    expect(releases()).toEqual([["paste-1.png"]]);
    await act(async () => add().click());
    await settle();
    expect(memoCreate.mock.calls[1][0]).toMatchObject({ attachments: [{ name: "paste-2.png" }] });
    expect(releases()).toEqual([["paste-1.png"], ["paste-2.png"]]);
  });

  it("releases an upload that finishes after the composer is gone", async () => {
    let finish: (u: Upload) => void = () => {};
    memoPasteImage.mockImplementationOnce(() => new Promise<Upload>((r) => (finish = r)));
    await pasteImage();
    await act(async () => root.render(null));
    expect(releases()).toEqual([]);
    finish(uploaded);
    await settle();
    expect(releases()).toEqual([["paste-1.png"]]);
  });
});
