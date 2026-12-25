-- Work state schema, version 7 (IMPL-067 slice 10C, the standing conditions of a work). Only a table and columns are
-- added, and a local migration is never undone: a build that predates this step refuses a database at version 7, so the
-- host copies the database file before it applies the step (migrate.go). Every new column has a default that reads as
-- "none", so a database written before this step loads the same states, and the journal payloads of existing works
-- encode as they did.

-- A condition is a message of a person, kept by its id in messages, with the interpretation of the one who recorded it. It
-- is bound to a root assignment and written once, as a message between participants is. The original text lives in
-- messages and is not copied here. request_id is the execution request of the attempt whose turn recorded it, empty for the
-- owner's.
CREATE TABLE conditions (
    work_id        TEXT    NOT NULL REFERENCES works (id),
    id             TEXT    NOT NULL,
    position       INTEGER NOT NULL,
    root_item_id   TEXT    NOT NULL,
    message_id     TEXT    NOT NULL,
    interpretation TEXT    NOT NULL,
    author_id      TEXT    NOT NULL,
    seq            INTEGER NOT NULL,
    request_id     TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (work_id, id)
) STRICT;

-- The newest condition of the root that the data layer of an attempt showed, frozen with the snapshot of the attempt.
ALTER TABLE attempt_snapshots ADD COLUMN conditions_up_to INTEGER NOT NULL DEFAULT 0;

-- 1 for an attempt whose result was submitted after a condition of its root that the attempt did not see (stale_conditions).
ALTER TABLE attempts ADD COLUMN stale_conditions INTEGER NOT NULL DEFAULT 0 CHECK (stale_conditions IN (0, 1));

PRAGMA user_version = 7;
