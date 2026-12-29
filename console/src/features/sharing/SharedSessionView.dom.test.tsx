// A handoff has to be readable in a shared session too.
//
// propose_session_handoff leaves only a tool line and a boilerplate completion sentence in
// the transcript; the prompt handed to the next session lives in a separate store on the
// owner's side. The mirror injects it into the conversation as a card, so a shared view
// that fetches the transcript alone shows the recipient nothing but "a handoff apparently
// happened".
//
// It also holds the promise of docs/log/59 §3 — never render a control for a capability the
// viewer does not have: a recipient can neither edit, discard nor launch, so those buttons
// must not appear.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";

// MarkdownView drags in all of remark/rehype; the handoff card is what matters here, so it
// is passed through.
vi.mock("../viewer/MarkdownView.tsx", () => ({
  MarkdownView: ({ source }: { source?: string }) => <div className="markdown">{source}</div>,
}));

const api = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../core/api/client.ts", () => ({
  api: (path: string) => api(path),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  errText: (e: unknown) => String((e as { message?: string })?.message ?? e),
  // Marks (docs/log/69) look up the reader's login id through the tenant store, which needs
  // this to initialise.
  getTenant: () => "",
}));

import { SharedSessionView } from "./SharedSessionView.tsx";
import { useHandoffStore, type HandoffOffer } from "./handoffStore.ts";
import { useSharedSessionsStore, type SharedSession } from "./store.ts";
import { clearMarks } from "../mirror/scrollMark.ts";
import { jumpIntoView } from "../../lib/jumpIntoView.ts";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { MIRROR_POLL_REST } from "../mirror/pollCadence.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

const MESSAGES = {
  cursor: 10,
  firstLine: 0,
  hasMore: false,
  status: "idle",
  messages: [
    { role: "user", text: "続きを頼む", idx: 1, anchorId: "u1", ts: "2026-08-18T10:00:00Z" },
    { role: "assistant", idx: 2, ts: "2026-08-18T10:01:00Z", parts: [{ kind: "text", text: "引き継ぎを用意しました" }] },
  ],
};
const PROPOSALS = {
  proposals: [{ id: "hp_1", title: "残作業の続き", prompt: "未完了: 表示の実装。次はここから。", created_at: Date.parse("2026-08-18T10:02:00Z") }],
};

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  api.mockReset();
  apiJSON.mockReset();
  apiJSON.mockImplementation(async () => ({}));
  api.mockImplementation(async (path: string) => {
    if (path.includes("/handoff-proposals")) return PROPOSALS;
    if (path.includes("/messages")) return MESSAGES;
    return { sessions: [] };
  });
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  delete (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT;
});

async function render(sessionId = "catalog-1") {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ConfirmProvider>
        <SharedSessionView sharedSessionId={sessionId} />
      </ConfirmProvider>,
    );
  });
  // The transcript and the proposals arrive on separate polls.
  await act(async () => {
    await Promise.resolve();
  });
  return host;
}

it("updates a backfilled Antigravity error inside the shared history window", async () => {
  vi.useFakeTimers();
  const earlier = { role: "assistant", idx: 1, text: "Earlier reply" };
  const nextPrompt = { role: "user", idx: 10, text: "Next prompt" };
  const nextReply = { role: "assistant", idx: 11, text: "Next reply" };
  const error = { kind: "error", cause: "agy_executor_failure", text: "Saved executor error" };
  const failed = { role: "assistant", idx: 5, parts: [error] };
  const updated = { ...failed, parts: [{ kind: "text", text: "Late partial reply" }, error] };
  const messagesPath = "api/shared-sessions/catalog-agy-error/messages";
  const pollPath = messagesPath + "?since=12&from=1";
  let liveReads = 0;
  api.mockImplementation(async (path: string) => {
    if (path.startsWith(messagesPath + "?since=0")) {
      return { cursor: 12, firstLine: 1, hasMore: true, messages: [earlier, nextPrompt, nextReply] };
    }
    if (path === pollPath) {
      return { cursor: 12, messages: [liveReads++ === 0 ? failed : updated] };
    }
    return { sessions: [] };
  });
  try {
    const el = await render("catalog-agy-error");
    const indexes = () => Array.from(el.querySelectorAll<HTMLElement>(".mirror-turn"), (turn) => turn.dataset.turnIdx);
    expect(indexes()).toEqual(["1", "10", "11"]);
    await act(async () => vi.advanceTimersByTimeAsync(MIRROR_POLL_REST));
    expect(api).toHaveBeenCalledWith(pollPath);
    expect(indexes()).toEqual(["1", "5", "10", "11"]);
    const block = el.querySelector('[data-turn-idx="5"]');
    expect(block?.querySelector(".mirror-error-body")?.textContent).toBe(error.text);
    await act(async () => vi.advanceTimersByTimeAsync(MIRROR_POLL_REST));
    expect(indexes()).toEqual(["1", "5", "10", "11"]);
    expect(el.querySelector('[data-turn-idx="5"]')).toBe(block);
    expect(block?.textContent).toContain("Late partial reply");
    expect(block?.querySelectorAll(".mirror-error")).toHaveLength(1);
  } finally {
    act(() => root?.unmount());
    root = null;
    vi.useRealTimers();
  }
});

it("puts a verdict an earlier poll applied on the card of a page loaded after it (#6871)", async () => {
  vi.useFakeTimers();
  const messagesPath = "api/shared-sessions/catalog-plan/messages";
  const answers = { p1: { text: "User has approved your plan.", editedPlan: "# Edited plan" } };
  api.mockImplementation(async (path: string) => {
    if (path.startsWith(messagesPath + "?since=0")) {
      return { cursor: 900, firstLine: 500, hasMore: true, messages: [{ role: "assistant", idx: 800, text: "Still working." }] };
    }
    // The Agent served the page before the result was written: the card is open and so is its map.
    if (path.startsWith(messagesPath + "?before=")) {
      return { firstLine: 100, hasMore: false, messages: [{ role: "assistant", idx: 100, parts: [{ kind: "plan", qid: "p1", plan: "# Presented plan" }] }] };
    }
    if (path.startsWith(messagesPath)) return { cursor: 900, messages: [], answers };
    return { sessions: [] };
  });
  try {
    const el = await render("catalog-plan");
    // Two polls of the same payload: the second is skipped as unchanged, so nothing sends it again.
    await act(async () => vi.advanceTimersByTimeAsync(MIRROR_POLL_REST));
    await act(async () => vi.advanceTimersByTimeAsync(MIRROR_POLL_REST));
    await act(async () => el.querySelector<HTMLButtonElement>(".mirror-loadmore-btn")!.click());
    expect(el.querySelector(".mt-plan-badge")?.textContent).toBeTruthy();
    expect(el.querySelector(".mt-plan-title")?.textContent).toBe("Edited plan");
  } finally {
    act(() => root?.unmount());
    root = null;
    vi.useRealTimers();
  }
});

// A "load older" read still in flight when the pane swaps sessions belongs to the session left.
describe("SharedSessionView older page across a session swap (#6935)", () => {
  const view = (id: string) => (
    <ConfirmProvider>
      <SharedSessionView sharedSessionId={id} />
    </ConfirmProvider>
  );
  const page = (firstLine: number, idx: number, text: string) => ({
    cursor: 900,
    firstLine,
    hasMore: true,
    messages: [{ role: "assistant", idx, text }],
  });

  // Each session's older-page reads stay pending until the test answers them.
  function pendingOlderReads() {
    const reads: { path: string; resolve: (v: unknown) => void }[] = [];
    api.mockImplementation(async (path: string) => {
      if (path.includes("/handoff-proposals")) return { proposals: [] };
      if (path.includes("/messages?before=")) return new Promise((resolve) => reads.push({ path, resolve }));
      if (path.includes("-a/messages")) return page(500, 800, "Turn of A");
      if (path.includes("-b/messages")) return page(300, 400, "Turn of B");
      return { sessions: [] };
    });
    return reads;
  }

  async function show(id: string) {
    await act(async () => root!.render(view(id)));
    await act(async () => {
      await Promise.resolve();
    });
  }

  const button = () => host!.querySelector<HTMLButtonElement>(".mirror-loadmore-btn");
  const click = () => act(async () => button()!.click());
  const olderPage = { firstLine: 0, hasMore: false, messages: [{ role: "assistant", idx: 100, text: "Older turn of A" }] };

  function mount() {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  }

  it("drops the late page and keeps the new session's paging state", async () => {
    const reads = pendingOlderReads();
    mount();
    await show("late-a");
    await click();
    await show("late-b");
    // The read of the session left must not keep the new session's button locked.
    expect(button()!.disabled).toBe(false);
    await act(async () => reads[0].resolve(olderPage));
    expect(host!.textContent).not.toContain("Older turn of A");
    expect(host!.textContent).toContain("Turn of B");
    expect(button()).toBeTruthy(); // hasMore was not overwritten
    await click();
    expect(reads[1].path).toContain("late-b/messages?before=300&"); // nor firstLine
  });

  it("does not let the late page release the new session's in-flight read", async () => {
    const reads = pendingOlderReads();
    mount();
    await show("lock-a");
    await click();
    await show("lock-b");
    await click();
    expect(reads).toHaveLength(2);
    await act(async () => reads[0].resolve(olderPage));
    expect(button()!.disabled).toBe(true);
    await click();
    expect(reads).toHaveLength(2);
  });

  it("drops the late page after the pane swaps away and back", async () => {
    const reads = pendingOlderReads();
    mount();
    await show("back-a");
    await click();
    await show("back-b");
    await show("back-a");
    await act(async () => reads[0].resolve(olderPage));
    expect(host!.textContent).not.toContain("Older turn of A");
    await click();
    expect(reads[1].path).toContain("back-a/messages?before=500&");
  });
});

// The pane switches shared sessions in place, so whatever the view holds for the session left
// must not be stored under, shown on or sent to the one switched to.
describe("SharedSessionView state across a session swap (#6978)", () => {
  const view = (id: string) => (
    <ConfirmProvider>
      <SharedSessionView sharedSessionId={id} />
    </ConfirmProvider>
  );

  async function show(id: string) {
    await act(async () => root!.render(view(id)));
    await act(async () => {
      await Promise.resolve();
    });
  }

  function mount() {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  }

  // Closing the pane, as opposed to swapping it: the next show() is a fresh mount.
  function close() {
    act(() => root!.unmount());
    host!.remove();
    mount();
  }

  const writable = (id: string): SharedSession => ({
    id,
    ownerUserKey: "a-example-com",
    name: id,
    kind: "claude",
    state: "running",
    permission: "rw",
    workspaceState: "running",
  });

  afterEach(() => useSharedSessionsStore.setState({ sessions: [] }));

  // Every session has one turn of its own; ids listed in silent never answer.
  function sessions(ids: string[], silent: string[] = []) {
    useSharedSessionsStore.setState({ sessions: ids.map(writable) });
    api.mockImplementation(async (path: string) => {
      if (path.includes("/handoff-proposals")) return { proposals: [] };
      const id = ids.find((x) => path.includes(`${x}/messages`));
      if (id && silent.includes(id)) return new Promise(() => {});
      if (id) return { cursor: 10, firstLine: 0, hasMore: false, messages: [{ role: "assistant", idx: 1, text: `Turn of ${id}` }] };
      return { sessions: ids.map(writable) };
    });
  }

  const textarea = () => host!.querySelector<HTMLTextAreaElement>(".shared-propose textarea")!;
  const proposeButton = () => host!.querySelector<HTMLButtonElement>(".shared-propose button")!;
  async function type(text: string) {
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      set.call(textarea(), text);
      textarea().dispatchEvent(new Event("input", { bubbles: true }));
    });
  }

  it("does not cache the previous session's turns under the new one", async () => {
    sessions(["cache-a", "cache-b"], ["cache-b"]);
    mount();
    await show("cache-a");
    expect(host!.textContent).toContain("Turn of cache-a");
    await show("cache-b");
    expect(host!.textContent).not.toContain("Turn of cache-a");
    close();
    await show("cache-b");
    expect(host!.textContent).not.toContain("Turn of cache-a");
  });

  it("does not carry a typed proposal to the new session", async () => {
    sessions(["draft-a", "draft-b"]);
    mount();
    await show("draft-a");
    await type("Meant for A");
    await show("draft-b");
    expect(textarea().value).toBe("");
    await act(async () => proposeButton().click());
    expect(apiJSON).not.toHaveBeenCalled();
  });

  it("does not read the handoff backlog again on a swap", async () => {
    sessions(["offer-a", "offer-b"]);
    mount();
    await show("offer-a");
    const reads = () => api.mock.calls.filter((c) => String(c[0]).includes("session-handoff-offers")).length;
    const before = reads();
    expect(before).toBeGreaterThan(0);
    await show("offer-b");
    expect(reads()).toBe(before);
  });

  it("keeps a send still in flight from touching the new session", async () => {
    sessions(["send-a", "send-b"]);
    let answer!: (v: unknown) => void;
    apiJSON.mockImplementation(() => new Promise((resolve) => (answer = resolve)));
    mount();
    await show("send-a");
    await type("Meant for A");
    await act(async () => proposeButton().click());
    await show("send-b");
    await type("Meant for B");
    expect(proposeButton().disabled).toBe(false);
    await act(async () => answer({}));
    expect(textarea().value).toBe("Meant for B");
    expect(host!.querySelector(".shared-view-notice")).toBeNull();
  });

  describe("reading position", () => {
    let turnHeight = 100;
    let viewport = 150;
    const resized: (() => void)[] = [];
    const tops = new WeakMap<Element, number>();
    const turnsIn = (el: Element) => Array.from(el.querySelectorAll("[data-turn-idx]"));

    // jsdom has no layout: give the transcript body a viewport of viewport px over turns of TURN px.
    beforeEach(() => {
      // Frozen timers: the position recorded once scrolling settles never fires, so only the
      // measurement made on the way out can be what comes back.
      vi.useFakeTimers();
      turnHeight = 100;
      viewport = 150;
      resized.length = 0;
      vi.stubGlobal(
        "ResizeObserver",
        class {
          constructor(cb: () => void) {
            resized.push(cb);
          }
          observe() {}
          disconnect() {}
        },
      );
      clearMarks();
      const proto = HTMLElement.prototype;
      vi.spyOn(proto, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
        const body = this.closest(".shared-view-body");
        const i = body ? turnsIn(body).indexOf(this) : -1;
        const top = i < 0 ? 0 : i * turnHeight - (tops.get(body!) ?? 0);
        return { top, bottom: top + (i < 0 ? viewport : turnHeight) } as DOMRect;
      });
      Object.defineProperty(proto, "scrollHeight", { configurable: true, get(this: Element) { return turnsIn(this).length * turnHeight; } });
      Object.defineProperty(proto, "clientHeight", { configurable: true, get: () => viewport });
      Object.defineProperty(proto, "scrollTop", {
        configurable: true,
        get(this: Element) { return tops.get(this) ?? 0; },
        set(this: Element, v: number) { tops.set(this, Math.max(0, Math.min(v, this.scrollHeight - viewport))); },
      });
    });
    afterEach(() => {
      vi.useRealTimers();
      vi.unstubAllGlobals();
      // unstubAllGlobals also drops the flag the outer beforeEach set on globalThis.
      (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
      vi.restoreAllMocks();
      for (const key of ["scrollHeight", "clientHeight", "scrollTop"]) delete (HTMLElement.prototype as unknown as Record<string, unknown>)[key];
    });

    function longSessions() {
      api.mockImplementation(async (path: string) => {
        if (path.includes("/handoff-proposals")) return { proposals: [] };
        // Turns alternate between roles so that each one stays a block of its own.
        const messages = Array.from({ length: 6 }, (_, i) => ({ role: i % 2 ? "assistant" : "user", idx: i + 1, text: `line ${i}` }));
        if (path.includes("/messages")) return { cursor: 10, firstLine: 0, hasMore: false, messages };
        return { sessions: [] };
      });
    }

    const body = () => host!.querySelector<HTMLDivElement>(".shared-view-body")!;
    async function readAt(top: number) {
      await act(async () => {
        body().scrollTop = top;
        body().dispatchEvent(new Event("scroll", { bubbles: true }));
      });
    }

    it("comes back to where it was left after a swap away and back", async () => {
      longSessions();
      mount();
      await show("pos-a");
      expect(body().scrollTop).toBe(450); // the tail
      await readAt(120);
      await show("pos-b");
      await show("pos-a");
      expect(body().scrollTop).toBe(120);
    });

    it("comes back to where it was left after the pane was closed", async () => {
      longSessions();
      mount();
      await show("shut-a");
      await readAt(120);
      close();
      // The cache alone has to land it. Only the transcript hangs: a handoff backlog read that never
      // settled would be joined by every later test (the store shares the read in flight).
      api.mockImplementation(async (path: string) => (path.includes("/messages") ? new Promise(() => {}) : { proposals: [] }));
      await show("shut-a");
      expect(body().scrollTop).toBe(120);
    });

    it("keeps the position while the heights have not arrived, under StrictMode", async () => {
      longSessions();
      mount();
      await show("late-height");
      await readAt(120);
      close();
      turnHeight = 20; // nothing to scroll yet, so the restore lands clamped
      await act(async () => root!.render(<StrictMode>{view("late-height")}</StrictMode>));
      turnHeight = 100;
      await act(async () => resized.forEach((cb) => cb()));
      expect(body().scrollTop).toBe(120);
    });

    it("does not take the restore's own scroll event for the tail while heights are arriving", async () => {
      longSessions();
      mount();
      await show("echo");
      await readAt(120);
      close();
      turnHeight = 30; // 30px of scroll: the restore lands clamped, at the bottom of what is there
      await show("echo");
      expect(body().scrollTop).toBe(30);
      await act(async () => void body().dispatchEvent(new Event("scroll", { bubbles: true })));
      turnHeight = 100;
      await act(async () => resized.forEach((cb) => cb()));
      expect(body().scrollTop).toBe(120);
    });

    // A jump to a mark or a pane-find hit scrolls the body without any input reaching it.
    async function jumpTo(top: number) {
      const target = turnsIn(body())[0] as HTMLElement;
      target.scrollIntoView = () => {
        body().scrollTop = top;
        body().dispatchEvent(new Event("scroll", { bubbles: true }));
      };
      await act(async () => jumpIntoView(target, { block: "center" }));
    }

    it("stays where a jump took a restored view when a late height arrives", async () => {
      longSessions();
      mount();
      await show("jump-held");
      await readAt(120);
      close();
      await show("jump-held");
      turnHeight = 110; // a height landed, and the observer has not run yet
      await jumpTo(220);
      await act(async () => resized.forEach((cb) => cb()));
      expect(body().scrollTop).toBe(220);
    });

    it("saves where a jump took a restored view", async () => {
      longSessions();
      mount();
      await show("jumped");
      await readAt(120);
      close();
      await show("jumped");
      await jumpTo(220);
      close();
      await show("jumped");
      expect(body().scrollTop).toBe(220);
    });

    it("follows the tail after a jump there, though a restore was on", async () => {
      longSessions();
      mount();
      await show("to-tail");
      await readAt(120);
      close();
      await show("to-tail");
      await jumpTo(420); // 30px short of the tail
      await act(async () => resized.forEach((cb) => cb())); // a late height must not pull it back
      expect(body().scrollTop).toBe(450);
    });

    it("saves the tail after a jump there, with no resize before leaving", async () => {
      longSessions();
      mount();
      await show("tail-shut");
      await readAt(120);
      close();
      await show("tail-shut");
      await jumpTo(420);
      close();
      await show("tail-shut");
      expect(body().scrollTop).toBe(450);
    });

    // Should a browser move the body for the reader without any input event (a scrollbar drag).
    it("ends the restore on a move with nothing resized", async () => {
      longSessions();
      mount();
      await show("silent");
      await readAt(120);
      close();
      await show("silent");
      await readAt(220);
      await act(async () => resized.forEach((cb) => cb()));
      expect(body().scrollTop).toBe(220);
      close();
      await show("silent");
      expect(body().scrollTop).toBe(220);
    });

    // Content that shrinks under a restore makes the browser clamp the view, to its bottom. The
    // view can be left before the observer puts the anchor back, with or without the clamp's
    // scroll event delivered.
    it.each([true, false])("keeps the position over a clamp by shorter content (scroll event: %s)", async (event) => {
      longSessions();
      mount();
      await show(`clamp-${event}`);
      await readAt(120);
      close();
      await show(`clamp-${event}`);
      turnHeight = 30;
      body().scrollTop = body().scrollTop; // the clamp: 30px of scroll left
      if (event) await act(async () => void body().dispatchEvent(new Event("scroll", { bubbles: true })));
      close();
      turnHeight = 100;
      await show(`clamp-${event}`);
      expect(body().scrollTop).toBe(120);
    });

    // A band above going, or the pane growing: the same content in a taller body.
    it("keeps restoring after a clamp by a taller viewport", async () => {
      longSessions();
      mount();
      await show("taller");
      await readAt(120);
      close();
      await show("taller");
      viewport = 550; // 50px of scroll left
      body().scrollTop = body().scrollTop; // the clamp
      await readAt(body().scrollTop); // and its scroll event
      viewport = 150;
      await act(async () => resized.forEach((cb) => cb()));
      expect(body().scrollTop).toBe(120);
    });

    it("keeps restoring after a clamp by shorter content reads as the tail", async () => {
      longSessions();
      mount();
      await show("clamp-held");
      await readAt(120);
      close();
      await show("clamp-held");
      turnHeight = 30;
      await readAt(body().scrollTop); // the clamp and its scroll event
      turnHeight = 100;
      await act(async () => resized.forEach((cb) => cb()));
      expect(body().scrollTop).toBe(120);
    });

    // A scrollbar drag or a key on the scroller never reaches the handlers inside it.
    it.each(["pointerdown", "keydown"])("ends the restore on a %s on the scroller", async (input) => {
      longSessions();
      mount();
      await show(`drag-${input}`);
      await readAt(120);
      close();
      await show(`drag-${input}`);
      await act(async () => void body().dispatchEvent(new Event(input, { bubbles: true })));
      await readAt(220);
      await act(async () => resized.forEach((cb) => cb())); // a late height must not pull them back
      expect(body().scrollTop).toBe(220);
      close();
      await show(`drag-${input}`);
      expect(body().scrollTop).toBe(220);
    });
  });
});

describe("SharedSessionView handoff poll guards (#4786)", () => {
  it("drops a proposal read for the previous session after a pane swaps sessions in place", async () => {
    let resolveOld!: (v: unknown) => void;
    let resolveNew!: (v: unknown) => void;
    api.mockImplementation(async (path: string) => {
      if (path.includes("/handoff-proposals")) {
        if (path.includes("catalog-old")) return new Promise((r) => (resolveOld = r));
        return new Promise((r) => (resolveNew = r));
      }
      if (path.includes("/messages")) return MESSAGES;
      return { sessions: [] };
    });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    const view = (id: string) => (
      <ConfirmProvider>
        <SharedSessionView sharedSessionId={id} />
      </ConfirmProvider>
    );
    await act(async () => root!.render(view("catalog-old")));
    await act(async () => root!.render(view("catalog-new")));
    await act(async () => {
      await Promise.resolve();
    });
    await act(async () =>
      resolveOld({ proposals: [{ id: "hp_old", title: "OLD-SESSION-CARD", prompt: "x", created_at: Date.parse("2026-08-18T10:02:00Z") }] }),
    );
    // The new session's read is still out: the old answer must not reach this surface.
    expect(host.textContent).not.toContain("OLD-SESSION-CARD");
    await act(async () => resolveNew(PROPOSALS));
    expect(host.textContent).toContain("残作業の続き");
  });
});

describe("SharedSessionView handoff poll beat", () => {
  it("restarts the period on a swap and the tick reads the new session", async () => {
    vi.useFakeTimers();
    try {
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
      const view = (id: string) => (
        <ConfirmProvider>
          <SharedSessionView sharedSessionId={id} />
        </ConfirmProvider>
      );
      // The first read of the new session answers late, with an older card; the tick's read answers
      // at once with the newer one.
      let resolveFirstNew!: (v: unknown) => void;
      let newReads = 0;
      const card = (title: string) => ({ proposals: [{ id: title, title, prompt: "x", created_at: Date.parse("2026-08-18T10:02:00Z") }] });
      api.mockImplementation(async (path: string) => {
        if (path.includes("catalog-new/handoff-proposals")) {
          return ++newReads === 1 ? new Promise((r) => (resolveFirstNew = r)) : card("NEWER-CARD");
        }
        if (path.includes("/handoff-proposals")) return card("OLD-SESSION-CARD");
        if (path.includes("/messages")) return MESSAGES;
        return { sessions: [] };
      });
      const reads = (id: string) => api.mock.calls.filter((c) => String(c[0]).includes(`${id}/handoff-proposals`)).length;
      await act(async () => root!.render(view("catalog-old")));
      await act(async () => void vi.advanceTimersByTime(2500));
      await act(async () => root!.render(view("catalog-new")));
      expect(reads("catalog-new")).toBe(1);
      await act(async () => void vi.advanceTimersByTime(2500)); // the period of the session left ends
      expect(reads("catalog-new")).toBe(1);
      await act(async () => void vi.advanceTimersByTime(2500));
      expect(reads("catalog-new")).toBe(2);
      expect(reads("catalog-old")).toBe(1);
      expect(host.textContent).toContain("NEWER-CARD");
      await act(async () => resolveFirstNew(card("STALE-CARD")));
      expect(host.textContent).toContain("NEWER-CARD");
      expect(host.textContent).not.toContain("STALE-CARD");
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("SharedSessionView handoff proposals", () => {
  it("shows the proposal title and prompt", async () => {
    const el = await render();
    const card = el.querySelector(".mirror-handoff");
    expect(card).toBeTruthy();
    expect(card!.textContent).toContain("残作業の続き");
    expect(card!.querySelector(".mirror-handoff-prompt")?.textContent).toBe("未完了: 表示の実装。次はここから。");
  });

  it("shows no edit, discard or launch control (the recipient has no such capability)", async () => {
    const el = await render();
    expect(el.querySelector(".mirror-handoff-actions")).toBeNull();
    expect(el.querySelector(".mirror-handoff")!.querySelectorAll("button, textarea, input").length).toBe(0);
  });

  it("places the card after the conversation up to that point, not pinned to the end where later turns would be hidden", async () => {
    const el = await render();
    const nodes = [...el.querySelectorAll(".mirror-turn, .mirror-handoff")];
    expect(nodes.at(-1)?.classList.contains("mirror-handoff")).toBe(true);
    expect(nodes.length).toBeGreaterThan(1);
  });
});

// A handoff received from another member (docs/log/77). The "a handoff arrived"
// notification leads to this surface, so without a way to accept here whoever pressed it
// reaches a dead end — the only entry point used to be the rail heading icon.
describe("SharedSessionView received handoffs", () => {
  const OFFER: HandoffOffer = {
    id: "ho_1",
    sessionId: "catalog-1", // shared-catalog id = this surface's sharedSessionId
    sessionName: "sess-a",
    recipientUserKey: "b@example.com",
    ownerUserKey: "a@example.com",
    title: "残作業の続き",
    status: "pending",
    branch: "feature/x",
    repoRemote: "https://github.com/k-k1/agent-fleet.git",
    headSha: "0123456789ab",
    prompt: "未完了: 表示の実装。次はここから。",
  };
  const withOffer = (offer: HandoffOffer | null) =>
    api.mockImplementation(async (path: string) => {
      if (path.includes("session-handoff-offers/received")) return { offers: offer ? [offer] : [] };
      if (path.includes("session-handoff-offers")) return { offers: [] };
      if (path.includes("/handoff-proposals")) return { proposals: [] };
      if (path.includes("/messages")) return MESSAGES;
      return { sessions: [] };
    });

  // This surface fetches the offers itself, so the banner appears even in a detached tab
  // with no rail; reset the store between tests.
  afterEach(() => useHandoffStore.setState({ owned: [], received: [] }));

  async function renderWithToast() {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => {
      // Accepting rides on the launch path, so the row requires a toast — rendered in the
      // same context as the inbox.
      root!.render(
        <ToastProvider>
<ConfirmProvider>
          <SharedSessionView sharedSessionId="catalog-1" />
        </ConfirmProvider>
</ToastProvider>,
      );
    });
    // Transcript, proposals and inbox all arrive on separate polls (the inbox does two in a
    // Promise.all).
    await act(async () => {
      for (let i = 0; i < 4; i++) await Promise.resolve();
    });
    return host;
  }

  it("shows the banner and a way to accept when an unprocessed offer is addressed to me", async () => {
    withOffer(OFFER);
    const el = await renderWithToast();
    const banner = el.querySelector(".shared-view-handoff");
    expect(banner).toBeTruthy();
    expect(banner!.textContent).toContain("a@example.com");
    // The banner button has to reach the inbox (accept / decline). Modal portals directly
    // under body.
    await act(async () => {
      banner!.querySelector("button")!.click();
    });
    const modal = document.body.querySelector(".ui-modal");
    expect(modal).toBeTruthy();
    expect(modal!.textContent).toContain("未完了: 表示の実装。次はここから。");
    // Accept and decline, two of them; the wording is locale-dependent, so assert structure.
    expect(modal!.querySelectorAll(".handoff-inbox-actions button").length).toBe(2);
  });

  it("names the sender on the banner by e-mail, not by the internal key (#2075)", async () => {
    withOffer({ ...OFFER, ownerUserKey: "a-example-com", ownerEmail: "a@example.com" });
    const el = await renderWithToast();
    const banner = el.querySelector(".shared-view-handoff");
    expect(banner!.textContent).toContain("a@example.com");
    expect(banner!.textContent).not.toContain("a-example-com");
  });

  it("shows nothing for a handoff addressed to another session", async () => {
    withOffer({ ...OFFER, sessionId: "catalog-2" });
    const el = await renderWithToast();
    expect(el.querySelector(".shared-view-handoff")).toBeNull();
  });
});

// A pending AskUserQuestion. While the modal is open the owner's Agent keeps the question
// out of the transcript (messages), stops the cursor before it and returns it separately as
// pendingQuestions. Without rendering that, the recipient sees nothing for exactly as long
// as the question is up.
describe("SharedSessionView pending question", () => {
  const PENDING = {
    ...MESSAGES,
    // The real shape: a pending question is absent from messages.
    pendingText: "方式が2つあります",
    pendingQuestions: [
      {
        header: "方式",
        question: "どちらにしますか",
        options: [
          { label: "A 案", description: "既存を拡張する" },
          { label: "B 案", description: "作り直す", preview: "+--+\n|  |\n+--+" },
        ],
      },
    ],
  };
  const withPending = () =>
    api.mockImplementation(async (path: string) => {
      if (path.includes("/handoff-proposals")) return { proposals: [] };
      if (path.includes("/messages")) return PENDING;
      return { sessions: [] };
    });

  it("shows the question and its options, preview included", async () => {
    withPending();
    const el = await render();
    const card = el.querySelector(".mt-question");
    expect(card).toBeTruthy();
    expect(card!.textContent).toContain("どちらにしますか");
    expect([...card!.querySelectorAll(".mq-opt")].map((o) => o.textContent)).toEqual([
      expect.stringContaining("A 案"),
      expect.stringContaining("B 案"),
    ]);
    expect(card!.querySelector(".mq-opt-preview")?.textContent).toContain("+--+");
    // The prose that ran just before the question comes along too; the card alone gives no
    // idea what it is about.
    expect(el.textContent).toContain("方式が2つあります");
  });

  it("shows a question that is in the transcript as well once", async () => {
    const question = PENDING.pendingQuestions[0];
    api.mockImplementation(async (path: string) => {
      if (path.includes("/handoff-proposals")) return { proposals: [] };
      if (path.includes("/messages")) {
        return {
          ...PENDING,
          messages: [
            { role: "assistant", idx: 90, parts: [{ kind: "question", qid: "call_a", questions: [question] }] },
            { role: "assistant", idx: 91, parts: [{ kind: "text", text: "meanwhile" }] },
          ],
          pendingQuestions: [{ ...question, id: "call_a" }],
        };
      }
      return { sessions: [] };
    });
    const el = await render("question-in-both");
    expect(el.textContent).toContain("meanwhile");
    expect(el.querySelectorAll(".mt-question")).toHaveLength(1);
  });

  it("keeps the work open while the question's turn runs on, and folds it after", async () => {
    const turn = {
      role: "assistant", idx: 90,
      parts: [{ kind: "tool", tool: "exec_command", info: "ls -la" }, { kind: "text", text: "a final answer" }],
    };
    const folded = async (id: string, turnRunning: boolean) => {
      api.mockImplementation(async (path: string) => {
        if (path.includes("/handoff-proposals")) return { proposals: [] };
        if (path.includes("/messages")) return { ...MESSAGES, status: "question", turnRunning, messages: [turn] };
        return { sessions: [] };
      });
      const el = await render(id);
      return !!el.querySelector(".mt-work");
    };
    expect(await folded("runs-on", true)).toBe(false);
    expect(await folded("ended", false)).toBe(true);
  });

  it("offers no way to answer (the owner answers)", async () => {
    withPending();
    const el = await render();
    const card = el.querySelector(".mt-question")!;
    expect(card.querySelector(".mq-submit")).toBeNull();
    expect(card.querySelector(".mq-freetext")).toBeNull();
    expect([...card.querySelectorAll("button")].every((b) => (b as HTMLButtonElement).disabled)).toBe(true);
    // Unresolved, so there is no "answered" badge either.
    expect(card.querySelector(".mq-done")).toBeNull();
  });

  it("does not collapse to \"no history\" when the transcript is empty", async () => {
    api.mockImplementation(async (path: string) => {
      if (path.includes("/handoff-proposals")) return { proposals: [] };
      if (path.includes("/messages")) return { ...PENDING, messages: [] };
      return { sessions: [] };
    });
    const el = await render();
    expect(el.querySelector(".mt-question")).toBeTruthy();
    expect(el.querySelector(".mirror-empty")).toBeNull();
  });

  it("drops the card once the question is resolved", async () => {
    withPending();
    vi.useFakeTimers();
    try {
      const el = await render();
      expect(el.querySelector(".mt-question")).toBeTruthy();
      // No pendingQuestions in the next poll means the modal is gone. Keeping the previous
      // value would leave the card sitting in the recipient's view alone, after the owner
      // already answered.
      api.mockImplementation(async (path: string) => {
        if (path.includes("/handoff-proposals")) return { proposals: [] };
        if (path.includes("/messages")) return MESSAGES;
        return { sessions: [] };
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(3100); // POLL_IDLE
      });
      expect(el.querySelector(".mt-question")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
});
