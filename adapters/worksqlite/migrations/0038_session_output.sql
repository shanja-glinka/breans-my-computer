-- Work state schema, version 38 (IMPL-072 A2; owner's finding P2 of 16 November: the measured context of a turn lacks its answer). Only a column is
-- added, and a local migration is never undone: a build that predates this step refuses a database at version 38, so the host copies the database
-- file before it applies the step (migrate.go). A row written before keeps 0: no reported output, and the core estimates the answer from its bytes.

-- The output tokens of the turn as its CLI reported them together with context_tokens; 0 when it reported none.
ALTER TABLE attempts ADD COLUMN output_tokens INTEGER NOT NULL DEFAULT 0 CHECK (output_tokens >= 0);

PRAGMA user_version = 38;
