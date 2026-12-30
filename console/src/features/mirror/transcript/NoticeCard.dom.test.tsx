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
import type { Notice, NoticeEvent, Turn } from "./types.ts";
import { t, tCount } from "../../../lib/i18n/index.ts";
import { fmtDateTime } from "../../../lib/intl.ts";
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

  it.each<[string, Notice, string, string[]]>([
    ["a child without its tools", { kind: "af-mcp-missing", sessions: ["c1"], detail: "<i>exec</i> failed" },
      "mirror.notice_af_missing_child", ["Fix the parser", "<i>exec</i> failed"]],
    ["this session without its tools", { kind: "af-mcp-missing", detail: "exec failed" },
      "mirror.notice_af_missing_self", ["exec failed"]],
    ["the session in the working copy", { kind: "shared-copy", sessions: ["c1"] }, "mirror.notice_shared_copy", ["Fix the parser"]],
  ])("names %s, and the reason as text", (_, notice, key, items) => {
    useSessionsStore.setState({ sessions: [{ name: "c1", title: "Fix the parser" } as Session] });
    const el = render(turn(notice));
    expect(lines(el)[0]).toContain(t(key as Parameters<typeof t>[0]));
    expect([...el.querySelectorAll(".mt-notice-items li")].map((i) => i.textContent)).toEqual(items);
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

  it.each<[string, string, string | null]>([
    ["github", "https://evil.example/o/r/pull/7", null],
    ["github", "javascript:alert(1)", null],
    ["gitlab", "https://git.example/g/p/-/merge_requests/7", "https://git.example/g/p/-/merge_requests/7"],
    ["gitlab", "https://git.example/g/p/-/jobs/7", null],
  ])("links the request itself by its source's rule: %s %s", (source, url, href) => {
    const el = render(turn({ kind: "pr-feedback", events: [{ source, type: "pr.checks.failed", ref: "the ref", url }] }));
    expect(el.querySelector(".mt-notice-ref")!.textContent).toBe("the ref");
    expect(el.querySelector(".mt-notice-ref a")?.getAttribute("href") ?? null).toBe(href);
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
    ["a known event beside one it does not know", {
      kind: "pr-feedback",
      events: [{ source: "github", type: "pr.checks.failed" }, { source: "github", type: "pr.new" }],
    }],
    ["unresolved threads without their number", { kind: "pr-feedback", events: [{ source: "github", type: "pr.review.threads_unresolved" }] }],
    ["a notice with no event", { kind: "pr-feedback" }],
  ])("shows the text as before for %s", (_, notice) => {
    const el = render(turn(notice));
    expect(el.querySelector(".mt-notice")).toBeNull();
    expect(el.querySelector(".mt-user-text")!.textContent).toContain(TEXT);
  });

  // The refused prompt comes right before the resume, so the member's block can be on either side.
  it.each([0, 2])("keeps the limit resume, a schedule's prompt, out of the member's own block (idx %i)", (idx) => {
    const mine: Turn = { role: "user", text: "mine", idx, anchorId: "u" + idx };
    const resume = turn({ kind: "limit-resume" }, "schedule");
    const el = render(idx === 0 ? [mine, ...resume] : [...resume, mine]);
    const blocks = [...el.querySelectorAll(".mirror-turn.user")];
    expect(blocks).toHaveLength(2);
    const [own, card] = idx === 0 ? blocks : [blocks[1], blocks[0]];
    expect(own.querySelector(".mt-user-text")!.textContent).toBe("mine");
    expect(own.querySelector(".mt-op")).toBeNull();
    expect(card.querySelector(".mt-notice-what")!.textContent).toBe(t("mirror.notice_limit_resume"));
    expect(card.querySelector(".mt-op")!.textContent).toContain(t("mirror.from_schedule"));
  });
});

describe("watch notice card", () => {
  type Key = Parameters<typeof t>[0];
  const watch = (...events: NoticeEvent[]): Turn[] => turn({ kind: "watch", events });
  const items = (el: HTMLElement) => [...el.querySelectorAll(".mt-notice-items li")].map((i) => i.textContent);
  const links = (el: HTMLElement) => [...el.querySelectorAll(".mt-notice a")].map((a) => [a.textContent, a.getAttribute("href")]);

  it.each<[string, string, string | undefined, string]>([
    ["github", "pr.checks.completed", "passed", "notice_checks_passed"],
    ["github", "pr.checks.completed", "failed", "notice_checks_failed"],
    ["bitbucket", "pr.checks.failed", undefined, "notice_checks_failed"],
    ["github", "pr.checks.failing", undefined, "notice_checks_failing"],
    ["gitlab", "pr.merged", undefined, "notice_pr_merged"],
    ["gitea", "pr.closed", undefined, "notice_pr_closed"],
    ["github", "pr.conflict", undefined, "notice_pr_conflict"],
    ["github", "pr.mergeable", undefined, "notice_pr_mergeable"],
    ["github", "pr.ready", undefined, "notice_pr_ready"],
    ["github", "pr.review.changes_requested", undefined, "notice_changes_requested"],
    ["github_actions", "ci.run.completed", "success", "notice_run_passed"],
    ["github_actions", "ci.run.failed", "startup_failure", "notice_run_failed"],
    ["github_actions", "ci.run.failed", "timed_out", "notice_run_timed_out"],
    ["github_actions", "ci.run.completed", "action_required", "notice_run_held"],
    ["github_actions", "ci.run.completed", "skipped", "notice_run_finished"],
    ["bitbucket_pipelines", "ci.run.completed", "successful", "notice_run_passed"],
    ["bitbucket_pipelines", "ci.run.failed", "error", "notice_run_failed"],
    ["bitbucket_pipelines", "ci.run.failed", "stopped", "notice_run_cancelled"],
    ["bitbucket_pipelines", "ci.run.failed", "expired", "notice_run_timed_out"],
    ["github_issues", "issue.closed", "completed", "notice_issue_completed"],
    ["github_issues", "issue.closed", "not_planned", "notice_issue_not_planned"],
    ["github_issues", "issue.closed", "duplicate", "notice_issue_duplicate"],
    ["github_issues", "issue.closed", "unspecified", "notice_issue_closed"],
    ["github_issues", "issue.reopened", undefined, "notice_issue_reopened"],
    ["github_issues", "issue.labeled", undefined, "notice_issue_labeled"],
    ["github_discussion", "discussion.answered", undefined, "notice_discussion_answered"],
    ["jira", "jira.status.changed", "changed", "notice_jira_changed"],
    ["jira", "jira.status.changed", "reached", "notice_jira_reached"],
    ["jira", "jira.resolved", undefined, "notice_jira_resolved"],
    ["status", "status.degraded", undefined, "notice_status_degraded"],
    ["status", "status.recovered", undefined, "notice_status_recovered"],
    ["status", "status.incident.resolved", undefined, "notice_status_incident"],
    ["fleet", "fleet.session.idle", undefined, "notice_session_idle"],
    ["fleet", "fleet.session.stopped", undefined, "notice_session_stopped"],
    ["fleet", "fleet.quota.reopened", undefined, "notice_session_quota"],
    ["jira", "watch.ended", undefined, "notice_watch_ended"],
  ])("words %s %s (%s)", (source, type, result, key) => {
    const el = render(watch({ source, type, result, ref: "the ref" }));
    expect(lines(el)).toEqual([t(`mirror.${key}` as Key) + "the ref"]);
  });

  it.each<[string, string, string | undefined, string]>([
    ["github_releases", "github.release.published", "release", "notice_release"],
    ["github_releases", "github.release.published", "pre-release", "notice_prerelease"],
    ["github_tags", "github.tag.created", undefined, "notice_tag"],
  ])("names the tag of %s %s (%s)", (source, type, result, key) => {
    const el = render(watch({ source, type, result, ref: "o/r", items: [{ role: "tag", text: "v2" }] }));
    expect(lines(el)[0]).toContain(t(`mirror.${key}` as Key) + "o/r");
    expect(items(el)).toEqual([t("mirror.notice_role_tag") + "v2"]);
  });

  it("counts unresolved review threads", () => {
    const el = render(watch({ source: "github", type: "pr.review.threads_unresolved", ref: "o/r#7", count: 2 }));
    expect(lines(el)).toEqual([tCount("mirror.notice_threads", 2) + "o/r#7"]);
  });

  it("names a run and its failed jobs, and says how many are left out", () => {
    const run = "https://github.com/o/r/actions/runs/5";
    const el = render(
      watch({
        source: "github_actions", type: "ci.run.failed", ref: "o/r", result: "failure", more: 4,
        items: [
          { role: "run", text: "CI #5", url: run },
          { role: "job", text: "<b>test</b>", url: "https://evil.example/x" },
        ],
      }),
    );
    expect(items(el)).toEqual([
      t("mirror.notice_role_run") + "CI #5",
      t("mirror.notice_role_job") + "<b>test</b>",
      t("mirror.notice_more", { count: 4 }),
    ]);
    expect(links(el)).toEqual([["CI #5", run]]);
  });

  it("counts new discussions and posts, links each, and warns of ones that may be missing", () => {
    const post = "https://github.com/o/r/discussions/2#discussioncomment-3";
    const el = render(
      watch({
        source: "github_discussions", type: "discussion.commented", ref: "o/r", result: "incomplete", more: 5,
        items: [
          { role: "comment", text: "eve · #2 <b>New</b>", url: post },
          { role: "reply", text: "ann · #1 Old", url: "https://evil.example/x" },
        ],
      }),
    );
    expect(lines(el)[0]).toContain(tCount("mirror.notice_discussion_posts", 7) + "o/r");
    expect(lines(el)[1]).toBe(t("mirror.notice_discussions_missed"));
    expect(items(el)).toEqual([
      t("mirror.notice_role_comment") + "eve · #2 <b>New</b>",
      t("mirror.notice_role_reply") + "ann · #1 Old",
      t("mirror.notice_more", { count: 5 }),
    ]);
    expect(links(el)).toEqual([["eve · #2 <b>New</b>", post]]);
    const opened = render(watch({ source: "github_discussions", type: "discussion.created", ref: "o/r", items: [{ role: "discussion", text: "eve · #2 New" }] }));
    expect(lines(opened)[0]).toContain(tCount("mirror.notice_discussions", 1) + "o/r");
  });

  it.each(["issue.commented", "issue.commented.any"])("counts new comments on an issue and links each (%s)", (type) => {
    const post = "https://github.com/o/r/issues/3#issuecomment-4";
    const el = render(
      watch({
        source: "github_issues", type, ref: "o/r#3", result: "incomplete", more: 2,
        items: [{ role: "comment", text: "github-actions[bot]", url: post }],
      }),
    );
    expect(lines(el)[0]).toContain(tCount("mirror.notice_issue_comments", 3) + "o/r#3");
    expect(lines(el)[1]).toBe(t("mirror.notice_discussions_missed"));
    expect(items(el)).toEqual([t("mirror.notice_role_comment") + "github-actions[bot]", t("mirror.notice_more", { count: 2 })]);
    expect(links(el)).toEqual([["github-actions[bot]", post]]);
  });

  it("says who mentioned the member, when, and links the posts on a Teams host only", () => {
    const post = "https://teams.microsoft.com/l/message/1";
    const at = "2026-12-27T02:22:00Z";
    const event: NoticeEvent = {
      source: "teams", type: "teams.mention", name: "Team > Channel", url: "https://teams.microsoft.com/l/channel/1", more: 1,
      items: [
        { role: "mention", text: "Alice", at, url: post },
        { role: "mention", text: "Bob", at: "nonsense", url: "https://github.com/o/r" },
      ],
    };
    const el = render(watch(event));
    expect(lines(el)[0]).toContain(tCount("mirror.notice_mentions", 3) + "Team > Channel");
    expect(items(el)).toEqual(["Alice" + fmtDateTime(at) + t("mirror.notice_open_post"), "Bob", t("mirror.notice_more", { count: 1 })]);
    expect(links(el)).toEqual([["Team > Channel", event.url], [t("mirror.notice_open_post"), post]]);
  });

  it("warns of mentions that may be missing, with or without any to show", () => {
    const missed: NoticeEvent = { source: "teams", type: "teams.mention", name: "Team > Channel", result: "incomplete" };
    expect(lines(render(watch(missed)))).toEqual([t("mirror.notice_mentions_missed") + "Team > Channel"]);
    act(() => root!.unmount());
    host!.remove();
    const both = lines(render(watch({ ...missed, items: [{ role: "mention", text: "Alice" }] })));
    expect(both).toHaveLength(2);
    expect(both[1]).toBe(t("mirror.notice_mentions_missed"));
  });

  it("shows a timer's due time, and none for one it cannot read", () => {
    const at = "2026-12-27T02:22:00Z";
    const el = render(watch({ source: "time", type: "time.fired", at }, { source: "time", type: "time.fired", at: "x" }));
    expect(lines(el)).toEqual([t("mirror.notice_time") + fmtDateTime(at), t("mirror.notice_time")]);
  });

  it("words a service's component and incident states, and keeps one it does not know", () => {
    const el = render(
      watch({
        source: "status", type: "status.degraded", ref: "github",
        items: [
          { role: "component", text: "Actions", state: "major_outage" },
          { role: "incident", text: "Slow", state: "constructor" },
        ],
      }),
    );
    expect(lines(el)[0]).toContain(t("mirror.notice_status_degraded") + "GitHub");
    expect(items(el)).toEqual([
      t("mirror.notice_role_component") + "Actions" + t("mirror.notice_state_major"),
      t("mirror.notice_role_incident") + "Slowconstructor",
    ]);
  });

  it("names a watched session, and the child that asked for the watch, by title", () => {
    useSessionsStore.setState({
      sessions: [{ name: "c1", title: "Reviewer" } as Session, { name: "c2", title: "Implementer" } as Session],
    });
    const el = render(turn({ kind: "watch", sessions: ["c2"], events: [{ source: "fleet", type: "fleet.session.idle", ref: "c1" }] }));
    expect(el.querySelector(".mt-notice-ref")!.textContent).toBe("Reviewer");
    act(() => el.querySelector<HTMLButtonElement>(".mt-notice-ref button")!.click());
    expect(openChat).toHaveBeenCalledWith("c1");
    expect(items(el)).toEqual([t("mirror.notice_role_requester") + "Implementer"]);
  });

  it("shows a member's own source in its own words, as text", () => {
    const el = render(
      watch({ source: "ext.pager", type: "ext.pager.alert.fired", ref: "svc-1", url: "https://pager.example/1", items: [{ text: "<i>CPU</i> high" }] }),
    );
    expect(lines(el)[0]).toContain(t("mirror.notice_ext", { source: "pager", type: "alert.fired" }) + "svc-1");
    expect(items(el)).toEqual(["<i>CPU</i> high"]);
    expect(links(el)).toEqual([]);
  });

  it.each<[string, NoticeEvent[]]>([
    ["no event", []],
    ["an unknown type", [{ source: "github", type: "pr.new" }]],
    ["an unknown source", [{ source: "ext.pager", type: "ext.other.fired" }]],
    ["an unknown role", [{ source: "github", type: "pr.merged", items: [{ role: "toString", text: "x" }] }]],
    ["checks without their result", [{ source: "github", type: "pr.checks.completed" }]],
    ["unresolved threads without their number", [{ source: "github", type: "pr.review.threads_unresolved" }]],
    ["a run with an unknown result", [{ source: "github_actions", type: "ci.run.completed", result: "aborted" }]],
    ["a close without its reason", [{ source: "github_issues", type: "issue.closed" }]],
    ["a close with an unknown reason", [{ source: "github_issues", type: "issue.closed", result: "moved" }]],
    ["a release without its kind", [{ source: "github_releases", type: "github.release.published", items: [{ role: "tag", text: "v2" }] }]],
    ["a release without its tag", [{ source: "github_releases", type: "github.release.published", result: "release" }]],
    ["a tag without its name", [{ source: "github_tags", type: "github.tag.created" }]],
    ["mentions with an unknown result", [{ source: "teams", type: "teams.mention", result: "x", items: [{ role: "mention", text: "A" }] }]],
    ["a mention without its role", [{ source: "teams", type: "teams.mention", items: [{ text: "thread 1: A at 2026-01-01" }] }]],
    ["a label without its role", [{ source: "github_issues", type: "issue.labeled", items: [{ text: "added: a" }] }]],
    ["a component without its role", [{ source: "status", type: "status.degraded", items: [{ text: "Component: A" }] }]],
    ["a run without its result", [{ source: "github_actions", type: "ci.run.completed" }]],
    ["a status change without its kind", [{ source: "jira", type: "jira.status.changed" }]],
    ["a mention with nobody", [{ source: "teams", type: "teams.mention" }]],
    ["new discussions without one", [{ source: "github_discussions", type: "discussion.created", ref: "o/r" }]],
    ["a known event beside an unknown one", [{ source: "github", type: "pr.merged" }, { source: "github", type: "pr.new" }]],
  ])("shows the text as before for %s", (_, events) => {
    const el = render(watch(...events));
    expect(el.querySelector(".mt-notice")).toBeNull();
    expect(el.querySelector(".mt-user-text")!.textContent).toContain(TEXT);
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
