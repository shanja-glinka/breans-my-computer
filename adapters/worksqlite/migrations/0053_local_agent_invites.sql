ALTER TABLE agent_post_grants ADD COLUMN invite_agents INTEGER NOT NULL DEFAULT 0 CHECK (invite_agents >= 0);

ALTER TABLE local_factory_receipts RENAME TO local_factory_receipts_before_invites;
DROP INDEX local_factory_budget;

CREATE TABLE local_factory_receipts (
    source_work_id TEXT NOT NULL REFERENCES works (id),
    owner_id TEXT NOT NULL,
    participant_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    command_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('agent', 'work', 'invite')),
    fingerprint TEXT NOT NULL,
    created_id TEXT NOT NULL,
    target_revision TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (source_work_id, owner_id, participant_id, agent_id, command_id)
) WITHOUT ROWID;

INSERT INTO local_factory_receipts (source_work_id, owner_id, participant_id, agent_id, command_id, kind, fingerprint, created_id)
SELECT source_work_id, owner_id, participant_id, agent_id, command_id, kind, fingerprint, created_id
FROM local_factory_receipts_before_invites;

DROP TABLE local_factory_receipts_before_invites;
CREATE INDEX local_factory_budget ON local_factory_receipts (source_work_id, owner_id, participant_id, kind);

PRAGMA user_version = 53;
