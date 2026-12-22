// sessionLinks — what a session row's link line says about its branch's pull request (#1062).
// Pure, so the wording and the tones are pinned by node tests; SessionLinks.tsx draws it.
import { browserTarget } from "../browser/target.ts";
import { FORGE_SEG, forgePageBase, isForgeProvider, workItemKeyId } from "../workitems/pageUrl.ts";
import type { Session, SessionPR, SessionWorkLink, SessionWorkLinkRole } from "../../types/session.ts";

export type PRStateKey = "open" | "draft" | "merged" | "closed";

/** The PR's state as the row names it: a draft is its own state, as on GitHub. */
export function prStateKey(pr: SessionPR): PRStateKey {
  if (pr.state === "merged") return "merged";
  if (pr.state === "closed") return "closed";
  return pr.draft ? "draft" : "open";
}

export const PR_ICON: Record<PRStateKey, string> = {
  open: "git-pull-request",
  draft: "git-pull-request-draft",
  merged: "git-merge",
  closed: "git-pull-request-closed",
};

/** The CI mark, shown for an open PR only: a red run on a PR that is already merged or
 * closed is nothing to act on. Absent checks draw nothing — never green. */
export function prChecks(pr: SessionPR): "success" | "failure" | "pending" | null {
  if (pr.state !== "open" || !pr.checks) return null;
  return pr.checks;
}

/** The key of the CI wording in a PR chip's title (the session row's and the board card's): the mark's own, except that
 * pending checks all held for a maintainer's approval are not "running" (nothing runs them until
 * someone approves). */
export function prChecksWordKey(pr: { checks?: string; awaitingApproval?: boolean }, ci: "success" | "failure" | "pending"): `srow.pr_checks.${"success" | "failure" | "pending" | "approval"}` {
  return ci === "pending" && pr.awaitingApproval === true ? "srow.pr_checks.approval" : `srow.pr_checks.${ci}`;
}

export type PRFlag = "changes" | "conflict";

/** What the chip adds after the CI mark (#3129), open PRs only, like the CI mark. They are
 * marks on the chip and never the row's state: a session waiting on a question or a permission
 * still reads as that, whatever its PR says. */
export function prFlags(pr: SessionPR): PRFlag[] {
  if (pr.state !== "open") return [];
  const out: PRFlag[] = [];
  if (pr.changesRequested) out.push("changes");
  if (pr.conflict) out.push("conflict");
  return out;
}

export const PR_FLAG_ICON: Record<PRFlag, string> = {
  changes: "request-changes",
  conflict: "warning",
};

export const CHECK_ICON: Record<"success" | "failure" | "pending", string> = {
  success: "pass",
  failure: "error",
  pending: "clock",
};

/** A pull request page on github.com or bitbucket.org, and nothing else, may become the row's
 * href: the URL arrives from the provider through two relays. Only
 * https://github.com/<owner>/<repo>/pull/<n> and https://bitbucket.org/<workspace>/<repo>/pull-requests/<n>
 * with no port and no userinfo pass, and they are rebuilt from those parts, so a query or a
 * fragment never rides along. */
const PR_PATHS: Record<string, RegExp> = {
  "github.com": /^\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+\/pull\/[1-9][0-9]*$/,
  "bitbucket.org": /^\/[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+\/pull-requests\/[1-9][0-9]*$/,
};

export function safePRURL(url: string): string | null {
  try {
    const u = new URL(url);
    const path = Object.hasOwn(PR_PATHS, u.hostname) ? PR_PATHS[u.hostname] : undefined;
    if (!path || u.protocol !== "https:" || u.port !== "" || u.username || u.password) return null;
    return path.test(u.pathname) ? `https://${u.hostname}${u.pathname}` : null;
  } catch {
    return null;
  }
}

/** The page of a pull / merge request on a connected forge (GitLab, Gitea / Forgejo). Such a
 * forge is on a host of the member's own, so no host list can vet it: the Agent builds the URL
 * from the connection's base URL and says which forge it is (SessionPR.provider). What passes is
 * an https URL with no userinfo whose path is exactly a PR page of that kind
 * (…/<group…>/<project>/-/merge_requests/<n> on GitLab, …/<owner>/<repo>/pulls/<n> on Gitea,
 * under any sub-path), rebuilt from its parts so a query or a fragment never rides along. */
const FORGE_PR_PATHS: Record<string, RegExp> = {
  gitlab: new RegExp(String.raw`^(?:\/${FORGE_SEG}){2,}\/-\/merge_requests\/[1-9][0-9]*$`),
  gitea: new RegExp(String.raw`^(?:\/${FORGE_SEG}){2,}\/pulls\/[1-9][0-9]*$`),
};

export function forgePRURL(url: string, provider: string): string | null {
  const path = Object.hasOwn(FORGE_PR_PATHS, provider) ? FORGE_PR_PATHS[provider] : undefined;
  if (!path) return null;
  // Refused before URL resolves them: it turns an encoded dot segment or a backslash into a
  // path of its own, which would pass the check below as another page than the Agent sent.
  if (/%2[ef]|%5c|\\/i.test(url)) return null;
  // So are plain dot segments, which URL removes before the path below is seen; the connection
  // refuses them too (gitx.ValidForgeBasePath).
  if (/\/\.\.?(?:\/|$)/.test(url.split(/[?#]/, 1)[0])) return null;
  try {
    const u = new URL(url);
    if (u.protocol !== "https:" || u.username || u.password) return null;
    if (u.pathname.split("/").some((seg) => seg === "." || seg === "..")) return null;
    return path.test(u.pathname) ? `https://${u.host}${u.pathname}` : null;
  } catch {
    return null;
  }
}

/** The page a row's PR chip may open: a forge PR by its provider, any other by its host. */
export function rowPRURL(pr: { url: string; provider?: string }): string | null {
  return pr.provider ? forgePRURL(pr.url, pr.provider) : safePRURL(pr.url);
}

/** Ports the row offers, in order. A port the browser pane would refuse (the Agent's own,
 * or out of range) is dropped rather than drawn as a link that cannot open. */
export function rowPorts(ports: number[] | undefined): number[] {
  if (!ports) return [];
  return ports.filter((p) => browserTarget(p, "/") !== null);
}

/** The work items a row names (#3134), strongest role first and finished pull requests last
 * (#3166): a merged PR is history, and the items still in flight are what the row is for. The
 * branch's own PR is left out while the row draws it as the PR chip: the same PR twice on one
 * line says nothing new. Keys compare case-insensitively, as the Agent compares them
 * (owner/repo names are). */
export function rowWorkLinks(s: Pick<Session, "links" | "pr">): SessionWorkLink[] {
  const pr = s.pr ? prItemOf(s.pr.url) : null;
  const isRowPR = (l: SessionWorkLink): boolean => {
    if (!isForgeProvider(l.provider)) return !!pr && sameWorkItem(l, pr.provider, pr.key);
    const base = s.pr?.provider === l.provider ? forgePageBase(l.provider, l.key, s.pr.url) : "";
    return !!base && base === forgePageBase(l.provider, l.key, l.url || "");
  };
  return (s.links || [])
    .filter((l) => l.key && !isRowPR(l))
    .map((l, i) => ({ l, i }))
    .sort(
      (a, b) =>
        Number(linkDone(a.l)) - Number(linkDone(b.l)) || roleRank(b.l.role) - roleRank(a.l.role) || a.i - b.i,
    )
    .map(({ l }) => l);
}

/** Whether the link is a pull request by what it was launched from or by its page, whatever its
 * state: a GitHub PR key and an issue key look the same. */
export function linkNamesPR(l: Pick<SessionWorkLink, "kind" | "url">): boolean {
  return l.kind === "pull_request" || (!!l.url && !!safePRURL(l.url));
}

/** What a link's chip reads: its key, a forge's without the host, which the rail has no room for
 * and the chip's title still names. */
export function workLinkLabel(l: Pick<SessionWorkLink, "provider" | "key">): string {
  if (!isForgeProvider(l.provider)) return l.key;
  const slash = l.key.indexOf("/");
  return slash > 0 ? l.key.slice(slash + 1) : l.key;
}

/** Whether a link names a pull request last seen merged or closed: work that has ended. */
export function linkDone(l: Pick<SessionWorkLink, "state">): boolean {
  return l.state === "merged" || l.state === "closed";
}

/** The PR state a link records, as the PR chip names it, or null when it records none (or one
 * the Console does not know: the value arrives from the Agent's meta). */
export function linkPRState(l: Pick<SessionWorkLink, "state">): PRStateKey | null {
  const s = l.state;
  return s === "open" || s === "draft" || s === "merged" || s === "closed" ? s : null;
}

/** Whether a link names provider/key, ignoring case on both, as the Agent does. */
export function sameWorkItem(l: { provider: string; key: string }, provider: string, key: string): boolean {
  return l.provider.toLowerCase() === provider.toLowerCase() && workItemKeyId(provider, l.key) === workItemKeyId(provider, key);
}

const ROLE_RANK: Record<SessionWorkLinkRole, number> = { started: 5, created: 4, working: 3, reviewing: 2, watching: 1 };

/** A role the Console knows, or null: the value arrives from the Agent's meta, and an older or
 * hand-edited one must not become a class name or an i18n key. */
export function knownRole(role: string): SessionWorkLinkRole | null {
  return Object.hasOwn(ROLE_RANK, role) ? (role as SessionWorkLinkRole) : null;
}

const roleRank = (role: string): number => {
  const known = knownRole(role);
  return known ? ROLE_RANK[known] : 0;
};

export const LINK_ROLE_ICON: Record<SessionWorkLinkRole, string> = {
  started: "rocket",
  created: "git-pull-request-create",
  working: "tools",
  reviewing: "eye",
  watching: "bell",
};

/** The page of the PR provider/key names, "" when they make none. */
export function prURLOf(provider: string, key: string): string {
  const [repo = "", n = ""] = key.split("#");
  const p = provider.toLowerCase();
  const page = p === "bitbucket" ? `https://bitbucket.org/${repo}/pull-requests/${n}` : p === "github" ? `https://github.com/${repo}/pull/${n}` : "";
  return safePRURL(page) ?? "";
}

/** The provider and "owner/repo#N" of a PR page, as the Agent keys it. */
export function prItemOf(url: string): { provider: string; key: string } | null {
  const safe = safePRURL(url);
  if (!safe) return null;
  const u = new URL(safe);
  const [, owner, repo, , n] = u.pathname.split("/");
  return { provider: u.hostname === "bitbucket.org" ? "bitbucket" : "github", key: `${owner}/${repo}#${n}` };
}

const OWN_PR_ROLES = new Set(["started", "working", "created"]);

/** Whether every pull request the session started from, worked on or created is finished, at
 *  least one of them merged (#3131): the session's work has landed. A PR the session only
 *  reviews or watches is someone else's to finish, and a PR link with no recorded state (linked
 *  before states were) is not known to be finished. The Agent's session.PRsAllMerged words the
 *  Cleanup modal's reason by the same rule.
 *
 *  The branch's PR on the row only ever blocks: it is linked one poll after it is first seen, so
 *  an open one may not be in the links yet, but whose PR it is (a reviewer sharing the copy only
 *  watches it) is known only once it is linked, so it is never the evidence of a merge. */
export function prsAllMerged(s: Pick<Session, "links" | "pr">): boolean {
  let merged = false;
  for (const l of s.links || []) {
    if (!OWN_PR_ROLES.has(l.role)) continue;
    if (!l.state) {
      // A GitLab or Gitea / Forgejo link can stay without a state for good (a Gitea pull request
      // linked by hand, a server disconnected), so waiting for it would never end.
      if (linkNamesPR(l) && !isForgeProvider(l.provider)) return false;
      continue;
    }
    if (l.state === "open" || l.state === "draft") return false;
    if (l.state === "merged") merged = true;
  }
  if (s.pr && rowPRURL(s.pr) && s.pr.state === "open") return false;
  return merged;
}

/** Whether the row offers to tidy a session whose PRs all merged: only while nothing is going
 *  on in it. A working session may be preparing its next PR, and one waiting on a question,
 *  a plan or a permission needs an answer first. */
export function offersMergedTidy(s: Pick<Session, "links" | "pr" | "state" | "alive" | "locked">): boolean {
  if (s.locked) return false;
  const quiet = !s.alive || !s.state || s.state === "idle";
  return quiet && prsAllMerged(s);
}
