// mcpCatalogApi — the MCP catalog's calls (control-plane/internal/mcpcatalogsrv, ADR 0150). The
// paths stay string literals: control-plane/console_routes_test.go reads them as text. A caller
// gets `Reply<T>` and tells the outcomes apart with `isOk`; the member routes answer 404
// mcp_catalog_off where the deployment has the catalog turned off.
import { api, apiJSON } from "../../../core/api/client.ts";
import type { Reply } from "../api.ts";
import type { McpServer } from "./mcpWire.ts";
import type {
  CatalogAddAnswer,
  CatalogAddRefusal,
  CatalogAddRequest,
  CatalogInfo,
  CatalogPolicy,
  CatalogPolicyWire,
  CatalogSearch,
  CatalogStatus,
  CatalogVerdict,
} from "./mcpCatalogWire.ts";

export const getCatalogInfo = (): Promise<Reply<CatalogInfo> | null> => api("api/mcp-catalog");

export const searchCatalog = (q: string, signal?: AbortSignal): Promise<Reply<CatalogSearch> | null> =>
  api(`api/mcp-catalog/search?q=${encodeURIComponent(q)}`, signal ? { signal } : undefined);

/** One remote read fresh, for the issuer-changed confirmation. */
export const getCatalogVerdict = (name: string, version: string, index: number): Promise<Reply<CatalogVerdict> | null> =>
  api(
    `api/mcp-catalog/verdict?name=${encodeURIComponent(name)}&version=${encodeURIComponent(version)}&index=${encodeURIComponent(String(index))}`,
  );

export const addFromCatalog = (body: CatalogAddRequest): Promise<CatalogAddAnswer | CatalogAddRefusal | null> =>
  apiJSON("api/mcp-catalog/add", "POST", body);

/** The status of the member's definitions made from the catalog, as their own Agent lists them. */
export const getCatalogStatus = (): Promise<Reply<CatalogStatus> | null> => apiJSON("api/mcp-catalog/status", "POST", {});

/** Records the issuer the member confirmed after a sign-in stopped with catalog_issuer_changed. */
export const confirmCatalogIssuer = (id: string, issuer: string): Promise<Reply<McpServer> | null> =>
  apiJSON("api/mcp-servers/catalog-issuer", "POST", { id, issuer });

export const getCatalogPolicy = (slug: string): Promise<Reply<CatalogPolicyWire> | null> =>
  api(`api/admin/tenants/${encodeURIComponent(slug)}/mcp-catalog-policy`);

export const putCatalogPolicy = (slug: string, policy: CatalogPolicy): Promise<Reply<CatalogPolicyWire> | null> =>
  apiJSON(`api/admin/tenants/${encodeURIComponent(slug)}/mcp-catalog-policy`, "PUT", { policy });
