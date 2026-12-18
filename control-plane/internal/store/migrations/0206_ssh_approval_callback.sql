-- The loopback port the helper listens on for the approval's redirect. It is stored with the
-- consent ticket, so the redirect target is what the helper asked for and never what a form says.
ALTER TABLE ssh_approval ADD COLUMN callback_port INTEGER NOT NULL DEFAULT 0;
