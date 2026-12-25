CREATE TABLE agent_post_grants (
    work_id TEXT NOT NULL REFERENCES works (id) ON DELETE CASCADE,
    participant_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    config_revision TEXT NOT NULL,
    digest BLOB NOT NULL CHECK (length(digest) = 32),
    recipients TEXT NOT NULL,
    broadcast INTEGER NOT NULL CHECK (broadcast IN (0, 1)),
    wake_recipient_id TEXT NOT NULL,
    read_inbox INTEGER NOT NULL CHECK (read_inbox IN (0, 1)),
    inbox_after_seq INTEGER NOT NULL CHECK (inbox_after_seq >= 0),
    PRIMARY KEY (work_id, participant_id)
) WITHOUT ROWID;

CREATE INDEX peer_messages_inbox ON peer_messages (work_id, to_id, seq, id);

PRAGMA user_version = 48;
