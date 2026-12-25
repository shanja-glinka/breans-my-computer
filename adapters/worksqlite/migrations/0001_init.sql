-- Work state schema, version 1 (IMPL-067 B2). The store is not released, so this single
-- step carries the whole schema. Every child table carries work_id, so a command writes
-- only the rows it changes. Texts that are written once (item goals, messages, question
-- texts, result texts and evidence) live in their own tables and are never rewritten.
-- The journal and the outbox only grow.

CREATE TABLE works (
    id                           TEXT    NOT NULL PRIMARY KEY,
    owner_id                     TEXT    NOT NULL,
    representative_id            TEXT    NOT NULL,
    config_revision              TEXT    NOT NULL,
    max_parallel_per_participant INTEGER NOT NULL,
    max_attempts                 INTEGER NOT NULL,
    next_seq                     INTEGER NOT NULL
) STRICT;

CREATE TABLE participants (
    work_id  TEXT    NOT NULL REFERENCES works (id),
    position INTEGER NOT NULL,
    id       TEXT    NOT NULL,
    agent_id TEXT    NOT NULL,
    PRIMARY KEY (work_id, position)
) STRICT;

-- Mutable item columns. The goal is in item_goals, because it is written once.
CREATE TABLE items (
    work_id           TEXT    NOT NULL REFERENCES works (id),
    id                TEXT    NOT NULL,
    position          INTEGER NOT NULL,
    author_id         TEXT    NOT NULL,
    lead_id           TEXT    NOT NULL,
    assignee_id       TEXT    NOT NULL,
    addressed_to      TEXT    NOT NULL,
    parent_id         TEXT    NOT NULL,
    source_message_id TEXT    NOT NULL,
    handover_to       TEXT    NOT NULL,
    state             TEXT    NOT NULL,
    wait_reason       TEXT    NOT NULL,
    failure_reason    TEXT    NOT NULL,
    revision          INTEGER NOT NULL,
    accepted_seq      INTEGER NOT NULL,
    generation        INTEGER NOT NULL,
    attempts_used     INTEGER NOT NULL,
    PRIMARY KEY (work_id, id)
) STRICT;

-- The goal of an item is written together with the item and never updated.
CREATE TABLE item_goals (
    work_id TEXT NOT NULL,
    item_id TEXT NOT NULL,
    goal    TEXT NOT NULL,
    PRIMARY KEY (work_id, item_id),
    FOREIGN KEY (work_id, item_id) REFERENCES items (work_id, id)
) STRICT;

CREATE TABLE item_dependencies (
    work_id    TEXT    NOT NULL,
    item_id    TEXT    NOT NULL,
    position   INTEGER NOT NULL,
    depends_on TEXT    NOT NULL,
    PRIMARY KEY (work_id, item_id, position),
    FOREIGN KEY (work_id, item_id) REFERENCES items (work_id, id)
) STRICT;

CREATE TABLE attempts (
    work_id              TEXT    NOT NULL,
    id                   TEXT    NOT NULL,
    position             INTEGER NOT NULL,
    item_id              TEXT    NOT NULL,
    generation           INTEGER NOT NULL,
    execution_request_id TEXT    NOT NULL UNIQUE,
    participant_id       TEXT    NOT NULL,
    outcome              TEXT    NOT NULL,
    PRIMARY KEY (work_id, id),
    UNIQUE (work_id, item_id, generation),
    FOREIGN KEY (work_id, item_id) REFERENCES items (work_id, id)
) STRICT;

-- A result is written once, with its attempt, and never changes afterwards.
CREATE TABLE results (
    work_id           TEXT NOT NULL,
    attempt_id        TEXT NOT NULL,
    item_id           TEXT NOT NULL,
    result_attempt_id TEXT NOT NULL,
    submitted_by      TEXT NOT NULL,
    text              TEXT NOT NULL,
    PRIMARY KEY (work_id, attempt_id),
    FOREIGN KEY (work_id, attempt_id) REFERENCES attempts (work_id, id)
) STRICT;

CREATE TABLE result_evidence (
    work_id    TEXT    NOT NULL,
    attempt_id TEXT    NOT NULL,
    position   INTEGER NOT NULL,
    value      TEXT    NOT NULL,
    PRIMARY KEY (work_id, attempt_id, position),
    FOREIGN KEY (work_id, attempt_id) REFERENCES results (work_id, attempt_id)
) STRICT;

-- A message is written once. Afterwards only its link to an item (item_id) and its
-- clarification flag (needs_clarification) may change.
CREATE TABLE messages (
    work_id              TEXT    NOT NULL REFERENCES works (id),
    id                   TEXT    NOT NULL,
    position             INTEGER NOT NULL,
    author_id            TEXT    NOT NULL,
    addressed_to         TEXT    NOT NULL,
    reply_to_question_id TEXT    NOT NULL,
    text                 TEXT    NOT NULL,
    item_id              TEXT    NOT NULL,
    seq                  INTEGER NOT NULL,
    needs_clarification  INTEGER NOT NULL CHECK (needs_clarification IN (0, 1)),
    PRIMARY KEY (work_id, id)
) STRICT;

-- A question's text is written once. Afterwards only its answer (answer_message_id) changes.
CREATE TABLE questions (
    work_id           TEXT    NOT NULL REFERENCES works (id),
    id                TEXT    NOT NULL,
    position          INTEGER NOT NULL,
    item_id           TEXT    NOT NULL,
    asked_by          TEXT    NOT NULL,
    text              TEXT    NOT NULL,
    answer_message_id TEXT    NOT NULL,
    PRIMARY KEY (work_id, id)
) STRICT;

CREATE TABLE events (
    work_id     TEXT    NOT NULL REFERENCES works (id),
    seq         INTEGER NOT NULL,
    kind        TEXT    NOT NULL,
    item_id     TEXT    NOT NULL,
    command_ref TEXT    NOT NULL,
    origin      TEXT    NOT NULL,
    PRIMARY KEY (work_id, seq)
) STRICT;

CREATE TABLE outbox (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    work_id              TEXT    NOT NULL REFERENCES works (id),
    kind                 TEXT    NOT NULL,
    execution_request_id TEXT    NOT NULL,
    item_id              TEXT    NOT NULL,
    generation           INTEGER NOT NULL,
    participant_id       TEXT    NOT NULL,
    delivered_at         TEXT
) STRICT;

CREATE INDEX outbox_undelivered ON outbox (id) WHERE delivered_at IS NULL;

CREATE TABLE receipts (
    work_id     TEXT    NOT NULL,
    command_id  TEXT    NOT NULL,
    fingerprint TEXT    NOT NULL,
    applied     INTEGER NOT NULL CHECK (applied IN (0, 1)),
    refusal     TEXT    NOT NULL,
    first_seq   INTEGER NOT NULL,
    last_seq    INTEGER NOT NULL,
    at          TEXT    NOT NULL,
    PRIMARY KEY (work_id, command_id)
) STRICT;

PRAGMA user_version = 1;
