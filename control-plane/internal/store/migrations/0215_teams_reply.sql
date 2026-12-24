-- Replies to mentions without a card (ADR 0155 decision 4). teams_reply_permission is what a member
-- allowed for one watch of a channel, teams_reply_claim one message such a reply answered, so that no
-- message is answered twice. The text of a message or a reply is never stored. Times are Unix seconds.
-- Additive: an older Control Plane reads none of it, so it allows no reply without a card.
CREATE TABLE IF NOT EXISTS teams_reply_permission(
  id            TEXT PRIMARY KEY,
  membership_id TEXT NOT NULL,
  tenant_id     TEXT NOT NULL,
  session       TEXT NOT NULL,
  watch_id      TEXT NOT NULL,
  account_id    TEXT NOT NULL,
  client_id     TEXT NOT NULL,
  directory_id  TEXT NOT NULL,
  team_id       TEXT NOT NULL,
  channel_id    TEXT NOT NULL,
  ends_at       BIGINT NOT NULL,
  created_at    BIGINT NOT NULL,
  UNIQUE(membership_id, watch_id)
);
CREATE INDEX IF NOT EXISTS teams_reply_permission_tenant ON teams_reply_permission(tenant_id);

CREATE TABLE IF NOT EXISTS teams_reply_claim(
  permission_id TEXT NOT NULL REFERENCES teams_reply_permission(id) ON DELETE CASCADE,
  message_id    TEXT NOT NULL,
  claim_id      TEXT NOT NULL,
  notice        TEXT NOT NULL,
  root_id       TEXT NOT NULL,
  claimed_at    BIGINT NOT NULL,
  PRIMARY KEY(permission_id, message_id)
);
CREATE INDEX IF NOT EXISTS teams_reply_claim_id ON teams_reply_claim(claim_id);
