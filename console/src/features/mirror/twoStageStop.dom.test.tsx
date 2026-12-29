// The chat's two-stage stop (ADR 0105), driven through the whole MirrorView against a stubbed
// Agent. The branches live in MirrorView's wiring — which guard a stop passes, when the stop
// row is drawn, what a notice restores — so mounting the parts alone would prove the parts and
// leave the wiring untested. The Agent's answers are the frozen wire fixture the Go side tests
// against too (workspace/agent/testdata/stop-queue-wire.json).
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";

import { MirrorView } from "./MirrorView.tsx";
import { Pane } from "../panes/Pane.tsx";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { t } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";
import type { PaneView } from "../../layout/types.ts";
import { sendEchoKey, sweptDiscards, updateSendEchoes } from "./parts/sendEcho.ts";
import { useSendQueueStore } from "./sendQueue/store.ts";

// eslint-disable-next-line @typescript-eslint/no-explicit-any
type Json = any;
// Resolved from the working directory: the Console tests always run from console/ (AGENTS.md),
// and under the dom project import.meta.url does not survive fileURLToPath at module scope.
const fixture: Json = JSON.parse(
  readFileSync(resolve(process.cwd(), "../workspace/agent/testdata/stop-queue-wire.json"), "utf8"),
);
const T = fixture.turn;
const M = fixture.messages;

const SESSION = "fixture-session";

// What the stubbed Agent answers. `messages` is the poll body; `turn` answers each POST /turn
// by op (a function may hold the answer back to model a request still in flight).
let messages: Json;
let turn: (body: Json) => Promise<{ status: number; body: Json }>;
let turnBodies: Json[];
let respondBodies: Json[];
let polls = 0;

const answer = (c: { status: number; response: Json }) => Promise.resolve({ status: c.status, body: c.response });

function stubFetch() {
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const json = (status: number, body: Json) =>
      new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    // Any session's poll: a test may switch the pane to a second one.
    if (url.includes(`/messages`)) {
      polls++;
      return json(200, { cursor: 1, alive: true, ...messages });
    }
    if (url.includes(`/sessions/${SESSION}/turn`)) {
      const body = JSON.parse(String(init?.body ?? "{}"));
      turnBodies.push(body);
      const r = await turn(body);
      return json(r.status, r.body);
    }
    if (url.includes(`/sessions/${SESSION}/respond`)) {
      respondBodies.push(JSON.parse(String(init?.body ?? "{}")));
      return json(200, {});
    }
    return json(200, {});
  });
}

let root: Root | null = null;
let host: HTMLDivElement | null = null;

const meta = (driver: "managed" | "tui"): Session =>
  ({ name: SESSION, kind: driver === "managed" ? "codex" : "claude", driver, alive: true }) as unknown as Session;

async function mount(driver: "managed" | "tui" = "managed", onToggleMirror = (_mirror: boolean) => {}) {
  await mountView(<MirrorView paneId="p1" session={SESSION} sessionMeta={meta(driver)} active mirror onToggleMirror={onToggleMirror} />);
}

async function mountView(view: ReactNode) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>{view}</ConfirmProvider>
      </ToastProvider>,
    );
  });
  await settle();
}

// Lets the poll's fetch resolve and React commit what it set.
async function settle(rounds = 5) {
  for (let i = 0; i < rounds; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
}

// repoll waits, in real time, until the mirror has fetched /messages again and applied it. The
// poll runs every 1.2-3 s, so a test that needs a later poll to have happened must wait for
// one: settling React alone would pass without the poll it claims to test ever running.
async function repoll() {
  const n = polls;
  for (let i = 0; i < 100 && polls === n; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 50));
    });
  }
  if (polls === n) throw new Error("no poll came");
  await settle(3);
}

async function until(cond: () => boolean, what: string) {
  for (let i = 0; i < 50; i++) {
    if (cond()) return;
    await settle(1);
  }
  throw new Error("timed out waiting for " + what);
}

const QUESTION = { id: "q1", question: "Which?", options: [{ label: "A" }, { label: "B" }] };

const $ = <E extends Element = HTMLElement>(sel: string) => document.querySelector<E>(sel);
const $$ = (sel: string) => Array.from(document.querySelectorAll<HTMLElement>(sel));
const click = async (el: Element | null) => {
  expect(el, "element to click").toBeTruthy();
  await act(async () => (el as HTMLElement).click());
  await settle(2);
};
const composer = () => $<HTMLTextAreaElement>("textarea");
async function typeDraft(text: string) {
  await act(async () => {
    const el = composer()!;
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, text);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
// Empties the composer the way typing does: React owns the value property, so the write has to
// go through the native setter for onChange to fire. The staged attachment chips go too.
async function clearComposer() {
  await typeDraft("");
  for (const x of $$(".ma-del")) await click(x);
  await settle(2);
}
const toasts = () => $$(".ui-toast-msg").map((e) => e.textContent || "");

beforeEach(() => {
  localStorage.clear();
  turnBodies = [];
  respondBodies = [];
  // Both are module-level per session name, and every test uses the same name.
  updateSendEchoes(sendEchoKey(SESSION), () => []);
  sweptDiscards.clear();
  useSendQueueStore.setState({ bySession: {}, paused: {}, gate: {} });
  messages = { status: "working", messages: [] };
  turn = () => answer(T.interrupt_first);
  useWorkspaceStore.setState({ state: "running" });
  stubFetch();
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
});

it("opens the terminal for a connector sign-in and restores the composer after dismissal", async () => {
  const toggle = vi.fn();
  messages = { ...messages, status: "working", terminalState: "connector_sign_in" };
  await mount("tui", toggle);
  expect(composer()).toBeNull();
  expect(host?.textContent).toContain(t("mirror.connector_sign_in_hint"));
  await click($(".mirror-compose-resume button"));
  expect(toggle).toHaveBeenCalledWith(false);
  expect(turnBodies).toEqual([]);
  delete messages.terminalState;
  await repoll();
  expect(composer()).not.toBeNull();
  expect(host?.textContent).not.toContain(t("mirror.connector_sign_in_hint"));
});

it("sends the member to the terminal for agy's first-run setup and restores the composer after it", async () => {
  const toggle = vi.fn();
  messages = { ...messages, status: "permission", terminalState: "agy_setup" };
  await mount("tui", toggle);
  expect(composer()).toBeNull();
  expect(host?.textContent).toContain(t("mirror.agy_setup_hint"));
  await click($(".mirror-compose-resume button"));
  expect(toggle).toHaveBeenCalledWith(false);
  expect(turnBodies).toEqual([]);
  delete messages.terminalState;
  messages = { ...messages, status: "idle" };
  await repoll();
  expect(composer()).not.toBeNull();
  expect(host?.textContent).not.toContain(t("mirror.agy_setup_hint"));
});

describe("stop button", () => {
  it("stays pressable while a stop is in flight, and a second press sends a second stop", async () => {
    let release!: () => void;
    turn = () =>
      new Promise((res) => {
        release = () => res({ status: T.interrupt_first.status, body: T.interrupt_first.response });
      });
    await mount();
    const stop = $<HTMLButtonElement>(".mirror-stop");
    await click(stop);
    expect(turnBodies).toEqual([T.interrupt_first.request]);
    // The first answer has not come back: this is when the second stop is needed.
    expect($<HTMLButtonElement>(".mirror-stop")!.disabled).toBe(false);
    turn = () => answer(T.interrupt_second);
    await click($(".mirror-stop"));
    expect(turnBodies).toEqual([T.interrupt_first.request, T.interrupt_second.request]);
    release();
    await settle();
  });

  it("says a second press also stops what the queue starts (Managed)", async () => {
    await mount();
    expect($(".mirror-stop")!.title).toMatch(/もう一度|again/);
  });

  it("tells the member a first stop let the queue go on", async () => {
    messages = { status: "working", messages: [], ...M.working };
    await mount();
    await click($(".mirror-stop"));
    await until(() => toasts().some((t) => /キューの入力が続けて|queued input starts next/.test(t)), "first-stop toast");
  });
});

describe("stop and discard the queue", () => {
  it("is in the menu while running even when the chat sees no queue, and sends discard_queue", async () => {
    turn = () => answer(T.interrupt_discard_queue_nothing_queued);
    await mount();
    const more = $(".mirror-stop-more");
    expect(more).toBeTruthy();
    expect(more!.classList.contains("mirror-stop-hot")).toBe(false);
    await click(more);
    await click($(".mirror-stop-menu .ui-menu-item"));
    expect(turnBodies).toEqual([T.interrupt_discard_queue_nothing_queued.request]);
  });

  it("is emphasised, with the count, while the chat sees a queue", async () => {
    messages = { status: "working", messages: [], ...M.working };
    await mount();
    const more = $(".mirror-stop-more")!;
    expect(more.classList.contains("mirror-stop-hot")).toBe(true);
    expect(more.textContent).toContain("3");
  });

  it("is reachable while the session is idle with something still queued", async () => {
    messages = { status: "idle", messages: [], queuedItems: M.held_by_the_runtime.queuedItems };
    await mount();
    expect($(".mirror-stop-more")).toBeTruthy();
  });

  it("is reachable while a question card is shown, with nothing queued", async () => {
    // A pending question reads status "question", not "working": nothing but the question
    // itself keeps the brake on screen here.
    messages = { status: "question", messages: [], pendingQuestions: [QUESTION] };
    await mount();
    expect($(".mq-cancel")).toBeTruthy(); // the card is up
    expect($(".mirror-stop")).toBeTruthy();
    expect($(".mirror-stop-more")).toBeTruthy();
    expect($(".mirror-stop-more")!.classList.contains("mirror-stop-hot")).toBe(false);
  });

  it("shows the queue behind a question with its actions, and emphasises the brake", async () => {
    // queuedItems now comes whenever the runtime is up and holds a queue — a codex question
    // with input queued behind it included.
    messages = { status: "question", messages: [], pendingQuestions: [QUESTION], queuedItems: M.working.queuedItems };
    await mount();
    expect($(".mq-cancel")).toBeTruthy();
    expect($$(".mirror-turn.user")).toHaveLength(3);
    expect($$(".mt-queue-remove")).toHaveLength(2);
    const more = $(".mirror-stop-more")!;
    expect(more.classList.contains("mirror-stop-hot")).toBe(true);
    expect(more.textContent).toContain("3");
  });

  it("a Managed question's Cancel declines it through /respond, never as a stop", async () => {
    messages = { status: "question", messages: [], pendingQuestions: [QUESTION], queuedItems: M.working.queuedItems };
    await mount();
    await click($(".mq-cancel"));
    expect(respondBodies).toEqual([{ id: "q1", decision: "cancel" }]);
    expect(turnBodies).toEqual([]);
  });

  it("is not offered on Terminal (CLI), whose queue lives in the CLI", async () => {
    messages = { status: "working", messages: [], queuedPrompts: ["then deploy it"] };
    await mount("tui");
    expect($(".mirror-stop")).toBeTruthy();
    expect($(".mirror-stop-more")).toBeNull();
    await click($(".mirror-stop"));
    expect(turnBodies).toEqual([{ op: "interrupt" }]);
  });

  // claude puts a prompt stopped before its first reply byte back into its own input box; the
  // Agent takes it out (or the next send is glued to it) and hands it here (issue #3290).
  it("puts the prompt a Terminal stop took back into the empty input box", async () => {
    turn = () => answer(T.interrupt_tui_restored);
    await mount("tui");
    await clearComposer();
    await click($(".mirror-stop"));
    expect(turnBodies).toEqual([T.interrupt_tui_restored.request]);
    expect(composer()!.value).toBe(T.interrupt_tui_restored.response.restored);
    expect(toasts()).toEqual([]);
  });

  // A launch or a Terminal send writes the attachment paths into the prompt, so that is what a
  // stop hands back.
  it("puts a taken-back prompt's attachments on the composer as chips", async () => {
    const path = "/home/dev/.cache/agent-fleet/pasted/k/paste-1-build.log";
    turn = () => answer({
      ...T.interrupt_tui_restored,
      response: { ...T.interrupt_tui_restored.response, restored: `read it Open the following file(s) with the Read tool: ${path}` },
    });
    await mount("tui");
    await clearComposer();
    await click($(".mirror-stop"));
    expect(composer()!.value).toBe("read it");
    expect($(".mirror-attach")?.textContent).toContain("paste-1-build.log");
  });

  // The composer is judged when the answer arrives, not when Stop was pressed.
  const typeInto = async (text: string) => {
    await act(async () => {
      const el = composer()!;
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, text);
      el.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle(2);
  };
  const holdStop = () => {
    let release!: () => void;
    turn = () =>
      new Promise((res) => {
        release = () => res({ status: T.interrupt_tui_restored.status, body: T.interrupt_tui_restored.response });
      });
    return () => release();
  };

  it("keeps what was typed while the stop was in flight, and says where the stopped prompt went", async () => {
    const release = holdStop();
    await mount("tui");
    await clearComposer();
    await click($(".mirror-stop"));
    await typeInto("my next message");
    release();
    await settle();
    expect(composer()!.value).toBe("my next message");
    expect(toasts().length).toBe(1);
  });

  it("restores into a composer emptied while the stop was in flight", async () => {
    const release = holdStop();
    await mount("tui");
    await typeInto("a draft");
    await click($(".mirror-stop"));
    await clearComposer();
    release();
    await settle();
    expect(composer()!.value).toBe(T.interrupt_tui_restored.response.restored);
    expect(toasts()).toEqual([]);
  });

  it("does not put a stopped prompt into another session the pane switched to meanwhile", async () => {
    const release = holdStop();
    await mount("tui");
    await clearComposer();
    await click($(".mirror-stop"));
    await act(async () => {
      root!.render(
        <ToastProvider>
<ConfirmProvider>
          <MirrorView paneId="p1" session="other-session" sessionMeta={{ ...meta("tui"), name: "other-session" } as Session} active mirror onToggleMirror={() => {}} />
        </ConfirmProvider>
</ToastProvider>,
      );
    });
    await settle();
    await clearComposer();
    release();
    await settle();
    expect(composer()!.value).toBe("");
  });

  it("keeps Terminal (CLI)'s stop out from under a question, whose Cancel owns the Esc", async () => {
    messages = {
      status: "working",
      messages: [],
      pendingQuestions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }],
    };
    await mount("tui");
    expect($(".mirror-stop")).toBeNull();
  });
});

describe("queued bubbles", () => {
  it.each(["queued", "cancel_pending"])("removes saved Pi input in state %s from a stopped pane", async (state) => {
    const view: PaneView = { id: "p1", session: SESSION, content: { kind: "terminal", chat: true }, wrap: null };
    const stopped: Session = { ...meta("managed"), kind: "pi", alive: false };
    messages = { status: "idle", alive: false, messages: [], queuedItems: [T.remove.response.removed] };
    messages.queuedItems[0] = {
      ...messages.queuedItems[0],
      state,
      reason: state === "cancel_pending" ? "cancellation_pending" : undefined,
    };
    turn = () => {
      messages.queuedItems = [];
      return answer(T.remove);
    };
    const noop = () => {};
    await mountView(
      <Pane
        pane={view}
        cell={{ id: "c1", selectedViewId: view.id, views: [view] }}
        sessionMeta={stopped}
        onActivate={noop}
        onClose={noop}
        onSwap={noop}
        onDropSplit={noop}
      />,
    );
    expect(composer()).toBeNull();
    expect($(".mt-queue-restore")).toBeNull();
    if (state === "cancel_pending") {
      expect($(".mt-pending")?.textContent).toContain(t("mirror.queued_cancel_pending"));
      expect($(".mt-queue-remove")?.textContent).toContain(t("mirror.queued_remove_retry"));
    }
    await click($(".mt-queue-remove"));
    expect(turnBodies).toEqual([T.remove.request]);
    await repoll();
    expect($(".mt-queue-remove")).toBeNull();
    expect(composer()).toBeNull();
  });

  it("offer back-to-input and remove on still-queued entries only", async () => {
    messages = { status: "working", messages: [], ...M.working };
    await mount();
    const bubbles = $$(".mirror-turn.user");
    expect(bubbles).toHaveLength(3); // one per entry, never folded together
    const acts = (sel: string) => bubbles.map((b) => b.querySelectorAll(sel).length);
    // cm_a is committed; af_c (a peer) and cm_b (discord, the member) are still queued. Only
    // the member's own input may go back into the input box; any queued entry may be removed.
    expect(acts(".mt-queue-remove")).toEqual([0, 1, 1]);
    expect(acts(".mt-queue-restore")).toEqual([0, 0, 1]);
    // A queued peer message wears its origin badge before it runs.
    expect(bubbles[1].classList.contains("from-peer")).toBe(true);
  });

  it("puts the text back into the input box only once remove succeeded", async () => {
    messages = { status: "working", messages: [], ...M.working };
    turn = () => answer(T.remove);
    await mount();
    const bubble = $$(".mirror-turn.user")[2];
    await click(bubble.querySelector(".mt-queue-act"));
    expect(turnBodies).toEqual([T.remove.request]);
    expect(composer()!.value).toBe(T.remove.response.removed.text);
  });

  it("leaves the input box alone and says so when the entry already started", async () => {
    messages = { status: "working", messages: [], ...M.working };
    turn = () => answer(T.remove_already_started);
    await mount();
    await click($$(".mirror-turn.user")[2].querySelector(".mt-queue-act"));
    expect(composer()!.value).toBe("");
    await until(() => toasts().some((t) => /すでに始まって|already started/.test(t)), "already_started toast");
  });

  it("has no actions without queuedItems (an older Agent, or Terminal)", async () => {
    messages = { status: "working", messages: [], queuedPrompts: M.working.queuedPrompts };
    await mount();
    expect($$(".mirror-turn.user").length).toBeGreaterThan(0);
    expect($$(".mt-queue-act")).toHaveLength(0);
  });
});

describe("discard notice", () => {
  it("warns that an unconfirmed prompt may have reached Muse and restores it without sending", async () => {
    const d = M.idle_after_a_second_stop.discardedInputs[0];
    const prompt = d.items.find((item: Json) => item.origin.kind === "member");
    messages = {
      status: "idle",
      messages: [],
      discardedInputs: [{ ...d, reason: "delivery_unconfirmed", items: [prompt] }],
    };
    turn = () => answer(T.dismiss_discard);
    await mount();
    expect($(".mirror-discard")!.textContent).toMatch(/Muse に届いている可能性|may already have reached Muse/);
    expect($(".mirror-discard")!.textContent).toMatch(/再送する前に会話履歴を確認|Check the transcript before sending/);
    await click($(".md-restore"));
    expect(composer()!.value).toBe("look at this");
    expect(turnBodies).toEqual([{ op: "dismiss_discard", id: d.id }]);
  });

  it("counts what was discarded, lists other origins, and restores the member's input one at a time", async () => {
    messages = { status: "idle", messages: [], ...M.idle_after_a_second_stop };
    turn = (b) => answer(b.op === "dismiss_discard" ? T.dismiss_discard : T.interrupt_first);
    await mount();
    const notice = $(".mirror-discard")!;
    expect(notice.textContent).toMatch(/6 件を捨てました|6 queued inputs were discarded/);
    // Member input is member + discord/slack: cm_d and af_i. The rest are listed by origin.
    expect($$(".mirror-discard .md-item")).toHaveLength(1 + 4);
    await click($(".md-restore"));
    expect(composer()!.value).toBe("look at this");
    expect($$(".ma-chip").length).toBe(1); // its attachment came back too
    // The next one waits for an empty input box rather than overwriting it.
    expect($<HTMLButtonElement>(".md-restore")!.disabled).toBe(true);
  });

  it("dismisses only once the last of the member's inputs is back, not after the first", async () => {
    messages = { status: "idle", messages: [], ...M.idle_after_a_second_stop };
    turn = () => answer(T.dismiss_discard);
    await mount();
    await click($(".md-restore"));
    expect(composer()!.value).toBe("look at this");
    // One of two is back. Dismissing now would lose the other on the server if the tab closed.
    expect(turnBodies).toEqual([]);
    await clearComposer();
    await click($(".md-restore"));
    expect(composer()!.value).toBe("from slack");
    expect(turnBodies).toEqual([{ op: "dismiss_discard", id: "dsc_0002" }]);
    expect($(".mirror-discard")).toBeNull();
  });

  it("stays shown for the rest after the poll no longer carries the dismissed discard", async () => {
    messages = { status: "idle", messages: [], ...M.idle_after_a_second_stop };
    turn = () => answer(T.dismiss_discard);
    await mount();
    await click($(".md-restore"));
    messages = { status: "idle", messages: [] };
    await repoll();
    expect($(".mirror-discard")).toBeTruthy();
  });

  it("closing dismisses it once and hides it even if a stale poll still carries it", async () => {
    messages = { status: "working", messages: [], ...M.working };
    turn = () => answer(T.dismiss_discard);
    await mount();
    expect($(".mirror-discard")).toBeTruthy();
    await click($(".md-close"));
    expect(turnBodies).toEqual([T.dismiss_discard.request]);
    await repoll(); // still carries the discard
    expect($(".mirror-discard")).toBeNull();
  });

  it("words a first stop's discard as stopped before sending", async () => {
    messages = { status: "idle", messages: [], discardedInputs: [T.interrupt_first_stops_unsent_start.response.discard] };
    await mount();
    expect($(".mirror-discard .md-msg")!.textContent).toMatch(/送る前に止めました。1 件を戻せます|Stopped before it was sent\. 1 input/);
  });

  it("sweeps the Pending echo of an input a discard threw away, once", async () => {
    messages = { status: "working", messages: [] };
    turn = () => Promise.resolve({ status: 200, body: { sent: SESSION, op: "steer" } });
    await mount();
    const send = async (text: string) => {
      await act(async () => {
        const el = composer()!;
        Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, text);
        el.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await click($(".mirror-send"));
    };
    await send("just sent");
    expect($$(".mirror-turn.user .mt-pending")).toHaveLength(1);
    messages = { status: "idle", messages: [], discardedInputs: [T.interrupt_first_stops_unsent_start.response.discard] };
    await repoll();
    expect($$(".mirror-turn.user")).toHaveLength(0);
    // The member puts it back and sends it again: the still-listed discard must not eat it. The
    // session now reads working, so the next poll is a new payload and is applied in full.
    await send("just sent");
    messages = { ...messages, status: "working" };
    await repoll();
    expect($$(".mirror-turn.user .mt-pending")).toHaveLength(1);
  });

  it("is not shown on Terminal (CLI)", async () => {
    messages = { status: "idle", messages: [], ...M.idle_after_a_second_stop };
    await mount("tui");
    expect($(".mirror-discard")).toBeNull();
  });
});

describe("a Pending echo of a prompt with invisible characters", () => {
  const sendText = async (text: string) => {
    await act(async () => {
      const el = composer()!;
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, text);
      el.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click($(".mirror-send"));
  };
  // claude logs the prompt without the zero-width space; codex logs it as sent.
  it.each([
    ["tui", "claude", 0],
    ["managed", "codex", 1],
  ] as const)("on %s (%s) lands on the turn without them: %i left Pending", async (driver, _kind, left) => {
    messages = { status: "working", messages: [] };
    turn = () => Promise.resolve({ status: 200, body: { sent: SESSION, op: "steer" } });
    await mount(driver);
    await sendText("x\u200by");
    expect($$(".mirror-turn.user .mt-pending")).toHaveLength(1);
    messages = { status: "idle", messages: [{ role: "user", text: "xy", idx: 5 }] };
    await repoll();
    expect($$(".mirror-turn.user .mt-pending")).toHaveLength(left);
  });
});

describe("a prompt left in the terminal's input box", () => {
  // Not an unconfirmed delivery: no echo with a resend action. The draft still comes back (the
  // text may not be in the terminal at all: a dialog can drop the paste), and the Agent's own
  // guidance is shown, which says to check the terminal before sending again.
  it("restores the draft with the terminal guidance and offers no resend", async () => {
    messages = { status: "idle", messages: [] };
    turn = async () => ({ status: 409, body: { error: { code: "prompt_left_in_box", message: "left in the box" } } });
    await mount();
    await typeDraft("typed but not submitted");
    await click($(".mirror-send"));
    expect(composer()!.value).toBe("typed but not submitted");
    expect(toasts().join("\n")).toMatch(/入力欄に残っている可能性|may still be in the terminal/);
    expect($(".mt-unconfirmed")).toBeNull();
    expect($(".mt-resend")).toBeNull();
    expect($(".mirror-turn.user")).toBeNull();
  });

  it("restores the draft for a refusal that sent nothing", async () => {
    messages = { status: "idle", messages: [] };
    turn = async () => ({ status: 409, body: { error: { code: "terminal_busy", message: "busy" } } });
    await mount();
    await typeDraft("refused text");
    await click($(".mirror-send"));
    expect(composer()!.value).toBe("refused text");
  });
});

describe("unconfirmed chat delivery", () => {
  const unconfirmed = { status: 502, body: { error: { code: "delivery_unconfirmed" } } };
  const refused = { status: 409, body: { error: { code: "terminal_busy" } } };
  const accepted = { status: 200, body: { sent: SESSION, op: "start" } };
  const resend = () => $<HTMLButtonElement>(".mt-resend button");

  it("holds a prompt in the conversation and sends it again only by an explicit action", async () => {
    messages = { status: "idle", messages: [] };
    turn = async () => unconfirmed;
    await mount();
    await typeDraft("maybe delivered");
    await click($(".mirror-send"));
    expect(composer()!.value).toBe("");
    expect($(".mt-unconfirmed")?.textContent).toMatch(/送信を確認|unconfirmed/i);
    expect($(".mirror-turn.user")?.textContent).toContain("maybe delivered");
    await typeDraft("another draft");
    await repoll();
    // Every retry carries the first send's id, so the Agent can tell it from a new input.
    const sent = { op: "start", prompt: "maybe delivered", clientMessageID: expect.stringMatching(/^msg_console_/) };
    expect(turnBodies).toEqual([sent]);
    const id = (turnBodies[0] as { clientMessageID: string }).clientMessageID;

    turn = async () => refused;
    await click(resend());
    expect(resend()).toBeTruthy();
    expect(composer()!.value).toBe("another draft");

    let acknowledge!: () => void;
    turn = () => new Promise((resolve) => { acknowledge = () => resolve(accepted); });
    await act(async () => {
      resend()!.click();
      resend()!.click();
    });
    expect(resend()?.disabled).toBe(true);
    expect(turnBodies).toEqual(Array(3).fill({ ...sent, clientMessageID: id }));
    await act(async () => acknowledge());
    expect(resend()).toBeNull();
    expect($(".mt-unconfirmed")).toBeNull();
    expect($(".mirror-turn.user .mt-pending")).toBeTruthy();
    expect(composer()!.value).toBe("another draft");
  });

  it("settles against the matching user turn while an unrelated error leaves the warning visible", async () => {
    messages = { status: "idle", messages: [{ role: "user", text: "same text", idx: 1 }] };
    turn = async () => unconfirmed;
    await mount();
    await typeDraft("same text");
    await click($(".mirror-send"));
    messages = { status: "idle", messages: [{ role: "assistant", idx: 2, parts: [{ kind: "error", text: "unrelated" }] }] };
    await repoll();
    expect(resend()).toBeTruthy();
    messages = { status: "idle", messages: [{ role: "user", text: "same text", idx: 3 }] };
    await repoll();
    expect(resend()).toBeNull();
    expect(turnBodies).toHaveLength(1);
  });

  it("keeps the unconfirmed prompt when a queue discard names the same text", async () => {
    turn = async () => unconfirmed;
    await mount();
    await typeDraft("same text");
    await click($(".mirror-send"));
    expect(resend()).toBeTruthy();
    messages = {
      status: "idle", messages: [],
      discardedInputs: [{ id: "discard-duplicate", reason: "member", items: [{ id: "other", text: "same text" }] }],
    };
    await repoll();
    expect($(".mirror-discard")).toBeTruthy();
    expect(resend()).toBeTruthy();
  });

  it("blocks retry while an agent question awaits a decision", async () => {
    turn = async () => unconfirmed;
    await mount();
    await typeDraft("maybe delivered");
    await click($(".mirror-send"));
    expect(resend()?.disabled).toBe(false);
    messages = { status: "question", messages: [], pendingQuestions: [QUESTION] };
    await repoll();
    expect($(".mq-cancel")).toBeTruthy();
    expect(resend()?.disabled).toBe(true);
    await click(resend());
    expect(turnBodies).toHaveLength(1);
  });

  it("keeps an attachment-only queued send available when the answer comes after the chat closes", async () => {
    const path = "/workspace/agent-fleet/pasted/session/paste-1.png";
    useSendQueueStore.getState().add(SESSION, "", [path]);
    messages = { status: "idle", messages: [] };
    let finish!: () => void;
    turn = () => new Promise((resolve) => { finish = () => resolve(unconfirmed); });
    await mount();
    const request = { op: "start", prompt: "", attachments: [path], clientMessageID: expect.stringMatching(/^msg_console_/) };
    expect(turnBodies).toEqual([request]);
    const first = turnBodies[0];
    await act(async () => root!.unmount());
    host?.remove();
    finish();
    await settle();
    await mount();
    expect(useSendQueueStore.getState().bySession[SESSION] ?? []).toEqual([]);
    expect(resend()).toBeTruthy();
    expect(turnBodies).toEqual([request]);
    turn = async () => accepted;
    await click(resend());
    // Same id after a remount: it is kept with the unconfirmed echo in sessionStorage.
    expect(turnBodies).toEqual([first, first]);
  });

  const withdrawn = { status: 409, body: { error: { code: "input_withdrawn", message: "withdrawn" } } };

  it("drops a withdrawn input's bubble and puts it back into the composer", async () => {
    messages = { status: "idle", messages: [] };
    turn = async () => unconfirmed;
    await mount();
    await typeDraft("removed elsewhere");
    await click($(".mirror-send"));
    turn = async () => withdrawn;
    await click(resend());
    expect($(".mirror-turn.user")).toBeNull();
    expect(composer()!.value).toBe("removed elsewhere");
    expect(toasts().join("\n")).toMatch(/入力欄に戻しました|back in the input box/);
    expect(turnBodies).toHaveLength(2);
    // Sending it again is a new input, under a new id.
    turn = async () => accepted;
    await click($(".mirror-send"));
    const ids = turnBodies.map((b) => (b as { clientMessageID: string }).clientMessageID);
    expect(ids[2]).not.toBe(ids[0]);
  });

  it("keeps a withdrawn input's bubble while the composer holds another draft", async () => {
    messages = { status: "idle", messages: [] };
    turn = async () => unconfirmed;
    await mount();
    await typeDraft("removed elsewhere");
    await click($(".mirror-send"));
    await typeDraft("another draft");
    turn = async () => withdrawn;
    await click(resend());
    expect(composer()!.value).toBe("another draft");
    expect($(".mirror-turn.user")?.textContent).toContain("removed elsewhere");
    expect(resend()?.disabled).toBe(false);
    expect(toasts()).toHaveLength(1);
    expect(toasts()[0]).toMatch(/入力欄を空にして|Clear the input box/);
    await typeDraft("");
    await click(resend());
    expect(composer()!.value).toBe("removed elsewhere");
    expect($(".mirror-turn.user")).toBeNull();
  });

  it("gives a withdrawn attachment-only input back as its file", async () => {
    const path = "/workspace/agent-fleet/pasted/session/paste-1.png";
    useSendQueueStore.getState().add(SESSION, "", [path]);
    messages = { status: "idle", messages: [] };
    turn = async () => unconfirmed;
    await mount();
    turn = async () => withdrawn;
    await click(resend());
    expect($(".mirror-turn.user")).toBeNull();
    turn = async () => accepted;
    await click($(".mirror-send"));
    expect(turnBodies.at(-1)).toMatchObject({ prompt: "", attachments: [path] });
  });

  it("keeps a withdrawn input of a chat that was closed before the answer", async () => {
    messages = { status: "idle", messages: [] };
    turn = async () => unconfirmed;
    await mount();
    await typeDraft("removed elsewhere");
    await click($(".mirror-send"));
    let finish!: () => void;
    turn = () => new Promise((resolve) => { finish = () => resolve(withdrawn); });
    await click(resend());
    await act(async () => root!.unmount());
    host?.remove();
    finish();
    await settle();
    await mount();
    expect($(".mirror-turn.user")?.textContent).toContain("removed elsewhere");
    expect(resend()).toBeTruthy();
  });

  it("keeps a withdrawn input out of the composer of another session", async () => {
    messages = { status: "idle", messages: [] };
    turn = async () => unconfirmed;
    await mount();
    await typeDraft("removed elsewhere");
    await click($(".mirror-send"));
    let finish!: () => void;
    turn = () => new Promise((resolve) => { finish = () => resolve(withdrawn); });
    await click(resend());
    const show = (name: string) =>
      act(async () => {
        root!.render(
          <ToastProvider>
            <ConfirmProvider>
              <MirrorView paneId="p1" session={name} sessionMeta={{ ...meta("managed"), name } as Session} active mirror onToggleMirror={() => {}} />
            </ConfirmProvider>
          </ToastProvider>,
        );
      });
    await show("other-session");
    await settle();
    await act(async () => finish());
    await settle();
    expect(composer()!.value).toBe("");
    await show(SESSION);
    await settle();
    expect($(".mirror-turn.user")?.textContent).toContain("removed elsewhere");
    expect(composer()!.value).toBe("");
    expect(resend()).toBeTruthy();
  });

  it("restores the draft on a definite refusal", async () => {
    turn = async () => ({ status: 502, body: { error: { code: "runtime_failed" } } });
    await mount();
    await typeDraft("refused prompt");
    await click($(".mirror-send"));
    expect(resend()).toBeNull();
    expect(composer()!.value).toBe("refused prompt");
  });

  it("retains the retry action when the request loses its response", async () => {
    turn = async () => { throw new TypeError("fetch failed"); };
    await mount();
    await typeDraft("lost response");
    await click($(".mirror-send"));
    expect(resend()).toBeTruthy();
    expect(composer()!.value).toBe("");
    expect(turnBodies).toHaveLength(1);
  });
});

describe("delivering a queued child report", () => {
  function reports() {
    return ["child-a", "child-b"].map((from) => ({
      id: from,
      text: `[agent-fleet:peer from=${from} intent=answer reply=none] report from ${from}`,
      origin: { kind: "peer", from },
      state: "queued",
      steerTurnId: "turn_1",
    }));
  }

  it("targets just the selected report and distinguishes Codex acceptance from queueing", async () => {
    const [first, second] = reports();
    messages.queuedItems = [first, second];
    turn = async () => {
      messages.queuedItems = [first];
      return { status: 200, body: { accepted: true } };
    };
    await mount();
    const buttons = $$(".mt-queue-steer");
    expect(buttons).toHaveLength(2);
    expect($$(".mt-peer").some((p) => p.textContent?.includes("child-b"))).toBe(true);
    await click(buttons[1]);
    expect(turnBodies).toEqual([{ op: "steer_queued_report", id: "child-b", turn_id: "turn_1" }]);
    await until(() => $$(".mt-queue-steer").length === 1, "remaining report");
    expect($(".mirror-turn.user")?.textContent).toContain("report from child-a");
    expect(toasts().some((text) => /Codex accepted|Codex が実行中/.test(text))).toBe(true);
  });

  it.each([
    ["a question", { pendingQuestions: [QUESTION] }],
    ["a plan", { pendingPlan: "Review this plan" }],
    ["a permission prompt", { pendingPermission: "Read a file" }],
    ["a managed approval", { pendingApproval: { id: "a1", request: { summary: "Read a file" } } }],
  ])("hides delivery during %s and restores it when the decision clears", async (_name, decision) => {
    const [first, second] = reports();
    messages.queuedItems = [first, { ...second, steerTurnId: undefined }];
    await mount();
    expect($$(".mt-queue-steer")).toHaveLength(1);
    messages = { ...messages, ...decision };
    await repoll();
    expect($$(".mt-queue-steer")).toHaveLength(0);
    expect($(".mirror-turn.user")?.textContent).toContain("report from child-a");
    messages = { status: "working", messages: [], queuedItems: messages.queuedItems };
    await repoll();
    expect($$(".mt-queue-steer")).toHaveLength(1);
  });

  it("reports a definite refusal and leaves the report queued", async () => {
    messages.queuedItems = [reports()[0]];
    turn = async () => ({ status: 200, body: { accepted: false } });
    await mount();
    await click($(".mt-queue-steer"));
    expect(toasts()).toContain(t("mirror.queued_steer_refused"));
    expect($(".mt-queue-steer")).toBeTruthy();
    expect($(".mt-unconfirmed")).toBeNull();
  });

  it("reports a lost response and shows the parked report after the next poll", async () => {
    const [first] = reports();
    messages.queuedItems = [first];
    turn = async () => {
      messages.queuedItems = [{ ...first, state: "unconfirmed", steerTurnId: undefined }];
      throw new TypeError("fetch failed");
    };
    await mount();
    await click($(".mt-queue-steer"));
    expect(toasts()).toContain(t("mirror.queued_steer_unconfirmed"));
    await until(() => !!$(".mt-unconfirmed"), "unconfirmed report");
    expect($(".mt-queue-steer")).toBeNull();
    expect($(".mt-queue-remove")).toBeTruthy();
    expect(turnBodies).toHaveLength(1);
  });

  it("shows a parked refusal and requeues it only on request", async () => {
    const [first] = reports();
    messages.queuedItems = [first];
    turn = async () => {
      messages.queuedItems = [{ ...first, state: "declined", steerTurnId: undefined }];
      messages.status = "idle";
      return { status: 409, body: { error: { code: "queued_report_declined" } } };
    };
    await mount();
    await click($(".mt-queue-steer"));
    expect(toasts()).toContain(t("mirror.queued_steer_parked"));
    await until(() => !!$(".mt-queue-requeue"), "manual recovery");
    expect($(".mirror-turn.user")?.textContent).toContain(t("mirror.queued_report_declined"));
    expect($(".mt-unconfirmed")).toBeNull();
    expect($(".mt-queue-steer")).toBeNull();
    expect($(".mirror-stop-count")).toBeNull();
    expect(turnBodies).toHaveLength(1);

    turn = async () => ({ status: 409, body: { error: { code: "queued_report_requeue_failed" } } });
    await click($(".mt-queue-requeue"));
    expect(toasts()).toContain(t("mirror.queued_report_requeue_failed"));
    expect($(".mt-queue-requeue")).toBeTruthy();

    turn = async () => {
      messages.queuedItems = [{ ...first, steerTurnId: undefined }];
      return { status: 200, body: { op: "requeue_declined_report" } };
    };
    await click($(".mt-queue-requeue"));
    expect(toasts()).toContain(t("mirror.queued_report_requeued"));
    expect(turnBodies.slice(1)).toEqual([
      { op: "requeue_declined_report", id: "child-a" },
      { op: "requeue_declined_report", id: "child-a" },
    ]);
    await until(() => !$(".mt-queue-requeue"), "report returned to queue");
  });

  it("uses the stale queue message when the report has gone", async () => {
    messages.queuedItems = [reports()[0]];
    turn = async () => {
      messages.queuedItems = [];
      return { status: 404, body: { error: { code: "not_queued", message: "no such queued input" } } };
    };
    await mount();
    await click($(".mt-queue-steer"));
    expect(toasts()).toContain(t("mirror.queued_gone"));
    await until(() => !$(".mt-queue-steer"), "stale report removed");
  });

  it("shows an ambiguous delivery without offering to send it again", async () => {
    const [first] = reports();
    messages.status = "idle";
    messages.queuedItems = [{ ...first, state: "unconfirmed", steerTurnId: undefined }];
    await mount();
    expect($(".mt-unconfirmed")).toBeTruthy();
    expect($(".mt-queue-steer")).toBeNull();
    expect($(".mt-queue-requeue")).toBeNull();
    expect($(".mt-queue-remove")).toBeTruthy();
    expect($(".mirror-stop-count")).toBeNull();
  });
});

describe("a discarded input that is attachments only", () => {
  it("is named in the notice and comes back as chips", async () => {
    const path = "/home/dev/.cache/agent-fleet/pasted/k/paste-1-build.log";
    messages = {
      status: "idle", messages: [],
      discardedInputs: [{ id: "d-att", at: "2026-01-01T00:00:00Z", reason: "second_stop", items: [{ id: "q-att", text: "", attachments: [path], origin: { kind: "member" } }] }],
    };
    await mount();
    await clearComposer();
    expect($(".mirror-discard .md-yours .md-text")?.textContent).toBe("[paste-1-build.log]");
    await click($(".mirror-discard .md-restore"));
    expect(composer()!.value).toBe("");
    expect($(".mirror-attach")?.textContent).toContain("paste-1-build.log");
  });
});

// The pre-send queue drains by itself, composer on screen or not: under a terminal screen its
// text and Enter would land on that screen.
describe("the pre-send queue under a terminal screen", () => {
  it("waits without pausing, and drains once the screen is gone", async () => {
    useSendQueueStore.getState().add(SESSION, "held text", []);
    messages = { status: "idle", messages: [], terminalState: "resume" };
    turn = () => answer({ status: 200, response: {} });
    await mount("tui");
    expect(turnBodies).toEqual([]);
    expect(useSendQueueStore.getState().paused[SESSION]).toBeFalsy();
    delete messages.terminalState;
    await repoll();
    await until(() => turnBodies.length === 1, "the held item's send");
  });
});

// A codex question on the Terminal route has no card and does not lock the composer: the next
// message is its answer, so the queue must not provide one.
describe("the pre-send queue under a question without a card", () => {
  it("waits, and drains once it is answered", async () => {
    useSendQueueStore.getState().add(SESSION, "held text", []);
    messages = { status: "question", messages: [] };
    turn = () => answer({ status: 200, response: {} });
    await mount("tui");
    expect(turnBodies).toEqual([]);
    expect(useSendQueueStore.getState().bySession[SESSION]).toHaveLength(1);
    messages = { status: "idle", messages: [] };
    await repoll();
    await until(() => turnBodies.length === 1, "the held item's send");
  }, 15_000);
});
