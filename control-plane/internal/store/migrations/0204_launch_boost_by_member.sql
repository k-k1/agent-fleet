-- The tenant-wide boost hours read (#5089): TenantOverrideRunningSecs now starts from the tenant's
-- memberships and reads each one's boosted launches, so the rows it reads follow that tenant's own
-- history and not the whole deployment's boosted launches. Needs a way to find a tenant's
-- memberships (there was none) and a launch index that holds the override after the membership.
-- Purely additive. A binary that predates them reads the same rows without them.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
CREATE INDEX IF NOT EXISTS idx_membership_tenant ON membership(tenant_id);

CREATE INDEX IF NOT EXISTS idx_workspace_launch_member_override ON workspace_launch(membership_id, override, started_at)
