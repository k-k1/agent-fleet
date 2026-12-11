-- The daily status check of tenant definitions distributed from the MCP catalog (ADR 0150
-- decision 1, #6081 phase 4 part 5a).
--
-- tenant_admitted marks a status row the tenants' pool holds: the checker admitted it, within that
-- pool's bound, for a version a tenant definition is pinned to. A row no claim names is kept only
-- while it is admitted, so a member's claim cannot leave rows behind that no bound counted. The
-- mark goes when no definition names the version any more.
--
-- mcp_server_catalog_key lets the check ask, per row, whether any definition names its version
-- without reading every definition of every tenant.
--
-- Forward compatible: a column with a default and an index, which nothing older reads.
ALTER TABLE mcp_catalog_status ADD COLUMN tenant_admitted INTEGER NOT NULL DEFAULT 0;
CREATE INDEX mcp_server_catalog_key ON mcp_server (catalog_registry, catalog_name, catalog_version);
