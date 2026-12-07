import { describe, expect, it } from "vitest";
import { asOfText, boardItemURL, boardPRURL, laneGroups, LANE_ORDER } from "./laneView.ts";
import { boardCards } from "./board.ts";
import { validateStoredContent } from "../../layout/migrate.ts";
import { setFormatPrefs } from "../../lib/intl.ts";
import type { Session, SessionWorkLink } from "../../types/session.ts";
import type { WorkItem } from "../workitems/read.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";

const AT = "2026-12-01T10:00:00Z";

const sess = (name: string, links: SessionWorkLink[] = [], over: Partial<Session> = {}): Session => ({
  name,
  kind: "claude",
  alive: true,
  state: "idle",
  links,
  ...over,
});
const link = (key: string, over: Partial<SessionWorkLink> = {}): SessionWorkLink => ({
  provider: "github",
  key,
  role: "working",
  ...over,
});
const row = (key: string, over: Partial<WorkItem> = {}): WorkItem => ({
  id: key,
  queryId: "q1",
  provider: "github",
  kind: "issue",
  key,
  title: `title of ${key}`,
  state: "open",
  url: `https://github.com/o/r/issues/${key.split("#")[1]}`,
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "o/r",
  updatedAt: AT,
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
  fetchedAt: AT,
  observedAt: AT,
  ...over,
});

const all = { set: null, repos: [], showStopped: false };
const shape = (sessions: Session[], items: WorkItem[], over: Partial<Parameters<typeof laneGroups>[2]> = {}) =>
  laneGroups(sessions, items, { ...all, ...over }).map((g) => [g.lane, g.entries.map((e) => e.card.id)]);

describe("laneGroups", () => {
  it("draws the lanes that have cards, what waits for the member first", () => {
    const items = [row("o/r#1"), row("o/r#2", { state: "done" }), row("o/r#3")];
    const asking = sess("a", [link("o/r#3")], { state: "question" });
    expect(shape([asking], items)).toEqual([
      ["needs_you", ["github:o/r#3"]],
      ["todo", ["github:o/r#1"]],
      ["done", ["github:o/r#2"]],
    ]);
    expect(LANE_ORDER).toEqual(["needs_you", "ready", "in_review", "in_progress", "todo", "done"]);
  });

  it("orders a lane by identity, whatever order the sources arrive in", () => {
    const items = [row("o/r#10"), row("o/r#9")];
    expect(shape([], items)).toEqual([["todo", ["github:o/r#9", "github:o/r#10"]]]);
    expect(shape([], [...items].reverse())).toEqual([["todo", ["github:o/r#9", "github:o/r#10"]]]);
  });

  it("hides a stopped session with no work item unless stopped rows are shown", () => {
    const stopped = sess("s", [], { alive: false });
    expect(shape([stopped], [])).toEqual([]);
    expect(shape([stopped], [], { showStopped: true })).toEqual([["in_progress", ["session:s"]]]);
  });

  it("keeps a stopped session that still holds a question", () => {
    const carried = sess("s", [], { alive: false, state: "stopped", carried: "question", resumable: true });
    expect(shape([carried], [])).toEqual([["needs_you", ["session:s"]]]);
  });

  it("does not let the stopped toggle change a work item's lane", () => {
    const stopped = sess("s", [link("o/r#1")], { alive: false });
    expect(shape([stopped], [row("o/r#1")])).toEqual([["in_progress", ["github:o/r#1"]]]);
  });

  it("narrows by working set without moving a card to another lane", () => {
    const set: WorkingSet = { id: "w", name: "w", repos: ["app"], convs: [], sessions: [], schedules: [] };
    const outside = sess("out", [link("o/r#1")], { repo: "other" });
    const inside = sess("in", [link("o/r#2")], { repo: "app" });
    const items = [row("o/r#1"), row("o/r#2"), row("o/r#3")];
    expect(shape([outside, inside], items, { set })).toEqual([
      ["in_progress", ["github:o/r#2"]],
      // Nobody drives #3, so it stays; #1 is another set's work, not a To do of this one.
      ["todo", ["github:o/r#3"]],
    ]);
  });
});

describe("board links", () => {
  it("links a pull request only to a PR page of that pull request", () => {
    const pr = { provider: "github", key: "o/r#5" };
    expect(boardPRURL({ ...pr, url: "https://github.com/O/R/pull/5?x=1" })).toBe("https://github.com/O/R/pull/5");
    for (const url of [
      "javascript:alert(1)",
      "https://evil.example/o/r/pull/5",
      "http://github.com/o/r/pull/5",
      "https://u@github.com/o/r/pull/5",
      "https://github.com/o/r/pull/6",
      "https://github.com/o/other/pull/5",
      "",
    ])
      expect(boardPRURL({ ...pr, url }), url).toBeNull();
  });

  const only = (sessions: Session[], items: WorkItem[]) => boardCards(sessions, items)[0];

  it("takes a card's page from the inbox row, https only", () => {
    const jira = row("PROJ-1", { provider: "jira", url: "https://jira.example/browse/PROJ-1" });
    expect(boardItemURL(only([], [jira]), [jira])).toBe("https://jira.example/browse/PROJ-1");
    const bad = row("o/r#1", { url: "javascript:alert(1)" });
    expect(boardItemURL(only([], [bad]), [bad])).toBeNull();
  });

  it("never links to a URL a session's link carries for an item", () => {
    const s = sess("s", [link("o/r#1", { url: "https://evil.example/phish" })]);
    expect(boardItemURL(only([s], []), [])).toBe("https://github.com/o/r/issues/1");
    const j = sess("j", [link("PROJ-1", { provider: "jira", url: "https://evil.example/browse/PROJ-1" })]);
    expect(boardItemURL(only([j], []), [])).toBeNull();
  });

  it("gives a session-only card no page", () => {
    expect(boardItemURL(only([sess("s")], []), [])).toBeNull();
  });
});

describe("asOfText", () => {
  const now = new Date(2026, 11, 8, 18, 0).getTime();

  it("is the time alone for today, and carries the date for any other day", () => {
    const today = asOfText(new Date(2026, 11, 8, 9, 5).getTime(), now);
    const yesterday = asOfText(new Date(2026, 11, 7, 9, 5).getTime(), now);
    expect(today).toContain("05");
    expect(today).not.toContain("12");
    expect(yesterday).toContain("12");
    expect(yesterday).toContain("07");
  });

  it("takes the day from the member's display time zone", () => {
    setFormatPrefs("", "Asia/Tokyo");
    try {
      // 23:50 on the 7th and 00:10 on the 8th in Tokyo; one day in UTC.
      const text = asOfText(Date.UTC(2026, 11, 7, 14, 50), Date.UTC(2026, 11, 7, 15, 10));
      expect(text).toContain("23:50");
      expect(text).toContain("07");
    } finally {
      setFormatPrefs("", "");
    }
  });
});

describe("the stored pane", () => {
  it("keeps the lane grouping across a reload, and only a true one", () => {
    expect(validateStoredContent({ kind: "sessions", showStopped: false, byLane: true })).toEqual({
      kind: "sessions",
      showStopped: false,
      byLane: true,
    });
    expect(validateStoredContent({ kind: "sessions", showStopped: false, byLane: "yes" })).toEqual({
      kind: "sessions",
      showStopped: false,
    });
  });
});
