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

/** The URL a cached work item may link to, rebuilt from its parts so a query or a fragment never
 * rides along; "" when the URL does not name this item. GitHub and Bitbucket: the item's own page
 * on github.com / bitbucket.org, the repository compared case-blind as both hosts do. Jira: the
 * item's own `/browse/<key>` page. Which site that is cannot be told here: the Console knows the
 * member's Jira site only through these rows, and the Agent builds them from the connection's
 * site (workspace/agent/internal/workitems/workitems_jira_search.go). */
export function workItemPageURL(provider: string, key: string, url: string): string {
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
