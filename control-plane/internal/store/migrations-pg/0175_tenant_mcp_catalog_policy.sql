-- Postgres mirror of migrations/0190_tenant_mcp_catalog_policy.sql.
-- See the SQLite file for what the column means.
ALTER TABLE tenant ADD COLUMN mcp_catalog_policy TEXT NOT NULL DEFAULT ''
