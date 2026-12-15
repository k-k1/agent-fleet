-- The tenant-wide boost hours read, Postgres mirror of migrations/0204_launch_boost_by_member.sql. See that file.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
CREATE INDEX IF NOT EXISTS idx_membership_tenant ON membership(tenant_id);

CREATE INDEX IF NOT EXISTS idx_workspace_launch_member_override ON workspace_launch(membership_id, override, started_at)
