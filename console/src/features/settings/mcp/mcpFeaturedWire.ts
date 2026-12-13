// The featured list's wire (ADR 0150 decision 4; control-plane/internal/mcpcatalogsrv/featured_routes.go).
// A tenant holds one list, applied whole by an admin (or automatically once one is held); members
// see it read again from the Registry at the exact version listed.
import type { CatalogEntry, CatalogPolicy, CatalogRemote } from "./mcpCatalogWire.ts";

export type FeaturedTier = "warning" | "third-party" | "first-party" | "unconfirmed" | string;

/** One remote as mcporigin's shortlist lists it. URL is redacted as mcporigin publishes it. */
export interface FeaturedRemote {
  name: string;
  version: string;
  title?: string;
  remoteIndex: number;
  url: string;
  urlUnchanged?: boolean;
  tier: FeaturedTier;
  relativeTo?: { organisation?: string; name?: string; domain?: string; registrableDomain?: string };
  unconfirmedBy?: string;
  warningBy?: string;
  issuerHost?: string;
  readAt?: string;
  listedBy: { organisation?: string; prominence?: unknown };
}

export interface FeaturedChange {
  before: FeaturedRemote;
  after: FeaturedRemote;
  version?: boolean;
  url?: boolean;
  urlMayHaveChanged?: boolean;
  tier?: boolean;
  relativeTo?: boolean;
  issuerHost?: boolean;
  position?: boolean;
}

export interface FeaturedChanges {
  added: FeaturedRemote[] | null;
  removed: FeaturedRemote[] | null;
  changed: FeaturedChange[] | null;
}

/** GET/POST api/admin/tenants/{slug}/mcp-catalog-featured[...]: the admin's view. */
export interface FeaturedAdmin {
  tenant: string;
  /** The deployment fetches and serves the featured list; off, nothing is fetched or applied
   *  automatically, and members see none. */
  served: boolean;
  /** The catalog is on but the featured list alone is turned off on this deployment. */
  featuredOff?: boolean;
  held: {
    digest: string;
    generatedAt: string;
    specVersion: string;
    prominenceList: string;
    appliedAt: string;
    appliedBy: string;
    remotes: FeaturedRemote[] | null;
  } | null;
  autoApply: boolean;
  autoError?: string;
  autoErrorAt?: string;
  publication: { digest: string; generatedAt: string; fetchedAt: string } | null;
  fetch: { attemptAt: string; error?: string } | null;
  fetching?: boolean;
  nextTakeInAt?: string;
  pending: boolean;
  changes?: FeaturedChanges;
  /** On the take-in's answer only: an attempt that stored or kept the copy, one that failed, or none. */
  takeIn?: "fetched" | "failed" | "fetching" | "wait" | "fresh";
}

/** How mcporigin's shortlist listed a remote, dated by its publication: shown apart from the
 *  badge, which is the current one. Given only while it describes the remote the Registry answers. */
export interface FeaturedListed {
  tier: FeaturedTier;
  relativeTo?: FeaturedRemote["relativeTo"];
  unconfirmedBy?: string;
  warningBy?: string;
  publishedAt: string;
  readAt?: string;
}

export interface FeaturedItem {
  name: string;
  version: string;
  /** With name and version, the item's identity: a list can name several remotes of one version. */
  remoteIndex: number;
  /** False when the deployment reads another registry than the official one. */
  official?: boolean;
  listed?: FeaturedListed;
  title?: string;
  description?: string;
  websiteUrl?: string;
  status?: string;
  statusMessage?: string;
  unavailable?: boolean;
  overBound?: boolean;
  remote?: CatalogRemote;
}

/** GET api/mcp-catalog/featured: the tenant's held list as a member sees it. */
export interface FeaturedMember {
  policy: CatalogPolicy;
  policyIsDefault: boolean;
  held: boolean;
  generatedAt?: string;
  items: FeaturedItem[] | null;
  leftOut: number;
  /** Listed remotes not shown because the listing is not about what the Registry answers now. */
  unmatched?: number;
}

/** A listed remote that could be read, as the catalog's entry with that one remote; null for one
 *  that could not be read now or is over the display bounds. */
export function featuredEntry(it: FeaturedItem): CatalogEntry | null {
  if (!it.remote || it.unavailable || it.overBound) return null;
  return {
    name: it.name,
    version: it.version,
    ...(it.title ? { title: it.title } : {}),
    ...(it.description ? { description: it.description } : {}),
    ...(it.websiteUrl ? { websiteUrl: it.websiteUrl } : {}),
    status: it.status ?? "active",
    ...(it.statusMessage ? { statusMessage: it.statusMessage } : {}),
    official: it.official === true,
    remotes: [it.remote],
  };
}

/** What changed for a remote in both lists, as message-key suffixes, in a fixed order. A URL whose
 *  equality is not proven is said as such: never shown as no change. */
export function changeKinds(c: FeaturedChange): string[] {
  const out: string[] = [];
  if (c.version) out.push("version");
  if (c.url) out.push("url");
  else if (c.urlMayHaveChanged) out.push("url_maybe");
  if (c.tier) out.push("tier");
  if (c.relativeTo) out.push("relative");
  if (c.issuerHost) out.push("issuer");
  if (c.position) out.push("position");
  return out;
}

/** Who a listing is relative to, in words: the organisation's name, else its domain. */
export const relativeText = (r?: FeaturedRemote["relativeTo"]): string =>
  r ? r.name || r.organisation || r.domain || r.registrableDomain || "" : "";

export const remoteKey = (r: Pick<FeaturedRemote, "name" | "version" | "remoteIndex">): string =>
  `${r.name}@${r.version}#${r.remoteIndex}`;
