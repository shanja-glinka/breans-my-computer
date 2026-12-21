-- Work state schema, version 9 (IMPL-067 slice 10F-A, the status of the work and the observation of the ambient, K92, W11).
-- Only a table and columns are added, and a local migration is never undone: a build that predates this step refuses a
-- database at version 9, so the host copies the database file before it applies the step (migrate.go). Every new column has a
-- default that reads as "none", so a database written before this step loads the same states, and the journal payloads of
-- existing works encode as they did.

-- The last status of the work the cooperator published (K92): one row per work, replaced by the next publication. version
-- counts the publications from 1, basis_seq is the sequence of the event the text rests on, author_id the cooperator and at_ms
-- the time of the publication. A work without a cooperator, and a work that never published, has no row ("no description").
CREATE TABLE work_status (
    work_id   TEXT    NOT NULL PRIMARY KEY REFERENCES works (id),
    version   INTEGER NOT NULL,
    text      TEXT    NOT NULL,
    basis_seq INTEGER NOT NULL,
    author_id TEXT    NOT NULL,
    at_ms     INTEGER NOT NULL
) STRICT;

-- An observation item of the ambient (W11): the item the cooperator asked it to look at and the range of events the
-- observation covers, after observe_since_seq up to and including observe_up_to_seq (INV-12). Empty and zero for every other
-- item.
ALTER TABLE items ADD COLUMN observes_item      TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN observe_since_seq  INTEGER NOT NULL DEFAULT 0;
ALTER TABLE items ADD COLUMN observe_up_to_seq  INTEGER NOT NULL DEFAULT 0;

PRAGMA user_version = 9;
