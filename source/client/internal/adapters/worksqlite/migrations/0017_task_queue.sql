-- Work state schema, version 17 (IMPL-070, D-126: the board of tasks of the cooperator). Only columns are added, and a local
-- migration is never undone: a build that predates this step refuses a database at version 17, so the host copies the
-- database file before it applies the step (migrate.go). Every new column has a default that reads as "none" or as "the default
-- of the domain", so a database written before this step loads the same states, and the journal payloads of existing works
-- encode as they did.

-- A task the cooperator posted to a role waits in the queue of that role (work.Item.QueueRole) from the time the core began to
-- count its wait for a holder (work.Item.QueuedAtMs). Both are empty and zero for every other item, and the core clears them
-- when the item gets an executor or is stopped.
ALTER TABLE items ADD COLUMN queue_role   TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN queued_at_ms INTEGER NOT NULL DEFAULT 0;

-- How long a task posted to a role may wait for a free holder before the cooperator is told (work.Limits.ClaimWaitMs). Zero is
-- the default of the domain (work.DefaultClaimWaitMs). Like the other limits of the policy it is recorded once and repeated.
ALTER TABLE works ADD COLUMN claim_wait_ms INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version = 17;
