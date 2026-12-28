// Edge cases of a claude plan card (#6871): a verdict that a poll applies while the page holding
// the card is still on its way, and the label of the comment button on a history card while a plan
// dialog with the same text is up. The whole view is mounted, so what the poll holds reaches the
// pager and what the transcript capabilities read reaches the turn.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

import { MirrorView } from "./MirrorView.tsx";
import { addPlanComment, planKey, resetPlanCommentsForTest } from "./planComments.ts";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { setLocale, t as tr } from "../../lib/i18n/index.ts";
import type { Session } from "../../types/session.ts";

const TAIL = {
  cursor: 900,
  firstLine: 500,
  hasMore: true,
  messages: [{ role: "assistant", idx: 800, parts: [{ kind: "text", text: "Still working." }] }],
};
const card = (plan: string) => ({ role: "assistant", idx: 100, parts: [{ kind: "plan", qid: "p1", plan }] });
const APPROVED = { text: "User has approved your plan. You can now start coding." };

let root: Root | null = null;
let host: HTMLDivElement | null = null;
let polls: Record<string, unknown>[] = [];
let page: Record<string, unknown> = {};
let asked: string[] = [];

async function settle(rounds = 5) {
  for (let i = 0; i < rounds; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
}

beforeEach(() => {
  localStorage.clear();
  resetPlanCommentsForTest();
  setLocale("en");
  asked = [];
  page = {};
  useWorkspaceStore.setState({ state: "running" });
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const url = String(input);
    let body: unknown = {};
    if (url.includes("/messages")) {
      asked.push(url);
      body = url.includes("before=")
        ? page
        : { cursor: 900, alive: true, status: "idle", messages: [], ...(polls.length > 1 ? polls.shift() : polls[0]) };
    }
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  });
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
});

async function show(extra: Partial<Session> = {}) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  const meta = { name: "pc", kind: "claude", alive: true, ...extra } as unknown as Session;
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <MirrorView paneId="p1" session="pc" sessionMeta={meta} active mirror onToggleMirror={() => {}} />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await settle();
}

/** Coming back to the tab polls at once, without waiting for the cadence. */
async function poll() {
  const before = asked.length;
  await act(async () => void document.dispatchEvent(new Event("visibilitychange")));
  await settle();
  expect(asked.length).toBeGreaterThan(before);
}

async function loadOlder() {
  await act(async () => document.querySelector<HTMLButtonElement>(".mirror-loadmore-btn")!.click());
  await settle();
}

const badge = () => document.querySelector(".mt-plan-badge")?.textContent;

describe("a verdict applied before the page that holds its card", () => {
  it("is still put on the card when the page lands, after polls that no longer send it", async () => {
    polls = [TAIL, { answers: { p1: APPROVED }, aggSig: "s1" }, { aggSame: true, aggSig: "s1" }];
    await show();
    await poll();
    await poll();
    // The Agent served this page before the result was written: the card is open and so is its map.
    page = { messages: [card("# Plan")], firstLine: 100, hasMore: true };
    await loadOlder();
    expect(badge()).toBe(tr("mirror.approved"));
  });

  it("brings the text of a plan edited in the dialog with it", async () => {
    polls = [TAIL, { answers: { p1: { ...APPROVED, editedPlan: "# Edited plan" } }, aggSig: "s1" }];
    await show();
    await poll();
    page = { messages: [card("# Presented plan")], firstLine: 100, hasMore: true };
    await loadOlder();
    expect(document.querySelector(".mt-plan-title")?.textContent).toBe("Edited plan");
  });

  it("reads the page's own map when no poll has carried the verdict", async () => {
    polls = [TAIL, { aggSame: true }];
    await show();
    page = { messages: [card("# Plan")], firstLine: 100, hasMore: true, answers: { p1: APPROVED } };
    await loadOlder();
    expect(badge()).toBe(tr("mirror.approved"));
  });
});

describe("the comment button of a history plan card", () => {
  const label = () => [...document.querySelectorAll(".mt-plan")].map((c) => c.querySelector(".mt-plan-send")?.textContent?.trim());
  const older = { role: "assistant", idx: 700, parts: [{ kind: "plan", qid: "p0", plan: "# Plan", answer: "rejected" }] };

  it("says it rejects while a plan with its text is waiting, and only then", async () => {
    addPlanComment(planKey("pc", "# Plan"), { quote: "Plan", nth: 0, body: "change it" });
    polls = [
      { ...TAIL, messages: [older], pendingPlan: "# Plan" },
      { pendingPlan: "# Another plan" },
      {},
    ];
    await show();
    const rejecting = tr("plan.send_and_keep_planning", { count: 1 });
    // The history card, then the pending one at the bottom.
    expect(label()).toEqual([rejecting, rejecting]);
    await poll();
    expect(label()).toEqual([tr("plan.send_comments", { count: 1 }), undefined]);
    await poll();
    expect(label()).toEqual([tr("plan.send_comments", { count: 1 })]);
  });
});

// The pane is on a screen of the CLI's own (terminalScreen.ts): the comment button goes through
// /plan-respond, which types a key, so both the history card and the pending one hold it.
describe("a plan card while a terminal screen is up", () => {
  const older = { role: "assistant", idx: 700, parts: [{ kind: "plan", qid: "p0", plan: "# Old plan", answer: "rejected" }] };
  const sends = () => [...document.querySelectorAll<HTMLButtonElement>(".mt-plan .mt-plan-send")];

  it("holds its buttons until the screen is gone", async () => {
    addPlanComment(planKey("pc", "# Old plan"), { quote: "Old", nth: 0, body: "change it" });
    addPlanComment(planKey("pc", "# Plan"), { quote: "Plan", nth: 0, body: "change it" });
    polls = [
      { ...TAIL, messages: [older], pendingPlan: "# Plan", terminalState: "resume" },
      { pendingPlan: "# Plan" },
    ];
    await show();
    const approve = () => document.querySelector<HTMLButtonElement>(".mt-plan-approve")!;
    expect(sends()).toHaveLength(2);
    expect(sends().every((b) => b.matches(":disabled"))).toBe(true);
    // The history card is outside the pending cards' wrapper, so it says why itself.
    expect(sends()[0].title).toBe(tr("plan.send_terminal_screen"));
    expect(approve().matches(":disabled")).toBe(true);
    await poll();
    expect(sends().some((b) => b.matches(":disabled"))).toBe(false);
    expect(approve().matches(":disabled")).toBe(false);
  });
});

describe("a plan review that awaits before it rejects", () => {
  it("sends no decision once a terminal screen has come up meanwhile", async () => {
    polls = [
      { ...TAIL, messages: [], pendingPlan: "# Plan" },
      { pendingPlan: "# Plan", terminalState: "resume" },
    ];
    const posted: string[] = [];
    let release = () => {};
    const held = new Promise<void>((r) => (release = r));
    const base = globalThis.fetch;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/plan-respond")) posted.push(url);
      if (!url.includes("/plan-file")) return base(input, init);
      await held;
      return new Response(JSON.stringify({ path: "/p/plan.md", source: "claude" }), { status: 200 });
    });
    await show({ dir: "/work/pc" });
    const review = [...document.querySelectorAll<HTMLButtonElement>(".mt-plan button")].find(
      (b) => b.title === tr("plan.review_in_session_title"),
    )!;
    await act(async () => review.click());
    await poll();
    release();
    await settle();
    expect(posted).toEqual([]);
    expect(document.body.textContent).toContain(tr("plan.send_terminal_screen"));
  });
});
