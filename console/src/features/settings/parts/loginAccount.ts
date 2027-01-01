import type { ConnectionsStatus } from "../../../types/session.ts";

/** The account an agent is signed in to, as its usage reading names it ("" when not known). GitHub
 *  Copilot signs in through the GitHub connection, so that one names its account. */
export function loginAccount(conns: ConnectionsStatus | null, kind: string): string {
  const github: { username?: string } | undefined = conns?.github;
  return ((kind === "copilot" ? github?.username : conns?.[kind]?.email) ?? "").toLowerCase();
}
