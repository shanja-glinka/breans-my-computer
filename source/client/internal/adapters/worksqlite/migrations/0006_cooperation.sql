-- Work state schema, version 6 (IMPL-067 slice 10B, the cooperation of participants). Only columns and tables are added,
-- and a local migration is never undone: a build that predates this step refuses a database at version 6, so the
-- host copies the database file before it applies the step (migrate.go). Every new column has a default that reads as
-- "none", so a database written before this step loads the same states, and the journal payloads of existing works
-- encode as they did.
--
-- attempts.outcome has no CHECK (0001), so the new outcome "continued" needs no change to the column.

-- What the local core knows about its Core for this work (K117): 1 once the registration answer announced the
-- cooperation protocol. It is written by its own statement and never by the update of a configuration, so a new
-- revision of the work does not clear it. The limits are the bounds of the work for the inbox, the waits and the
-- continue actions; zero means the default of the domain.
ALTER TABLE works ADD COLUMN coop                 INTEGER NOT NULL DEFAULT 0 CHECK (coop IN (0, 1));
ALTER TABLE works ADD COLUMN inbox_turns_per_hour INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN reconsider_min_ms    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN reconsider_max_ms    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN continues_per_item   INTEGER NOT NULL DEFAULT 0;

-- kind is member (the default), cooperator or ambient; inbox_cursor is the sequence up to which the messages and
-- questions addressed to the participant are provided to it, a running position that changes on its own.
ALTER TABLE participants ADD COLUMN kind         TEXT    NOT NULL DEFAULT '';
ALTER TABLE participants ADD COLUMN inbox_cursor INTEGER NOT NULL DEFAULT 0;

-- kind is what the item is for (empty is a task); request_message_id names the request an obligation was accepted from;
-- continues counts the continue actions; condition and reconsider_at_ms are the reason and the time of reconsideration
-- of an item that waits with the reason condition.
ALTER TABLE items ADD COLUMN kind               TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN request_message_id TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN continues          INTEGER NOT NULL DEFAULT 0;
ALTER TABLE items ADD COLUMN condition          TEXT    NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN reconsider_at_ms   INTEGER NOT NULL DEFAULT 0;

-- addressed_to is the participant a question is for ('' is the person); to_person is 1 when the addressee named the
-- representative at the time of the question, which makes it a question for the person whoever represents later; seq is
-- the sequence of the event that recorded it.
ALTER TABLE questions ADD COLUMN addressed_to TEXT    NOT NULL DEFAULT '';
ALTER TABLE questions ADD COLUMN to_person    INTEGER NOT NULL DEFAULT 0 CHECK (to_person IN (0, 1));
ALTER TABLE questions ADD COLUMN seq          INTEGER NOT NULL DEFAULT 0;

ALTER TABLE attempts ADD COLUMN started_at_ms INTEGER NOT NULL DEFAULT 0;

-- The snapshot frozen with an attempt gains the version of its action schema and the inbox position it held.
ALTER TABLE attempt_snapshots ADD COLUMN schema_kind  TEXT    NOT NULL DEFAULT '';
ALTER TABLE attempt_snapshots ADD COLUMN inbox_up_to  INTEGER NOT NULL DEFAULT 0;

-- A message between participants is written once, as a message of a person is. Its text lives here.
CREATE TABLE peer_messages (
    work_id     TEXT    NOT NULL REFERENCES works (id),
    id          TEXT    NOT NULL,
    position    INTEGER NOT NULL,
    from_id     TEXT    NOT NULL,
    to_id       TEXT    NOT NULL,
    kind        TEXT    NOT NULL,
    text        TEXT    NOT NULL,
    item_id     TEXT    NOT NULL,
    reply_to    TEXT    NOT NULL,
    question_id TEXT    NOT NULL,
    seq         INTEGER NOT NULL,
    PRIMARY KEY (work_id, id)
) STRICT;

PRAGMA user_version = 6;
