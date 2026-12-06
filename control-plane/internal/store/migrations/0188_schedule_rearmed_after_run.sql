-- Schedule outcome (issue #5693): marks a row a person armed again after its last recorded run
-- (resume, run-now, approval, an edit that arms it, a moved time, a restore). Until the next run
-- is recorded, last_run and last_status no longer describe the row, so the outcome read answers
-- paused or pending instead of that old result. The scheduler clears it when it records a run.
-- Default 0 = the last run describes the row, which is how every row written before this column
-- was read.
-- 0/1 integer.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
ALTER TABLE schedule ADD COLUMN rearmed_after_run INTEGER NOT NULL DEFAULT 0
