-- Work state schema, version 44 (IMPL-072, P9 of 17 November; review of the stop of a work): the owner deleted the conversation of a work and
-- stopped the whole work (work.State.StopWork). The work keeps the sequence of the event that stopped it, so a stopped work stays stopped after
-- the next load: it takes no message, clarification or exchange, nothing starts and no signal is raised. Only a column is added, and a local
-- migration is never undone: a build that predates this step refuses a database at version 44, so the host copies the database file before it
-- applies the step (migrate.go). A row written before keeps 0: the work runs.

-- The sequence of the event work_stopped (work.State.StoppedSeq); 0 while the work runs.
ALTER TABLE works ADD COLUMN stopped_seq INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version = 44;
