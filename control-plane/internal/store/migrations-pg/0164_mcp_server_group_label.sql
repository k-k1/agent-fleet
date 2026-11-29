-- Display name of an OAuth MCP server's shared sign-in group (#5474), Postgres mirror of
-- migrations/0179_mcp_server_group_label.sql. See that file for the column semantics.
ALTER TABLE mcp_server ADD COLUMN group_label TEXT NOT NULL DEFAULT ''
