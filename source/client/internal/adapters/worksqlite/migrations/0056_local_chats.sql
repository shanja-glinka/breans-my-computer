ALTER TABLE agent_post_grants ADD COLUMN create_chats INTEGER NOT NULL DEFAULT 0 CHECK (create_chats >= 0);

CREATE TABLE local_chats (
    id TEXT NOT NULL PRIMARY KEY,
    owner_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('direct', 'group')),
    revision INTEGER NOT NULL CHECK (revision > 0),
    next_seq INTEGER NOT NULL CHECK (next_seq > 0),
    created_at_ms INTEGER NOT NULL
) STRICT;
CREATE INDEX local_chats_created_at ON local_chats (created_at_ms);

CREATE TABLE local_chat_members (
    chat_id TEXT NOT NULL REFERENCES local_chats (id),
    agent_id TEXT NOT NULL REFERENCES local_agent_definitions (id),
    PRIMARY KEY (chat_id, agent_id)
) WITHOUT ROWID;

CREATE TABLE local_chat_creations (
    source_work_id TEXT NOT NULL REFERENCES works (id),
    owner_id TEXT NOT NULL,
    creator_participant_id TEXT NOT NULL,
    creator_agent_id TEXT NOT NULL,
    command_id TEXT NOT NULL,
    fingerprint BLOB NOT NULL CHECK (length(fingerprint) = 32),
    chat_id TEXT NOT NULL REFERENCES local_chats (id),
    PRIMARY KEY (source_work_id, owner_id, creator_participant_id, creator_agent_id, command_id)
) WITHOUT ROWID;
CREATE INDEX local_chat_factory_budget ON local_chat_creations (source_work_id, owner_id, creator_participant_id);

CREATE TABLE local_chat_grants (
    chat_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision > 0),
    digest BLOB NOT NULL CHECK (length(digest) = 32),
    recipients TEXT NOT NULL,
    broadcast INTEGER NOT NULL CHECK (broadcast IN (0, 1)),
    read_history INTEGER NOT NULL CHECK (read_history IN (0, 1)),
    request_recipient TEXT NOT NULL,
    after_seq INTEGER NOT NULL CHECK (after_seq >= 0),
    PRIMARY KEY (chat_id, agent_id),
    FOREIGN KEY (chat_id, agent_id) REFERENCES local_chat_members (chat_id, agent_id)
) WITHOUT ROWID;

CREATE TABLE local_chat_messages (
    chat_id TEXT NOT NULL,
    seq INTEGER NOT NULL CHECK (seq > 0),
    sender_id TEXT NOT NULL,
    command_id TEXT NOT NULL,
    fingerprint BLOB NOT NULL CHECK (length(fingerprint) = 32),
    text TEXT NOT NULL,
    broadcast INTEGER NOT NULL CHECK (broadcast IN (0, 1)),
    request INTEGER NOT NULL CHECK (request IN (0, 1)),
    turn_id TEXT NOT NULL,
    PRIMARY KEY (chat_id, seq),
    UNIQUE (chat_id, sender_id, command_id),
    FOREIGN KEY (chat_id, sender_id) REFERENCES local_chat_members (chat_id, agent_id)
) WITHOUT ROWID;

CREATE TABLE local_chat_delivery (
    chat_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    agent_id TEXT NOT NULL,
    PRIMARY KEY (chat_id, seq, agent_id),
    FOREIGN KEY (chat_id, seq) REFERENCES local_chat_messages (chat_id, seq),
    FOREIGN KEY (chat_id, agent_id) REFERENCES local_chat_members (chat_id, agent_id)
) WITHOUT ROWID;
CREATE INDEX local_chat_inbox ON local_chat_delivery (chat_id, agent_id, seq);

CREATE TABLE local_chat_ready_turns (
    chat_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    agent_id TEXT NOT NULL,
    id TEXT NOT NULL UNIQUE,
    PRIMARY KEY (chat_id, seq),
    FOREIGN KEY (chat_id, seq, agent_id) REFERENCES local_chat_delivery (chat_id, seq, agent_id)
) WITHOUT ROWID;

PRAGMA user_version = 56;
