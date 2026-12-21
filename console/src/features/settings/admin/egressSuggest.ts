// Hosts an enforcing egress policy needs for an agent kind, which the product leaves to the
// admin: a general-purpose upload endpoint cannot be a builtin or a retirable default, so the
// Admin egress tab suggests it instead (workspace/agent/testdata/installer-egress-hosts.txt, the
// "!" lines). Without it the kind's install at start and every update fail in enforce.
export const ADMIN_EGRESS_HOST_BY_KIND: Readonly<Record<string, string>> = {
  agy: "storage.googleapis.com",
};

/** Whether an allowlist entry admits host: the same host, or a ".suffix" entry above it. */
export function entryCovers(entry: string, host: string): boolean {
  const e = entry.trim().toLowerCase();
  const h = host.toLowerCase();
  return e === h || (e.startsWith(".") && h.endsWith(e));
}

/**
 * suggestedEgressHosts is the hosts to offer for the enabled kinds, minus those an entry already
 * covers. `admitted` is every entry in force: the active ones, the product defaults and the
 * builtin hosts. `kinds` null (no answer from the Agent) suggests nothing.
 */
export function suggestedEgressHosts(kinds: ReadonlySet<string> | null, admitted: readonly string[]): string[] {
  if (!kinds) return [];
  const out: string[] = [];
  for (const [kind, host] of Object.entries(ADMIN_EGRESS_HOST_BY_KIND)) {
    if (!kinds.has(kind) || out.includes(host)) continue;
    if (admitted.some((e) => entryCovers(e, host))) continue;
    out.push(host);
  }
  return out;
}
