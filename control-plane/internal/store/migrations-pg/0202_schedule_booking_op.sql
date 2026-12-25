-- The id a caller gave its usage-limit resume request (issue #6941), so it can find the row when the
-- answer was lost. The row carries the id of the last request that was answered with it.
-- Default '' = no such id, which is how every row written before this column reads.
ALTER TABLE schedule ADD COLUMN IF NOT EXISTS booking_op TEXT NOT NULL DEFAULT ''
