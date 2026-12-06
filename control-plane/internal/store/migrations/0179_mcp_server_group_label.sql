-- The name a tenant-distributed OAuth MCP server's shared sign-in group is shown under (#5474),
-- e.g. "Google Workspace". Display only: grouping stays the Agent's grantGroup. Empty = no name.
-- Additive.
ALTER TABLE mcp_server ADD COLUMN group_label TEXT NOT NULL DEFAULT ''
