// An Agent notice is a card in the member's words, with the text the model got folded away. The
// card is built from the data the Agent recorded (Turn.notice), never from the text.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../viewer/MarkdownView.tsx", () => ({
  MarkdownView: ({ source }: { source?: string }) => <div className="markdown">{source}</div>,
}));
const openChat = vi.hoisted(() => vi.fn());
vi.mock("../../sessions/open.ts", async (orig) => ({ ...(await orig<object>()), openSessionChat: openChat }));

import { TranscriptView, resetWatchStarts } from "./TranscriptView.tsx";
import { groupTurns, noticeKindOf } from "./model.ts";
import type { TranscriptCaps } from "./capabilities.ts";
import type { Notice, Turn } from "./types.ts";
import { t } from "../../../lib/i18n/index.ts";
import { useSessionsStore } from "../../sessions/store.ts";
import type { Session } from "../../../types/session.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

function render(turns: Turn[], caps: Partial<TranscriptCaps> = { sessionRefs: true }) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root!.render(<TranscriptView groups={groupTurns(turns)} caps={caps as TranscriptCaps} working={false} />));
  return host;
}
afterEach(() => {
  act(() => root?.unmount());
  resetWatchStarts();
  host?.remove();
  root = null;
  host = null;
  openChat.mockReset();
  useSessionsStore.setState({ sessions: [] });
});

const TEXT = "[agent-fleet:notice kind=x reply=none] For the model: read_it(now)";
const turn = (notice?: Notice, source = "notice"): Turn[] => [
  { role: "user", text: TEXT, idx: 1, anchorId: "u1", ts: "2026-12-27T10:00:00Z", source, notice },
];
const lines = (el: HTMLElement) => [...el.querySelectorAll(".mt-notice-what")].map((n) => n.textContent);
const PR = "https://github.com/o/r/pull/7";

describe("notice card", () => {
  it.each<[string, Notice, string]>([
    ["background-done", { kind: "background-done" }, "mirror.notice_background"],
    ["af-mcp-missing (self)", { kind: "af-mcp-missing" }, "mirror.notice_af_missing_self"],
    ["af-mcp-missing (child)", { kind: "af-mcp-missing", sessions: [""] }, "mirror.notice_af_missing_child"],
    ["shared-copy", { kind: "shared-copy" }, "mirror.notice_shared_copy"],
  ])("words %s and folds the model's text", (_, notice, key) => {
    const el = render(turn(notice));
    expect(lines(el)).toEqual([t(key as Parameters<typeof t>[0])]);
    const panel = el.querySelector(".mt-notice-full .mirror-disclosure-panel")!;
    expect(panel.getAttribute("aria-hidden")).toBe("true");
    expect(panel.textContent).toBe(TEXT);
    const toggle = el.querySelector<HTMLButtonElement>(".mt-notice-toggle")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(panel.getAttribute("aria-hidden")).toBe("false");
  });

  it("names the idle children by title for the owner and opens their chat", () => {
    useSessionsStore.setState({ sessions: [{ name: "c1", title: "Fix the parser" } as Session] });
    const el = render(turn({ kind: "stalled-tree", sessions: ["c1", "gone"], minutes: 15 }));
    expect(lines(el)[0]).toContain(t("mirror.notice_stalled", { minutes: 15 }));
    const items = [...el.querySelectorAll(".mt-notice-items li")];
    expect(items.map((i) => i.textContent)).toEqual(["Fix the parser", "gone"]);
    act(() => items[0].querySelector("button")!.click());
    expect(openChat).toHaveBeenCalledWith("c1");
    expect(items[1].querySelector("button")).toBeNull();
  });

  it("shows a recipient session names as text, never a session of their own", () => {
    useSessionsStore.setState({ sessions: [{ name: "c1", title: "Mine" } as Session] });
    const el = render(turn({ kind: "stalled-tree", sessions: ["c1"], minutes: 15 }), {});
    expect(el.querySelector(".mt-notice-items")!.textContent).toBe("c1");
    expect(el.querySelector(".mt-notice-items button")).toBeNull();
  });

  it("links a pull request and its checks only to a known host, and shows provider text as text", () => {
    const el = render(
      turn({
        kind: "pr-feedback",
        events: [
          {
            source: "github", type: "pr.checks.failed", ref: "o/r#7", url: PR,
            items: [
              { text: "<b>build</b>", url: "https://github.com/o/r/actions/runs/1" },
              { text: "lint", url: "https://evil.example/x" },
              { text: "js", url: "javascript:alert(1)" },
            ],
          },
        ],
      }),
    );
    expect(lines(el)[0]).toContain(t("mirror.notice_checks_failed"));
    expect([...el.querySelectorAll(".mt-notice a")].map((a) => [a.textContent, a.getAttribute("href")])).toEqual([
      ["o/r#7", PR],
      ["<b>build</b>", "https://github.com/o/r/actions/runs/1"],
    ]);
    expect([...el.querySelectorAll(".mt-notice-items li")].map((i) => i.textContent)).toEqual(["<b>build</b>", "lint", "js"]);
  });

  it("gives each review event its line", () => {
    const ev = { source: "github", ref: "o/r#7", url: PR };
    const el = render(
      turn({
        kind: "pr-feedback",
        events: [
          { ...ev, type: "pr.review.changes_requested" },
          { ...ev, type: "pr.review.threads_unresolved", count: 3 },
        ],
      }),
    );
    expect(lines(el)).toHaveLength(2);
    expect(lines(el)[0]).toContain(t("mirror.notice_changes_requested"));
    expect(lines(el)[1]).toContain("3");
  });

  it.each<[string, Notice | undefined]>([
    ["no data (an older Agent or record)", undefined],
    ["a kind this Console does not know", { kind: "something-new" }],
    ["an event type it does not know", { kind: "pr-feedback", events: [{ source: "github", type: "pr.new" }] }],
    ["a notice with no event", { kind: "pr-feedback" }],
  ])("shows the text as before for %s", (_, notice) => {
    const el = render(turn(notice));
    expect(el.querySelector(".mt-notice")).toBeNull();
    expect(el.querySelector(".mt-user-text")!.textContent).toContain(TEXT);
  });

  it("keeps the limit resume, a schedule's prompt, out of the member's own block", () => {
    const el = render([...turn({ kind: "limit-resume" }, "schedule"), { role: "user", text: "mine", idx: 2, anchorId: "u2" }]);
    expect(el.querySelectorAll(".mirror-turn.user")).toHaveLength(2);
    expect(lines(el)).toEqual([t("mirror.notice_limit_resume")]);
    expect(el.querySelector(".mt-op")!.textContent).toContain(t("mirror.from_schedule"));
  });
});

describe("noticeKindOf", () => {
  it.each([
    ["[agent-fleet:notice kind=background-done reply=none] x", "background-done"],
    ["[agent-fleet:notice kind=af-mcp-missing reply=none] x", "af-mcp-missing"],
    ["[agent-fleet:notice kind=limit-resume reply=none] x", "limit-resume"],
    ["[agent-fleet:shared-working-copy id=c1] x", "shared-copy"],
    ["see [agent-fleet:shared-working-copy id=c1] x", "other"],
  ])("reads %s", (text, kind) => {
    expect(noticeKindOf(text).kind).toBe(kind);
  });
});
