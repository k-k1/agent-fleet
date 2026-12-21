-- The Entra directory (tenant) id of a tenant's Microsoft Teams app (ADR 0154): the app is
-- single-tenant, so its sign-in and token endpoints are the directory's own. Empty for every
-- other provider.
ALTER TABLE tenant_git_oauth ADD COLUMN directory_id TEXT NOT NULL DEFAULT ''
