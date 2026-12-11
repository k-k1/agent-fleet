-- The MCP catalog reference of a tenant definition (ADR 0150 decisions 5 and 6, #6081): the
-- Registry entry, version and remote it was distributed from, the URL that remote named, and the
-- authorization server the administrator's connection test selected (catalog_issuer, in full) or
-- that it settled there is none (catalog_no_oauth). catalog_verdict_at is the mcporigin
-- publication the distribution judged by ('' when none did). catalog_issuer_pending is an issuer
-- reported as changed and not yet confirmed ('' when none).
--
-- catalog_registry = '' means the definition has no reference. Only the catalog distribution
-- writes these columns, a generic save never does, and a save that would change the URL, the auth
-- or the OAuth issuer of a row with a reference is refused rather than clearing it: the Agent
-- keeps a pin while the definition stays at the same URL.
ALTER TABLE mcp_server ADD COLUMN catalog_registry TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_server ADD COLUMN catalog_name TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_server ADD COLUMN catalog_version TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_server ADD COLUMN catalog_remote_index INTEGER NOT NULL DEFAULT 0;
ALTER TABLE mcp_server ADD COLUMN catalog_url TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_server ADD COLUMN catalog_issuer TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_server ADD COLUMN catalog_no_oauth INTEGER NOT NULL DEFAULT 0;
ALTER TABLE mcp_server ADD COLUMN catalog_verdict_at TEXT NOT NULL DEFAULT '';
ALTER TABLE mcp_server ADD COLUMN catalog_issuer_pending TEXT NOT NULL DEFAULT '';
