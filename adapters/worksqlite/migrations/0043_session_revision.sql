-- Work state schema, version 43 (IMPL-072, D-148; review of 17 November): a change of only the memory of a task (the budget of the session of a
-- task, its warning and the settings of single participants) makes a new configuration revision, and the sessions of tasks must go on under it.
-- The work keeps the revision its sessions go on under and every snapshot freezes it, so the next turn of a task goes on in its session when only
-- the memory changed. Only columns are added, and a local migration is never undone: a build that predates this step refuses a database at
-- version 43, so the host copies the database file before it applies the step (migrate.go). A row written before keeps '': the sessions go on
-- under the configuration revision itself, as before.

-- The revision of the configuration the sessions of tasks go on under (work.Work.SessionRevision); '' while it is config_revision itself.
ALTER TABLE works ADD COLUMN session_revision TEXT NOT NULL DEFAULT '';
-- The same, frozen with the attempt (work.Snapshot.SessionRevision); '' while it was the config_revision of the snapshot.
ALTER TABLE attempt_snapshots ADD COLUMN session_revision TEXT NOT NULL DEFAULT '';

PRAGMA user_version = 43;
