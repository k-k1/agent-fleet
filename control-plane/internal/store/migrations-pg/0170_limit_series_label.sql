-- Postgres mirror of migrations/0185_limit_series_label.sql. Member-set nicknames for the subscription limit history's account lines (ADR 0148 decision 2,
-- issue #5626). Forward compatible: one new table, nothing existing is read differently.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
--
-- series_key is hex(sha256("af-limit-series:" + kind + ":" + wire epoch)) cut to 12 characters.
-- It names an account's line without carrying the epoch, and it joins a nickname to the runs of
-- that line. It is not authorisation: every read and write is the member's own, with the board on.
-- Deleting a membership deletes its nicknames.
CREATE TABLE limit_series_label (
    membership_id TEXT NOT NULL REFERENCES membership(id) ON DELETE CASCADE,
    kind          TEXT NOT NULL,
    series_key    TEXT NOT NULL,
    nickname      TEXT NOT NULL,
    updated_at    TEXT NOT NULL,
    PRIMARY KEY (membership_id, kind, series_key)
)
