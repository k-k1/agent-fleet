import { agentOf } from "../../../agents/registry.ts";
import type { ConnectionsStatus } from "../../../types/session.ts";

/** The account an agent is signed in to, as its usage reading names it ("" when not known). */
export function loginAccount(conns: ConnectionsStatus | null, kind: string): string {
  const from = agentOf(kind).accountFrom;
  return ((from ? conns?.[from]?.username : conns?.[kind]?.email) ?? "").toLowerCase();
}
