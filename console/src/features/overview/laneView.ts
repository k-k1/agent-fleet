// What the lane view (ADR 0143 decision 8) draws around the board's cards: lane order, the order
// inside a lane, what the pane's filters leave out, the links a card may show and the "as of"
// wording. Pure, so the node vitest project pins it. The lanes themselves are board.ts's.
import { TIME_HM, compareText, fmtDateTime, zonedDayKey } from "../../lib/intl.ts";
import { needsAttention } from "../../lib/sessionview.ts";
import { placeByWorkingCopy } from "../../lib/project.ts";
import { sessionInWorkingSet } from "../../lib/workingSets.ts";
import { prItemOf, safePRURL, sameWorkItem } from "../sessions/sessionLinks.ts";
import { originOf, resolveWorkItemRef } from "../workitems/refs.ts";
import { PROVIDER_NAMES } from "../workitems/read.ts";
import { forgeItemPageURL, isForgeProvider, workItemPageURL } from "../workitems/pageUrl.ts";
import { boardCards, laneOf } from "./board.ts";
import { sessionGroupFolder } from "./overview.ts";
import type { BoardCard, Lane, LaneVerdict } from "./board.ts";
import type { Repo } from "../repos/store.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";
import type { WorkItem } from "../workitems/read.ts";
import type { Session } from "../../types/session.ts";

/** The order the lanes are drawn in: what waits for the member first. This is not the precedence
 * of ADR 0143 decision 2, which laneOf owns. */
export const LANE_ORDER: readonly Lane[] = ["needs_you", "ready", "in_review", "in_progress", "todo", "done"];

export interface LaneEntry {
  card: BoardCard;
  verdict: LaneVerdict;
}

export interface LaneGroup {
  lane: Lane;
  entries: LaneEntry[];
}

/** How many To do cards are drawn until the member asks for the rest. */
export const TODO_CAP = 12;

export interface LaneFilter {
  /** The active working set; null = no filter. */
  set: WorkingSet | null;
  repos: Repo[];
  showStopped: boolean;
  /** The one project to draw (a LaneProject id); absent = every project. */
  project?: string;
}

/** A repository, or a Jira project: what the lane view's picker narrows the board to. */
export interface LaneProject {
  /** "github:owner/name" (github.com), "bitbucket:workspace/name" (bitbucket.org), "jira:KEY",
   * "host:host/path" for a repository elsewhere, or "local:folder" for a copy with no origin.
   * Compare with sameProject. */
  id: string;
  label: string;
}

/** The label of a stored choice that no card answers to any more. */
export const projectLabel = (id: string): string => id.slice(id.indexOf(":") + 1);

// GitHub, Bitbucket Cloud and Jira names ignore case. A folder does not, and neither may a path on
// another server (the grid keeps two such repositories apart too).
const projectKey = (id: string): string => (/^(github|bitbucket|jira):/i.test(id) ? id.toLowerCase() : id);

export const sameProject = (a: string, b: string): boolean => projectKey(a) === projectKey(b);

/** A work item's or pull request's project, off its key ("owner/name#45", "PROJ-12",
 * "host/path!7"). */
function itemProject(provider: string, key: string): LaneProject | null {
  const forge = isForgeProvider(provider);
  const cut = provider === "jira" ? key.lastIndexOf("-") : Math.max(key.lastIndexOf("#"), forge ? key.lastIndexOf("!") : -1);
  if (cut <= 0) return null;
  const name = key.slice(0, cut);
  // A forge's key carries its host, which is how a working copy of it is named too (sessionProject).
  if (forge) return { id: `host:${name}`, label: name };
  return { id: `${provider}:${name}`, label: name };
}

/** The project of a session with no work item: its working copy's repository, spelt as that
 * repository's items are. */
function sessionProject(s: Session, byFolder: Map<string, Repo>): LaneProject | null {
  const folder = sessionGroupFolder(s, byFolder);
  if (!folder) return null;
  const repo = byFolder.get(folder);
  const parent = repo?.worktree && repo.parent ? byFolder.get(repo.parent) : undefined;
  const remote = repo?.remotePath ? repo : parent?.remotePath ? parent : undefined;
  // Only github.com and bitbucket.org hold work items: the same path on a self-hosted server is
  // another repository, though the Agent calls its provider "github" too.
  const saas = originOf(remote);
  if (saas) return { id: `${saas.provider}:${saas.path}`, label: saas.path };
  if (remote?.remotePath) {
    const path = `${remote.remote || remote.provider}/${remote.remotePath}`;
    return { id: `host:${path}`, label: path };
  }
  const base = (repo?.worktree && repo.parent) || folder;
  return { id: `local:${base}`, label: base };
}

/** When a card last changed, for the order inside a lane: the tracker's update, and without one
 * the start of its newest session. Never session activity: a working agent would keep its card
 * moving. */
function updatedAt({ card }: LaneEntry): number {
  return card.updatedAt || Math.max(0, ...card.sessions.map((s) => Date.parse(s.createdAt ?? "") || 0));
}

/** The projects of the cards, by label; two providers' equal names are told apart. */
function projectList(found: Iterable<LaneProject>): LaneProject[] {
  const byId = new Map<string, LaneProject>();
  for (const p of found) if (!byId.has(projectKey(p.id))) byId.set(projectKey(p.id), p);
  const all = [...byId.values()];
  const kind = (p: LaneProject): string => p.id.slice(0, p.id.indexOf(":")).toLowerCase();
  return all
    .map((p) => {
      const shared = all.some((o) => kind(o) !== kind(p) && o.label.toLowerCase() === p.label.toLowerCase());
      return shared ? { id: p.id, label: `${p.label} (${PROVIDER_NAMES[kind(p)] ?? kind(p)})` } : p;
    })
    .sort((a, b) => compareText(a.label, b.label) || compareText(a.id, b.id));
}

export interface LaneBoard {
  /** The non-empty lanes with their cards. */
  lanes: LaneGroup[];
  /** The projects to choose from: those of the cards the other two filters leave, and the chosen
   * one even when it has no card, so it can be seen and cleared. */
  projects: LaneProject[];
}

/** The board as the pane draws it.
 *
 * Every filter runs on the assembled cards, never on the session list: a card that lost a session
 * before assembly would change lane (a ticket someone works on would read To do). */
export function laneBoard(sessions: Session[], items: WorkItem[], { set, repos, showStopped, project }: LaneFilter): LaneBoard {
  const byFolder = new Map(repos.map((r) => [r.name, r]));
  const inSet = set
    ? new Set(
        placeByWorkingCopy(sessions, repos, set)
          .filter((s) => sessionInWorkingSet(set, s, byFolder))
          .map((s) => s.name),
      )
    : null;
  // A session started through a link is placed by its working-copy id. Without the set: one the
  // set holds by name stays unplaced there, and would lose its repository.
  const placed = new Map(placeByWorkingCopy(sessions, repos).map((s) => [s.name, s]));
  const found: { card: BoardCard; project: LaneProject | null }[] = [];
  for (const card of boardCards(sessions, items)) {
    // A card nobody drives belongs to no working copy, so a working set does not narrow it.
    if (inSet && card.sessions.length && !card.sessions.some((s) => inSet.has(s.name))) continue;
    // A stopped session with no work item is only a session, so it follows the grid's toggle;
    // one that still holds a question stays.
    if (!showStopped && card.type === "session" && card.sessions.every((s) => !s.alive && !needsAttention(s))) continue;
    const [first] = card.sessions;
    found.push({
      card,
      project:
        card.type === "session" ? sessionProject(placed.get(first.name) ?? first, byFolder) : itemProject(card.provider, card.key),
    });
  }
  const lanes = new Map<Lane, LaneEntry[]>();
  for (const { card, project: own } of found) {
    if (project && !(own && sameProject(own.id, project))) continue;
    const verdict = laneOf(card);
    const list = lanes.get(verdict.lane);
    if (list) list.push({ card, verdict });
    else lanes.set(verdict.lane, [{ card, verdict }]);
  }
  return {
    // Newest first, so what the To do cap keeps is the newest; identity breaks a tie, and the
    // session list's order moves nothing.
    lanes: LANE_ORDER.flatMap((lane) => {
      const entries = lanes.get(lane);
      return entries
        ? [{ lane, entries: entries.sort((a, b) => updatedAt(b) - updatedAt(a) || compareText(a.card.id, b.card.id)) }]
        : [];
    }),
    // Items first: a name takes the tracker's spelling, not whichever card was assembled first.
    projects: projectList([
      ...[...found.filter((f) => f.card.type !== "session"), ...found.filter((f) => f.card.type === "session")].flatMap((f) =>
        f.project ? [f.project] : [],
      ),
      // Last, so a card's own spelling wins.
      ...(project ? [{ id: project, label: projectLabel(project) }] : []),
    ]),
  };
}

/** The URL a pull request of the board may link to: a PR page of that very pull request. The value
 * is as received from a tracker or an Agent, so anything else gives no link. */
export function boardPRURL(pr: { provider: string; key: string; url: string }): string | null {
  if (isForgeProvider(pr.provider)) return forgeItemPageURL(pr.provider, pr.key, pr.url) || null;
  const safe = safePRURL(pr.url);
  const named = safe ? prItemOf(safe) : null;
  return named && sameWorkItem(named, pr.provider, pr.key) ? safe : null;
}

/** The tracker page a card's head may link to: the inbox row's URL, or without a row an address
 * built from the provider and key, because a session link's URL can be written by an agent. Either
 * way it must be the page of this very item (pageUrl.ts). */
export function boardItemURL(card: BoardCard, items: WorkItem[]): string | null {
  if (card.type === "session") return null;
  if (card.type === "pr") return boardPRURL(card);
  const url = card.item ? card.item.url : resolveWorkItemRef({ provider: card.provider, key: card.key }, items).item.url;
  // A GitLab or Gitea / Forgejo row of the same key can be another server's item. The link's own
  // page is checked against the key, and is the only thing that names the server.
  const linked = card.item ? "" : forgeItemPageURL(card.provider, card.key, card.url);
  return linked || workItemPageURL(card.provider, card.key, url) || null;
}

/** "hh:mm" for today, with the date for any other day: a stale fact must not read as this
 * morning's. */
export function asOfText(at: number, now: number = Date.now()): string {
  return fmtDateTime(at, zonedDayKey(at) === zonedDayKey(now) ? TIME_HM : { month: "2-digit", day: "2-digit", ...TIME_HM });
}
