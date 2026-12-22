// The work-item board's cards (ADR 0143 decision 1): which work items there are, and which
// sessions and pull requests hang off each. Pure functions over the data the Console already
// holds (the session list with its links, and the inbox rows). Nothing here is stored.
import { needsAttention } from "../../lib/sessionview.ts";
import { knownRole, linkNamesPR, linkPRState, prItemOf, prURLOf, sameWorkItem } from "../sessions/sessionLinks.ts";
import type { Session, SessionWorkLink, SessionWorkLinkFacts, SessionWorkLinkRole } from "../../types/session.ts";
import { forgePageBase, isForgeProvider, workItemKeyId } from "../workitems/pageUrl.ts";
import type { WorkItem } from "../workitems/read.ts";

/** "" = never observed, which counts as open. "ended" = an inbox row says it is over without
 * saying whether it merged. */
export type BoardPRState = "open" | "draft" | "merged" | "closed" | "ended" | "";

/** One pull request as every source together describes it. Times are epoch ms of the
 * observation the fact came from, 0 when it has none. */
export interface BoardPR {
  provider: string;
  key: string;
  title: string;
  /** As received from the tracker or the Agent: check it before making it a link. */
  url: string;
  state: BoardPRState;
  stateAt: number;
  /** "" = not read or nothing ran, which is not green. */
  checks: "success" | "failure" | "pending" | "";
  checksAt: number;
  /** Every pending check is held for a maintainer's approval, as the newest read of the checks said:
   * the Agent's facts, or an inbox row a panel's live read wrote (a list refresh cannot tell held
   * from running and clears it). Only with `checks` "pending". */
  awaitingApproval: boolean;
  conflict: boolean;
  conflictAt: number;
  changesRequested: boolean;
  /** The Agent's verdict on an open, non-draft PR, dropped once an inbox row reports a tracker
   * update after it, or observed failing or pending CI, or a conflict, after it. */
  ready: boolean;
  /** When the Agent's facts (changesRequested, ready) were read. */
  factsAt: number;
  /** The latest tracker update any inbox row of the pull request reports. */
  updatedAt: number;
}

export interface BoardOnlooker {
  session: Session;
  role: "watching" | "reviewing";
}

export interface BoardCard {
  /** "provider:key" case-folded (with "@<server>" when the key is another server's too), or "session:<name>" for a session with no driving link. */
  id: string;
  /** "item" is a ticket or issue, "pr" a pull request on its own, "session" an orphan. */
  type: "item" | "pr" | "session";
  provider: string;
  key: string;
  title: string;
  url: string;
  /** The newest inbox row of the card's own item; null when the inbox does not list it. */
  item: WorkItem | null;
  /** The latest tracker update any inbox row of the item or of `prs` reports, 0 when none does.
   * Orders the cards. Only a PR's own `updatedAt` bears on a lane (mergePR, `ready`). */
  updatedAt: number;
  /** The sessions that drive the card. */
  sessions: Session[];
  /** Sessions that only watch or review the card's item or one of its PRs. They move nothing. */
  onlookers: BoardOnlooker[];
  /** Open and merged PRs; one that ended without merging is not the card's any more. */
  prs: BoardPR[];
}

export type Lane = "done" | "needs_you" | "ready" | "in_review" | "in_progress" | "todo";

export interface LaneVerdict {
  lane: Lane;
  /** The oldest time among the facts that put the card there; null when none has a time. */
  asOf: number | null;
}

export const isOpenPR = (pr: BoardPR): boolean => pr.state === "open" || pr.state === "draft" || pr.state === "";

const ms = (at: string | undefined): number => (at ? Date.parse(at) || 0 : 0);
const rowAt = (row: WorkItem): number => ms(row.observedAt || row.fetchedAt);
// Over every row, not the newest observed one: a later query can return an older snapshot.
const lastUpdate = (rows: WorkItem[]): number => Math.max(0, ...rows.map((r) => ms(r.updatedAt)));

const oldest = (times: number[]): number | null => {
  const known = times.filter((t) => t > 0);
  return known.length ? Math.min(...known) : null;
};

/** The newest of the observations; the earlier entry wins a tie. */
function freshest<T extends { at: number }>(seen: T[]): T | undefined {
  return seen.reduce<T | undefined>((best, o) => (!best || o.at > best.at ? o : best), undefined);
}

/** Which lane a card is in (ADR 0143 decision 2). First match wins. */
export function laneOf(card: BoardCard): LaneVerdict {
  const open = card.prs.filter(isOpenPR);
  const merged = card.prs.filter((p) => p.state === "merged");

  if (!open.length) {
    if (card.type === "item" && card.item?.state === "done") return { lane: "done", asOf: oldest([rowAt(card.item)]) };
    // A ticket's merged PR does not close it while a session is alive or still holds a question:
    // that is more work, unless its folder is gone and nobody can answer. A PR's own card is over
    // when the PR is.
    if (merged.length && (card.type === "pr" || !card.sessions.some((s) => s.alive || (!!s.carried && s.resumable !== false))))
      return { lane: "done", asOf: oldest(merged.map((p) => p.stateAt)) };
  }

  const troubles = open.flatMap((p) => [
    ...(p.checks === "failure" ? [p.checksAt] : []),
    ...(p.changesRequested ? [p.factsAt] : []),
    ...(p.conflict ? [p.conflictAt] : []),
  ]);
  if (troubles.length || card.sessions.some(needsAttention)) return { lane: "needs_you", asOf: oldest(troubles) };

  // `ready` is never set on a draft or unobserved PR (mergePR).
  if (open.length && open.every((p) => p.ready))
    return { lane: "ready", asOf: oldest(open.map((p) => p.factsAt)) };

  const inReview = open.filter((p) => p.state !== "draft");
  if (inReview.length) return { lane: "in_review", asOf: oldest(inReview.map((p) => p.stateAt)) };

  // The session list never holds an archived session, so any driving session counts.
  if (card.sessions.length || open.length) return { lane: "in_progress", asOf: oldest(open.map((p) => p.stateAt)) };

  return { lane: "todo", asOf: oldest(card.item ? [rowAt(card.item)] : []) };
}

interface Held {
  session: Session;
  link: SessionWorkLink;
  role: SessionWorkLinkRole;
}

/** Everything known about one (provider, key), on one server for a self-hosted forge. */
interface Entry {
  id: string;
  rows: WorkItem[];
  links: Held[];
}

const itemId = (provider: string, key: string): string => `${provider.toLowerCase()}:${workItemKeyId(provider, key)}`;

const drives = (role: SessionWorkLinkRole): boolean => role === "started" || role === "working" || role === "created";

// A link's kind is known only for a launch item (#5062). One with no PR kind, no state, no facts
// and no PR URL, naming nothing the inbox lists as a PR, is taken as the item it names.
const isPullRequest = (e: Entry): boolean =>
  e.rows.some((r) => r.kind === "pr") ||
  e.links.some(({ link }) => !!linkPRState(link) || !!link.facts || linkNamesPR(link));

const rowState = (state: string): BoardPRState =>
  state === "open" || state === "in_review" ? "open" : state === "in_progress" ? "draft" : state === "done" ? "ended" : "";

const identityOf = (e: Entry) => {
  const row = freshest(e.rows.map((r) => ({ at: rowAt(r), r })))?.r ?? null;
  const provider = row?.provider || e.links[0].link.provider;
  const key = row?.key || e.links[0].link.key;
  // A launch records a PR's kind and no address, so without a row the page is another link's page
  // of this very PR, or one built from the key. An agent may link the key with any address (an
  // issue page, another PR's), and the card draws no link for one of those (boardPRURL).
  const isThisPR = (u: string) => {
    if (isForgeProvider(provider)) return !!forgePageBase(provider, key, u);
    const named = prItemOf(u);
    return !!named && sameWorkItem(named, provider, key);
  };
  const launched = e.links.some((h) => h.link.kind === "pull_request");
  const linked = launched
    ? e.links.map((h) => h.link.url || "").find(isThisPR) || prURLOf(provider, key)
    : e.links.find((h) => h.link.url)?.link.url || "";
  return {
    row,
    provider,
    key,
    title: row?.title || e.links.find((h) => h.link.title)?.link.title || "",
    url: row?.url || linked,
  };
};

const ciState = (v: string | undefined): BoardPR["checks"] =>
  v === "success" || v === "failure" || v === "pending" ? v : "";

/** One PR from all its rows and links: each fact from the newest observation that has it. */
function mergePR(e: Entry): BoardPR {
  const { provider, key, title, url } = identityOf(e);

  const states: { at: number; state: BoardPRState }[] = [];
  const checks: { at: number; value: BoardPR["checks"]; held: boolean }[] = [];
  const conflicts: { at: number; value: boolean }[] = [];
  const agent: { at: number; facts: SessionWorkLinkFacts }[] = [];
  for (const { link } of e.links) {
    // A link's state and facts are one read (the Agent's RecordPRRead), so they share a time.
    const at = ms(link.facts?.observedAt);
    const state = linkPRState(link);
    if (state) states.push({ at, state });
    if (!link.facts) continue;
    agent.push({ at, facts: link.facts });
    // The live list relays facts as the Agent stored them, so the value is checked here.
    checks.push({ at, value: ciState(link.facts.checks), held: link.facts.awaitingApproval === true });
    conflicts.push({ at, value: !!link.facts.conflict });
  }
  // Links of every role count here: what they observed is a fact about the PR. Roles decide only
  // which cards the PR is on.
  // A row's empty value is "not read", never an observation of "none" or "no conflict".
  for (const row of e.rows) {
    const state = rowState(row.state);
    if (state) states.push({ at: rowAt(row), state });
    const value = ciState(row.checks.state);
    // Only a panel's live read counts the workflows held for approval, so a list refresh that
    // follows it has none and reads as running. The same test as the Agent's: all of them held.
    const held = (row.checks.awaitingApproval ?? 0) > 0 && row.checks.awaitingApproval === row.checks.pending;
    if (value) checks.push({ at: ms(row.checksAt || row.fetchedAt), value, held });
    if (row.mergeable === "clean" || row.mergeable === "conflict")
      conflicts.push({ at: ms(row.mergeableAt || row.fetchedAt), value: row.mergeable === "conflict" });
  }

  // Merged is final: no later-looking observation reopens it.
  const merged = freshest(states.filter((s) => s.state === "merged"));
  const state = merged ?? freshest(states);
  const ci = freshest(checks);
  const conflict = freshest(conflicts);
  const verdict = freshest(agent);
  // Retired by what the inbox knows that is later than the verdict: a tracker update (a new
  // commit, a review, also a comment or label), or a row observing CI that is not success or a
  // conflict, which need not move the update time. A row that merely agrees keeps it, because the
  // inbox is re-read more often than the Agent rewrites unchanged facts and retiring on every
  // re-read moves a ready card back and forth (decision 1). Retiring only takes ready away; it
  // comes back with a newer Agent verdict. Nothing is stored: a disagreement stops counting once
  // the inbox replaces that row, and an update time counts for as long as a row reports it.
  // The verdict's time is when the Agent sent its read. Update times are cut down (to the second by
  // GitHub and Gitea / Forgejo, to the millisecond by Date.parse for the rest). Keep the comparison
  // strict: cutting never puts an update made before that send after it.
  const updatedAt = lastUpdate(e.rows);
  const retired =
    !!verdict &&
    (updatedAt > verdict.at ||
      e.rows.some(
        (r) =>
          (["failure", "pending"].includes(ciState(r.checks.state)) && ms(r.checksAt || r.fetchedAt) > verdict.at) ||
          (r.mergeable === "conflict" && ms(r.mergeableAt || r.fetchedAt) > verdict.at),
      ));

  return {
    provider,
    key,
    title,
    url,
    state: state?.state ?? "",
    stateAt: state?.at ?? 0,
    checks: ci?.value ?? "",
    checksAt: ci?.at ?? 0,
    // Taken from the observation that won the CI value: a later read of "pending" that says nothing
    // on approval reads as running, as the older read of the same wait no longer holds.
    awaitingApproval: ci?.value === "pending" && ci.held,
    conflict: conflict?.value ?? false,
    conflictAt: conflict?.at ?? 0,
    changesRequested: !!verdict?.facts.changesRequested,
    ready: state?.state === "open" && !!verdict?.facts.ready && !retired,
    factsAt: verdict?.at ?? 0,
    updatedAt,
  };
}

const onCard = (pr: BoardPR): boolean => isOpenPR(pr) || pr.state === "merged";

/**
 * The board's cards. `sessions` is the session list (live, or the stopped Workspace's mirror),
 * `items` the inbox rows. The order is stable for the same input and means nothing else.
 */
export function boardCards(sessions: Session[], items: WorkItem[]): BoardCard[] {
  const entries = new Map<string, Entry>();
  // A GitLab or Gitea / Forgejo key names its server by host only. The server the inbox read last
  // has the plain id (with no row, the first by name of those the links name, whatever the
  // sessions' order); an item known to be of another one (a link made, or a row left, under the
  // host's previous connection) is a card of its own.
  const serverOf = new Map<string, { at: number; base: string }>();
  for (const row of items) {
    const base = forgePageBase(row.provider, row.key, row.url);
    const id = itemId(row.provider, row.key);
    const cur = serverOf.get(id);
    if (base && (!cur || rowAt(row) > cur.at)) serverOf.set(id, { at: rowAt(row), base });
  }
  for (const link of sessions.flatMap((s) => s.links ?? [])) {
    const base = forgePageBase(link.provider, link.key, link.url || "");
    const id = itemId(link.provider, link.key);
    const cur = serverOf.get(id);
    if (base && (!cur || (cur.at < 0 && base < cur.base))) serverOf.set(id, { at: -1, base });
  }
  const entry = (provider: string, key: string, url: string): Entry => {
    const plain = itemId(provider, key);
    const base = forgePageBase(provider, key, url);
    const current = serverOf.get(plain)?.base;
    const id = base && current && base !== current ? `${plain}@${base}` : plain;
    let e = entries.get(id);
    if (!e) entries.set(id, (e = { id, rows: [], links: [] }));
    return e;
  };
  const held = sessions.map((session) => {
    const own: { e: Entry; role: SessionWorkLinkRole }[] = [];
    for (const link of session.links ?? []) {
      const role = knownRole(link.role);
      if (!role || !link.provider || !link.key) continue;
      const e = entry(link.provider, link.key, link.url || "");
      e.links.push({ session, link, role });
      own.push({ e, role });
    }
    return { session, own };
  });
  for (const row of items) {
    if (row.provider && row.key) entry(row.provider, row.key, row.url).rows.push(row);
  }

  // Which entries get a card, who drives it, and which PRs sit on it.
  const drafts = new Map<string, { entry: Entry | null; sessions: Session[]; prs: Set<Entry> }>();
  const draft = (id: string, e: Entry | null) => {
    let d = drafts.get(id);
    if (!d) drafts.set(id, (d = { entry: e, sessions: [], prs: new Set() }));
    return d;
  };
  /** PRs that sit on a ticket's card, so their inbox row makes no card of its own. */
  const claimed = new Set<Entry>();
  for (const { session, own } of held) {
    const driven = [...new Set(own.filter((o) => drives(o.role)).map((o) => o.e))];
    const tickets = driven.filter((e) => !isPullRequest(e));
    const prs = driven.filter(isPullRequest);
    for (const t of tickets) {
      const d = draft(t.id, t);
      d.sessions.push(session);
      for (const p of prs) {
        d.prs.add(p);
        claimed.add(p);
      }
    }
    if (!tickets.length) {
      // A PR closed unmerged keeps a card only when it is all the session has: beside a
      // replacement PR it would stay In progress for good.
      const live = prs.filter((p) => onCard(mergePR(p)));
      for (const p of live.length ? live : prs) draft(p.id, p).sessions.push(session);
    }
    if (!driven.length) draft(`session:${session.name}`, null).sessions.push(session);
  }
  for (const e of entries.values()) {
    if (!e.rows.length) continue;
    // An ended PR row makes no card of its own (only a driving session does, above), and neither
    // does a row that a newer link says closed.
    if (!isPullRequest(e)) draft(e.id, e);
    else if (!claimed.has(e) && identityOf(e).row?.state !== "done" && onCard(mergePR(e))) draft(e.id, e);
  }

  return [...drafts].map(([id, d]): BoardCard => {
    const e = d.entry;
    if (!e) {
      return { id, type: "session", provider: "", key: "", title: "", url: "", item: null, updatedAt: 0, sessions: d.sessions, onlookers: [], prs: [] };
    }
    const pr = isPullRequest(e);
    const prEntries = pr ? [e] : [...d.prs].filter((p) => onCard(mergePR(p)));
    const onlookers = new Map<string, BoardOnlooker>();
    for (const { session, role } of [e, ...prEntries].flatMap((x) => x.links)) {
      if ((role !== "watching" && role !== "reviewing") || d.sessions.includes(session)) continue;
      // Reviewing says more than watching when one session holds both on this card.
      if (onlookers.get(session.name)?.role !== "reviewing") onlookers.set(session.name, { session, role });
    }
    const { row, provider, key, title, url } = identityOf(e);
    const prs = prEntries.map(mergePR).filter(onCard);
    return {
      id,
      type: pr ? "pr" : "item",
      provider,
      key,
      title,
      url,
      item: row,
      updatedAt: Math.max(lastUpdate(e.rows), ...prs.map((p) => p.updatedAt)),
      sessions: d.sessions,
      onlookers: [...onlookers.values()],
      prs,
    };
  });
}
