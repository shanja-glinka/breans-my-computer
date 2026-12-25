-- Work state schema, version 35 (IMPL-072 A8, D-148: the exchange between works of one owner on one computer). Only a table is added, and a local
-- migration is never undone: a build that predates this step refuses a database at version 35, so the host copies the database file before it applies
-- the step (migrate.go). A work without rows reads as a work that exchanged nothing.

-- The exchanges a work sent (out = 1) or received (out = 0), in the order it recorded them (work.Exchange). A row is written once; only the state and
-- the reason of an exchange this work sent change, when its delivery is settled.
CREATE TABLE work_exchanges (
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
    state          TEXT    NOT NULL CHECK (state IN ('sent', 'delivered', 'refused', 'received')),
    reason         TEXT    NOT NULL DEFAULT '' CHECK (length(reason) <= 64),
    at_ms          INTEGER NOT NULL,
    seq            INTEGER NOT NULL,
    PRIMARY KEY (work_id, position),
    UNIQUE (work_id, id)
) STRICT;

-- Whether Core announced that the audience of the work allows the exchange (work_exchange_v1). Like works.handoff it is only ever set; no Core announces
-- it until the owner decides which audiences may share (D-148 item 9).
ALTER TABLE works ADD COLUMN exchange INTEGER NOT NULL DEFAULT 0 CHECK (exchange IN (0, 1));

PRAGMA user_version = 35;
