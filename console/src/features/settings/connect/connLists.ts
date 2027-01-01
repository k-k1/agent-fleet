import type { ProviderConn } from "../../../types/session.ts";
import type { ForgeConn, OpsConnMeta, SvnServer } from "./connectApi.ts";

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

/** One listed connection. `id` is "" for the single connection an older Agent reports. */
export type OpsEntry<F> = OpsConnMeta & F;

export type OpsToolStatus<F> = (ProviderConn & F & { connections?: OpsEntry<F>[] }) | undefined;

/** The connections a status lists, and whether the Agent can address them one by one. */
export function opsEntriesOf<F>(st: OpsToolStatus<F>): { entries: OpsEntry<F>[]; multi: boolean } {
  if (Array.isArray(st?.connections)) return { entries: st.connections, multi: true };
  if (st?.connected) {
    const { connections: _omit, ...first } = st;
    return { entries: [{ ...(first as F), id: "" }], multi: false };
  }
  return { entries: [], multi: false };
}
