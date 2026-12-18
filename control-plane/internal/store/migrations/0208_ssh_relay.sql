-- The SSH relay (ADR 0152). A stream's signed request carries a nonce, and the unique key makes it
-- work once on any Control Plane replica. expires_at is the request's own expiry: a row is useless
-- once it is past, and pruned some time after.
CREATE TABLE IF NOT EXISTS ssh_nonce(
  device_id  TEXT NOT NULL,
  nonce      TEXT NOT NULL,
  expires_at BIGINT NOT NULL,
  PRIMARY KEY(device_id, nonce)
);
CREATE INDEX IF NOT EXISTS ssh_nonce_expires ON ssh_nonce(expires_at);

-- lease_until is how long open SSH streams hold the Workspace awake against idle stop (0 = no
-- stream has been admitted for this incarnation yet). The first stream sets it, keepalives and
-- more streams do not move it, and only an explicit renewal does.
ALTER TABLE ssh_workspace ADD COLUMN lease_until BIGINT NOT NULL DEFAULT 0;
