-- Message queues: memo_delivery.refusal is the Agent's answer to a create it refused because of the
-- run's recipe (a model or route the agent kind does not offer), as JSON with the HTTP status, the
-- error code and the message. Empty for every other delivery. refusal_held is 1 when the refusal
-- repeated one the queue already retried, so the delivery held its messages for the member instead
-- of returning them to pending. A held refusal does not count towards the queue's back-off.
-- Forward compatible: two columns are added with defaults that mean today's behaviour (no
-- refusal), and a binary that predates them ignores them. An old row reads as empty.
-- NOTE the migrator splits on the semicolon, so comments must not contain one.
ALTER TABLE memo_delivery ADD COLUMN refusal TEXT NOT NULL DEFAULT '';
ALTER TABLE memo_delivery ADD COLUMN refusal_held INTEGER NOT NULL DEFAULT 0
