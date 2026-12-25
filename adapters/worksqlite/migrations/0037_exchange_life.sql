-- Work state schema, version 37 (IMPL-072 A8 step 4, D-148: the life of an exchange between works). The table of the exchanges is built again
-- with the states of the life of an exchange, the task a request became and a reason long enough for the words of a refusal; the rows keep their
-- values. A local migration is never undone: a build that predates this step refuses a database at version 37, so the host copies the database file
-- before it applies the step (migrate.go).

-- The exchanges a work sent (out = 1) or received (out = 0), in the order it recorded them (work.Exchange). A row is written once; its state moves
-- only forward (sent or received, delivered, shown, accepted, result_sent, result_accepted, or refused with its reason), and item_id is set once,
-- when the request it holds became a task of the receiving work.
CREATE TABLE work_exchanges_v37 (
    work_id        TEXT    NOT NULL REFERENCES works (id),
    position       INTEGER NOT NULL,
    id             TEXT    NOT NULL CHECK (length(id) <= 64),
    out            INTEGER NOT NULL CHECK (out IN (0, 1)),
    peer_work_id   TEXT    NOT NULL CHECK (length(peer_work_id) <= 128),
    kind           TEXT    NOT NULL CHECK (kind IN ('note', 'request', 'result')),
    text           TEXT    NOT NULL CHECK (length(CAST(text AS BLOB)) BETWEEN 1 AND 8192),
    source_item_id TEXT    NOT NULL DEFAULT '' CHECK (length(source_item_id) <= 128),
    author_id      TEXT    NOT NULL CHECK (length(author_id) <= 128),
    reply_to       TEXT    NOT NULL DEFAULT '' CHECK (length(reply_to) <= 64),
    state          TEXT    NOT NULL CHECK (state IN ('sent', 'delivered', 'refused', 'received', 'shown', 'accepted', 'result_sent', 'result_accepted')),
    reason         TEXT    NOT NULL DEFAULT '' CHECK (length(CAST(reason AS BLOB)) <= 400),
    item_id        TEXT    NOT NULL DEFAULT '' CHECK (length(item_id) <= 128),
    at_ms          INTEGER NOT NULL,
    seq            INTEGER NOT NULL,
    PRIMARY KEY (work_id, position),
    UNIQUE (work_id, id)
) STRICT;

INSERT INTO work_exchanges_v37 (work_id, position, id, out, peer_work_id, kind, text, source_item_id, author_id, reply_to, state, reason, at_ms, seq)
SELECT work_id, position, id, out, peer_work_id, kind, text, source_item_id, author_id, reply_to, state, reason, at_ms, seq FROM work_exchanges;

DROP TABLE work_exchanges;

ALTER TABLE work_exchanges_v37 RENAME TO work_exchanges;

PRAGMA user_version = 37;
