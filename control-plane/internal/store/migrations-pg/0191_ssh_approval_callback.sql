-- Postgres mirror of migrations/0206_ssh_approval_callback.sql. See that file.
ALTER TABLE ssh_approval ADD COLUMN callback_port INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ssh_approval ADD COLUMN provider TEXT NOT NULL DEFAULT '';
