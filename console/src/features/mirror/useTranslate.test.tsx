// useTranslate: the module-level stash that lets a shown translation survive a remount or a
// reused MirrorView swapping its `session` prop (Pane.tsx's same-cell tab reuse, and the
// chat-to-terminal unmount case) without one — the bug being that `shown` had nowhere to live
// but component state, so looking at another tab and back silently flipped an open translation
// back to the original. Also covers the chunked request for an answer too long for one
// translate request part (translate.ts's splitForTranslate), reassembled here into the same
// whole-answer cache entry the rest of the mirror reads by.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, create, type ReactTestRenderer } from "react-test-renderer";

interface MockCall {
  path: string;
  opts?: RequestInit;
}

const calls: MockCall[] = [];
const apiMock = vi.fn((path: string, opts?: RequestInit): Promise<unknown> => {
  calls.push({ path, opts });
  if (opts?.method === "POST") {
    const body = JSON.parse(String(opts.body)) as { to: string; parts: { text: string }[] };
    return Promise.resolve({
      lang: body.to,
      parts: body.parts.map((p) => ({ hash: translateHash(p.text), text: "訳:" + p.text, cached: false })),
    });
  }
  return Promise.resolve({ lang: "ja", entries: {} });
});

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: (path: string, opts?: RequestInit) => apiMock(path, opts),
  errText: (e: unknown) => (e && typeof e === "object" && "message" in e ? String((e as { message?: string }).message) : "err"),
}));

import { useTranslate } from "./useTranslate.ts";
import type { TranscriptTranslateWiring } from "./useTranslate.ts";
import { splitForTranslate, translateHash } from "./translate.ts";

let seen: (TranscriptTranslateWiring | undefined)[] = [];

function Harness({ session, auto = false, scope }: { session: string; auto?: boolean; scope?: string }) {
  seen.push(useTranslate({ session, lang: "ja", enabled: true, auto, scope }));
  return null;
}

let renderer: ReactTestRenderer | null = null;

function mount(session: string, auto = false, scope?: string): void {
  act(() => {
    renderer = create(<Harness session={session} auto={auto} scope={scope} />);
  });
}

function switchTo(session: string, scope?: string): void {
  act(() => {
    renderer!.update(<Harness session={session} scope={scope} />);
  });
}

function unmount(): void {
  act(() => renderer!.unmount());
  renderer = null;
}

const latest = (): TranscriptTranslateWiring | undefined => seen[seen.length - 1];

/** Lets the resolved api() promises (and their chained .then()s) reach React state. */
async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
}

beforeEach(() => {
  seen = [];
  calls.length = 0;
  apiMock.mockClear();
});

afterEach(() => {
  if (renderer) unmount();
});

const TEXT = "Done — the tests are green and the branch is pushed.";
const KEY = translateHash(TEXT);

// stateStore is module-level (that is the whole point), so each test uses its own session name
// to stay isolated from what earlier tests left behind — there is no reset hook between tests,
// same as the real store never being cleared between one session and the next.

describe("useTranslate — surviving a tab switch", () => {
  it("keeps a shown translation when the pane is reused for another session and back", async () => {
    mount("tabswitch-a");
    await flush();
    act(() => latest()!.toggle(KEY, [TEXT]));
    await flush();
    expect(latest()!.shown(KEY)).toBe(true);
    const postCallsAfterFirstPress = calls.filter((c) => c.opts?.method === "POST").length;
    expect(postCallsAfterFirstPress).toBe(1);

    // The pane's session prop changes without unmounting (Pane.tsx reuses one MirrorView across
    // same-cell tabs) — a different session must not see the other one's translation.
    switchTo("tabswitch-b");
    await flush();
    expect(latest()!.shown(KEY)).toBe(false);

    // Switching back must restore exactly what was left open, with no new network round trip:
    // the translation is still held from the first press.
    switchTo("tabswitch-a");
    await flush();
    expect(latest()!.shown(KEY)).toBe(true);
    expect(latest()!.get(TEXT)).toBe("訳:" + TEXT);
    expect(calls.filter((c) => c.opts?.method === "POST")).toHaveLength(postCallsAfterFirstPress);
  });

  it("keeps a shown translation across a full remount", async () => {
    mount("remount-a");
    await flush();
    act(() => latest()!.toggle(KEY, [TEXT]));
    await flush();
    expect(latest()!.shown(KEY)).toBe(true);

    // A chat-to-terminal tab switch unmounts MirrorView entirely (Pane.tsx's showMirror branch).
    unmount();
    mount("remount-a");
    // Read synchronously from the module stash on the first render — true even before
    // the GET /translations re-fetch (which is asserted below to still fire and not clobber it).
    expect(latest()!.shown(KEY)).toBe(true);
    expect(latest()!.get(TEXT)).toBe("訳:" + TEXT);
    await flush();
    expect(latest()!.shown(KEY)).toBe(true);
    expect(latest()!.get(TEXT)).toBe("訳:" + TEXT);
  });
});

// A press takes tens of seconds, so a pane remounting (or a reused MirrorView switching session)
// while one is in flight is ordinary. Each test holds the POST open, moves the pane, then lets
// the reply land.
describe("useTranslate — a reply that lands after the pane moved (#1589)", () => {
  function holdNextPost(reply: unknown): () => Promise<void> {
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    apiMock.mockImplementationOnce(async (path: string, opts?: RequestInit) => {
      calls.push({ path, opts });
      await gate;
      return reply;
    });
    return async () => {
      release();
      await flush();
    };
  }

  it("shows the translation in the pane mounted after the press", async () => {
    mount("inflight-remount");
    await flush();
    const land = holdNextPost({ lang: "ja", parts: [{ hash: KEY, text: "訳:" + TEXT, cached: false }] });
    act(() => latest()!.toggle(KEY, [TEXT]));
    await flush();
    unmount();
    mount("inflight-remount");
    await flush();
    expect(latest()!.busy(KEY)).toBe(true);

    await land();
    expect(latest()!.busy(KEY)).toBe(false);
    expect(latest()!.shown(KEY)).toBe(true);
    expect(latest()!.get(TEXT)).toBe("訳:" + TEXT);
  });

  it("lets the reader press again after a failure that landed in the remounted pane", async () => {
    mount("inflight-remount-fail");
    await flush();
    const land = holdNextPost({ error: { code: "generation_failed", message: "translation failed" } });
    act(() => latest()!.toggle(KEY, [TEXT]));
    await flush();
    unmount();
    mount("inflight-remount-fail");
    await flush();

    await land();
    expect(latest()!.busy(KEY)).toBe(false);
    expect(latest()!.error(KEY)).toBe("translation failed");

    act(() => latest()!.toggle(KEY, [TEXT]));
    await flush();
    expect(latest()!.shown(KEY)).toBe(true);
  });

  it("files the reply under the session that was pressed, not the one on screen when it lands", async () => {
    mount("inflight-swap-a");
    await flush();
    const land = holdNextPost({ lang: "ja", parts: [{ hash: KEY, text: "訳:" + TEXT, cached: false }] });
    act(() => latest()!.toggle(KEY, [TEXT]));
    await flush();
    switchTo("inflight-swap-b");
    await flush();

    await land();
    expect(latest()!.shown(KEY)).toBe(false);
    expect(latest()!.get(TEXT)).toBeUndefined();

    switchTo("inflight-swap-a");
    await flush();
    expect(latest()!.shown(KEY)).toBe(true);
    expect(latest()!.get(TEXT)).toBe("訳:" + TEXT);
  });
});

describe("useTranslate — the press nobody made (docs/log/97 §97.12)", () => {
  it("fires once per turn, for good — a second ask, and one after going back to the original", async () => {
    mount("auto-a", true);
    await flush();
    act(() => latest()!.autoPress(KEY, [TEXT]));
    await flush();
    expect(latest()!.shown(KEY)).toBe(true);
    expect(calls.filter((c) => c.opts?.method === "POST")).toHaveLength(1);

    act(() => latest()!.autoPress(KEY, [TEXT]));
    await flush();
    expect(calls.filter((c) => c.opts?.method === "POST")).toHaveLength(1);

    // The reader reads the translation and flips back. The mirror re-renders about once a
    // second, and every one of those renders asks again: without the latch the original would be
    // taken away from them on the next poll, over and over.
    act(() => latest()!.toggle(KEY, [TEXT]));
    expect(latest()!.shown(KEY)).toBe(false);
    act(() => latest()!.autoPress(KEY, [TEXT]));
    act(() => latest()!.autoPress(KEY, [TEXT]));
    await flush();
    expect(latest()!.shown(KEY)).toBe(false);
  });

  it("tells the ledger which press it was, and leaves the reader's own press unlabelled", async () => {
    mount("auto-trigger", true);
    await flush();
    act(() => latest()!.autoPress(translateHash("auto " + TEXT), ["auto " + TEXT]));
    act(() => latest()!.toggle(translateHash("manual " + TEXT), ["manual " + TEXT]));
    await flush();
    const posts = calls.filter((c) => c.opts?.method === "POST").map((c) => JSON.parse(String(c.opts!.body)));
    expect(posts).toHaveLength(2);
    expect(posts[0].trigger).toBe("auto");
    // Absent, not "manual": an Agent older than this Console rejects unknown fields outright, and
    // the reader's own button has to keep working while a deployment rolls.
    expect("trigger" in posts[1]).toBe(false);
  });

  it("fails silently, where the reader's own press reports", async () => {
    apiMock.mockImplementationOnce((path: string, opts?: RequestInit) => {
      calls.push({ path, opts });
      return Promise.resolve({ error: { code: "translate_too_long", message: "too long" } });
    });
    mount("auto-fail", true);
    await flush();
    apiMock.mockImplementationOnce((path: string, opts?: RequestInit) => {
      calls.push({ path, opts });
      return Promise.resolve({ error: { code: "translate_too_long", message: "too long" } });
    });
    act(() => latest()!.autoPress(KEY, [TEXT]));
    await flush();
    // Nothing on screen: an error beside a button the reader never pressed is noise they cannot
    // act on, and the answer is still readable as it came.
    expect(latest()!.error(KEY)).toBeUndefined();
    expect(latest()!.busy(KEY)).toBe(false);
    expect(latest()!.shown(KEY)).toBe(false);
  });
});

describe("useTranslate — splitting a too-long answer", () => {
  it("sends a long answer as several request parts in one call and reassembles the translation", async () => {
    const paragraph = "This paragraph repeats itself so the whole answer is long enough to split. ";
    const longText = Array.from({ length: 600 }, (_, i) => paragraph + i).join("\n\n"); // well over 32 KiB
    const expectedChunks = splitForTranslate(longText);
    expect(expectedChunks.length).toBeGreaterThan(1); // sanity: this test exercises the split path

    mount("split-a");
    await flush();
    const key = translateHash(longText);
    act(() => latest()!.toggle(key, [longText]));
    await flush();

    const postCalls = calls.filter((c) => c.opts?.method === "POST");
    expect(postCalls).toHaveLength(1); // one request, not one per chunk
    const sentParts = (JSON.parse(String(postCalls[0].opts!.body)) as { parts: { text: string }[] }).parts;
    expect(sentParts.map((p) => p.text)).toEqual(expectedChunks);

    expect(latest()!.shown(key)).toBe(true);
    expect(latest()!.get(longText)).toBe(expectedChunks.map((c) => "訳:" + c).join(""));
  });
});

describe("useTranslate — more parts than one request may carry (#3332)", () => {
  const many = Array.from({ length: 13 }, (_, i) => `Narration ${i}: running the next check.`);
  const postedParts = (): string[][] =>
    calls
      .filter((c) => c.opts?.method === "POST")
      .map((c) => (JSON.parse(String(c.opts!.body)) as { parts: { text: string }[] }).parts.map((p) => p.text));

  it("sends a 13-part turn as requests of at most 8 parts and shows every part translated", async () => {
    mount("batch-a");
    await flush();
    const key = translateHash(many.join("\n\n"));
    act(() => latest()!.toggle(key, many));
    await flush();
    await flush();

    expect(postedParts()).toEqual([many.slice(0, 8), many.slice(8)]);
    expect(latest()!.shown(key)).toBe(true);
    for (const t of many) expect(latest()!.get(t)).toBe("訳:" + t);
  });

  it("keeps the batches that succeeded when a later one fails, and re-asks only for the rest", async () => {
    mount("batch-b");
    await flush();
    const real = apiMock.getMockImplementation()!;
    apiMock.mockImplementationOnce(real).mockImplementationOnce((path: string, opts?: RequestInit) => {
      calls.push({ path, opts });
      return Promise.resolve({ error: { code: "translate_failed", message: "boom" } });
    });
    const key = translateHash(many.join("\n\n"));
    act(() => latest()!.toggle(key, many));
    await flush();
    await flush();

    expect(postedParts()).toHaveLength(2);
    expect(latest()!.shown(key)).toBe(false);
    expect(latest()!.busy(key)).toBe(false);
    expect(latest()!.error(key)).toBe("boom");
    expect(latest()!.get(many[0])).toBe("訳:" + many[0]); // first batch kept

    calls.length = 0;
    act(() => latest()!.toggle(key, many));
    await flush();
    expect(postedParts()).toEqual([many.slice(8)]);
    expect(latest()!.shown(key)).toBe(true);
  });
});

// The same session name under two owners (the Console switches tenant or member in one tab):
// nothing one held may reach the other, not the translation, the shown state or the latch.
describe("useTranslate — scope", () => {
  it("keeps same-named sessions of two owners apart, and the automatic latch too", async () => {
    mount("scoped-s", true, "tenant-a\nmember-1");
    await flush();
    act(() => latest()!.autoPress(KEY, [TEXT]));
    await flush();
    expect(latest()!.shown(KEY)).toBe(true);
    expect(calls.filter((c) => c.opts?.method === "POST")).toHaveLength(1);

    switchTo("scoped-s", "tenant-b\nmember-1");
    await flush();
    expect(latest()!.shown(KEY)).toBe(false);
    expect(latest()!.get(TEXT)).toBeUndefined();
    // The other owner's latch is not spent: its automatic press goes out.
    act(() => latest()!.autoPress(KEY, [TEXT]));
    await flush();
    expect(calls.filter((c) => c.opts?.method === "POST")).toHaveLength(2);
    // The request path is still the session's own.
    expect(calls.every((c) => c.path.startsWith("api/sessions/scoped-s/"))).toBe(true);

    switchTo("scoped-s", "tenant-a\nmember-1");
    await flush();
    expect(latest()!.shown(KEY)).toBe(true);
  });
});
