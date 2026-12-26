-- The occurrences of the facts the Assistant speaks from (ADR 0159 decision 3): one JSON document per
-- membership, so that a state that went away and came back is told apart from one that stayed.
-- rev is a compare-and-set counter: a collection that read older facts must not write over a newer one.
CREATE TABLE IF NOT EXISTS assistant_fact_ledger(
  membership_id TEXT PRIMARY KEY,
  rev           INTEGER NOT NULL,
  body          TEXT NOT NULL
);
