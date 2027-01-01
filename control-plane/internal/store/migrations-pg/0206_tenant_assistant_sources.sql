-- Postgres mirror of migrations/0221_tenant_assistant_sources.sql.
ALTER TABLE tenant ADD COLUMN assistant_sources INTEGER NOT NULL DEFAULT 0
