// The one test every surface's tracker link goes through: the Issue tracker rows, the work item
// panel, the report dialog and the board's cards. A row's URL is stored by the Control
// Plane as the Agent returned it, so it is linked only when it is the page of that very item.
//
// Pure, so the node vitest project pins it.

// owner/name on github.com and bitbucket.org, as the hosts spell a path segment.
const SEG = String.raw`[A-Za-z0-9_.-]+`;
const HOSTED: Record<string, { provider: string; re: RegExp }> = {
  // GitHub redirects /issues/N to /pull/N for a pull request, so either names the same item.
  "github.com": { provider: "github", re: new RegExp(String.raw`^/(${SEG}/${SEG})/(issues|pull)/([1-9]\d{0,9})/?$`) },
  // The inbox knows Bitbucket's pull requests only.
  "bitbucket.org": { provider: "bitbucket", re: new RegExp(String.raw`^/(${SEG}/${SEG})/(pull-requests)/([1-9]\d{0,9})/?$`) },
};
// The Agent's own key shape (jiraKeyRe, workitems_detail.go): a one-letter project is a key too.
const JIRA_KEY = /^[A-Z][A-Z0-9_]*-[1-9]\d{0,9}$/;

/** One path segment, the set gitx.ValidForgeBasePath accepts for a forge's base path: URL path
 * characters and percent-escapes, never an encoded slash, backslash or dot, which a server may
 * decode into another path than the one checked. */
export const FORGE_SEG = String.raw`(?:[A-Za-z0-9\-._~!$&'()*+,;=:@]|%(?:[01346-9A-Fa-f][0-9A-Fa-f]|2[0-9A-Da-d]|5[0-9ABabD-Fd-f]))+`;
const FORGE_BASE = new RegExp(String.raw`^(?:\/${FORGE_SEG})*$`);
// A forge item's key, as the Agent writes it (session.ParseForgeLinkKey): <host>/<path>#N, or
// <host>/<path>!N for a GitLab merge request. The host can be an IPv6 address in brackets.
const FORGE_KEY = /^((?:[a-z0-9.-]+|\[[0-9a-f:.]+\])(?::\d{1,5})?)\/([A-Za-z0-9._-]+(?:\/[A-Za-z0-9._-]+)+)([#!])([1-9]\d{0,9})$/;

/** Whether provider is a self-hosted forge, whose keys carry their host. */
export function isForgeProvider(provider: string): boolean {
  return provider === "gitlab" || provider === "gitea";
}

/** The page of a GitLab or Gitea / Forgejo item, "" when url is not that item's page. Such a forge
 * is on a host of the member's own, so no host list can vet it; the Agent builds the page from the
 * connection's base URL. What passes is an https URL with no userinfo on the key's own host whose
 * path is any base path followed by exactly the key's repository and the item's place in it
 * (GitLab …/-/issues/N or …/-/merge_requests/N, Gitea …/issues/N or …/pulls/N), rebuilt from its
 * parts so a query or a fragment never rides along. */
export function forgeItemPageURL(provider: string, key: string, url: string): string {
  return forgePage(provider, key, url)?.page ?? "";
}

/** The server a forge item's page is under: its origin and base path, "" when url is not the
 * item's page (forgeItemPageURL). Two pages of one key under different bases are two servers. */
export function forgePageBase(provider: string, key: string, url: string): string {
  return forgePage(provider, key, url)?.base ?? "";
}

/** A forge's host[:port] in the one spelling the Agent gives it (forgehost.Canon): lower case, no
 * :443, no leading zeros in a port, an IPv6 address as a URL writes it. A host the browser cannot read,
 * or reads as another name ("1.2" as "1.0.0.2"), is only lower-cased. */
export function canonForgeHost(host: string): string {
  const low = host.toLowerCase();
  if (/[/\\?#@\s]/.test(low)) return low; // not a host and a port, though a URL parser would cut or drop it
  let u: URL;
  try {
    u = new URL(`https://${low}`);
  } catch {
    return low;
  }
  const name = low.startsWith("[") ? u.hostname : low.replace(/:\d*$/, "");
  // The Agent takes no port 0; a browser does.
  return u.hostname === name && u.port !== "0" ? u.host : low;
}

/** What a work item's key is compared by: without case, as every provider compares repositories, and
 * a forge's host in its one spelling. A cached row, or a link a stopped Workspace left, can be from
 * before the Agent spelled it ("host:08443/…"). */
export function workItemKeyId(provider: string, key: string): string {
  const low = key.trim().toLowerCase();
  const slash = low.indexOf("/");
  return isForgeProvider(provider.toLowerCase()) && slash > 0 ? canonForgeHost(low.slice(0, slash)) + low.slice(slash) : low;
}

/** The page an item is kept by beside its key, "" where the key says it all (see forgePageBase). */
export function forgeItemPage(item: { provider: string; key: string; url: string }): string {
  return isForgeProvider(item.provider) ? forgeItemPageURL(item.provider, item.key, item.url) : "";
}

/** The page of the repository a GitLab or Gitea / Forgejo item is in, "" when the item's own page is
 * not known. */
export function forgeRepoPage(provider: string, key: string, url: string): string {
  const base = forgePageBase(provider, key, url);
  const path = FORGE_KEY.exec(key)?.[2];
  return base && path ? `${base}/${path}` : "";
}

/** The working copies of a GitLab or Gitea / Forgejo item's own repository: on the item's server,
 * by its whole base URL, and at the key's path. A copy of the same name on another server is not one,
 * and neither is any copy when the item's page or the copy's server is not known. */
export function reposOfForgeItem<T extends { forge?: { kind: string; base: string; repo: string } }>(
  item: { provider: string; key: string; url: string },
  repos: T[],
): T[] {
  const base = forgePageBase(item.provider, item.key, item.url);
  const path = FORGE_KEY.exec(item.key)?.[2].toLowerCase();
  if (!base || !path) return [];
  return repos.filter((r) => r.forge?.kind === item.provider && r.forge.repo.toLowerCase() === path && plainBase(r.forge.base) === base);
}

/** A connection's base URL as forgePageBase spells one, "" when it is not one. */
function plainBase(raw: string): string {
  try {
    const u = new URL(raw);
    return u.protocol === "https:" ? `https://${u.host}${u.pathname.replace(/\/+$/, "")}` : "";
  } catch {
    return "";
  }
}

function forgePage(provider: string, key: string, url: string): { page: string; base: string } | null {
  const k = FORGE_KEY.exec(key);
  if (!k || !isForgeProvider(provider)) return null;
  const [, host, repo, mark, n] = k;
  if (mark === "!" && provider !== "gitlab") return null;
  if (repo.split("/").some((seg) => seg === "." || seg === "..")) return null;
  // Refused before URL resolves them: it turns an encoded dot segment or a backslash into a path
  // of its own, and removes plain dot segments, either of which would pass the check below as
  // another page than the one the Agent sent.
  if (/%2[ef]|%5c|\\/i.test(url)) return null;
  if (/\/\.\.?(?:\/|$)/.test(url.split(/[?#]/, 1)[0])) return null;
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return null;
  }
  if (u.protocol !== "https:" || u.username || u.password || canonForgeHost(host) !== u.host) return null;
  const tails =
    provider === "gitlab"
      ? [mark === "!" ? `/${repo}/-/merge_requests/${n}` : `/${repo}/-/issues/${n}`]
      : [`/${repo}/issues/${n}`, `/${repo}/pulls/${n}`];
  for (const tail of tails) {
    const base = u.pathname.slice(0, -tail.length);
    if (u.pathname.endsWith(tail) && FORGE_BASE.test(base)) {
      return { page: `https://${u.host}${u.pathname}`, base: `https://${u.host}${base}` };
    }
  }
  return null;
}

/** The URL a cached work item may link to, rebuilt from its parts so a query or a fragment never
 * rides along; "" when the URL does not name this item. GitHub and Bitbucket: the item's own page
 * on github.com / bitbucket.org, the repository compared case-blind as both hosts do. Jira: the
 * item's own `/browse/<key>` page. Which site that is cannot be told here: the Console knows the
 * member's Jira site only through these rows, and the Agent builds them from the connection's
 * site (workspace/agent/internal/workitems/workitems_jira_search.go). */
export function workItemPageURL(provider: string, key: string, url: string): string {
  if (isForgeProvider(provider)) return forgeItemPageURL(provider, key, url);
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return "";
  }
  if (u.protocol !== "https:" || u.username || u.password || !u.hostname) return "";
  if (provider === "jira") {
    if (!JIRA_KEY.test(key)) return "";
    return u.pathname === `/browse/${key}` || u.pathname === `/browse/${key}/` ? `${u.origin}/browse/${key}` : "";
  }
  const host = Object.hasOwn(HOSTED, u.hostname) ? HOSTED[u.hostname] : undefined;
  if (!host || host.provider !== provider || u.port !== "") return "";
  const m = u.pathname.match(host.re);
  if (!m || `${m[1]}#${m[3]}`.toLowerCase() !== key.toLowerCase()) return "";
  return `https://${u.hostname}/${m[1]}/${m[2]}/${m[3]}`;
}
