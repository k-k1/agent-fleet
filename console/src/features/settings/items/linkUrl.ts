// The address of a settings item: `?settings=<id>`, and for one of a tenant `&tenant=<slug>`. No
// imports: the tenant store reads this while the Console starts, before any settings page loads.

/** Whether the id is one of a tenant's settings. Then `tenant` in the same URL says whose settings to
 *  open. In any other URL it asks for the tenant the member works in, and that choice is saved. */
export const isTenantItemId = (id: string | null): boolean => !!id?.startsWith("tenant.");

/** The id in `?settings=<id>` (null: none), the tenant it names, and the query without them. The
 *  sign-in returns read the same query string, so nothing else in it is touched. */
export function parseSettingsLink(search: string): { id: string; tenant: string; rest: string } | null {
  const q = new URLSearchParams(search);
  const id = q.get("settings");
  if (id === null) return null;
  q.delete("settings");
  let tenant = "";
  if (isTenantItemId(id)) {
    tenant = q.get("tenant") ?? "";
    q.delete("tenant");
  }
  const s = q.toString();
  return { id, tenant, rest: s ? "?" + s : "" };
}
