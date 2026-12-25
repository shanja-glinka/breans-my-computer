-- Work state schema, version 10 (IMPL-067 F-010, the tail of F-005: the cooperator's progress keeps what moved the work).
-- Only a column is added, and a local migration is never undone: a build that predates this step refuses a database at
-- version 10, so the host copies the database file before it applies the step (migrate.go). The column defaults to zero,
-- which reads as "no turn has moved the work on yet", so a database written before this step loads the same progress and the
-- journal payloads of existing works encode as they did (the payload of the progress does not carry it).

-- The sequence of the newest event by which a turn of the cooperator moved the work on (work.CoopProgress.MovedSeq); the
-- request for an observation of an item that was already asked about is refused until something newer than this came.
ALTER TABLE work_progress ADD COLUMN moved_seq INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version = 10;
