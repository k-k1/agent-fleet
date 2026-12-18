-- Postgres mirror of migrations/0208_ssh_relay.sql. See that file.
CREATE TABLE IF NOT EXISTS ssh_nonce(
  device_id  TEXT NOT NULL,
  nonce      TEXT NOT NULL,
  expires_at BIGINT NOT NULL,
  PRIMARY KEY(device_id, nonce)
);
CREATE INDEX IF NOT EXISTS ssh_nonce_expires ON ssh_nonce(expires_at);

ALTER TABLE ssh_workspace ADD COLUMN lease_until BIGINT NOT NULL DEFAULT 0;
