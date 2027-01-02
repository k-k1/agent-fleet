-- The project's name on a project's notification (#7683). Additive, '' is today's behaviour.
ALTER TABLE notification ADD COLUMN origin_project TEXT NOT NULL DEFAULT '';
