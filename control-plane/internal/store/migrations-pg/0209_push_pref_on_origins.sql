-- Postgres mirror of migrations/0224_push_pref_on_origins.sql. The migrator splits on the semicolon, so comments must not contain one.
-- The push switches a member turned on, which are off otherwise, and the switches of the groups of
-- #7683, kept apart from off_origins: a Console or a Control Plane from before them saves that list
-- whole. Additive, an empty list is the default. It is a migration of its own: the notification table can be rebuilt without it.
ALTER TABLE push_pref ADD COLUMN on_origins TEXT NOT NULL DEFAULT '[]';
ALTER TABLE push_pref ADD COLUMN off_groups TEXT NOT NULL DEFAULT '[]';
