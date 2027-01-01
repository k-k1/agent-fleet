-- The Assistant's daily summary in a stopped workspace (ADR 0159 decisions 5 and 12). One row per
-- membership that once allowed the start: the pause switch and the permission, which the member can
-- change while the workspace is stopped, the hour and zone the booking is made from, and a version
-- that every change raises and a booking names.
-- next_run is the booked instant (RFC3339 UTC) and next_day the local date it is for. last_day is the
-- newest date a start was committed for, and no date is committed twice.
-- zone_seq rises before the time zone can change and zone_read is the one the zone was read for. While
-- they differ the booking may be in a zone the member left, and nothing is started. zone_hold is until
-- when a change may still be on its way to the Agent: the scheduler reads the zone after it, not before.
-- Forward compatible: a new table nothing older reads.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
CREATE TABLE IF NOT EXISTS assistant_wake(
  membership_id TEXT PRIMARY KEY,
  wake          INTEGER NOT NULL,
  paused        INTEGER NOT NULL,
  hour          INTEGER NOT NULL,
  zone          TEXT NOT NULL,
  version       INTEGER NOT NULL,
  next_run      TEXT NOT NULL,
  next_day      TEXT NOT NULL,
  last_day      TEXT NOT NULL DEFAULT '',
  zone_seq      INTEGER NOT NULL DEFAULT 0,
  zone_read     INTEGER NOT NULL DEFAULT 0,
  zone_hold     TEXT NOT NULL DEFAULT ''
)
