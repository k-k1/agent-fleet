-- When the client secret of a tenant's OAuth app expires (#6966). Only Microsoft Teams (Entra)
-- secrets do, after 24 months at most, and the provider does not tell the app.
--
-- secret_rev names the stored secret: a new value for each secret saved, empty for one saved
-- before this migration. secret_expires_on is the day an administrator entered for it
-- (YYYY-MM-DD), empty when not known. secret_refused_at is when the provider first refused that
-- secret as expired, whatever the day entered says.
--
-- tenant_oauth_secret_notice is who was told what about which secret. The notice itself lives in
-- notification, which a retention sweep empties, so this row is what keeps an administrator from
-- being told the same thing twice. expires_on is part of the key because a corrected day is told
-- again. It is empty for a refusal, which does not depend on the day. told_at is Unix milliseconds.
--
-- Forward compatible: defaulted columns and a new table nothing older reads.
ALTER TABLE tenant_git_oauth ADD COLUMN secret_rev TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_git_oauth ADD COLUMN secret_expires_on TEXT NOT NULL DEFAULT '';
ALTER TABLE tenant_git_oauth ADD COLUMN secret_refused_at TEXT NOT NULL DEFAULT '';
CREATE TABLE tenant_oauth_secret_notice (
	tenant_id     TEXT    NOT NULL,
	provider      TEXT    NOT NULL,
	secret_rev    TEXT    NOT NULL,
	expires_on    TEXT    NOT NULL,
	notice        TEXT    NOT NULL,
	membership_id TEXT    NOT NULL,
	told_at       INTEGER NOT NULL,
	PRIMARY KEY (tenant_id, provider, secret_rev, expires_on, notice, membership_id)
)
