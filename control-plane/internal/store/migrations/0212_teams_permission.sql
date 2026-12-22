-- Posts a member permits a schedule beforehand (ADR 0154 decision 8). teams_permission is the
-- permission, teams_permission_run the timed run that opened it (one per schedule and due time, so a
-- repeated fire gets no new posts), teams_permission_claim one post the Agent asked to send. The text
-- of a post is never stored.
-- teams_permission.shape is a digest of what the member saw the schedule run (ScheduleShape), so an
-- edit made by an older Control Plane is noticed too. teams_permission_run.schedule_generation does the same for a pause. manual_fire_origin and schedule_run.origin say
-- who asked for a run-now.
-- Additive: an older Control Plane reads none of it, so it opens no run and allows no post.
ALTER TABLE schedule ADD COLUMN manual_fire_origin TEXT NOT NULL DEFAULT '';
ALTER TABLE schedule_run ADD COLUMN origin TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS teams_permission(
  schedule_id    TEXT PRIMARY KEY REFERENCES schedule(id) ON DELETE CASCADE,
  id             TEXT NOT NULL,
  generation     INTEGER NOT NULL DEFAULT 0,
  membership_id  TEXT NOT NULL,
  tenant_id      TEXT NOT NULL,
  account_id     TEXT NOT NULL,
  account_name   TEXT NOT NULL DEFAULT '',
  client_id      TEXT NOT NULL,
  directory_id   TEXT NOT NULL,
  shape          TEXT NOT NULL,
  team_id        TEXT NOT NULL,
  channel_id     TEXT NOT NULL,
  root_id        TEXT NOT NULL DEFAULT '',
  team_name      TEXT NOT NULL DEFAULT '',
  channel_name   TEXT NOT NULL DEFAULT '',
  posts_per_run  INTEGER NOT NULL,
  run_seconds    BIGINT NOT NULL,
  ends_at        BIGINT NOT NULL,
  suspended      TEXT NOT NULL DEFAULT '',
  unknown_streak INTEGER NOT NULL DEFAULT 0,
  created_at     BIGINT NOT NULL,
  updated_at     BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS teams_permission_membership ON teams_permission(membership_id);
CREATE INDEX IF NOT EXISTS teams_permission_tenant ON teams_permission(tenant_id);

CREATE TABLE IF NOT EXISTS teams_permission_run(
  schedule_id           TEXT NOT NULL REFERENCES schedule(id) ON DELETE CASCADE,
  slot                  TEXT NOT NULL,
  membership_id         TEXT NOT NULL,
  permission_id         TEXT NOT NULL,
  permission_generation INTEGER NOT NULL,
  posts_max             INTEGER NOT NULL,
  schedule_generation   INTEGER NOT NULL,
  session               TEXT NOT NULL DEFAULT '',
  opened_at             BIGINT NOT NULL,
  expires_at            BIGINT NOT NULL,
  closed_at             BIGINT NOT NULL DEFAULT 0,
  close_reason          TEXT NOT NULL DEFAULT '',
  no_post               INTEGER NOT NULL DEFAULT 0,
  denied                TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(schedule_id, slot)
);
CREATE INDEX IF NOT EXISTS teams_permission_run_open ON teams_permission_run(expires_at) WHERE closed_at=0;
CREATE INDEX IF NOT EXISTS teams_permission_run_membership ON teams_permission_run(membership_id);

CREATE TABLE IF NOT EXISTS teams_permission_claim(
  membership_id         TEXT NOT NULL,
  id                    TEXT NOT NULL,
  schedule_id           TEXT NOT NULL REFERENCES schedule(id) ON DELETE CASCADE,
  slot                  TEXT NOT NULL,
  permission_id         TEXT NOT NULL,
  permission_generation INTEGER NOT NULL,
  team_id               TEXT NOT NULL,
  channel_id            TEXT NOT NULL,
  root_id               TEXT NOT NULL DEFAULT '',
  state                 TEXT NOT NULL,
  reason                TEXT NOT NULL DEFAULT '',
  message_id            TEXT NOT NULL DEFAULT '',
  claimed_at            BIGINT NOT NULL,
  settle_at             BIGINT NOT NULL,
  settled_at            BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY(membership_id, id)
);
CREATE INDEX IF NOT EXISTS teams_permission_claim_schedule ON teams_permission_claim(schedule_id, slot);
CREATE UNIQUE INDEX IF NOT EXISTS teams_permission_claim_open ON teams_permission_claim(schedule_id) WHERE state='open';
