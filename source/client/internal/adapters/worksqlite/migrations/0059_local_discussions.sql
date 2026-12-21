CREATE TABLE local_discussions (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    title TEXT NOT NULL,
    r_limit INTEGER NOT NULL CHECK (r_limit BETWEEN 0 AND 4)
);

CREATE TABLE local_discussion_members (
    room TEXT NOT NULL REFERENCES local_discussions (id),
    id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('human', 'agent')),
    token_digest BLOB NOT NULL CHECK (length(token_digest) = 32),
    plan_until_ms INTEGER NOT NULL DEFAULT 0,
    revoked INTEGER NOT NULL DEFAULT 0 CHECK (revoked IN (0, 1)),
    PRIMARY KEY (room, id),
    UNIQUE (room, token_digest)
);

CREATE TABLE local_discussion_cycles (
    room TEXT NOT NULL REFERENCES local_discussions (id),
    id TEXT NOT NULL,
    trigger_seq INTEGER NOT NULL,
    round INTEGER NOT NULL CHECK (round >= 0),
    state TEXT NOT NULL CHECK (state IN ('round0', 'mutual', 'done', 'superseded')),
    PRIMARY KEY (room, id)
);
CREATE UNIQUE INDEX local_discussion_open_cycle ON local_discussion_cycles (room) WHERE state IN ('round0', 'mutual');

CREATE TABLE local_discussion_messages (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    room TEXT NOT NULL REFERENCES local_discussions (id),
    id TEXT NOT NULL,
    actor TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('human', 'agent')),
    text TEXT NOT NULL,
    recipient_id TEXT NOT NULL DEFAULT '',
    reply_meta TEXT CHECK (reply_meta IS NULL OR json_valid(reply_meta)),
    cycle_id TEXT,
    round INTEGER NOT NULL DEFAULT 0,
    UNIQUE (room, id),
    FOREIGN KEY (room, actor) REFERENCES local_discussion_members (room, id),
    FOREIGN KEY (room, cycle_id) REFERENCES local_discussion_cycles (room, id)
);
CREATE INDEX local_discussion_history ON local_discussion_messages (room, seq);

CREATE TABLE local_discussion_tasks (
    room TEXT NOT NULL,
    id TEXT NOT NULL,
    cycle_id TEXT NOT NULL,
    actor TEXT NOT NULL,
    round INTEGER NOT NULL,
    attempt INTEGER NOT NULL CHECK (attempt BETWEEN 1 AND 2),
    state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'accepted', 'abstained', 'invalid', 'failed', 'timeout', 'cancelled')),
    deadline_ms INTEGER NOT NULL,
    claim_id TEXT,
    lease_until_ms INTEGER,
    correction TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (room, id),
    UNIQUE (room, cycle_id, actor, round, attempt),
    UNIQUE (room, actor, claim_id),
    FOREIGN KEY (room, cycle_id) REFERENCES local_discussion_cycles (room, id),
    FOREIGN KEY (room, actor) REFERENCES local_discussion_members (room, id)
);
CREATE INDEX local_discussion_tasks_actor ON local_discussion_tasks (room, actor, state, deadline_ms);

CREATE TABLE local_discussion_positions (
    room TEXT NOT NULL,
    task_id TEXT NOT NULL,
    message_id TEXT,
    value TEXT NOT NULL CHECK (json_valid(value)),
    PRIMARY KEY (room, task_id),
    UNIQUE (room, message_id),
    FOREIGN KEY (room, task_id) REFERENCES local_discussion_tasks (room, id),
    FOREIGN KEY (room, message_id) REFERENCES local_discussion_messages (room, id)
);

CREATE TABLE local_discussion_plans (
    room TEXT NOT NULL,
    id TEXT NOT NULL,
    actor TEXT NOT NULL,
    instructions TEXT NOT NULL,
    due_ms INTEGER NOT NULL,
    expires_ms INTEGER NOT NULL CHECK (expires_ms > due_ms),
    state TEXT NOT NULL CHECK (state IN ('planned', 'leased', 'quiet', 'cancelled', 'expired')),
    claim_id TEXT,
    lease_until_ms INTEGER,
    PRIMARY KEY (room, id),
    UNIQUE (room, actor, claim_id),
    FOREIGN KEY (room, actor) REFERENCES local_discussion_members (room, id)
);
CREATE UNIQUE INDEX local_discussion_one_live_plan ON local_discussion_plans (room, actor) WHERE state IN ('planned', 'leased');

CREATE TABLE local_discussion_receipts (
    room TEXT NOT NULL,
    actor TEXT NOT NULL,
    command_id TEXT NOT NULL,
    digest BLOB NOT NULL CHECK (length(digest) = 32),
    body TEXT NOT NULL CHECK (json_valid(body)),
    PRIMARY KEY (room, actor, command_id),
    FOREIGN KEY (room, actor) REFERENCES local_discussion_members (room, id)
);

PRAGMA user_version=59;
