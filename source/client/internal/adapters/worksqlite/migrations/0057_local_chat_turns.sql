ALTER TABLE local_chat_grants ADD COLUMN execute_own_turns INTEGER NOT NULL DEFAULT 0 CHECK (execute_own_turns IN (0, 1));
ALTER TABLE local_chat_ready_turns RENAME TO local_chat_ready_turns_v56;

CREATE TABLE local_chat_ready_turns (
    id TEXT NOT NULL PRIMARY KEY,
    chat_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    request_seq INTEGER,
    revision INTEGER NOT NULL CHECK (revision > 0),
    kind TEXT NOT NULL CHECK (kind IN ('request', 'plan')),
    goal TEXT NOT NULL,
    reply_to_agent TEXT NOT NULL,
    created_at_ms INTEGER NOT NULL,
    state TEXT NOT NULL DEFAULT 'ready' CHECK (state IN ('ready', 'leased', 'completed', 'canceled')),
    lease_id TEXT NOT NULL DEFAULT '',
    lease_digest BLOB NOT NULL DEFAULT X'' CHECK (length(lease_digest) IN (0, 32)),
    lease_until_ms INTEGER NOT NULL DEFAULT 0,
    UNIQUE (chat_id, request_seq),
    FOREIGN KEY (chat_id, agent_id) REFERENCES local_chat_members (chat_id, agent_id),
    FOREIGN KEY (chat_id, request_seq, agent_id) REFERENCES local_chat_delivery (chat_id, seq, agent_id),
    CHECK ((kind = 'request' AND request_seq IS NOT NULL AND reply_to_agent <> '') OR (kind = 'plan' AND request_seq IS NULL))
) STRICT;
CREATE INDEX local_chat_ready_agent ON local_chat_ready_turns (chat_id, agent_id, created_at_ms, id) WHERE state IN ('ready', 'leased');

INSERT INTO local_chat_ready_turns (id, chat_id, agent_id, request_seq, revision, kind, goal, reply_to_agent, created_at_ms)
SELECT t.id, t.chat_id, t.agent_id, t.seq, h.revision, 'request', m.text, m.sender_id, 0
FROM local_chat_ready_turns_v56 t JOIN local_chat_messages m ON m.chat_id = t.chat_id AND m.seq = t.seq JOIN local_chats h ON h.id = t.chat_id;
DROP TABLE local_chat_ready_turns_v56;

CREATE TABLE local_chat_turn_receipts (
    chat_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    request_id TEXT NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('claim', 'complete')),
    grant_digest BLOB NOT NULL CHECK (length(grant_digest) = 32),
    fingerprint BLOB NOT NULL CHECK (length(fingerprint) = 32),
    turn_id TEXT NOT NULL REFERENCES local_chat_ready_turns (id),
    lease_id TEXT NOT NULL,
    lease_until_ms INTEGER NOT NULL,
    message_seq INTEGER NOT NULL,
    PRIMARY KEY (chat_id, agent_id, request_id),
    FOREIGN KEY (chat_id, agent_id) REFERENCES local_chat_members (chat_id, agent_id)
) WITHOUT ROWID;

PRAGMA user_version = 57;
