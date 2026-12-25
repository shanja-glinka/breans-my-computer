ALTER TABLE agent_post_grants ADD COLUMN schedule_own INTEGER NOT NULL DEFAULT 0 CHECK (schedule_own IN (0, 1));

CREATE TABLE local_agent_plans (
    work_id TEXT NOT NULL REFERENCES works (id),
    participant_id TEXT NOT NULL,
    id TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    grant_digest BLOB NOT NULL CHECK (length(grant_digest) = 32),
    kind TEXT NOT NULL CHECK (kind IN ('once', 'repeat', 'event')),
    event_key TEXT NOT NULL,
    text TEXT NOT NULL,
    first_at_ms INTEGER NOT NULL,
    next_at_ms INTEGER NOT NULL,
    interval_minutes INTEGER NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('active', 'paused', 'stopped', 'done', 'revoked')),
    version INTEGER NOT NULL,
    run_count INTEGER NOT NULL DEFAULT 0,
    last_run_ms INTEGER NOT NULL DEFAULT 0,
    last_item_id TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (work_id, participant_id, id)
) STRICT;

CREATE INDEX local_agent_plans_due ON local_agent_plans (next_at_ms, work_id, participant_id, id)
    WHERE status = 'active' AND next_at_ms > 0;
CREATE INDEX local_agent_plans_owner ON local_agent_plans (owner_id)
    WHERE status IN ('active', 'paused');
CREATE INDEX local_agent_plans_owner_open_task ON local_agent_plans (owner_id, work_id, last_item_id)
    WHERE last_item_id <> '' AND status IN ('done', 'stopped', 'revoked');

CREATE TABLE local_agent_plan_receipts (
    work_id TEXT NOT NULL REFERENCES works (id),
    participant_id TEXT NOT NULL,
    grant_digest BLOB NOT NULL,
    command_id TEXT NOT NULL,
    fingerprint BLOB NOT NULL,
    result TEXT NOT NULL,
    PRIMARY KEY (work_id, participant_id, grant_digest, command_id)
) STRICT;

CREATE TABLE local_agent_plan_events (
    work_id TEXT NOT NULL REFERENCES works (id),
    event_id TEXT NOT NULL,
    event_key TEXT NOT NULL,
    PRIMARY KEY (work_id, event_id)
) STRICT;

CREATE TRIGGER local_agent_plans_revoke_on_delete AFTER DELETE ON agent_post_grants
BEGIN
    UPDATE local_agent_plans SET status = 'revoked', next_at_ms = 0, version = version + 1
    WHERE work_id = old.work_id AND participant_id = old.participant_id AND status IN ('active', 'paused');
END;

CREATE TRIGGER local_agent_plans_revoke_on_grant_update AFTER UPDATE ON agent_post_grants
WHEN new.schedule_own = 0 OR old.digest <> new.digest OR old.owner_id <> new.owner_id
     OR old.agent_id <> new.agent_id OR old.config_revision <> new.config_revision
BEGIN
    UPDATE local_agent_plans SET status = 'revoked', next_at_ms = 0, version = version + 1
    WHERE work_id = old.work_id AND participant_id = old.participant_id AND status IN ('active', 'paused');
END;

CREATE TRIGGER local_agent_plans_revoke_on_work_update AFTER UPDATE OF config_revision, owner_id, stopped_seq ON works
WHEN old.config_revision <> new.config_revision OR old.owner_id <> new.owner_id OR (old.stopped_seq = 0 AND new.stopped_seq > 0)
BEGIN
    UPDATE local_agent_plans SET status = 'revoked', next_at_ms = 0, version = version + 1
    WHERE work_id = old.id AND status IN ('active', 'paused');
END;

PRAGMA user_version = 52;
