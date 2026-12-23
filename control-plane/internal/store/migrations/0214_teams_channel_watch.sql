-- Watching a Microsoft Teams channel for mentions (ADR 0155, issue #6900).
-- teams_channel: the one change subscription an Entra app may have per channel, shared by every
-- member of the tenant who watches it. maker_id is the member whose Agent makes and renews it,
-- until lease_until. seq counts what Microsoft reported, so an Agent can tell that it missed some.
-- generation moves with every new
-- maker, and the secret in a notification is derived from the id and it, so a former maker's secret
-- ends. No message text and no token is held.
-- teams_channel_watcher: who watches, renewed by the Agent and expired when it stops.
-- Times are Unix seconds. Both tables start empty, so the migration is forward compatible.
CREATE TABLE IF NOT EXISTS teams_channel (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    client_id       TEXT NOT NULL,
    team_id         TEXT NOT NULL,
    channel_id      TEXT NOT NULL,
    seq             BIGINT NOT NULL DEFAULT 0,
    generation      BIGINT NOT NULL DEFAULT 0,
    maker_id        TEXT NOT NULL DEFAULT '',
    subscription_id TEXT NOT NULL DEFAULT '',
    lease_until     BIGINT NOT NULL DEFAULT 0,
    rest_until      BIGINT NOT NULL DEFAULT 0,
    created_at      BIGINT NOT NULL,
    UNIQUE (tenant_id, client_id, team_id, channel_id)
);
CREATE TABLE IF NOT EXISTS teams_channel_watcher (
    channel_ref   TEXT NOT NULL REFERENCES teams_channel(id) ON DELETE CASCADE,
    membership_id TEXT NOT NULL,
    expires_at    BIGINT NOT NULL,
    PRIMARY KEY (channel_ref, membership_id)
);
CREATE INDEX IF NOT EXISTS idx_teams_channel_watcher_member ON teams_channel_watcher(membership_id);
