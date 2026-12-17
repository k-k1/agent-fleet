// The memo composer's holds on its unsent images (#5013): what is renewed, when, and that every
// way a draft lets go of an image releases it.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { MemoAttachment } from "../../types/memo.ts";

type Answer = { ok: boolean; status?: number; json?: () => Promise<unknown> };
const memoImageHold = vi.fn(async (_names: string[], _tenant: string, _release?: boolean): Promise<Answer> => ({ ok: true }));
const onMissing = vi.fn((_names: string[], _tenant: string) => {});
const gone = (...missing: string[]): Answer => ({ ok: true, status: 200, json: async () => ({ missing }) });
vi.mock("./api.ts", () => ({ memoImageHold: (n: string[], t: string, r?: boolean) => memoImageHold(n, t, r) }));

const { HOLD_RENEW_MS, HOLD_RETRY_MS, useComposerHold } = await import("./composerHold.ts");

const img = (name: string): MemoAttachment => ({ path: `/x/${name}`, name });
const A = img("paste-1.png");
const B = img("paste-2.png");

let adopt: (name: string, owner: string) => boolean;
interface P { images?: MemoAttachment[]; text?: string; tenant?: string; running?: boolean }
function Probe({ images = [], text = "", tenant = "t1", running = true }: P) {
  adopt = useComposerHold(images, text, tenant, running, onMissing);
  return null;
}

let root: Root;
let hidden = false;
const draw = (p: P) => act(async () => root.render(<Probe {...p} />));
// An upload's answer: the hold is adopted, then the image joins the draft.
const attach = async (p: P, owner = p.tenant ?? "t1") => {
  for (const a of p.images ?? []) adopt(a.name, owner);
  await draw(p);
};
const renewals = () => memoImageHold.mock.calls.filter((c) => !c[2]).map((c) => c.slice(0, 2));
const releases = () => memoImageHold.mock.calls.filter((c) => c[2]).map((c) => c.slice(0, 2));
const later = (ms: number) => act(async () => void vi.advanceTimersByTime(ms));
const comeBack = () => act(async () => void document.dispatchEvent(new Event("visibilitychange")));
const pagehide = (persisted: boolean) =>
  act(async () => void window.dispatchEvent(Object.assign(new Event("pagehide"), { persisted })));

beforeEach(() => {
  vi.useFakeTimers();
  hidden = false;
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  memoImageHold.mockClear();
  onMissing.mockClear();
  root = createRoot(document.createElement("div"));
});
afterEach(async () => {
  await act(async () => root.unmount());
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("useComposerHold", () => {
  it("renews when the person comes back, at most once per period, and never on a timer", async () => {
    await draw({});
    await comeBack();
    expect(memoImageHold).not.toHaveBeenCalled();
    await attach({ images: [A, B] });
    await comeBack();
    expect(renewals()).toEqual([[["paste-1.png", "paste-2.png"], "t1"]]);
    await later(HOLD_RENEW_MS - 1);
    await comeBack();
    expect(renewals()).toHaveLength(1);
    await later(HOLD_RENEW_MS * 30);
    expect(renewals()).toHaveLength(1);
    hidden = true;
    await comeBack();
    expect(renewals()).toHaveLength(1);
    hidden = false;
    await comeBack();
    expect(renewals()).toHaveLength(2);
  });

  it("counts writing in the composer as being there", async () => {
    await draw({});
    await attach({ images: [A] });
    await comeBack();
    await later(HOLD_RENEW_MS);
    await draw({ images: [A], text: "a" });
    expect(renewals()).toHaveLength(2);
  });

  it("tries a failed renewal again after a pause, not an hour later", async () => {
    await draw({});
    await attach({ images: [A] });
    memoImageHold.mockImplementationOnce(async () => ({ ok: false }));
    await comeBack();
    await comeBack();
    expect(renewals()).toHaveLength(1);
    await later(HOLD_RETRY_MS);
    await comeBack();
    expect(renewals()).toHaveLength(2);
  });

  it("renews as soon as the workspace runs again, whatever became of a request from before", async () => {
    await draw({});
    await attach({ images: [A] });
    let answer: (r: { ok: boolean }) => void = () => {};
    memoImageHold.mockImplementationOnce(() => new Promise((r) => (answer = r)));
    await comeBack();
    await draw({ images: [A], running: false });
    await comeBack();
    expect(renewals()).toHaveLength(1);
    await later(1);
    await draw({ images: [A], running: true });
    expect(renewals()).toHaveLength(2);
    await act(async () => answer({ ok: false }));
  });

  it("renews and releases each image in the tenant it was uploaded to", async () => {
    await draw({});
    await attach({ images: [A] });
    await draw({ images: [A], tenant: "t2" });
    await comeBack();
    expect(renewals()).toEqual([]);
    await draw({ images: [A], tenant: "t1" });
    expect(renewals()).toEqual([[["paste-1.png"], "t1"]]);
    await draw({ images: [A], tenant: "t2" });
    await draw({ images: [], tenant: "t2" });
    expect(releases()).toEqual([[["paste-1.png"], "t1"]]);
  });

  it("tells which of the asked images the workspace no longer has, by the tenant it asked", async () => {
    await draw({});
    memoImageHold.mockImplementationOnce(async () => gone("paste-1.png", "paste-9.png"));
    await attach({ images: [A, B] });
    await comeBack();
    expect(onMissing.mock.calls).toEqual([[["paste-1.png"], "t1"]]);
  });

  it("takes a 204 for a finished renewal with nothing missing", async () => {
    await draw({});
    await attach({ images: [A] });
    memoImageHold.mockImplementationOnce(async () => ({ ok: true, status: 204 }));
    await comeBack();
    await later(HOLD_RETRY_MS);
    await comeBack();
    expect(renewals()).toHaveLength(1);
    expect(onMissing).not.toHaveBeenCalled();
  });

  it("asks again soon when the body of an answer is lost on the way", async () => {
    await draw({});
    await attach({ images: [A] });
    memoImageHold.mockImplementationOnce(async () => ({
      ok: true,
      status: 200,
      json: async () => Promise.reject(new TypeError("network")),
    }));
    memoImageHold.mockImplementationOnce(async () => gone("paste-1.png"));
    await comeBack();
    expect(onMissing).not.toHaveBeenCalled();
    await later(HOLD_RETRY_MS);
    await comeBack();
    expect(renewals()).toHaveLength(2);
    expect(onMissing.mock.calls).toEqual([[["paste-1.png"], "t1"]]);
  });

  it("passes on what a partial answer names, and asks again soon", async () => {
    await draw({});
    await attach({ images: [A, B] });
    memoImageHold.mockImplementationOnce(async () => ({
      ok: true,
      status: 200,
      json: async () => ({ missing: ["paste-1.png"], partial: true }),
    }));
    await comeBack();
    expect(onMissing.mock.calls).toEqual([[["paste-1.png"], "t1"]]);
    await later(HOLD_RETRY_MS);
    await comeBack();
    expect(renewals()).toHaveLength(2);
  });

  it("asks each tenant about an image uploaded without naming one", async () => {
    await draw({});
    await attach({ images: [A] }, "");
    await draw({ images: [A], tenant: "t2" });
    expect(renewals()).toEqual([
      [["paste-1.png"], "t1"],
      [["paste-1.png"], "t2"],
    ]);
  });

  it("asks about an upload of unknown owner alone as it arrives, leaving the others' times", async () => {
    await draw({});
    await attach({ images: [A] });
    await comeBack();
    await later(HOLD_RENEW_MS - HOLD_RETRY_MS);
    memoImageHold.mockImplementationOnce(async () => gone("paste-2.png"));
    await act(async () => void adopt("paste-2.png", ""));
    expect(renewals()).toEqual([
      [["paste-1.png"], "t1"],
      [["paste-2.png"], "t1"],
    ]);
    expect(onMissing.mock.calls).toEqual([[["paste-2.png"], "t1"]]);
    // The first is still due an hour after its own renewal.
    await later(HOLD_RETRY_MS);
    await comeBack();
    expect(renewals()[2]).toEqual([["paste-1.png"], "t1"]);
  });

  it("asks again soon about the arrival alone when its check fails, whatever finishes after it", async () => {
    await draw({});
    await attach({ images: [A] });
    let answer: (r: Answer) => void = () => {};
    memoImageHold.mockImplementationOnce(() => new Promise((r) => (answer = r)));
    await comeBack();
    memoImageHold.mockImplementationOnce(async () => ({ ok: false }));
    await act(async () => void adopt("paste-2.png", ""));
    await act(async () => answer({ ok: true, status: 204 }));
    await later(HOLD_RETRY_MS);
    await comeBack();
    expect(renewals().slice(2)).toEqual([[["paste-2.png"], "t1"]]);
  });

  it("does not let one tenant's failed check renew another's images again", async () => {
    await draw({});
    await attach({ images: [A] });
    await comeBack();
    let answer: (r: Answer) => void = () => {};
    memoImageHold.mockImplementationOnce(() => new Promise((r) => (answer = r)));
    await act(async () => void adopt("paste-2.png", ""));
    await draw({ images: [A], tenant: "t2" });
    expect(renewals()[2]).toEqual([["paste-2.png"], "t2"]);
    await act(async () => answer({ ok: false }));
    await later(HOLD_RETRY_MS);
    await comeBack();
    expect(renewals()).toHaveLength(3);
  });

  it("asks about an arrival in a hidden tab once the person is back", async () => {
    await draw({});
    await attach({ images: [A] });
    await comeBack();
    hidden = true;
    await act(async () => void adopt("paste-2.png", ""));
    expect(renewals()).toHaveLength(1);
    hidden = false;
    await comeBack();
    expect(renewals()[1]).toEqual([["paste-2.png"], "t1"]);
  });

  it("does not ask on an upload's arrival with no tenant on screen", async () => {
    await draw({ tenant: "" });
    await act(async () => void adopt("paste-1.png", ""));
    expect(renewals()).toEqual([]);
  });

  it("forgets when it asked about an image that leaves the draft", async () => {
    await draw({});
    await attach({ images: [A] });
    await comeBack();
    await draw({});
    await attach({ images: [A] });
    await comeBack();
    expect(renewals()).toHaveLength(2);
  });

  it("releases an image that leaves the draft, and the rest when the composer unmounts", async () => {
    await draw({});
    await attach({ images: [A, B] });
    await draw({ images: [B] });
    expect(releases()).toEqual([[["paste-1.png"], "t1"]]);
    await act(async () => root.render(null));
    expect(releases().slice(1)).toEqual([[["paste-2.png"], "t1"]]);
  });

  it("releases an upload adopted before its image was drawn, or after the composer is gone", async () => {
    await draw({});
    expect(adopt("paste-1.png", "t1")).toBe(true);
    await act(async () => root.render(null));
    expect(releases()).toEqual([[["paste-1.png"], "t1"]]);
    expect(adopt("paste-2.png", "t1")).toBe(false);
    expect(releases().slice(1)).toEqual([[["paste-2.png"], "t1"]]);
  });

  it("releases on a page close, but not when the page is kept for the back button", async () => {
    await draw({});
    await attach({ images: [A] });
    await pagehide(true);
    expect(releases()).toEqual([]);
    await pagehide(false);
    expect(releases()).toEqual([[["paste-1.png"], "t1"]]);
  });

  it("releases an upload that finishes after the page closed, not one after it was kept", async () => {
    await draw({});
    await pagehide(true);
    expect(adopt("paste-1.png", "t1")).toBe(true);
    await pagehide(false);
    expect(adopt("paste-2.png", "t1")).toBe(false);
    expect(releases()).toEqual([[["paste-1.png"], "t1"], [["paste-2.png"], "t1"]]);
  });

  it("does not take an upload waiting to be drawn for one that was removed", async () => {
    await draw({});
    adopt("paste-1.png", "t1");
    adopt("paste-2.png", "t1");
    await draw({ images: [A] });
    await draw({ images: [A, B] });
    expect(releases()).toEqual([]);
    await draw({ images: [A] });
    expect(releases()).toEqual([[["paste-2.png"], "t1"]]);
  });
});
