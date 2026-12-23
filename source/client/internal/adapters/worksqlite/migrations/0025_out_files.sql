-- The files an agent attached to its results and questions (IMPL-071 P7, stage 5). Only a table is added, and a local migration is never
-- undone: a build that predates this step refuses a database at version 25, so the host copies the database file before it applies the
-- step (migrate.go). A work written before this step has no row here and loads the same state.

-- One row per file: the text it is attached to (kind result with the id of the attempt, or question with the id of the question), its
-- place among the files of the text, the facts the computer measured on its own copy, the root file it was attached from by id (empty
-- for a file with its own bytes) and where the transfer to Core stands. The state moves once, from announced to stored or failed
-- (reason: a word of the closed list of the platform). The bytes are not here: they are in the file store of the computer, under the id.
CREATE TABLE out_files (
    work_id      TEXT    NOT NULL REFERENCES works (id),
    id           TEXT    NOT NULL,
    position     INTEGER NOT NULL,
    text_kind    TEXT    NOT NULL CHECK (text_kind IN ('result', 'question')),
    text_id      TEXT    NOT NULL,
    ordinal      INTEGER NOT NULL,
    name         TEXT    NOT NULL,
    content_type TEXT    NOT NULL,
    bytes        INTEGER NOT NULL,
    sha256       TEXT    NOT NULL,
    source_id    TEXT    NOT NULL DEFAULT '',
    state        TEXT    NOT NULL CHECK (state IN ('announced', 'stored', 'failed')),
    reason       TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (work_id, id)
) STRICT;

PRAGMA user_version = 25;
