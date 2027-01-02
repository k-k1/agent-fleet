-- The project's name on a project's notification, and the instant after which a notification is
-- no longer pushed (#7683). Additive, '' is today's behaviour.
ALTER TABLE notification ADD COLUMN origin_project TEXT NOT NULL DEFAULT '';
ALTER TABLE notification ADD COLUMN push_until TEXT NOT NULL DEFAULT '';
