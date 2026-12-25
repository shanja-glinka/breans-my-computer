-- Work state schema, version 76 (IMPL-122, D-224). Only a column and a table are added, and a local migration is never undone: a build that predates
-- this step refuses a database at version 76, so the host copies the database file before it applies the step (migrate.go).

-- What git answered last about the result of the copy (work.BoxResult, JSON); empty while the copy holds nothing for the owner.
ALTER TABLE work_resource ADD COLUMN result TEXT NOT NULL DEFAULT '';

-- The names of the participants as the assembly of the work brought them. They are for the words of the team alone: every action names an id. A work
-- registered before has none until its next registration.
CREATE TABLE work_participant_names (
    work_id        TEXT NOT NULL REFERENCES works (id),
    participant_id TEXT NOT NULL,
    name           TEXT NOT NULL,
    PRIMARY KEY (work_id, participant_id)
) STRICT;

PRAGMA user_version = 76;
