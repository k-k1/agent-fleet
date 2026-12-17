// The memo composer's holds on its unsent images (#5013): what is renewed, when, and that every
// way a draft lets go of an image releases it.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { MemoAttachment } from "../../types/memo.ts";

const memoImageHold = vi.fn(async (_names: string[], _release?: boolean) => ({ ok: true }));
vi.mock("./api.ts", () => ({ memoImageHold: (n: string[], r?: boolean) => memoImageHold(n, r) }));

const { HOLD_RENEW_MS, useComposerHold } = await import("./composerHold.ts");

const img = (name: string): MemoAttachment => ({ path: `/x/${name}`, name });
const A = img("paste-1.png");
const B = img("paste-2.png");

function Probe({ images, running }: { images: MemoAttachment[]; running: boolean }) {
  useComposerHold(images, running);
  return null;
}

let root: Root;
let hidden = false;
const draw = (images: MemoAttachment[], running = true) => act(async () => root.render(<Probe images={images} running={running} />));
const renewals = () => memoImageHold.mock.calls.filter((c) => !c[1]).map((c) => c[0]);
const releases = () => memoImageHold.mock.calls.filter((c) => c[1]).map((c) => c[0]);
const comeBack = () => act(async () => void document.dispatchEvent(new Event("visibilitychange")));
const pagehide = (persisted: boolean) =>
  act(async () => void window.dispatchEvent(Object.assign(new Event("pagehide"), { persisted })));

beforeEach(() => {
  vi.useFakeTimers();
  hidden = false;
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  memoImageHold.mockClear();
  root = createRoot(document.createElement("div"));
});
afterEach(async () => {
  await act(async () => root.unmount());
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("useComposerHold", () => {
  it("renews when the person comes back, at most once per period, and never on a timer", async () => {
    await draw([]);
    expect(memoImageHold).not.toHaveBeenCalled();
    await draw([A, B]);
    expect(renewals()).toEqual([["paste-1.png", "paste-2.png"]]);
    await comeBack();
    expect(renewals()).toHaveLength(1);
    await act(async () => void vi.advanceTimersByTime(HOLD_RENEW_MS * 30));
    expect(renewals()).toHaveLength(1);
    hidden = true;
    await comeBack();
    expect(renewals()).toHaveLength(1);
    hidden = false;
    await comeBack();
    expect(renewals()).toHaveLength(2);
  });

  it("tries a failed renewal again on the next return", async () => {
    memoImageHold.mockImplementationOnce(async () => ({ ok: false }));
    await draw([A]);
    await comeBack();
    expect(renewals()).toHaveLength(2);
  });

  it("waits for the workspace to run", async () => {
    await draw([A], false);
    expect(renewals()).toHaveLength(0);
    await draw([A], true);
    expect(renewals()).toEqual([["paste-1.png"]]);
  });

  it("releases an image that leaves the draft, and the rest when the composer unmounts", async () => {
    await draw([A, B]);
    await draw([B]);
    expect(releases()).toEqual([["paste-1.png"]]);
    await act(async () => root.render(null));
    expect(releases()).toEqual([["paste-1.png"], ["paste-2.png"]]);
  });

  it("releases on a page close, but not when the page is kept for the back button", async () => {
    await draw([A]);
    await pagehide(true);
    expect(releases()).toEqual([]);
    await pagehide(false);
    expect(releases()).toEqual([["paste-1.png"]]);
  });
});
