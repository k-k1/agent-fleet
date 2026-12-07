import { describe, expect, it } from "vitest";
import { boardCards, laneOf } from "./board.ts";
import { needsAttention } from "../../lib/sessionview.ts";
import { readWorkItems } from "../workitems/read.ts";
import type { BoardCard, Lane } from "./board.ts";
import type { Session, SessionWorkLink, SessionWorkLinkFacts, SessionWorkLinkRole } from "../../types/session.ts";
import type { WorkItem } from "../workitems/read.ts";

const at = (hh: number) => `2026-12-01T${String(hh).padStart(2, "0")}:00:00Z`;
const T = (hh: number) => Date.parse(at(hh));

const sess = (name: string, links: SessionWorkLink[] = [], over: Partial<Session> = {}): Session => ({
  name,
  kind: "claude",
  alive: true,
  state: "idle",
  links,
  ...over,
});
const link = (key: string, role: SessionWorkLinkRole = "working", over: Partial<SessionWorkLink> = {}): SessionWorkLink => ({
  provider: "github",
  key,
  role,
  ...over,
});
const facts = (hh: number, over: Partial<SessionWorkLinkFacts> = {}): SessionWorkLinkFacts => ({ observedAt: at(hh), ...over });
const prLink = (key: string, over: Partial<SessionWorkLink> = {}, f?: Partial<SessionWorkLinkFacts>, hh = 10): SessionWorkLink =>
  link(key, "created", { state: "open", facts: facts(hh, f), ...over });

const row = (key: string, over: Partial<WorkItem> = {}, hh = 9): WorkItem => ({
  id: `${key}-${hh}`,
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
  updatedAt: at(1),
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
  fetchedAt: at(hh),
  observedAt: at(hh),
  checksAt: at(hh),
  mergeableAt: at(hh),
  ...over,
});
const prRow = (key: string, over: Partial<WorkItem> = {}, hh = 9): WorkItem => row(key, { kind: "pr", ...over }, hh);
const ci = (state: string) => ({ state, total: 1, failed: state === "failure" ? 1 : 0, pending: 0 });

const TICKET = "o/r#1";
const PR = "o/r#2";
const PR2 = "o/r#3";

const card = (cards: BoardCard[], id: string): BoardCard => {
  const found = cards.find((c) => c.id === id);
  if (!found) throw new Error(`no card ${id} among ${cards.map((c) => c.id).join(", ")}`);
  return found;
};
const ids = (cards: BoardCard[]) => cards.map((c) => c.id).sort();
const laneIn = (sessions: Session[], items: WorkItem[], id = `github:${TICKET}`): Lane =>
  laneOf(card(boardCards(sessions, items), id)).lane;

describe("laneOf: Done", () => {
  it("is where a ticket the tracker calls done goes, even with a question pending", () => {
    const s = sess("s1", [link(TICKET)], { state: "question" });
    expect(laneIn([s], [row(TICKET, { state: "done" })])).toBe("done");
  });
  it("does not win over an open PR", () => {
    const s = sess("s1", [link(TICKET), prLink(PR)]);
    expect(laneIn([s], [row(TICKET, { state: "done" })])).toBe("in_review");
  });
  it("takes a merged PR once no driving session is alive or carrying", () => {
    const s = sess("s1", [link(TICKET), prLink(PR, { state: "merged" })], { alive: false, state: undefined });
    expect(laneIn([s], [])).toBe("done");
  });
  it("keeps a ticket with a merged PR open while a session is alive", () => {
    const s = sess("s1", [link(TICKET), prLink(PR, { state: "merged" })]);
    expect(laneIn([s], [])).toBe("in_progress");
  });
  it("keeps it open for a folded session that carries a question", () => {
    const s = sess("s1", [link(TICKET), prLink(PR, { state: "merged" })], { alive: false, carried: "question" });
    expect(laneIn([s], [])).toBe("needs_you");
  });
  it("is where a PR's own card goes as soon as the PR is merged, whatever its session does", () => {
    const s = sess("s1", [prLink(PR, { state: "merged" })], { state: "question" });
    expect(laneIn([s], [], `github:${PR}`)).toBe("done");
  });
  it("is not read off an ended PR row", () => {
    const s = sess("s1", [link(PR, "working", { url: "https://github.com/o/r/pull/2" })]);
    expect(laneIn([s], [prRow(PR, { state: "done" })], `github:${PR}`)).toBe("in_progress");
  });
});

describe("laneOf: Needs you", () => {
  const states = ["question", "plan", "permission", "blocked", "auth", "spend_limit"];
  it.each(states)("takes a live session in state %s", (state) => {
    expect(laneIn([sess("s1", [link(TICKET)], { state })], [])).toBe("needs_you");
  });
  it("takes input that was not delivered, and a carried interaction", () => {
    expect(laneIn([sess("s1", [link(TICKET)], { inputNotDelivered: true })], [])).toBe("needs_you");
    expect(laneIn([sess("s1", [link(TICKET)], { alive: false, carried: "plan" })], [])).toBe("needs_you");
  });
  it("leaves out a usage-limit wait and a session whose folder is gone", () => {
    expect(laneIn([sess("s1", [link(TICKET)], { state: "limited" })], [])).toBe("in_progress");
    const gone = sess("s1", [link(TICKET)], { alive: false, carried: "question", resumable: false });
    expect(laneIn([gone], [])).toBe("in_progress");
    expect(needsAttention(gone)).toBe(false);
  });
  it.each([
    ["failed CI", { checks: "failure" as const }],
    ["changes requested", { changesRequested: true }],
    ["a conflict", { conflict: true }],
  ])("takes an open PR with %s, a draft too", (_, f) => {
    expect(laneIn([sess("s1", [link(TICKET), prLink(PR, {}, f)])], [])).toBe("needs_you");
    expect(laneIn([sess("s1", [link(TICKET), prLink(PR, { state: "draft" }, f)])], [])).toBe("needs_you");
  });
  it("takes a review request with failing CI that no session holds", () => {
    expect(laneIn([], [prRow(PR, { checks: ci("failure") })], `github:${PR}`)).toBe("needs_you");
  });
  it("beats Ready to merge", () => {
    const s = sess("s1", [link(TICKET), prLink(PR, {}, { ready: true })], { state: "question" });
    expect(laneIn([s], [])).toBe("needs_you");
  });
});

describe("laneOf: Ready to merge, In review, In progress, To do", () => {
  it("is ready when every open PR is", () => {
    const s = sess("s1", [link(TICKET), prLink(PR, {}, { ready: true }), prLink(PR2, {}, { ready: true })]);
    expect(laneIn([s], [])).toBe("ready");
  });
  it.each([
    ["another PR is not ready", prLink(PR2, {}, {})],
    ["another PR is a draft", prLink(PR2, { state: "draft" }, { ready: true })],
    ["another PR was never observed", link(PR2, "created", { url: "https://github.com/o/r/pull/3" })],
  ])("is in review when %s", (_, other) => {
    const s = sess("s1", [link(TICKET), prLink(PR, {}, { ready: true }), other]);
    expect(laneIn([s], [])).toBe("in_review");
  });
  it("is never ready from the inbox row alone", () => {
    expect(laneIn([], [prRow(PR, { checks: ci("success"), mergeable: "clean" })], `github:${PR}`)).toBe("in_review");
  });
  it("is in progress with a session and no PR, running or stopped, or with only a draft PR", () => {
    expect(laneIn([sess("s1", [link(TICKET)])], [row(TICKET)])).toBe("in_progress");
    expect(laneIn([sess("s1", [link(TICKET)], { alive: false })], [row(TICKET)])).toBe("in_progress");
    expect(laneIn([], [prRow(PR, { state: "in_progress" })], `github:${PR}`)).toBe("in_progress");
  });
  it("is to do with an inbox row and nothing else", () => {
    expect(laneIn([], [row(TICKET)])).toBe("todo");
  });
});

describe("boardCards: attachment and roles", () => {
  it("lets only a driving role attach or move anything", () => {
    const driver = sess("s1", [link(TICKET)]);
    const onlooker = sess("s2", [link(TICKET, "watching")], { state: "question" });
    const cards = boardCards([driver, onlooker], []);
    const c = card(cards, `github:${TICKET}`);
    expect(c.sessions.map((s) => s.name)).toEqual(["s1"]);
    expect(c.onlookers.map((o) => [o.session.name, o.role])).toEqual([["s2", "watching"]]);
    expect(laneOf(c).lane).toBe("in_progress");
    // The onlooker drives nothing, so it is also its own card.
    expect(laneOf(card(cards, "session:s2")).lane).toBe("needs_you");
  });
  it("does not let a merely watched PR's failing CI move the ticket", () => {
    const s = sess("s1", [link(TICKET), prLink(PR, { role: "reviewing" }, { checks: "failure" })]);
    const c = card(boardCards([s], []), `github:${TICKET}`);
    expect(c.prs).toEqual([]);
    expect(laneOf(c).lane).toBe("in_progress");
  });
  it("creates no card for a watched item that is nowhere else", () => {
    expect(ids(boardCards([sess("s1", [link(TICKET, "watching")])], []))).toEqual(["session:s1"]);
  });
  it("attaches a session and its PR to every ticket it drives, and the PR makes no card of its own", () => {
    const s = sess("s1", [link(TICKET), link("o/r#9"), prLink(PR)]);
    const cards = boardCards([s], [prRow(PR)]);
    expect(ids(cards)).toEqual([`github:${TICKET}`, "github:o/r#9"]);
    for (const c of cards) expect(c.prs.map((p) => p.key)).toEqual([PR]);
  });
  it("gives a PR its own card when a session drives it with no ticket", () => {
    const cards = boardCards([sess("s1", [link(TICKET), prLink(PR)]), sess("s2", [prLink(PR)])], []);
    expect(card(cards, `github:${PR}`).sessions.map((s) => s.name)).toEqual(["s2"]);
    expect(card(cards, `github:${PR}`).type).toBe("pr");
    expect(card(cards, `github:${TICKET}`).sessions.map((s) => s.name)).toEqual(["s1"]);
  });
  it("folds the case of provider and key", () => {
    const cards = boardCards([sess("s1", [link("O/R#1", "working", { provider: "GitHub" })])], [row(TICKET)]);
    expect(ids(cards)).toEqual([`github:${TICKET}`]);
    expect(cards[0].item?.key).toBe(TICKET);
    expect(cards[0].title).toBe(`title of ${TICKET}`);
  });
  it("keeps the same key of another provider apart", () => {
    const bb = row(TICKET, { provider: "bitbucket" });
    expect(ids(boardCards([], [row(TICKET), bb]))).toEqual([`bitbucket:${TICKET}`, `github:${TICKET}`]);
  });
  it("shows a reviewing session as a chip on the card that carries the PR", () => {
    const cards = boardCards([sess("s1", [link(TICKET), prLink(PR)]), sess("s2", [prLink(PR, { role: "reviewing" })])], []);
    expect(card(cards, `github:${TICKET}`).onlookers.map((o) => [o.session.name, o.role])).toEqual([["s2", "reviewing"]]);
  });
  it("takes a launch link with no state, facts or URL as the item it names", () => {
    const c = card(boardCards([sess("s1", [link(PR, "started")])], []), `github:${PR}`);
    expect(c.type).toBe("item");
  });
});

describe("boardCards: a PR that ended", () => {
  it("leaves the card's PR set when closed unmerged", () => {
    const s = sess("s1", [link(TICKET), prLink(PR, { state: "closed" })]);
    const c = card(boardCards([s], []), `github:${TICKET}`);
    expect(c.prs).toEqual([]);
    expect(laneOf(c).lane).toBe("in_progress");
  });
  it("makes no card by itself, as a row or as a watched link", () => {
    expect(boardCards([], [prRow(PR, { state: "done" })])).toEqual([]);
    const watcher = sess("s1", [prLink(PR, { state: "closed", role: "watching" })]);
    expect(ids(boardCards([watcher], [prRow(PR, { state: "done" })]))).toEqual(["session:s1"]);
  });
  it("keeps a done card when a link says the ended row merged", () => {
    const watcher = sess("s1", [prLink(PR, { state: "merged", role: "watching" })]);
    expect(laneIn([watcher], [prRow(PR, { state: "done" })], `github:${PR}`)).toBe("done");
  });
});

describe("boardCards: one PR, one entry", () => {
  const only = (sessions: Session[], items: WorkItem[]) => {
    const c = card(boardCards(sessions, items), `github:${PR}`);
    expect(c.prs).toHaveLength(1);
    return c.prs[0];
  };

  it("takes each fact from the newest observation that has it", () => {
    const s = sess("s1", [prLink(PR, {}, { checks: "success", changesRequested: true }, 10)]);
    const newer = only([s], [prRow(PR, { checks: ci("failure"), mergeable: "conflict" }, 11)]);
    expect([newer.checks, newer.conflict, newer.changesRequested]).toEqual(["failure", true, true]);
    const older = only([s], [prRow(PR, { checks: ci("failure"), mergeable: "conflict" }, 8)]);
    expect([older.checks, older.conflict]).toEqual(["success", false]);
  });
  it("does not read an empty row value as an observation", () => {
    const s = sess("s1", [prLink(PR, {}, { checks: "failure", conflict: true }, 10)]);
    const pr = only([s], [prRow(PR, { mergeable: "unknown" }, 11)]);
    expect([pr.checks, pr.conflict]).toEqual(["failure", true]);
  });
  it("orders checks and mergeability by their own stamps", () => {
    const s = sess("s1", [prLink(PR, {}, { checks: "success" }, 10)]);
    const pr = only([s], [prRow(PR, { checks: ci("failure"), checksAt: at(8), observedAt: at(12) }, 12)]);
    expect(pr.checks).toBe("success");
  });
  it("lets merged win over a later-looking open", () => {
    const s = sess("s1", [prLink(PR, { state: "merged" }, {}, 8)]);
    expect(only([s], [prRow(PR, {}, 11)]).state).toBe("merged");
  });
  it("takes the newest state otherwise, in both directions", () => {
    const closed = sess("s1", [prLink(PR, { state: "closed" }, {}, 8)]);
    expect(only([closed], [prRow(PR, {}, 11)]).state).toBe("open");
    const open = sess("s1", [prLink(PR, {}, {}, 8)]);
    expect(card(boardCards([open], [prRow(PR, { state: "done" }, 11)]), `github:${PR}`).prs).toEqual([]);
  });
  it("takes the newest of several sessions' links and counts one PR", () => {
    const stale = sess("s1", [link(TICKET), prLink(PR, {}, { checks: "failure" }, 8)]);
    const fresh = sess("s2", [link(TICKET), prLink(PR, {}, { checks: "success", ready: true }, 10)]);
    const c = card(boardCards([stale, fresh], []), `github:${TICKET}`);
    expect(c.prs).toHaveLength(1);
    expect(laneOf(c).lane).toBe("ready");
  });
  it.each([
    ["green CI", { checks: ci("success") }],
    ["unknown mergeability", { mergeable: "unknown" }],
  ])("retires ready after a later row observation of %s", (_, over) => {
    const s = sess("s1", [prLink(PR, {}, { ready: true }, 10)]);
    expect(only([s], [prRow(PR, over, 11)]).ready).toBe(false);
    expect(only([s], [prRow(PR, over, 9)]).ready).toBe(true);
    // A newer Agent verdict brings it back.
    const again = sess("s2", [prLink(PR, {}, { ready: true }, 12)]);
    expect(only([s, again], [prRow(PR, over, 11)]).ready).toBe(true);
  });
  it("does not retire ready for a later row that observed neither", () => {
    const s = sess("s1", [prLink(PR, {}, { ready: true }, 10)]);
    expect(only([s], [prRow(PR, {}, 11)]).ready).toBe(true);
  });
});

describe("laneOf: as of", () => {
  const asOf = (sessions: Session[], items: WorkItem[], id = `github:${TICKET}`) =>
    laneOf(card(boardCards(sessions, items), id)).asOf;

  it("is the oldest time among the facts that put the card there", () => {
    const s = sess("s1", [link(TICKET), prLink(PR, {}, { checks: "failure" }, 10), prLink(PR2, {}, { conflict: true }, 7)]);
    expect(asOf([s], [row(TICKET, {}, 3)])).toBe(T(7));
    const ready = sess("s1", [link(TICKET), prLink(PR, {}, { ready: true }, 10), prLink(PR2, {}, { ready: true }, 8)]);
    expect(asOf([ready], [])).toBe(T(8));
  });
  it("is the inbox row's time for the tracker's done and for to do", () => {
    expect(asOf([], [row(TICKET, {}, 5)])).toBe(T(5));
    expect(asOf([], [row(TICKET, { state: "done" }, 6)])).toBe(T(6));
  });
  it("falls back to the fetch time of a row with no observation stamp", () => {
    expect(asOf([], [row(TICKET, { observedAt: "", fetchedAt: at(4) })])).toBe(T(4));
  });
  it("is nothing when no fact has a time", () => {
    expect(asOf([sess("s1", [link(TICKET)], { state: "question" })], [row(TICKET)])).toBeNull();
    expect(asOf([sess("s1", [link(TICKET), link(PR, "created", { state: "open" })])], [])).toBeNull();
  });
});

describe("the inbox payload", () => {
  it("keeps the row stamps the board dates cards by", () => {
    const stamps = { fetchedAt: at(1), observedAt: at(2), checksAt: at(3), mergeableAt: at(4) };
    const { payload } = readWorkItems({ items: [{ provider: "github", key: TICKET, ...stamps }], queries: [] });
    expect(payload?.items[0]).toMatchObject(stamps);
  });
});
