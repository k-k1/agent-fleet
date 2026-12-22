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
  it("is not held open by a carried question whose folder is gone", () => {
    const s = sess("s1", [link(TICKET), prLink(PR, { state: "merged" })], { alive: false, carried: "question", resumable: false });
    expect(laneIn([s], [])).toBe("done");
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
  it.each([
    ["gitlab", "git.example/g/web!12", "https://git.example/g/web/-/merge_requests/12"],
    ["gitea", "tea.example:3000/o/web#12", "https://tea.example:3000/o/web/pulls/12"],
  ])("is ready for a %s PR the Agent found ready, merged with its inbox row", (provider, key, url) => {
    const s = sess("s1", [prLink(key, { provider, url }, { ready: true, checks: "success" })]);
    const cards = boardCards([s], [prRow(key, { provider, url })]);
    const c = card(cards, `${provider}:${key}`);
    expect([cards.length, c.type, c.prs.length, laneOf(c).lane]).toEqual([1, "pr", 1, "ready"]);
  });
  it("is in progress with a session and no PR, running or stopped, or with only a draft PR", () => {
    expect(laneIn([sess("s1", [link(TICKET)])], [row(TICKET)])).toBe("in_progress");
    expect(laneIn([sess("s1", [link(TICKET)], { alive: false })], [row(TICKET)])).toBe("in_progress");
    expect(laneIn([], [prRow(PR, { state: "in_progress" })], `github:${PR}`)).toBe("in_progress");
  });
  it("is to do with an inbox row and nothing else", () => {
    expect(laneIn([], [row(TICKET)])).toBe("todo");
  });
  it("takes a link launched from a PR for a PR before anything read it (#5062)", () => {
    const launched = sess("s1", [link(PR, "started", { kind: "pull_request" })]);
    const c = card(boardCards([launched], []), `github:${PR}`);
    expect([c.type, c.prs.map((p) => p.key)]).toEqual(["pr", [PR]]);
    // No row and no address on the link: the page comes from the key.
    expect(c.url).toBe("https://github.com/o/r/pull/2");
    for (const wrong of ["https://github.com/o/r/issues/2", "https://github.com/o/r/pull/3"]) {
      const other = sess("s3", [link(PR, "working", { url: wrong })]);
      expect(card(boardCards([other, launched], []), `github:${PR}`).url).toBe("https://github.com/o/r/pull/2");
    }
    // A forge's page cannot be built from the key: the link's own is the only one there is.
    const mr = { provider: "gitlab", kind: "pull_request" as const, url: "https://git.example/g/web/-/merge_requests/12" };
    const forge = boardCards([sess("s4", [link("git.example/g/web!12", "started", mr)])], []);
    expect(forge.map((x) => [x.type, x.url])).toEqual([["pr", mr.url]]);
    const issue = sess("s2", [link(TICKET, "started", { kind: "issue" })]);
    expect(card(boardCards([issue], []), `github:${TICKET}`).type).toBe("item");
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
  it("makes no card of an ended row for a merged link that only watches", () => {
    const watcher = sess("s1", [prLink(PR, { state: "merged", role: "watching" })]);
    expect(ids(boardCards([watcher], [prRow(PR, { state: "done" })]))).toEqual(["session:s1"]);
  });
  it("makes no card of an open row that a newer link says closed", () => {
    const watcher = sess("s1", [prLink(PR, { state: "closed", role: "watching" })]);
    expect(ids(boardCards([watcher], [prRow(PR)]))).toEqual(["session:s1"]);
  });
  it("drops the closed PR's card once its session drives a replacement", () => {
    const s = sess("s1", [prLink(PR, { state: "closed" }), prLink(PR2)]);
    expect(ids(boardCards([s], []))).toEqual([`github:${PR2}`]);
  });
  it("keeps the closed PR's card for a session that drives nothing else", () => {
    const c = card(boardCards([sess("s1", [prLink(PR, { state: "closed" })])], []), `github:${PR}`);
    expect([c.sessions.length, c.prs.length, laneOf(c).lane]).toEqual([1, 0, "in_progress"]);
  });
  it("takes no chip onto a ticket from a PR that left it", () => {
    const driver = sess("s1", [link(TICKET), prLink(PR, { state: "closed" })]);
    const reviewer = sess("s2", [prLink(PR, { state: "closed", role: "reviewing" })]);
    expect(card(boardCards([driver, reviewer], []), `github:${TICKET}`).onlookers).toEqual([]);
  });
});

describe("boardCards: several rows, chips and orphans", () => {
  it("reads the newest of the rows two queries returned", () => {
    const cards = boardCards([], [row(TICKET, {}, 8), row(TICKET, { state: "done", queryId: "q2" }, 11)]);
    expect(cards).toHaveLength(1);
    expect(laneOf(cards[0])).toEqual({ lane: "done", asOf: T(11) });
  });
  it("lists a session once, as reviewing over watching, and never a driver", () => {
    // s1 drives the ticket and only watches the PR that s4 brings onto it.
    const driver = sess("s1", [link(TICKET), prLink(PR, { role: "watching" })]);
    const author = sess("s4", [link(TICKET), prLink(PR)]);
    const other = sess("s2", [link(TICKET, "reviewing"), prLink(PR, { role: "watching" })]);
    const third = sess("s3", [link(TICKET, "watching"), prLink(PR, { role: "reviewing" })]);
    const c = card(boardCards([driver, other, third, author], []), `github:${TICKET}`);
    expect(c.onlookers.map((o) => [o.session.name, o.role])).toEqual([
      ["s2", "reviewing"],
      ["s3", "reviewing"],
    ]);
  });
  it("gives a session with no link its own card", () => {
    const c = card(boardCards([sess("s1")], []), "session:s1");
    expect([c.type, laneOf(c).lane]).toEqual(["session", "in_progress"]);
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
  it("orders mergeability by its own stamp", () => {
    const s = sess("s1", [prLink(PR, {}, {}, 10)]);
    const pr = only([s], [prRow(PR, { mergeable: "conflict", mergeableAt: at(8), observedAt: at(12) }, 12)]);
    expect(pr.conflict).toBe(false);
  });
  it("lets any timed row observation beat a link with no facts", () => {
    const old = sess("s1", [prLink(PR, { facts: undefined, state: "draft" })]);
    expect(only([old], [prRow(PR)]).state).toBe("open");
  });
  it("orders the row's nanosecond stamp against the Agent's seconds", () => {
    const s = sess("s1", [prLink(PR, {}, { checks: "success" }, 10)]);
    const stamp = "2026-12-01T10:00:01.123456789Z";
    expect(only([s], [prRow(PR, { checks: ci("failure"), checksAt: stamp })]).checks).toBe("failure");
  });
  it("carries the wait for approval of the read that won the CI value, and only while pending", () => {
    const held = sess("s1", [prLink(PR, {}, { checks: "pending", awaitingApproval: true }, 10)]);
    expect(only([held], []).awaitingApproval).toBe(true);
    // A newer inbox read of the same "pending" that says nothing on approval (a list refresh) reads as running.
    expect(only([held], [prRow(PR, { checks: ci("pending") }, 11)]).awaitingApproval).toBe(false);
    // A newer panel read that found every pending check held says so, with or without a session's link.
    const panel = { state: "pending", total: 3, failed: 0, pending: 3, awaitingApproval: 3 };
    expect(only([held], [prRow(PR, { checks: panel }, 11)]).awaitingApproval).toBe(true);
    expect(only([], [prRow(PR, { checks: panel })]).awaitingApproval).toBe(true);
    // Some held and some running is not a wait for approval: something is running.
    expect(only([], [prRow(PR, { checks: { ...panel, awaitingApproval: 2 } })]).awaitingApproval).toBe(false);
    // An older inbox read does not take the wait away from the newer Agent read.
    expect(only([held], [prRow(PR, { checks: ci("pending"), checksAt: at(8), observedAt: at(12) }, 12)]).awaitingApproval).toBe(true);
    // A flag on a rollup that is not pending (a stale or malformed relay) is not a wait.
    const stale = sess("s1", [prLink(PR, {}, { checks: "success", awaitingApproval: true }, 10)]);
    expect(only([stale], []).awaitingApproval).toBe(false);
  });
  it("reads an unknown CI value from a link as nothing", () => {
    const s = sess("s1", [prLink(PR, {}, { checks: "green" as unknown as "success" })]);
    expect(only([s], []).checks).toBe("");
  });
  it.each([
    ["a draft", { state: "in_progress" }],
    ["ended", { state: "done" }],
  ])("is not ready once a newer row says %s", (_, over) => {
    const s = sess("s1", [link(TICKET), prLink(PR, {}, { ready: true }, 10)]);
    const c = card(boardCards([s], [prRow(PR, over, 11)]), `github:${TICKET}`);
    expect(c.prs.some((p) => p.ready)).toBe(false);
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
    ["failing CI", { checks: ci("failure") }],
    ["pending CI", { checks: ci("pending") }],
    ["a conflict", { mergeable: "conflict" }],
  ])("retires ready after a later row observation of %s", (_, over) => {
    const s = sess("s1", [prLink(PR, {}, { ready: true }, 10)]);
    expect(only([s], [prRow(PR, over, 11)]).ready).toBe(false);
    expect(only([s], [prRow(PR, over, 9)]).ready).toBe(true);
    // A newer Agent verdict brings it back.
    const again = sess("s2", [prLink(PR, {}, { ready: true }, 12)]);
    expect(only([s, again], [prRow(PR, over, 11)]).ready).toBe(true);
  });
  it.each([
    ["green CI", { checks: ci("success") }],
    ["a clean merge", { mergeable: "clean" }],
    ["unknown mergeability", { mergeable: "unknown" }],
    ["green CI and a clean merge", { checks: ci("success"), mergeable: "clean" }],
  ])("keeps ready after a later row observation of %s", (_, over) => {
    const s = sess("s1", [link(TICKET), prLink(PR, {}, { ready: true }, 10)]);
    const c = card(boardCards([s], [prRow(PR, over, 11)]), `github:${TICKET}`);
    expect(c.prs[0].ready).toBe(true);
    expect(laneOf(c)).toEqual({ lane: "ready", asOf: T(10) });
  });
  it("retires ready when any later row disagrees, even if a still later one agrees", () => {
    const s = sess("s1", [prLink(PR, {}, { ready: true }, 10)]);
    const rows = [prRow(PR, { checks: ci("failure") }, 11), prRow(PR, { checks: ci("success") }, 12)];
    expect(only([s], rows).ready).toBe(false);
  });
  it("brings ready back once the inbox replaces the disagreeing row with an agreeing one not updated since", () => {
    // The cache replaces a query's rows on every read, and the board stores nothing (decision 3).
    const s = sess("s1", [prLink(PR, {}, { ready: true }, 10)]);
    expect(only([s], [prRow(PR, { checks: ci("failure") }, 11)]).ready).toBe(false);
    expect(only([s], [prRow(PR, { checks: ci("success") }, 12)]).ready).toBe(true);
  });
  it.each([
    ["failing CI", { checks: ci("failure") }, "checksAt"],
    ["a conflict", { mergeable: "conflict" }, "mergeableAt"],
  ] as const)("times %s by its own observation, not the row's", (_, over, field) => {
    const s = sess("s1", [prLink(PR, {}, { ready: true }, 10)]);
    // The row was fetched after the verdict, but the fact itself is older or the same instant.
    expect(only([s], [prRow(PR, { ...over, [field]: at(9) }, 11)]).ready).toBe(true);
    expect(only([s], [prRow(PR, { ...over, [field]: at(10) }, 11)]).ready).toBe(true);
    // A fact observed after the verdict on a row fetched before it still counts.
    expect(only([s], [prRow(PR, { ...over, [field]: at(11), observedAt: at(9), fetchedAt: at(9) }, 9)]).ready).toBe(false);
    // With no time of its own, the fact takes the row's fetch time.
    expect(only([s], [prRow(PR, { ...over, [field]: undefined, fetchedAt: at(11) }, 9)]).ready).toBe(false);
    expect(only([s], [prRow(PR, { ...over, [field]: undefined, fetchedAt: at(9) }, 11)]).ready).toBe(true);
  });
  it("keeps the PR's own CI and conflict facts from the newest observation either way", () => {
    const s = sess("s1", [prLink(PR, {}, { ready: true, checks: "success" }, 10)]);
    const pr = only([s], [prRow(PR, { checks: ci("failure"), mergeable: "conflict" }, 11)]);
    expect(pr).toMatchObject({ checks: "failure", conflict: true, ready: false });
    expect(laneOf(card(boardCards([s], [prRow(PR, { checks: ci("failure") }, 11)]), `github:${PR}`)).lane).toBe("needs_you");
  });
  it("does not retire ready for a later row that observed neither", () => {
    const s = sess("s1", [prLink(PR, {}, { ready: true }, 10)]);
    expect(only([s], [prRow(PR, {}, 11)]).ready).toBe(true);
  });
  it.each([
    ["says nothing else", {}],
    ["agrees", { checks: ci("success"), mergeable: "clean" }],
  ])("retires ready once the tracker updated the PR after the verdict, though the row %s", (_, over) => {
    const s = sess("s1", [link(TICKET), prLink(PR, {}, { ready: true }, 10)]);
    const c = card(boardCards([s], [prRow(PR, { ...over, updatedAt: at(11) }, 12)]), `github:${TICKET}`);
    expect(c.prs[0].ready).toBe(false);
    expect(laneOf(c).lane).toBe("in_review");
    // A newer Agent verdict brings it back while the row still reports that update.
    const again = sess("s2", [link(TICKET), prLink(PR, {}, { ready: true }, 12)]);
    expect(laneOf(card(boardCards([s, again], [prRow(PR, { ...over, updatedAt: at(11) }, 12)]), `github:${TICKET}`)).lane).toBe("ready");
  });
  it.each([
    ["older than the verdict", at(9)],
    ["the verdict's own instant", at(10)],
    ["missing", ""],
  ])("keeps ready while the row's tracker update is %s", (_, updatedAt) => {
    const s = sess("s1", [link(TICKET), prLink(PR, {}, { ready: true }, 10)]);
    // The row itself was read after the verdict: only the tracker's update time counts.
    expect(laneIn([s], [prRow(PR, { updatedAt }, 11)])).toBe("ready");
  });
  it("keeps ready on an update cut to the second the verdict is inside", () => {
    // The update may have come before the read the verdict is from, which then already saw it.
    const s = sess("s1", [prLink(PR, {}, { ready: true, observedAt: "2026-12-01T10:00:00.800Z" }, 10)]);
    expect(only([s], [prRow(PR, { updatedAt: at(10) }, 11)]).ready).toBe(true);
    expect(only([s], [prRow(PR, { updatedAt: "2026-12-01T10:00:01Z" }, 11)]).ready).toBe(false);
  });
  it("retires ready on a later update in the verdict's own second when the time has a fraction", () => {
    const s = sess("s1", [prLink(PR, {}, { ready: true, observedAt: "2026-12-01T10:00:00.400Z" }, 10)]);
    const ready = (updatedAt: string) => only([s], [prRow(PR, { updatedAt }, 11)]).ready;
    expect(ready("2026-12-01T10:00:00.5Z")).toBe(false);
    expect(ready("2026-12-01T10:00:00.049604Z")).toBe(true);
  });
  it("retires ready on the latest update any row reports, whichever row was read last", () => {
    const s = sess("s1", [prLink(PR, {}, { ready: true }, 10)]);
    const rows = [prRow(PR, { updatedAt: at(11) }, 11), prRow(PR, { queryId: "q2", updatedAt: at(9) }, 12)];
    expect(only([s], rows).ready).toBe(false);
    expect(only([s], rows.reverse()).ready).toBe(false);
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
  it("is the PR's observation for done, in review and a draft in progress", () => {
    const merged = sess("s1", [link(TICKET), prLink(PR, { state: "merged" }, {}, 7)], { alive: false });
    expect(asOf([merged], [])).toBe(T(7));
    expect(asOf([sess("s1", [link(TICKET), prLink(PR, {}, {}, 6)])], [])).toBe(T(6));
    expect(asOf([sess("s1", [link(TICKET), prLink(PR, { state: "draft" }, {}, 5)])], [])).toBe(T(5));
  });
  it("is the conflicting row's time for a review request with no session", () => {
    const cards = boardCards([], [prRow(PR, { mergeable: "conflict" }, 6)]);
    expect(laneOf(cards[0])).toEqual({ lane: "needs_you", asOf: T(6) });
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

// #6297: a GitLab or Gitea / Forgejo key names its server by host only.
describe("a forge key on two servers", () => {
  const KEY = "git.example/acme/web#7";
  const page = (base: string) => `https://git.example${base}/acme/web/-/issues/7`;
  const of = (base: string, over: Partial<WorkItem> = {}, hh = 9) => row(KEY, { provider: "gitlab", url: page(base), ...over }, hh);
  const linked = (name: string, url?: string) => sess(name, [link(KEY, "working", { provider: "gitlab", url })]);
  const drivers = (cards: BoardCard[]) => cards.map((c) => [c.id, c.sessions.map((s) => s.name), c.url]);

  it("does not let a session of the previous server drive the current one's card", () => {
    expect(drivers(boardCards([linked("old", page("/old")), linked("now", page("/new"))], [of("/new")]))).toEqual([
      [`gitlab:${KEY}@https://git.example/old`, ["old"], page("/old")],
      [`gitlab:${KEY}`, ["now"], page("/new")],
    ]);
  });

  it("keeps two servers apart with no row to say which is current, whatever the sessions' order", () => {
    const both = [linked("old", page("/old")), linked("now", page("/new")), linked("plain")];
    const by = (list: Session[]) => drivers(boardCards(list, [])).map(([id, names]) => [id, [...(names as string[])].sort()]).sort();
    expect(by(both)).toEqual([
      [`gitlab:${KEY}`, ["now", "plain"]],
      [`gitlab:${KEY}@https://git.example/old`, ["old"]],
    ]);
    expect(by([...both].reverse())).toEqual(by(both));
  });

  it("gives a row the previous connection left a card of its own", () => {
    const cards = boardCards([], [of("/old", { title: "old" }, 8), of("/new", { title: "new" }, 9)]);
    expect(cards.map((c) => c.title).sort()).toEqual(["new", "old"]);
  });

  it("keeps a link with no page on the card of its key", () => {
    expect(drivers(boardCards([linked("plain")], [of("/new")]))).toEqual([[`gitlab:${KEY}`, ["plain"], page("/new")]]);
  });

  it("puts a link and a row on one card when they spell the server's host in two ways", () => {
    const url = "https://git.example:8443/o/r/issues/5";
    const cards = boardCards(
      [sess("a", [link("git.example:8443/o/r#5", "working", { provider: "gitea", url })])],
      [row("git.example:08443/o/r#5", { provider: "gitea", url: "https://git.example:08443/o/r/issues/5" }, 9)],
    );
    expect(drivers(cards)).toEqual([["gitea:git.example:8443/o/r#5", ["a"], "https://git.example:08443/o/r/issues/5"]]);
  });
});
