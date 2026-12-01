-- Subscription limit history (ADR 0148 decision 1, issue #5626). Postgres mirror of
-- migrations/0184_limit_history.sql, see that file for what each column holds. Forward compatible.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
--
-- A row is a run: one value observed one or more times in a row within one window, one login
-- generation (epoch_since) and one collection period. A run never extends across a generation
-- or a period. window_id names the window the run belongs to (the first observation time of
-- its first run), and window_reset / reset_approx / window_mins are the window's current
-- values, kept equal on every run of the window. last_observed_at is the newest real
-- observation of the run. Times are RFC3339 UTC with second precision, so string comparison
-- is an ordering. Deleting a membership deletes its history.
CREATE TABLE limit_history_run (
    membership_id     TEXT NOT NULL REFERENCES membership(id) ON DELETE CASCADE,
    kind              TEXT NOT NULL,
    unit              TEXT NOT NULL,
    epoch             TEXT NOT NULL,
    epoch_since       TEXT NOT NULL,
    window_id         TEXT NOT NULL,
    window_reset      TEXT NOT NULL DEFAULT '',
    reset_approx      INTEGER NOT NULL DEFAULT 0,
    window_mins       INTEGER NOT NULL DEFAULT 0,
    used_pct          DOUBLE PRECISION NOT NULL,
    first_observed_at TEXT NOT NULL,
    last_observed_at  TEXT NOT NULL,
    period            INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (membership_id, kind, unit, epoch, first_observed_at)
);
CREATE INDEX idx_limit_history_run_series ON limit_history_run(membership_id, kind, unit, epoch, last_observed_at);
CREATE INDEX idx_limit_history_run_last ON limit_history_run(last_observed_at);
-- The tenant switch gains its last off to on time and a collection period. resumed_at is the CP
-- clock read under the tenant row lock in the transaction that switched the board on. period
-- counts those switches, so a run never crosses one.
ALTER TABLE limit_board_tenant ADD COLUMN resumed_at TEXT NOT NULL DEFAULT '';
ALTER TABLE limit_board_tenant ADD COLUMN period INTEGER NOT NULL DEFAULT 0
