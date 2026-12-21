-- Work state schema, version 28 (IMPL-071 step З7, the note of a work). Only tables are added, and a local migration is never undone: a build that
-- predates this step refuses a database at version 28, so the host copies the database file before it applies the step (migrate.go).

-- The note of an earlier work a work continues, attached once at its creation (event continuation_attached). The text is the whole note
-- (at most 64 KiB), kept apart from the rest of the state; note_digest is its sha256 and the version of the pages a reader reads.
CREATE TABLE work_continuations (
    work_id        TEXT    NOT NULL PRIMARY KEY REFERENCES works (id),
    source_work_id TEXT    NOT NULL CHECK (length(source_work_id) = 36),
    source_title   TEXT    NOT NULL CHECK (length(source_title) BETWEEN 1 AND 120),
    note_digest    TEXT    NOT NULL CHECK (length(note_digest) = 64),
    branch_ref     TEXT    NOT NULL DEFAULT '' CHECK (length(branch_ref) <= 200),
    base_commit    TEXT    NOT NULL DEFAULT '' CHECK (length(base_commit) <= 64),
    attached_at_ms INTEGER NOT NULL,
    text           TEXT    NOT NULL CHECK (length(CAST(text AS BLOB)) <= 65536)
) STRICT;

-- What became of the writing of the note of a work: the sequence of the journal the last good note rested on, when it was written, and the
-- last failure with its time (empty when the last writing succeeded). The note itself lies in the folder of the project, outside git.
CREATE TABLE work_note_status (
    work_id        TEXT    NOT NULL PRIMARY KEY REFERENCES works (id),
    written_seq    INTEGER NOT NULL DEFAULT 0,
    written_at_ms  INTEGER NOT NULL DEFAULT 0,
    error          TEXT    NOT NULL DEFAULT '' CHECK (length(error) <= 200),
    error_at_ms    INTEGER NOT NULL DEFAULT 0
) STRICT;

PRAGMA user_version = 28;
