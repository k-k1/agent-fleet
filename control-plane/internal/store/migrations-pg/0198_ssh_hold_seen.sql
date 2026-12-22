-- Until when an SSH stream that holds the Workspace awake was last seen to do so. lease_until says
-- how long a stream may hold it, not that one is open, and the streams live in the memory of one
-- Control Plane replica each: every holding stream moves this forward at its re-check, so any
-- replica can tell the member whether external access is what keeps the Workspace running.
ALTER TABLE ssh_workspace ADD COLUMN hold_seen_until BIGINT NOT NULL DEFAULT 0;
