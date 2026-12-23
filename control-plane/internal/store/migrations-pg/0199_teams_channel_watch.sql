-- Postgres mirror of migrations/0214_teams_channel_watch.sql. See that file.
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
