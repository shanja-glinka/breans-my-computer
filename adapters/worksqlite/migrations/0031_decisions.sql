-- Work state schema, version 31 (IMPL-071, D-147: the journal of the decisions of a work). Only a table and a column are added, and a local migration
-- is never undone: a build that predates this step refuses a database at version 31, so the host copies the database file before it applies the step
-- (migrate.go). A work without a row reads as a work with an empty journal, and its journal of events encodes as before.

-- The entries of the journal the cooperator keeps (work.Decision), in the order they were written; position counts from 0 and id is d<N> over every
-- entry the work ever had. A removed entry stays with removed = 1 and the time of its removal: it is history, in no data layer and no note. An entry
-- is written once; only its removal changes it.
CREATE TABLE work_decisions (
    work_id           TEXT    NOT NULL REFERENCES works (id),
    position          INTEGER NOT NULL,
    id                TEXT    NOT NULL,
    text              TEXT    NOT NULL CHECK (length(CAST(text AS BLOB)) BETWEEN 1 AND 400),
    source_message_id TEXT    NOT NULL DEFAULT '' CHECK (length(source_message_id) <= 128),
    at_ms             INTEGER NOT NULL,
    inherited         INTEGER NOT NULL DEFAULT 0 CHECK (inherited IN (0, 1)),
    removed           INTEGER NOT NULL DEFAULT 0 CHECK (removed IN (0, 1)),
    removed_at_ms     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (work_id, position),
    UNIQUE (work_id, id)
) STRICT;

-- Whether Core announced that it reads the journal and knows the action schema coop3 (work_decisions_v1). Like works.resources it is only ever set, and a
-- work registered before this step loads as one whose Core announced nothing, until its next registration names the capability.
ALTER TABLE works ADD COLUMN decisions INTEGER NOT NULL DEFAULT 0 CHECK (decisions IN (0, 1));

PRAGMA user_version = 31;
