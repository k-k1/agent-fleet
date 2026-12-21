// Hosts an enforcing egress policy needs for an agent kind, which the product leaves to the
// admin: a general-purpose upload endpoint cannot be a builtin or a retirable default, so the
// Admin egress tab suggests it instead (workspace/agent/testdata/installer-egress-hosts.txt, the
// "!" lines). Without it the kind's install at start and every update fail in enforce.
import type { EgressCheck } from "../mcp/egressCheck.ts";

export const ADMIN_EGRESS_HOST_BY_KIND: Readonly<Record<string, string>> = {
  agy: "storage.googleapis.com",
};

/** The hosts the enabled kinds need, whether or not the policy admits them yet. */
export function hostsForKinds(kinds: ReadonlySet<string> | null): string[] {
  if (!kinds) return [];
  const out: string[] = [];
  for (const [kind, host] of Object.entries(ADMIN_EGRESS_HOST_BY_KIND)) {
    if (kinds.has(kind) && !out.includes(host)) out.push(host);
  }
  return out;
}

/**
 * suggestedEgressHosts is the hosts to offer: needed by an enabled kind, and refused by the
 * deployment's effective policy (the Control Plane's own verdict, which counts the product
 * defaults, builtin hosts and every active entry). Nothing is suggested without that verdict
 * (not asked yet, or the request failed), where no gateway enforces anything (`configured`
 * false), or when a pending request already covers the host.
 */
export function suggestedEgressHosts(kinds: ReadonlySet<string> | null, check: EgressCheck | null): string[] {
  if (!check?.configured) return [];
  return hostsForKinds(kinds).filter((h) => {
    const v = check.hosts?.[h];
    return !!v && v.allowed === false && !v.proposed;
  });
}
