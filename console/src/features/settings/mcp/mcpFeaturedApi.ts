// The featured list's calls (control-plane/internal/mcpcatalogsrv/featured_routes.go). The paths
// stay string literals: control-plane/console_routes_test.go reads them as text.
import { api, apiJSON } from "../../../core/api/client.ts";
import type { Reply } from "../api.ts";
import type { FeaturedAdmin, FeaturedMember } from "./mcpFeaturedWire.ts";

const enc = encodeURIComponent;

export const getFeaturedAdmin = (slug: string, signal?: AbortSignal): Promise<Reply<FeaturedAdmin> | null> =>
  api(`api/admin/tenants/${enc(slug)}/mcp-catalog-featured`, { signal });

/** Asks for mcporigin's latest list now; the Control Plane fetches only when its copy is over an
 *  hour old, and never applies anything. */
export const takeInFeatured = (slug: string): Promise<Reply<FeaturedAdmin> | null> =>
  apiJSON(`api/admin/tenants/${enc(slug)}/mcp-catalog-featured/fetch`, "POST", {});

/** Applies the reviewed publication over the reviewed held list ("" for none). */
export const applyFeatured = (slug: string, publication: string, base: string): Promise<Reply<FeaturedAdmin> | null> =>
  apiJSON(`api/admin/tenants/${enc(slug)}/mcp-catalog-featured/apply`, "POST", { publication, base });

export const putFeaturedAuto = (slug: string, auto: boolean): Promise<Reply<FeaturedAdmin> | null> =>
  apiJSON(`api/admin/tenants/${enc(slug)}/mcp-catalog-featured/auto`, "PUT", { auto });

export const getFeatured = (): Promise<Reply<FeaturedMember> | null> => api("api/mcp-catalog/featured");
