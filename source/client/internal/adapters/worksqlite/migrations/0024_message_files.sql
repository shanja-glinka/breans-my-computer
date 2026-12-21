-- The files of the messages of a work (IMPL-071 П7, stage 4). Only a table is added, and a local migration is never undone: a build
-- that predates this step refuses a database at version 24, so the host copies the database file before it applies the step
-- (migrate.go). A work written before this step has no row here and loads the same state.

-- One row per file a message of a person carried: the facts Core announced with the message, and the state of the bytes on this
-- computer, which moves once from pending to delivered or failed (reason: a word of the closed list of the platform). The bytes are
-- not here: they are in the file store of the computer, under the id.
CREATE TABLE message_files (
    work_id      TEXT    NOT NULL REFERENCES works (id),
    id           TEXT    NOT NULL,
    position     INTEGER NOT NULL,
    message_id   TEXT    NOT NULL,
    name         TEXT    NOT NULL,
    content_type TEXT    NOT NULL,
    bytes        INTEGER NOT NULL,
    sha256       TEXT    NOT NULL,
    state        TEXT    NOT NULL CHECK (state IN ('pending', 'delivered', 'failed')),
    reason       TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (work_id, id)
) STRICT;

PRAGMA user_version = 24;
