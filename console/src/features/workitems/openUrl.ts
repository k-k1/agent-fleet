import { dedupeWorkItems, sortWorkItems } from "./read.ts";
import { useWorkItemStore } from "./store.ts";
import { useWorkItemModal } from "./modal.ts";
import { forgePageBase, workItemKeyId } from "./pageUrl.ts";
import type { WorkItem } from "./read.ts";
import { itemsForTicketUrl, resolveWorkItemRef, workItemRefOfUrl } from "./refs.ts";

/** Opens the detail modal for an item named by provider and key (a session row's chip, a board
 *  card). `url` is the page the caller already vetted; it stands in on an item that is not cached.
 *  The first cached row wins, unsorted: it carries the query the launch is seeded from.
 *  Repository names are case-insensitive on both hosts, but the cache lookup is exact: a PR URL
 *  spelled `Owner/Repo` must still find the row cached as `owner/repo#N`. */
export function openWorkItemRef(ref: { provider: string; key: string }, url = ""): void {
  const was = forgePageBase(ref.provider, ref.key, url);
  const items = (useWorkItemStore.getState().payload?.items || []).filter((i) => !was || sameServer(i, ref.provider, was));
  const id = workItemKeyId(ref.provider, ref.key);
  const hit = items.find((i) => i.provider === ref.provider && workItemKeyId(i.provider, i.key) === id);
  const resolved = resolveWorkItemRef(hit ? { provider: hit.provider, key: hit.key } : ref, items);
  const item = resolved.reference && url ? { ...resolved.item, url } : resolved.item;
  useWorkItemModal.getState().openDetail(item, { reference: resolved.reference });
}

/** Whether a cached row of a GitLab or Gitea / Forgejo is an item of the server at base. A forge's key
 *  names its host only, and a session can hold a link made under the host's previous connection:
 *  that one opens as the stand-in, whose live read then says the server changed. */
const sameServer = (row: WorkItem, provider: string, base: string): boolean =>
  row.provider === provider && forgePageBase(row.provider, row.key, row.url) === base;

/** openWorkItemUrl opens the work item detail modal for a tracker URL that names one ticket and
 *  returns true; false means the URL is not a ticket page and the caller must let the link go to
 *  the tracker. The cache is read now, not when the link was drawn: a row may have arrived since.
 *  A ticket that is not cached opens as the reference stand-in, keeping the URL that was linked
 *  (a pull request must not become a constructed `/issues/N`). */
export function openWorkItemUrl(href: string): boolean {
  const items = dedupeWorkItems(sortWorkItems(useWorkItemStore.getState().payload?.items || []));
  const ref = workItemRefOfUrl(href, items);
  if (!ref) return false;
  const resolved = resolveWorkItemRef(ref, itemsForTicketUrl(href, items));
  const item = resolved.reference ? { ...resolved.item, url: href } : resolved.item;
  useWorkItemModal.getState().openDetail(item, { reference: resolved.reference });
  return true;
}
