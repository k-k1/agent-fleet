-- An index on a tenant definition's MCP catalog version (ADR 0150 decision 1, #6081 phase 4 part
-- 5a). The daily status check keeps the row of every version a tenant definition is pinned to and
-- asks, per status row, whether any definition names it: without this index each of those asks
-- reads every definition of every tenant. Forward compatible: an index nothing requires.
CREATE INDEX mcp_server_catalog_key ON mcp_server (catalog_registry, catalog_name, catalog_version);
