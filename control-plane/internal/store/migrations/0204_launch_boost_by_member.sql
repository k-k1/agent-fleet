-- The tenant-wide boost hours read (#5089): TenantOverrideRunningSecs can start from the tenant's
-- memberships and read each one's boosted launches, so the rows it reads follow that tenant's own
-- history and not the whole deployment's boosted launches. Needs a way to find a tenant's
-- memberships (there was none) and a launch index that holds the override after the membership.
-- It takes that shape when the deployment has many more boosted launches than the tenant has
-- memberships, and the older one (the override index) otherwise. Purely additive. A binary that
-- predates these indexes reads the same rows without them.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
CREATE INDEX IF NOT EXISTS idx_membership_tenant ON membership(tenant_id);

CREATE INDEX IF NOT EXISTS idx_workspace_launch_member_override ON workspace_launch(membership_id, override, started_at)
