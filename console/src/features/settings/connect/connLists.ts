import type { ForgeConn, SvnServer } from "./connectApi.ts";

/** `forges` rides on GET /connections as a LIST, which ConnectionsStatus's index signature (one
 *  ProviderConn per key) cannot express; an Agent from before #5793 sends none. */
export function forgeConns(c: unknown): ForgeConn[] {
  const list = (c as { forges?: ForgeConn[] } | null)?.forges;
  return Array.isArray(list) ? list : [];
}

/** SVN rides along on GET /connections as a LIST, which ConnectionsStatus's index signature (one
 *  ProviderConn per key) cannot express. */
export function svnServers(c: unknown): SvnServer[] {
  const list = (c as { svn?: SvnServer[] } | null)?.svn;
  return Array.isArray(list) ? list : [];
}
