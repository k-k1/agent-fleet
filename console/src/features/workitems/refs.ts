// Ticket references written in prose — `#956`, `owner/name#956`, `PROJ-123` — resolved to the
// work item they name (#1659), so the mirror can open the same detail modal a rail row opens.
//
// Pure: every input (the cached rows, the working copy the text is about) is passed in, so the gates below are testable without a DOM or a store.
import type { WorkItem } from "./read.ts";

/** One reference, already rewritten into the inbox's own key ("owner/name#N" / "PROJ-123"). */
export interface WorkItemRef {
  provider: string;
  key: string;
  /** Linked without a cached row (prose only): the host is a guess, re-made when it is clicked. */
  guessed?: boolean;
}

/** Where a GitHub / Bitbucket working copy's origin lives. Only github.com and bitbucket.org
 * qualify: the inbox has no GHE or self-hosted support (docs/log/80 §80.12), so a link there
 * would open a modal that can do nothing for it. */
export interface RefOrigin {
  provider: "github" | "bitbucket";
  /** "owner/name" on that host. */
  path: string;
}

export interface WorkItemRefContext {
  /** The working copy the text is about; null = none, and a bare `#N` then stays text. */
  origin: RefOrigin | null;
  /** The inbox cache (the CP's rows). */
  items: WorkItem[];
  /** "owner/name" → the hosts it is cloned from in this workspace (see cloneHosts), so an
   * uncached `owner/name#N` about a Bitbucket repository is not guessed onto GitHub. */
  known: Map<string, Set<"github" | "bitbucket">>;
  /** Project keys of the member's Jira connection (jiraProjects.ts). A key of one of them links
   * even when no cached row shares its project. Absent = none known. */
  jiraProjects?: ReadonlySet<string>;
}

// A bare or qualified issue number. The look-behind is what keeps `C#`, `&#123;`, `page#12`
// and the middle of a path off it: a citation is preceded by a space, a bracket, a table bar or
// CJK text, never by a word character. `owner/name` is GitHub's own cross-reference syntax.
// The number is taken whole, however long and even with a leading zero, so a run of digits is
// never left over for the commit shape to claim (`#11223344`, `#00000000` are colours, not shas);
// classifyWorkItemRef decides what it is.
//
// The `-` in the look-behind keeps `foo-#12` off it, but a range `#573-#598` is two citations: the
// second end is also accepted when a complete reference (itself passing the plain look-behind, so
// `abc#1-#2` and a chain's third end stay text) sits right before the `-`.
const ISSUE_REF_BODY = String.raw`(?:[A-Za-z0-9][\w.\-]*\/[\w.\-]+)?#\d+`;
const ISSUE_REF_START = String.raw`(?<![\w&#/.\-])`;
export const ISSUE_REF_SRC = String.raw`(?:${ISSUE_REF_START}|(?<=${ISSUE_REF_START}${ISSUE_REF_BODY}-))${ISSUE_REF_BODY}(?![\w#])`;
// A Jira key. The shape alone also matches UTF-8, SHA-256, ISO-8601, GPT-4 and P2-1, so this is
// only a candidate: classifyWorkItemRef links it only for a project the cache holds.
export const JIRA_REF_SRC = String.raw`(?<![\w/\-])[A-Z][A-Z0-9_]{1,9}-[1-9]\d{0,6}(?![\w\-])`;

// A tracker URL that may be one ticket's page (workItemRefOfUrl decides). A Jira URL links only
// against cached rows, so without this a message citing tickets by URL alone never loads the cache.
const TICKET_URL_HINT_SRC = String.raw`\/(?:issues|pull|pull-requests)\/[1-9]|\/browse\/[A-Z][A-Z0-9_]+-[1-9]`;

/** "Does this text mention anything ticket-shaped at all" — decides whether loading the cache is
 * worth a request. */
export const WORK_ITEM_HINT_RE = new RegExp(`${ISSUE_REF_SRC}|${JIRA_REF_SRC}|${TICKET_URL_HINT_SRC}`);

/** A Jira-shaped candidate anywhere in a text — decides whether the project list is worth a request. */
export const JIRA_HINT_RE = new RegExp(JIRA_REF_SRC);

const ISSUE_TOKEN = /^(?:([\w.-]+\/[\w.-]+))?#(\d+)$/;
const JIRA_TOKEN = /^([A-Z][A-Z0-9_]+)-\d+$/;

/** Whole-token test for the qualified form, so a path-shaped `owner/name#12` in inline code is
 * handed to this linkifier rather than to the file-path one. */
export const isQualifiedIssueToken = (text: string): boolean => /^[A-Za-z0-9][\w.-]*\/[\w.-]+#[1-9]\d*$/.test(text);

/** The clones' hosts per "owner/name". A set, because the same owner/name can be cloned from both
 * hosts, and keeping only one would make the answer depend on the order of the repository list. */
export function cloneHosts(repos: { provider?: string; remote?: string; remotePath?: string }[]): WorkItemRefContext["known"] {
  const out: WorkItemRefContext["known"] = new Map();
  for (const r of repos) {
    const o = originOf(r);
    if (o) out.set(o.path, (out.get(o.path) ?? new Set()).add(o.provider));
  }
  return out;
}

/** cloneHosts as one comparable string: a rendered message re-links when it changes. */
export function cloneHostsInputs(known: WorkItemRefContext["known"]): string {
  return [...known].map(([path, hosts]) => `${path}:${[...hosts].sort().join("+")}`).sort().join(",");
}

/** The host an uncached `owner/name` is on, as far as this workspace can tell: the text's own
 * repository's host when it names that one, else the clones' when they agree. "both" when the
 * clones are on both hosts; undefined when no clone has it. */
export function hostOf(path: string, ctx: WorkItemRefContext): "github" | "bitbucket" | "both" | undefined {
  if (ctx.origin?.path === path) return ctx.origin.provider;
  const hosts = ctx.known.get(path);
  if (!hosts?.size) return undefined;
  return hosts.size > 1 ? "both" : [...hosts][0];
}

export function originOf(repo: { provider?: string; remote?: string; remotePath?: string } | undefined): RefOrigin | null {
  if (!repo?.remotePath) return null;
  if (repo.provider === "github" && repo.remote === "github.com") return { provider: "github", path: repo.remotePath };
  if (repo.provider === "bitbucket" && repo.remote === "bitbucket.org") return { provider: "bitbucket", path: repo.remotePath };
  return null;
}

/** What classifyWorkItemRef's and workItemRefOfUrl's answers depend on beyond the token, as one
 * comparable string: the context origin, the cached keys and the Jira site each Jira row is on. A
 * rendered message re-runs its linkifier when this changes — the repository list or the inbox
 * arriving after the text did, or the Jira connection moving to another site with the same keys. */
export function workItemRefInputs(origin: RefOrigin | null, items: WorkItem[], jiraProjects: readonly string[] = []): string {
  // A set: the same ticket matched by two saved queries is one key, not a change.
  const keys = [...new Set(items.map((i) => `${i.provider}:${i.key}${i.provider === "jira" ? `@${jiraSiteOf(i.url)}` : ""}`))];
  return [origin ? `${origin.provider}:${origin.path}` : "", keys.sort().join(","), [...jiraProjects].sort().join(",")].join("|");
}

// The site part of a Jira row's URL ("https://x.example/browse/KEY" → "https://x.example").
const jiraSiteOf = (url: string) => {
  const at = url.indexOf("/browse/");
  return at > 0 ? url.slice(0, at) : "";
};

const cachedRow = (items: WorkItem[], provider: string, key: string) =>
  items.find((i) => i.provider === provider && i.key === key);

/** Decide whether a matched token is a reference worth a link, and to what. null = leave the
 * text alone.
 *
 * Where the token sits decides how much evidence it needs:
 * - In prose, `#N` is how an agent cites a pull request or an issue, and the ones it cites are
 *   as often merged or closed — gone from the inbox, which holds open items only — as open. So a
 *   GitHub number is linked even when the cache does not hold it (`guessed`, as a commit hash is
 *   linked before it is verified), and a Jira key when the cache holds its project.
 * - In inline code, the same token is usually literal text: a search the user typed (`#166`), a
 *   colour, an example. Almost every number in a busy repository is SOME issue, so existence
 *   proves nothing there; only a ticket the inbox holds is linked.
 *
 * Either way:
 * - A bare `#N` needs a context repository on github.com / bitbucket.org, and is a number on
 *   THAT host: the same owner/name can exist on both, and the other host's row is a different
 *   ticket. Six digits and more than seven are left out: `#112233` / `#11223344` are colours.
 * - `owner/name#N` takes the cached row of either host, the context's host first.
 * - Bitbucket is never guessed: the inbox knows only its pull requests, and `#N` there is as
 *   often one of its issues. */
export function classifyWorkItemRef(token: string, ctx: WorkItemRefContext, inCode = false): WorkItemRef | null {
  const issue = token.match(ISSUE_TOKEN);
  if (issue) {
    const [, qualified, num] = issue;
    if (num.length > 10 || num.startsWith("0")) return null;
    let hosts: string[];
    let key: string;
    if (qualified) {
      key = `${qualified}#${num}`;
      // The text's own host first, whichever repository it names: a Bitbucket session cites
      // Bitbucket tickets.
      hosts = ctx.origin?.provider === "bitbucket" ? ["bitbucket", "github"] : ["github", "bitbucket"];
    } else {
      if (!ctx.origin || num.length === 6 || num.length > 7) return null;
      key = `${ctx.origin.path}#${num}`;
      hosts = [ctx.origin.provider];
    }
    const cached = hosts.find((p) => cachedRow(ctx.items, p, key));
    if (cached) return { provider: cached, key };
    if (inCode) return null;
    // An unknown repository is guessed onto GitHub; one cloned from Bitbucket (or from both, which
    // leaves the host unknown) is not guessed at all.
    const host = qualified ? (hostOf(qualified, ctx) ?? "github") : ctx.origin!.provider;
    return host === "github" ? { provider: host, key, guessed: true } : null;
  }
  const jira = token.match(JIRA_TOKEN);
  if (!jira) return null;
  if (cachedRow(ctx.items, "jira", token)) return { provider: "jira", key: token };
  // Prose only, like a GitHub number: in inline code a key is more often literal text.
  if (!inCode && (ctx.jiraProjects?.has(jira[1]) || ctx.items.some((i) => i.provider === "jira" && i.key.startsWith(`${jira[1]}-`)))) {
    return { provider: "jira", key: token, guessed: true };
  }
  return null;
}

// The pages that ARE one ticket. A sub-page (`/pull/N/files`), a fragment (`#issuecomment-…`) or
// any other host points at something more specific than the modal can show, so it stays a plain
// external link. Bitbucket issues are left out: the inbox knows only its pull requests.
const TICKET_URL_PATHS: Record<string, { provider: "github" | "bitbucket"; re: RegExp }> = {
  "github.com": { provider: "github", re: /^\/([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)\/(?:issues|pull)\/([1-9]\d{0,9})\/?$/ },
  "bitbucket.org": { provider: "bitbucket", re: /^\/([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)\/pull-requests\/([1-9]\d{0,9})\/?$/ },
};
const JIRA_BROWSE = /^\/browse\/([A-Z][A-Z0-9_]+-[1-9]\d{0,6})\/?$/;

/** The rows a ticket URL may resolve to: a Jira row of another site is a different ticket under the
 * same key, so only the URL's own site's Jira rows stay. Pass the result to resolveWorkItemRef. */
export function itemsForTicketUrl(href: string, items: WorkItem[]): WorkItem[] {
  let site: string;
  try {
    site = `${new URL(href).origin}/browse/`;
  } catch {
    return items;
  }
  return items.filter((i) => i.provider !== "jira" || i.url.startsWith(site));
}

/** The ticket a full tracker URL names, or null for any other link. Unlike a bare `#N`, the URL
 * names its repository and host itself, so no context repository is needed. A Jira URL qualifies
 * only on a site a cached Jira row lives on: the Console knows the member's Jira site through
 * those rows alone, and any other `/browse/` page may be someone else's tracker. Not cached =
 * `guessed`, opened as the reference stand-in. */
export function workItemRefOfUrl(href: string, items: WorkItem[]): WorkItemRef | null {
  let u: URL;
  try {
    u = new URL(href);
  } catch {
    return null;
  }
  if (u.protocol !== "https:" || u.port !== "" || u.username || u.password || u.hash) return null;
  const known = Object.hasOwn(TICKET_URL_PATHS, u.hostname) ? TICKET_URL_PATHS[u.hostname] : undefined;
  if (known) {
    const m = u.pathname.match(known.re);
    if (!m) return null;
    // Both hosts take owner/name in any case and the URL may not use the canonical one, so the
    // cached row is matched case-blind and its own key is what the link carries.
    const key = `${m[1]}#${m[2]}`.toLowerCase();
    const hit = items.find((i) => i.provider === known.provider && i.key.toLowerCase() === key);
    return hit ? { provider: known.provider, key: hit.key } : { provider: known.provider, key: `${m[1]}#${m[2]}`, guessed: true };
  }
  const jira = u.pathname.match(JIRA_BROWSE);
  if (!jira) return null;
  const onSite = itemsForTicketUrl(href, items).filter((i) => i.provider === "jira");
  if (!onSite.length) return null;
  return onSite.some((i) => i.key === jira[1]) ? { provider: "jira", key: jira[1] } : { provider: "jira", key: jira[1], guessed: true };
}

/** The row a reference opens: the cached one when there is one, else — a guessed reference, or a
 * row that left the cache after the link was drawn — a reference-only stand-in carrying the key and a constructed tracker
 * URL. The stand-in never claims a title, a state or
 * a kind it does not know; the modal says it is not in the inbox instead. */
export function resolveWorkItemRef(ref: WorkItemRef, items: WorkItem[]): { item: WorkItem; reference: boolean } {
  const hit = cachedRow(items, ref.provider, ref.key);
  if (hit) return { item: hit, reference: false };
  // A GitLab merge request is <host>/<path>!N, apart from its issues' #N.
  const bang = ref.provider === "gitlab" ? ref.key.lastIndexOf("!") : -1;
  const hash = Math.max(ref.key.lastIndexOf("#"), bang);
  const repo = hash > 0 ? ref.key.slice(0, hash) : "";
  const num = hash >= 0 ? ref.key.slice(hash + 1) : "";
  return {
    reference: true,
    item: {
      id: `ref:${ref.provider}:${ref.key}`,
      queryId: "",
      provider: ref.provider,
      kind: ref.provider === "bitbucket" || (bang >= 0 && bang === hash) ? "pr" : "issue",
      key: ref.key,
      title: "",
      state: "",
      url: referenceUrl(ref, repo, num, items),
      assignee: "",
      labels: [],
      labelColors: {},
      repo,
      updatedAt: "",
      checks: { state: "", total: 0, failed: 0, pending: 0 },
      mergeable: "",
    },
  };
}

// GitHub redirects /issues/N to /pull/N when N is a pull request, so one URL serves both. Jira's
// site is not known to the Console except through a cached row's URL.
function referenceUrl(ref: WorkItemRef, repo: string, num: string, items: WorkItem[]): string {
  if (ref.provider === "github" && repo) return `https://github.com/${repo}/issues/${num}`;
  if (ref.provider === "bitbucket" && repo) return `https://bitbucket.org/${repo}/pull-requests/${num}`;
  if (ref.provider === "jira") {
    for (const it of items) {
      if (it.provider !== "jira") continue;
      const at = it.url.indexOf("/browse/");
      if (at > 0) return `${it.url.slice(0, at)}/browse/${encodeURIComponent(ref.key)}`;
    }
  }
  return "";
}
