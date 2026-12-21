-- Work state schema, version 8 (IMPL-067 slice 10E-0, the limits of the policy of the service participants, K89, K120).
-- Only columns are added, and a local migration is never undone: a build that predates this step refuses a database at
-- version 8, so the host copies the database file before it applies the step (migrate.go). Every new column has a default
-- that reads as "the default of the domain", so a database written before this step loads the same states, and the
-- journal payloads of existing works encode as they did.
--
-- The limits are the ones Core froze with the first registration of the work; the host records them once and repeats the
-- stored values on every later registration (register_assembly.go). The first four limits of the policy (the inbox turns,
-- the bounds of a reconsideration and the continues per assignment) have their columns since step 6. Zero is the default
-- of the domain.
--
-- Slice 10E-3 adds the signals of the work, the hold of the whole work, the progress of the cooperator, the reason of a
-- failed attempt and the time an internal question was asked at, behind the limits and before the version. They are
-- written by this step before it has left the branch; a database at version 8 of an earlier build of this step is not a
-- release and is not carried.
ALTER TABLE works ADD COLUMN provider_deferral_ms      INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN cooperator_turns_per_hour INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN no_progress_turns         INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN ambient_turns_per_hour    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN answer_window_ms          INTEGER NOT NULL DEFAULT 0;

-- The reason a current failure of the attempt reported (S1 compares the last two of an item), and the time of the command
-- that asked an internal question, from which it is overdue after the answer window (S4). Zero and empty read as "none".
ALTER TABLE attempts  ADD COLUMN failure_reason TEXT    NOT NULL DEFAULT '';
ALTER TABLE questions ADD COLUMN asked_at_ms    INTEGER NOT NULL DEFAULT 0;

-- A signal of the work is a fact the core derived from a transition (K88, K122). It is written once and never changes.
-- to_id is the participant it is delivered to, empty for a fact for the owner only; seq is the sequence of the event that
-- recorded it, and id derives from it ("sig:<seq>.<n>").
CREATE TABLE signals (
    work_id   TEXT    NOT NULL REFERENCES works (id),
    id        TEXT    NOT NULL,
    position  INTEGER NOT NULL,
    kind      TEXT    NOT NULL,
    item_id   TEXT    NOT NULL,
    basis_seq INTEGER NOT NULL,
    to_id     TEXT    NOT NULL,
    detail    TEXT    NOT NULL,
    seq       INTEGER NOT NULL,
    PRIMARY KEY (work_id, id)
) STRICT;

-- The hold of the whole work (K125): while a row exists no attempt starts. At most one row per work; it is deleted when the
-- hold ends.
CREATE TABLE work_hold (
    work_id  TEXT    NOT NULL PRIMARY KEY REFERENCES works (id),
    reason   TEXT    NOT NULL,
    until_ms INTEGER NOT NULL,
    seq      INTEGER NOT NULL
) STRICT;

-- The progress of the cooperator on its coordination item (K123): the idle turns in a row, whether the start of the item is
-- paused, the kinds of signals seen since the last turn that moved the work on (comma-separated) and the attempt counted
-- last. At most one row per work.
CREATE TABLE work_progress (
    work_id      TEXT    NOT NULL PRIMARY KEY REFERENCES works (id),
    idle         INTEGER NOT NULL,
    paused       INTEGER NOT NULL CHECK (paused IN (0, 1)),
    kinds        TEXT    NOT NULL,
    last_attempt TEXT    NOT NULL
) STRICT;

PRAGMA user_version = 8;
