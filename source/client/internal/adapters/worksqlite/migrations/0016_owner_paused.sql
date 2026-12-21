-- Work state schema, version 16 (IMPL-069 item 2: the owner pauses and resumes the cooperator). Only a column is added, and a
-- local migration is never undone: a build that predates this step refuses a database at version 16, so the host copies the
-- database file before it applies the step (migrate.go). The column defaults to zero, which reads as "not paused by the
-- owner", so a database written before this step loads the same state, and the journal payloads of existing works encode as
-- they did (the field of the progress is omitted when false).

-- The pause the owner commanded (work.CoopProgress.OwnerPaused): no signal, message of a person or review lifts it.
ALTER TABLE work_progress ADD COLUMN owner_paused INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version = 16;
