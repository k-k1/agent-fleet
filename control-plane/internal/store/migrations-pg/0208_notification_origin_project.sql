-- Postgres mirror of migrations/0223_notification_origin_project.sql. The migrator splits on the semicolon, so comments must not contain one.
-- The project's name on a project's notification (#7683). Additive, '' is today's behaviour.
ALTER TABLE notification ADD COLUMN origin_project TEXT NOT NULL DEFAULT '';
ALTER TABLE notification ADD COLUMN push_until TEXT NOT NULL DEFAULT '';
