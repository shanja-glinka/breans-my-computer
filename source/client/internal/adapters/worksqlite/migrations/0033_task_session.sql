-- Work state schema, version 33 (IMPL-072, D-148: the session of a task). Only columns are added, and a local migration is never undone: a build
-- that predates this step refuses a database at version 33, so the host copies the database file before it applies the step (migrate.go). An attempt
-- frozen before keeps empty values and reads as one without a session.

-- The session of the task the attempt runs in (work.Snapshot.SessionKey), the accepted turn it may go on after (ResumeAfter) and the delta of the
-- Work data a resumed turn reads (SessionDelta), frozen with the attempt like the rest of its snapshot. The delta is at most the data layer.
ALTER TABLE attempt_snapshots ADD COLUMN session_key TEXT NOT NULL DEFAULT '' CHECK (length(session_key) <= 160);
ALTER TABLE attempt_snapshots ADD COLUMN resume_after TEXT NOT NULL DEFAULT '' CHECK (length(resume_after) <= 160);
ALTER TABLE attempt_snapshots ADD COLUMN session_delta TEXT NOT NULL DEFAULT '';

-- How the turn of the attempt began as the computer reported it: '', 'resumed' or 'reconstructed'.
ALTER TABLE attempts ADD COLUMN continuation TEXT NOT NULL DEFAULT '' CHECK (continuation IN ('', 'resumed', 'reconstructed'));

-- Whether Core announced the session of a task (work_task_session_v1). Like works.handoff it is only ever set.
ALTER TABLE works ADD COLUMN task_session INTEGER NOT NULL DEFAULT 0 CHECK (task_session IN (0, 1));

PRAGMA user_version = 33;
