-- Tenant-wide switch for the MCP sources of the Assistant (ADR 0159 decision 7, #7622). 1 = the
-- Workspace Agent may read the sources a member saved, 0 = it reads none. Forward compatible:
-- every existing tenant gets 0, which is the behaviour before this column.
ALTER TABLE tenant ADD COLUMN assistant_sources INTEGER NOT NULL DEFAULT 0
