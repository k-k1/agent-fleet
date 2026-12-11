-- The pin generation of a tenant definition's MCP catalog reference (ADR 0150 decision 5, #6081
-- phase 4 part 4d). It counts the pins a definition has had: 1 for its first, plus one each time
-- an adoption or an issuer confirmation moves the URL or the authorization server it signs in at.
-- 0 is a row without a reference.
--
-- Each workspace's Agent records it in a grant made under the pin and asks the Control Plane for
-- the live value before it exchanges, renews or presents that grant: a cached pin alone could still
-- be an old one. It is a counter rather than the issuer itself, so a pin moved from A to B and back
-- to A does not make a grant made under the first A serve again.
ALTER TABLE mcp_server ADD COLUMN catalog_pin_gen INTEGER NOT NULL DEFAULT 0;
UPDATE mcp_server SET catalog_pin_gen = 1 WHERE catalog_registry <> '';
