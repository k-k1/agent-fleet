-- The loopback port the helper listens on for the approval's redirect, and the sign-in provider
-- the member used when pressing Allow. Both are stored with the consent ticket and carried to the
-- code: the redirect goes where the helper asked and never where a form says, and the exchange,
-- which has no session, can check the tenant's provider rule against what was approved.
ALTER TABLE ssh_approval ADD COLUMN callback_port INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ssh_approval ADD COLUMN provider TEXT NOT NULL DEFAULT '';
