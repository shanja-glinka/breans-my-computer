-- Work state schema, version 18 (IMPL-070, D-126: the pipeline of the board of tasks). Only a column is added, and a local
-- migration is never undone: a build that predates this step refuses a database at version 18, so the host copies the database
-- file before it applies the step (migrate.go). The new column has a default that reads as "none", so a database written before
-- this step loads the same states, and the journal payloads of existing works encode as they did.

-- The sibling tasks a task posted to a role follows (work.Item.After): the ids of its child items, as a JSON array of strings in
-- the order the cooperator listed them. The core hands the task out once each of them has passed. The empty text is "none", and
-- the store never writes an empty array.
ALTER TABLE items ADD COLUMN after_items TEXT NOT NULL DEFAULT '';

PRAGMA user_version = 18;
