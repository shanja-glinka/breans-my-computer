ALTER TABLE agent_post_grants ADD COLUMN create_agents INTEGER NOT NULL DEFAULT 0 CHECK (create_agents >= 0);
ALTER TABLE agent_post_grants ADD COLUMN create_works INTEGER NOT NULL DEFAULT 0 CHECK (create_works >= 0);

CREATE TABLE local_agent_definitions (
    id TEXT NOT NULL PRIMARY KEY,
    source_work_id TEXT NOT NULL REFERENCES works (id),
    owner_id TEXT NOT NULL,
    creator_participant_id TEXT NOT NULL,
    creator_agent_id TEXT NOT NULL,
    name TEXT NOT NULL,
    instructions TEXT NOT NULL
) STRICT;

CREATE TABLE local_factory_receipts (
    source_work_id TEXT NOT NULL REFERENCES works (id),
    owner_id TEXT NOT NULL,
    participant_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    command_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('agent', 'work')),
    fingerprint TEXT NOT NULL,
    created_id TEXT NOT NULL,
    PRIMARY KEY (source_work_id, owner_id, participant_id, agent_id, command_id)
) WITHOUT ROWID;

CREATE INDEX local_factory_budget ON local_factory_receipts (source_work_id, owner_id, participant_id, kind);

PRAGMA user_version = 50;
