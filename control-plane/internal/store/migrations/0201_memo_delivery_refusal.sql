-- Message queues: memo_delivery.refusal is the Agent's answer to a create it refused for a reason
-- that will not change by sending it again (a model the agent kind does not offer, a bad request),
-- as JSON with the HTTP status, the error code and the message. Empty for every other delivery.
-- Such a delivery holds its messages for the member instead of returning them to pending, and it
-- does not count towards the queue's back-off.
-- Forward compatible: one column is added with a default that means today's behaviour (no
-- refusal), and a binary that predates it ignores it. An old row reads as empty.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
ALTER TABLE memo_delivery ADD COLUMN refusal TEXT NOT NULL DEFAULT ''
