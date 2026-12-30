// Which entries of tenant settings and Admin the search shows. The role decides first: what the
// member could not open is not in the results. Then what the deployment has; as in offered.ts an
// entry is left out only on a definite "no". None of this protects anything: the Control Plane
// answers a page as it always does.
import { orgPageId } from "../items/link.ts";
import type { OrgItem } from "../items/types.ts";

/** What the deployment answered; a missing field is not known. */
export interface OrgFacts {
  /** There is a tenant to open. */
  tenant?: boolean;
  /** The member's tenants that may take models in. */
  ingest?: readonly string[];
  pool?: boolean;
  engines?: boolean;
  machine?: boolean;
  boost?: boolean;
  ssh?: boolean;
  mcpOAuth?: boolean;
  provided?: boolean;
  push?: boolean;
}

export interface OrgOfferedBy {
  facts: OrgFacts;
  superAdmin: boolean;
  tenantAdmin: boolean;
  /** The deployment has a cost page; undefined = not known. */
  cost: boolean | undefined;
}

const PAGE_NEEDS: Record<string, keyof OrgFacts> = {
  "deployment.pool": "pool",
  "deployment.engines": "engines",
  "deployment.engine-tokens": "engines",
};
const ITEM_NEEDS: Record<string, keyof OrgFacts> = {
  "tenant.limits.home-hibernate": "pool",
  "tenant.limits.home-backup": "pool",
  "tenant.limits.machine": "machine",
  "tenant.limits.boost": "boost",
  "tenant.limits.boost-size": "boost",
  "tenant.limits.boost-hours": "boost",
  "tenant.limits.push-text": "push",
  "tenant.network.ssh": "ssh",
  "tenant.network.mcp-oauth": "mcpOAuth",
};

export function isOrgPageOffered(scope: OrgItem["scope"], section: string, by: OrgOfferedBy): boolean {
  if (!by.superAdmin && (scope === "deployment" || !by.tenantAdmin)) return false;
  if (scope === "tenant" && by.facts.tenant === false) return false;
  if (section === "cost") return by.cost !== false;
  if (scope === "tenant" && section === "engines") return by.facts.ingest?.length !== 0;
  const need = PAGE_NEEDS[orgPageId(scope, section)];
  return !need || by.facts[need] !== false;
}

export function isOrgItemOffered(item: OrgItem, by: OrgOfferedBy): boolean {
  if (item.role === "super_admin" && !by.superAdmin) return false;
  const need = item.view === "provided" ? "provided" : ITEM_NEEDS[item.id];
  return !need || by.facts[need] !== false;
}

/** The tenant a result has to name, "" = the one last used (openSettingsItem). A page that only some
 *  tenants have opens in one of those, or the search would find what the click does not show. */
export function tenantToOpen(section: string, facts: OrgFacts, last: string): string {
  if (section !== "engines" || !facts.ingest?.length || facts.ingest.includes(last)) return "";
  return facts.ingest[0];
}
