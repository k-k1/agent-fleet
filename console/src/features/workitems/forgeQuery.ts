// Builds a saved GitLab or Gitea / Forgejo query from a server, an intent and a repository (#6297).
//
// Assembled for the same reason as Bitbucket's (bitbucketQuery.ts): the leading host and list name
// are af's convention, and the parameters after them are an HTTP API's, which nobody writes by
// hand. The Agent parses the result (workitems_forge_list.go).

export type ForgeQueryProvider = "gitlab" | "gitea";
export type ForgeIntent = "assigned" | "reviewing" | "authored" | "repo_issues" | "repo_requests";

export const FORGE_INTENTS: ForgeIntent[] = ["assigned", "reviewing", "authored", "repo_issues", "repo_requests"];

/** Whether the intent lists one repository instead of everything on the server. */
export function forgeNeedsRepo(intent: ForgeIntent): boolean {
  return intent === "repo_issues" || intent === "repo_requests";
}

// GitLab's lists default to what the account created, so the server-wide ones name a scope.
// reviewer_username and not scope=reviews_for_me: an older GitLab knows only the former.
const QUERY: Record<ForgeQueryProvider, Record<ForgeIntent, string>> = {
  gitlab: {
    assigned: "issues?scope=assigned_to_me",
    reviewing: "merge_requests?scope=all&reviewer_username=@me",
    authored: "merge_requests?scope=created_by_me",
    repo_issues: "issues",
    repo_requests: "merge_requests",
  },
  gitea: {
    assigned: "issues?assigned=true",
    reviewing: "pulls?review_requested=true",
    authored: "pulls?created=true",
    repo_issues: "issues",
    repo_requests: "pulls",
  },
};

/** The queries to save, in FORGE_INTENTS order. Empty when one of the intents cannot be built yet
 * (no server, or no repository for an intent that needs one): adding the others and dropping that
 * one would look as if it had been saved. */
export function forgeQueries(provider: ForgeQueryProvider, host: string, intents: ForgeIntent[], repo: string): string[] {
  if (!host || (!repo && intents.some(forgeNeedsRepo))) return [];
  return FORGE_INTENTS.filter((i) => intents.includes(i)).map(
    (i) => `${forgeNeedsRepo(i) ? `${host}/${repo}` : host} ${QUERY[provider][i]}`,
  );
}

/** Whether the query's own filters already hold the one search term its list takes, so the tracker
 * search has nowhere to add what was typed (narrowForgeQuery, control-plane). */
export function forgeQueryHasSearch(provider: string, query: string): boolean {
  const cut = query.indexOf("?");
  return cut >= 0 && new URLSearchParams(query.slice(cut + 1)).has(provider === "gitea" ? "q" : "search");
}
