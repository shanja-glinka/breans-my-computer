-- Work state schema, version 75 (IMPL-119, D-221 item 6: a failed task is started again). Only columns are added, and a local migration is never
-- undone: a build that predates this step refuses a database at version 75, so the host copies the database file before it applies the step
-- (migrate.go). A row written before keeps the zero values: all its attempts are its first series, and the cooperator never started it again.

-- The generation the task had when it was last started again (work.Item.RetriedGeneration): attempts up to it belong to an earlier series.
ALTER TABLE items ADD COLUMN retried_generation INTEGER NOT NULL DEFAULT 0 CHECK (retried_generation >= 0);

-- The sequence of the event of that start (work.Item.RetriedSeq): a signal about an earlier event speaks of an earlier series.
ALTER TABLE items ADD COLUMN retried_seq INTEGER NOT NULL DEFAULT 0 CHECK (retried_seq >= 0);

-- The one retry of the cooperator (work.Item.CooperatorRetried).
ALTER TABLE items ADD COLUMN cooperator_retried INTEGER NOT NULL DEFAULT 0 CHECK (cooperator_retried IN (0, 1));

-- The oldest record a turn was shown when all of them are signals of the pressure of a session (work.Snapshot.PressureFrom); zero otherwise, and for
-- every turn started before.
ALTER TABLE attempt_snapshots ADD COLUMN pressure_from INTEGER NOT NULL DEFAULT 0 CHECK (pressure_from >= 0);

-- Core learns whether a failed task may start again only from the journal, and the events an earlier build wrote do not say it: the same transaction adds
-- the answer for the tasks that failed before (tellRetryableTasks).

PRAGMA user_version = 75;
