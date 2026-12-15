// Work item inbox — Console endpoints (docs/log/80). The tenant header rides every request
// via the global fetch wrapper (client.ts), so callers pass nothing extra.
import { api, apiJSON, apiJSONStatus, raw } from "../../core/api/client.ts";
import { commentOutcome, type CommentOutcome } from "./report.ts";
import { isForgeProvider } from "./pageUrl.ts";
import { forgeMergeAnswer, querySaveOutcome, type QuerySaveOutcome, type WorkItemQuery } from "./read.ts";

const q = (id: string) => encodeURIComponent(id);

/** The rail's payload. Works while the workspace is stopped — it reads the CP cache. */
export function workItemList(): Promise<unknown> {
  return api("api/work-items");
}

/** The refresh button: forced and synchronous on the CP side, so the response already carries
 * the new rows (a button that answers with the same stale list reads as broken). */
export function workItemRefresh(): Promise<unknown> {
  return apiJSON("api/work-items/refresh", "POST");
}

/** Candidate targets for a Bitbucket query, i.e. where to look (docs/log/80 §80.22). Same route
 *  as the repository list used for cloning: the Agent, which holds the token, answers it.
 *
 *  Unavailable while the Workspace is stopped (the rail itself still opens, because it reads the
 *  CP cache). A caller that gets nothing must fall back to the free-text query field: blocking
 *  here would let the settings side shut off the point of the feature, which is waking a stopped
 *  Workspace from a ticket. */
export function bitbucketRepoList(): Promise<unknown> {
  return api("api/connections/git/bitbucket.org/repos");
}

/** bitbucketRepoList for a connected GitLab or Gitea / Forgejo, by its host[:port]. */
export function forgeRepoList(host: string): Promise<unknown> {
  return api(`api/connections/git/${q(host)}/repos`);
}

/** A rejected promise is an unknown outcome too. */
export function workItemQueryCreate(patch: Partial<WorkItemQuery>): Promise<QuerySaveOutcome> {
  return apiJSONStatus("api/work-item-queries", "POST", patch).then(({ status, res }) => querySaveOutcome(status, res));
}

export function workItemQueryUpdate(
  id: string,
  patch: Partial<WorkItemQuery>,
): Promise<WorkItemQuery | { error?: unknown }> {
  return apiJSON(`api/work-item-queries/${q(id)}`, "PATCH", patch);
}

export function workItemQueryDelete(id: string): Promise<Response> {
  return raw(`api/work-item-queries/${q(id)}`, { method: "DELETE" });
}

/** Post a human-approved draft back to the ticket (docs/log/80 §80.10). The CP relays it to
 * the Agent, which holds the tokens; a stopped workspace answers 409 rather than being
 * started for it. `url` is the item's page as the panel showed it; a GitLab or Gitea / Forgejo
 * item needs it, because its key names the server only by host (#6297). A rejected promise is an
 * unknown outcome too. */
export function workItemComment(rec: { provider: string; key: string; body: string; url?: string }): Promise<CommentOutcome> {
  return apiJSONStatus("api/work-items/comment", "POST", rec).then(({ status, res }) => commentOutcome(status, res));
}

/** Read one pull request live, for the detail panel (docs/log/80 §80.24). The CP relays it to
 * the Agent and stores nothing; a stopped workspace answers 409 rather than being started,
 * and the panel then keeps showing the cached row. */
export function workItemDetail(rec: { provider: string; key: string; kind?: string }): Promise<unknown> {
  return apiJSON("api/work-items/detail", "POST", rec);
}

/** Merge a pull request, or a merge request on GitLab (ADR 0061, 2026-10-25 note on #2632 and the
 * notes after it). Only from the detail modal's confirm dialog. `sha` is the head commit the panel
 * displayed: the merge is refused when the branch has moved since. `closeSourceBranch` is
 * Bitbucket's merge option. `url` is the item's page as the panel showed it; a GitLab or Gitea /
 * Forgejo item needs it, as in workItemComment, and `base`, the target branch shown: there it can
 * change while the head stays. Their answer goes through forgeMergeAnswer. A stopped workspace answers 409 rather than being started. */
export function workItemMerge(rec: {
  provider: string;
  key: string;
  sha: string;
  method: string;
  closeSourceBranch?: boolean;
  url?: string;
  base?: string;
}): Promise<unknown> {
  if (isForgeProvider(rec.provider)) {
    return apiJSONStatus("api/work-items/merge", "POST", rec).then(({ status, res }) => forgeMergeAnswer(status, res));
  }
  return apiJSON("api/work-items/merge", "POST", rec);
}

/** Ledger: record that a session was started for an item. Idempotent per
 * (itemKey, sessionName) on the CP, so a retried launch does not double the row. */
export function workItemSessionCreate(rec: {
  provider: string;
  itemKey: string;
  sessionName: string;
  repo?: string;
  branch?: string;
  /** The item's page, for a GitLab or Gitea / Forgejo item only. */
  itemUrl?: string;
}): Promise<unknown> {
  return apiJSON("api/work-item-sessions", "POST", rec);
}

export function workItemSessionDelete(id: string): Promise<Response> {
  return raw(`api/work-item-sessions/${q(id)}`, { method: "DELETE" });
}

/** Search the trackers past the rail's cut (#1095): every enabled saved query narrowed by `q`,
 * resolved live. Nothing is cached, and a stopped workspace answers 409 rather than being
 * started. Only on an explicit press — GitHub allows 30 searches a minute. */
export function workItemSearch(q: string): Promise<unknown> {
  return apiJSON("api/work-items/search", "POST", { q });
}
