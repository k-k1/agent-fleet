-- Which MCP catalog entries a member of the tenant may add (ADR 0150 decision 6, #6081).
-- '' = the default, "official only", otherwise official, own-domain or not-warning. The column
-- governs the catalog's add flow only: the plain URL form is never restricted by it. Forward
-- compatible: every existing tenant gets '', the narrowest level, and nothing reads the column
-- before the catalog exists.
ALTER TABLE tenant ADD COLUMN mcp_catalog_policy TEXT NOT NULL DEFAULT ''
