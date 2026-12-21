-- Work state schema, version 34 (IMPL-072 A6, A7: the checks of a batch). Only tables and a column are added, and a local migration is never undone: a
-- build that predates this step refuses a database at version 34, so the host copies the database file before it applies the step
-- (migrate.go). A database written before this step loads the same states: no batch has a mark and no role a check of the batch.

-- The runs of the checks of a batch, one row for each run of a batch, numbered from 1 (no run replaces another, so the bound of the runs
-- in an hour outlives a restart), with the version of the tree the computer fixed for it (an empty digest for a run that could fix
-- none): the state, running until the run ends and then its outcome or stale, and the record as JSON in the form of
-- workstate.BatchCheck (the parts, the outcome of each check and the evidence the computer wrote). Never the whole output of a program.
CREATE TABLE batch_checks (
    work_id        TEXT    NOT NULL,
    batch_id       TEXT    NOT NULL CHECK (length(batch_id) <= 400),
    run            INTEGER NOT NULL CHECK (run >= 1),
    digest         TEXT    NOT NULL CHECK (length(digest) <= 64),
    state          TEXT    NOT NULL CHECK (state IN ('running', 'passed', 'failed', 'timed_out', 'not_run', 'refused', 'stale')),
    record         TEXT    NOT NULL,
    started_at_ms  INTEGER NOT NULL,
    done_at_ms     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (work_id, batch_id, run)
) STRICT;

-- The last word of the computer on the checks of each batch, as the state of the work keeps it (work.BatchMark): the gate of the acceptance
-- of a part and the line of the data layer read it.
CREATE TABLE work_batch_marks (
    work_id  TEXT    NOT NULL,
    batch_id TEXT    NOT NULL CHECK (length(batch_id) <= 400),
    position INTEGER NOT NULL,
    outcome  TEXT    NOT NULL CHECK (outcome IN ('running', 'passed', 'failed', 'timed_out', 'not_run', 'refused', 'stale')),
    digest   TEXT    NOT NULL CHECK (length(digest) <= 64),
    detail   TEXT    NOT NULL,
    seq      INTEGER NOT NULL,
    PRIMARY KEY (work_id, batch_id)
) STRICT;

-- The review item a result of a part of a batch with checks waits for until the checks pass or the owner refuses them
-- (work.Item.ReviewHeld); empty for every other item.
ALTER TABLE items ADD COLUMN review_held TEXT NOT NULL DEFAULT '' CHECK (length(review_held) <= 400);

-- Whether a role has a check of the batch among its tools (work.RoleSpec.BatchCheck).
ALTER TABLE work_roles ADD COLUMN batch_check INTEGER NOT NULL DEFAULT 0 CHECK (batch_check IN (0, 1));

PRAGMA user_version = 34;
