-- Work state schema, version 40 (IMPL-072 A8, D-148 item 9; review finding P1 of 16 November: the audience may change between the answer of Core
-- and the delivery). The delivery of an exchange has two phases: the receiving work records it as pending, Core is asked again, and only that
-- answer delivers it (received) or closes it as refused with its words wiped. The table of the exchanges is built again with the state pending and
-- a text that may be empty (a closed one); the rows keep their values. A local migration is never undone: a build that predates this step refuses a
-- database at version 40, so the host copies the database file before it applies the step (migrate.go).

-- The exchanges a work sent (out = 1) or received (out = 0), in the order it recorded them (work.Exchange). A row is written once; its state moves
-- only forward (sent, or pending then received, delivered, shown, accepted, result_sent, result_accepted, or refused with its reason), item_id is
-- set once, when the request it holds became a task of the receiving work, and text and source_title are wiped once, when the audience closes a
-- pending exchange.
CREATE TABLE work_exchanges_v40 (
    work_id        TEXT    NOT NULL REFERENCES works (id),
    position       INTEGER NOT NULL,
    id             TEXT    NOT NULL CHECK (length(id) <= 64),
    out            INTEGER NOT NULL CHECK (out IN (0, 1)),
    peer_work_id   TEXT    NOT NULL CHECK (length(peer_work_id) <= 128),
    kind           TEXT    NOT NULL CHECK (kind IN ('note', 'request', 'result')),
    text           TEXT    NOT NULL CHECK (length(CAST(text AS BLOB)) <= 8192 AND (length(text) > 0 OR (out = 0 AND state = 'refused'))),
    source_item_id TEXT    NOT NULL DEFAULT '' CHECK (length(source_item_id) <= 128),
    author_id      TEXT    NOT NULL CHECK (length(author_id) <= 128),
    reply_to       TEXT    NOT NULL DEFAULT '' CHECK (length(reply_to) <= 64),
    state          TEXT    NOT NULL CHECK (state IN ('sent', 'delivered', 'refused', 'pending', 'received', 'shown', 'accepted', 'result_sent', 'result_accepted')),
    reason         TEXT    NOT NULL DEFAULT '' CHECK (length(CAST(reason AS BLOB)) <= 400),
    item_id        TEXT    NOT NULL DEFAULT '' CHECK (length(item_id) <= 128),
    at_ms          INTEGER NOT NULL,
    seq            INTEGER NOT NULL,
    source_title   TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (work_id, position),
    UNIQUE (work_id, id)
) STRICT;

INSERT INTO work_exchanges_v40 (work_id, position, id, out, peer_work_id, kind, text, source_item_id, author_id, reply_to, state, reason, item_id, at_ms, seq, source_title)
SELECT work_id, position, id, out, peer_work_id, kind, text, source_item_id, author_id, reply_to, state, reason, item_id, at_ms, seq, source_title FROM work_exchanges;

DROP TABLE work_exchanges;

ALTER TABLE work_exchanges_v40 RENAME TO work_exchanges;

PRAGMA user_version = 40;
