-- Whether the host key on an ssh_workspace row has been checked against the Agent of its open
-- incarnation. A start sets it to 0 (the key carried over is the previous start's) and recording
-- the key the Agent presents sets it to 1. Until then the Control Plane does not hand the carried
-- key out as the current one. The partial index is the set of rows still owed that check.
ALTER TABLE ssh_workspace ADD COLUMN host_key_verified INTEGER NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS ssh_workspace_unverified ON ssh_workspace(workspace_id) WHERE incarnation<>'' AND host_key_verified=0;
