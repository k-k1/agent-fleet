// The composer's images across a tenant switch (#6470): the section stays mounted, but a file exists
// only in the workspace it was uploaded to, so each tenant has its own image draft.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

type Upload = { status: number; path?: string; name?: string };
const upload = (name: string): Upload => ({ status: 201, path: `/x/${name}`, name });
let uploads = 0;
const nextUpload = async (): Promise<Upload> => upload(`paste-${++uploads}.png`);
const memoPasteImage = vi.fn((_f: File, _o?: { hold?: boolean; tenant?: string }) => nextUpload());
const memoImageHold = vi.fn(async (_names: string[], _tenant: string, _release?: boolean): Promise<object> => ({ ok: true }));
// What the hold route of each tenant's workspace answers it has no file for.
const swept = new Map<string, string[]>();
const memoCreate = vi.fn(async (_in: unknown): Promise<object> => ({ id: "m1" }));
const memoImageGC = vi.fn(async (_keep: string[], _listedAt: number) => ({}));
const memoImageGCClock = vi.fn(async (): Promise<number | null> => 1);
const memoList = vi.fn(async (): Promise<object[]> => [memo]);
type Share = { text: string; files: File[] } | null;
const consumeShare = vi.fn(async (): Promise<Share> => null);
const memo = { id: "m9", kind: "text", body: "queued", repo: "", category: "", state: "pending" };

vi.mock("./api.ts", () => ({
  memoList: () => memoList(),
  memoCategoryList: async () => [],
  memoCreate: (i: unknown) => memoCreate(i),
  memoDelete: async () => ({ ok: true }),
  memoPasteImage: (f: File, o?: { hold?: boolean; tenant?: string }) => memoPasteImage(f, o),
  memoImageHold: (n: string[], t: string, r?: boolean) => memoImageHold(n, t, r),
  memoImageGC: (k: string[], at: number) => memoImageGC(k, at),
  memoImageGCClock: () => memoImageGCClock(),
  memoImageURL: (n: string) => n,
  memoQueueList: async () => ({ tenantEnabled: false, queues: [] }),
}));
vi.mock("./share.ts", () => ({ consumeShare: () => consumeShare(), registerShareSW: () => {} }));
vi.mock("./MemoImageThumb.tsx", () => ({
  MemoImageThumb: ({ name, onRemove }: { name: string; onRemove?: () => void }) => (
    <button type="button" data-thumb={name} onClick={onRemove} />
  ),
}));

const { MemoQueueSection } = await import("./MemoQueueSection.tsx");
const { useMemoStore } = await import("./store.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { setTenant } = await import("../../core/api/client.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");

let root: Root;
let host: HTMLDivElement;

async function settle(): Promise<void> {
  for (let i = 0; i < 5; i++) await act(async () => void (await new Promise((r) => setTimeout(r, 0))));
}
async function switchTo(tenant: string): Promise<void> {
  await act(async () => {
    setTenant(tenant);
    useTenantStore.setState({ tenant });
  });
  await settle();
}
async function paste(count = 1): Promise<void> {
  const input = host.querySelector<HTMLInputElement>('input[type="file"]')!;
  const files = Array.from({ length: count }, (_, i) => new File(["x"], `${i}.png`, { type: "image/png" }));
  Object.defineProperty(input, "files", { configurable: true, value: files });
  await act(async () => void input.dispatchEvent(new Event("change", { bubbles: true })));
  await settle();
}
const thumbs = () => [...host.querySelectorAll<HTMLElement>("[data-thumb]")].map((e) => e.dataset.thumb);
const spinner = () => host.querySelector(".memo-thumb.loading");
const add = () => host.querySelector<HTMLButtonElement>(".memo-add-row .ui-btn-primary")!;
const releases = () => memoImageHold.mock.calls.filter((c) => c[2]).map((c) => c.slice(0, 2));
const lost = () => host.querySelector(".memo-add-lost");
const closeLost = () => act(async () => lost()!.querySelector("button")!.click());

// A tenant of "" mounts as at a boot whose membership read has not answered.
async function mount(tenant: string): Promise<void> {
  setTenant(tenant);
  useTenantStore.setState({ tenant, resolved: !!tenant });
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
}
async function unmount(): Promise<void> {
  await act(async () => root.unmount());
  host.remove();
}
// The first memo in the list, ticked and deleted from the selection bar.
async function deleteSelected(): Promise<void> {
  await act(async () => host.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());
  await settle();
  await act(async () => host.querySelector<HTMLButtonElement>(".memo-selbar .ui-btn-danger")!.click());
  await settle();
  await act(async () => document.querySelector<HTMLButtonElement>('[role="dialog"] .ui-btn-danger')!.click());
  await settle();
}

beforeEach(async () => {
  localStorage.clear();
  uploads = 0;
  memoPasteImage.mockClear();
  swept.clear();
  memoImageHold.mockClear();
  memoImageHold.mockImplementation(async (names: string[], tenant: string, release?: boolean) => {
    const missing = release ? [] : names.filter((n) => swept.get(tenant)?.includes(n));
    return missing.length ? { ok: true, status: 200, json: async () => ({ missing }) } : { ok: true, status: 204 };
  });
  memoCreate.mockClear();
  memoImageGC.mockClear();
  useWorkspaceStore.setState({ state: "running" });
  await mount("t1");
});
afterEach(async () => {
  await unmount();
  setTenant("");
  useTenantStore.setState({ tenant: "", resolved: false });
  useWorkspaceStore.setState({ state: "none" });
});

describe("the memo composer across a tenant switch", () => {
  it("shows and saves only the images of the tenant on screen, and keeps the others held", async () => {
    await paste();
    expect(thumbs()).toEqual(["paste-1.png"]);

    await switchTo("t2");
    expect(thumbs()).toEqual([]);
    expect(add().disabled).toBe(true); // nothing of this tenant's to add
    await paste();
    expect(thumbs()).toEqual(["paste-2.png"]);
    await act(async () => add().click());
    await settle();
    expect(memoCreate.mock.calls[0][0]).toMatchObject({ attachments: [{ name: "paste-2.png" }] });
    expect(releases()).toEqual([[["paste-2.png"], "t2"]]);

    await switchTo("t1");
    expect(thumbs()).toEqual(["paste-1.png"]);
    await act(async () => add().click());
    await settle();
    expect(memoCreate.mock.calls[1][0]).toMatchObject({ attachments: [{ name: "paste-1.png" }] });
    expect(releases().slice(1)).toEqual([[["paste-1.png"], "t1"]]);
  });

  it("puts a batch still uploading into the draft it was started in", async () => {
    let finish: () => void = () => {};
    memoPasteImage.mockImplementationOnce(() => new Promise<Upload>((r) => (finish = () => r(upload("paste-first.png")))));
    await paste(2);
    expect(spinner()).not.toBeNull();

    await switchTo("t2");
    expect(spinner()).toBeNull();
    await act(async () => finish());
    await settle();
    expect(memoPasteImage.mock.calls.map((c) => c[1]?.tenant)).toEqual(["t1", "t1"]);
    expect(thumbs()).toEqual([]);

    await switchTo("t1");
    expect(spinner()).toBeNull();
    expect(thumbs()).toEqual(["paste-first.png", "paste-1.png"]);
  });

  it("keeps every tenant's draft images through a sweep after a delete", async () => {
    await paste();
    await switchTo("t2");
    await paste();
    await deleteSelected();
    expect(memoImageGC).toHaveBeenCalledTimes(1);
    expect(memoImageGC.mock.calls[0][0].sort()).toEqual(["paste-1.png", "paste-2.png"]);
  });

  it("does not sweep one tenant with the other's list after a switch", async () => {
    let listed: (l: object[]) => void = () => {};
    let clock: (at: number) => void = () => {};
    // Hold the agent's clock back until the delete's own refresh has read the list, so that the
    // next read is the sweep's; hold that one open over a switch.
    memoImageGCClock.mockImplementationOnce(() => new Promise((r) => (clock = r)));
    await act(async () => host.querySelector<HTMLInputElement>('input[type="checkbox"]')!.click());
    await settle();
    await act(async () => host.querySelector<HTMLButtonElement>(".memo-selbar .ui-btn-danger")!.click());
    await settle();
    await act(async () => document.querySelector<HTMLButtonElement>('[role="dialog"] .ui-btn-danger')!.click());
    await settle();
    memoList.mockClear();
    memoList.mockImplementationOnce(() => new Promise((r) => (listed = r)));
    await act(async () => clock(1));
    await settle();
    expect(memoList).toHaveBeenCalledTimes(1);
    await switchTo("t2");
    await act(async () => listed([]));
    await settle();
    expect(memoImageGC).not.toHaveBeenCalled();
  });

  it("uploads a share that arrives after a switch into the tenant on screen", async () => {
    await unmount();
    let arrive: (s: Share) => void = () => {};
    consumeShare.mockImplementationOnce(() => new Promise<Share>((r) => (arrive = r)));
    await mount("t1");
    await switchTo("t2");
    await act(async () => arrive({ text: "", files: [new File(["x"], "s.png", { type: "image/png" })] }));
    await settle();
    expect(memoPasteImage.mock.calls[0][1]).toMatchObject({ tenant: "t2" });
    expect(thumbs()).toEqual(["paste-1.png"]);
  });

  it("sends nothing until the tenant is resolved, then the whole batch to it", async () => {
    await unmount();
    await mount("");
    await paste(2);
    expect(memoPasteImage).not.toHaveBeenCalled();
    expect(spinner()).not.toBeNull();

    await switchTo("a");
    expect(memoPasteImage.mock.calls.map((c) => c[1]?.tenant)).toEqual(["a", "a"]);
    expect(spinner()).toBeNull();
    expect(thumbs()).toEqual(["paste-1.png", "paste-2.png"]);

    await switchTo("b");
    expect(thumbs()).toEqual([]);
    await act(async () => void window.dispatchEvent(Object.assign(new Event("pagehide"), { persisted: false })));
    expect(releases()).toEqual([[["paste-1.png", "paste-2.png"], "a"]]);
  });

  it("uploads without a tenant once it is resolved that there is none", async () => {
    await unmount();
    await mount("");
    await paste();
    await act(async () => useTenantStore.setState({ resolved: true }));
    await settle();
    expect(memoPasteImage.mock.calls[0][1]).toMatchObject({ tenant: "" });
    expect(spinner()).toBeNull();
    expect(thumbs()).toEqual(["paste-1.png"]);
  });

  it("keeps an image sent with no tenant when a first membership appears", async () => {
    await unmount();
    await mount("");
    // A member of no tenant when the list was read: one added since takes the upload.
    await act(async () => useTenantStore.setState({ resolved: true }));
    let finish: () => void = () => {};
    memoPasteImage.mockImplementationOnce(() => new Promise<Upload>((r) => (finish = () => r(upload("paste-new.png")))));
    await paste();
    await switchTo("a");
    expect(spinner()).not.toBeNull();
    await act(async () => finish());
    await settle();
    expect(spinner()).toBeNull();
    expect(thumbs()).toEqual(["paste-new.png"]);
    await act(async () => add().click());
    await settle();
    expect(memoCreate.mock.calls[0][0]).toMatchObject({ attachments: [{ name: "paste-new.png" }] });
  });

  it("uploads nothing for a composer that went away while waiting for the tenant", async () => {
    await unmount();
    await mount("");
    await paste();
    await unmount();
    await act(async () => useTenantStore.setState({ tenant: "a", resolved: true }));
    await settle();
    expect(memoPasteImage).not.toHaveBeenCalled();
    await mount("a"); // for afterEach
  });

  it("asks on the return for an image the workspace lost meanwhile, and saves without it", async () => {
    await paste(2);
    await switchTo("t2");
    swept.set("t1", ["paste-1.png"]);
    expect(lost()).toBeNull();

    await switchTo("t1");
    expect(thumbs()).toEqual(["paste-2.png"]);
    expect(lost()!.textContent).toContain("1");
    // Another tenant's loss is not this one's to hear about.
    await switchTo("t2");
    expect(lost()).toBeNull();
    await switchTo("t1");
    expect(lost()).not.toBeNull();

    await act(async () => add().click());
    await settle();
    expect(memoCreate.mock.calls[0][0]).toMatchObject({ attachments: [{ name: "paste-2.png" }] });
    expect(lost()).toBeNull();
    // Dismissed with the add: it is out of the draft, so a later return does not ask about it.
    await switchTo("t2");
    await switchTo("t1");
    expect(lost()).toBeNull();
  });

  it("has nothing to add once the only image is gone, and the notice can be closed", async () => {
    await paste();
    await switchTo("t2");
    swept.set("t1", ["paste-1.png"]);
    await switchTo("t1");
    expect(thumbs()).toEqual([]);
    expect(add().disabled).toBe(true);
    await closeLost();
    expect(lost()).toBeNull();
    expect(releases()).toEqual([[["paste-1.png"], "t1"]]);
  });

  it("hides an image of unknown owner only where the workspace has no file for it", async () => {
    await unmount();
    await mount("");
    await act(async () => useTenantStore.setState({ resolved: true }));
    await paste(); // no tenant named: which workspace took it is unknown
    swept.set("b", ["paste-1.png"]);

    await switchTo("b");
    expect(thumbs()).toEqual([]);
    expect(add().disabled).toBe(true);
    expect(lost()).not.toBeNull();
    await closeLost();
    expect(lost()).toBeNull();

    await switchTo("a");
    expect(thumbs()).toEqual(["paste-1.png"]);
    expect(lost()).toBeNull();
    await switchTo("b");
    expect(thumbs()).toEqual([]);
    expect(lost()).toBeNull();
  });

  // Holds the next renewal's answer back; the returned function lets it go, naming `missing`.
  function holdAnswer(): (...missing: string[]) => Promise<void> {
    let answer: (r: object) => void = () => {};
    memoImageHold.mockImplementationOnce(() => new Promise<object>((r) => (answer = r)));
    return async (...missing) => {
      await act(async () => answer({ ok: true, status: 200, json: async () => ({ missing }) }));
      await settle();
    };
  }
  const focus = () => act(async () => void window.dispatchEvent(new Event("focus")));

  it("applies an answer that arrives after a switch to the tenant it was asked of", async () => {
    await paste();
    await switchTo("t2");
    await paste();
    const answer = holdAnswer();
    await switchTo("t1");
    await switchTo("t2");
    await answer("paste-1.png");
    expect(thumbs()).toEqual(["paste-2.png"]);
    expect(lost()).toBeNull();
    await switchTo("t1");
    expect(thumbs()).toEqual([]);
    expect(lost()).not.toBeNull();
  });

  it("says after an add that a sent image was found missing while it was being saved", async () => {
    await paste();
    await switchTo("t2");
    const answer = holdAnswer();
    await switchTo("t1");
    let saved: () => void = () => {};
    memoCreate.mockImplementationOnce(() => new Promise((r) => (saved = () => r({ id: "m2" }))));
    await act(async () => add().click());
    await answer("paste-1.png");
    await act(async () => saved());
    await settle();
    expect(thumbs()).toEqual([]);
    expect(lost()).not.toBeNull();
    await closeLost();
    expect(lost()).toBeNull();
  });

  it("keeps a sent image of unknown owner out of other drafts, its notice where it was sent", async () => {
    await unmount();
    await mount("");
    await act(async () => useTenantStore.setState({ resolved: true }));
    await paste(); // no tenant named
    const answer = holdAnswer();
    await switchTo("a");
    let saved: () => void = () => {};
    memoCreate.mockImplementationOnce(() => new Promise((r) => (saved = () => r({ id: "m2" }))));
    await act(async () => add().click());
    await answer("paste-1.png");
    await act(async () => saved());
    await settle();
    expect(lost()).not.toBeNull();

    memoImageHold.mockClear();
    await switchTo("b");
    expect(thumbs()).toEqual([]);
    expect(add().disabled).toBe(true);
    expect(lost()).toBeNull();
    // Nothing renews it, and no sweep from here keeps it.
    await focus();
    expect(memoImageHold.mock.calls.filter((c) => !c[2])).toEqual([]);
    await deleteSelected();
    expect(memoImageGC.mock.calls[0][0]).toEqual([]);

    await switchTo("a");
    await closeLost();
    expect(lost()).toBeNull();
  });

  it("applies an answer that arrives after an add to nothing that was sent or attached since", async () => {
    await paste();
    await switchTo("t2");
    const answer = holdAnswer();
    await switchTo("t1");
    await act(async () => add().click());
    await settle();
    await paste();
    await answer("paste-1.png");
    expect(thumbs()).toEqual(["paste-2.png"]);
    expect(lost()).toBeNull();
  });

  it("checks an upload of unknown owner that finishes after a switch", async () => {
    await unmount();
    await mount("");
    await act(async () => useTenantStore.setState({ resolved: true }));
    let finish: () => void = () => {};
    memoPasteImage.mockImplementationOnce(() => new Promise<Upload>((r) => (finish = () => r(upload("paste-new.png")))));
    await paste();
    swept.set("b", ["paste-new.png"]);
    await switchTo("b");
    await focus();
    await act(async () => finish());
    await settle();
    expect(thumbs()).toEqual([]);
    expect(lost()).not.toBeNull();
  });

  it("shows the spinner for a tenant named like an object member", async () => {
    await switchTo("constructor");
    let finish: () => void = () => {};
    memoPasteImage.mockImplementationOnce(() => new Promise<Upload>((r) => (finish = () => r(upload("paste-c.png")))));
    await paste();
    expect(spinner()).not.toBeNull();
    await act(async () => finish());
    await settle();
    expect(spinner()).toBeNull();
  });
});
