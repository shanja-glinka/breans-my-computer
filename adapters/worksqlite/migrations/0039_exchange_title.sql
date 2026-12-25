-- Work state schema, version 39 (IMPL-072 A8; review finding P3 of 16 November: a task of another work is shown by its id). Only a column is added,
-- and a local migration is never undone: a build that predates this step refuses a database at version 39, so the host copies the database file
-- before it applies the step (migrate.go). A row written before keeps '': the task of the other work is shown by its id, as before.

-- The first line of the goal of the source task of an exchange, as the sending work had it when it sent the exchange; the receiving work keeps
-- the copy it received. Written once with the exchange.
ALTER TABLE work_exchanges ADD COLUMN source_title TEXT NOT NULL DEFAULT '';

PRAGMA user_version = 39;
