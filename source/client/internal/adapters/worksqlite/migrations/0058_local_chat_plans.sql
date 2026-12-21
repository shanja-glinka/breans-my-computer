ALTER TABLE local_chat_grants ADD COLUMN schedule_own INTEGER NOT NULL DEFAULT 0 CHECK (schedule_own IN (0, 1));
ALTER TABLE local_chat_ready_turns ADD COLUMN plan_grant_digest BLOB NOT NULL DEFAULT X'' CHECK (length(plan_grant_digest) IN (0, 32));

CREATE TABLE local_chat_plans (
    chat_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    id TEXT NOT NULL,
    owner_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision > 0),
    grant_digest BLOB NOT NULL CHECK (length(grant_digest) = 32),
    kind TEXT NOT NULL CHECK (kind IN ('once', 'repeat', 'event')),
    event_key TEXT NOT NULL,
    text TEXT NOT NULL,
    reply_to_agent TEXT NOT NULL,
    first_at_ms INTEGER NOT NULL,
    next_at_ms INTEGER NOT NULL,
    interval_minutes INTEGER NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('active', 'paused', 'stopped', 'done', 'revoked')),
    version INTEGER NOT NULL CHECK (version > 0),
    run_count INTEGER NOT NULL DEFAULT 0,
    last_turn_id TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (chat_id, agent_id, id),
    FOREIGN KEY (chat_id, agent_id) REFERENCES local_chat_members (chat_id, agent_id)
) WITHOUT ROWID;
CREATE INDEX local_chat_plans_due ON local_chat_plans (next_at_ms, chat_id, agent_id, id)
    WHERE status = 'active' AND next_at_ms > 0;
CREATE INDEX local_chat_plans_owner ON local_chat_plans (owner_id) WHERE status IN ('active', 'paused');

CREATE TABLE local_chat_plan_receipts (
    chat_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    command_id TEXT NOT NULL,
    grant_digest BLOB NOT NULL CHECK (length(grant_digest) = 32),
    fingerprint BLOB NOT NULL CHECK (length(fingerprint) = 32),
    result TEXT NOT NULL,
    PRIMARY KEY (chat_id, agent_id, command_id),
    FOREIGN KEY (chat_id, agent_id) REFERENCES local_chat_members (chat_id, agent_id)
) WITHOUT ROWID;

CREATE TABLE local_chat_plan_events (
    chat_id TEXT NOT NULL REFERENCES local_chats (id),
    event_id TEXT NOT NULL,
    event_key TEXT NOT NULL,
    PRIMARY KEY (chat_id, event_id)
) WITHOUT ROWID;

CREATE TRIGGER local_chat_plans_on_grant_delete AFTER DELETE ON local_chat_grants
BEGIN
    UPDATE local_chat_plans SET status = 'revoked', next_at_ms = 0, version = version + 1
    WHERE chat_id = old.chat_id AND agent_id = old.agent_id AND status IN ('active', 'paused');
    UPDATE local_chat_ready_turns SET state = 'canceled' WHERE chat_id = old.chat_id AND agent_id = old.agent_id
    AND kind = 'plan' AND state IN ('ready', 'leased');
END;

CREATE TRIGGER local_chat_plans_on_grant_change AFTER UPDATE ON local_chat_grants
WHEN new.schedule_own = 0 OR new.execute_own_turns = 0 OR old.digest <> new.digest OR old.owner_id <> new.owner_id OR old.revision <> new.revision
BEGIN
    UPDATE local_chat_plans SET status = 'revoked', next_at_ms = 0, version = version + 1
    WHERE chat_id = old.chat_id AND agent_id = old.agent_id AND status IN ('active', 'paused');
    UPDATE local_chat_ready_turns SET state = 'canceled' WHERE chat_id = old.chat_id AND agent_id = old.agent_id
    AND kind = 'plan' AND state IN ('ready', 'leased');
END;

CREATE TRIGGER local_chat_plans_on_roster_change AFTER UPDATE OF revision, owner_id ON local_chats
WHEN old.revision <> new.revision OR old.owner_id <> new.owner_id
BEGIN
    UPDATE local_chat_plans SET status = 'revoked', next_at_ms = 0, version = version + 1
    WHERE chat_id = old.id AND status IN ('active', 'paused');
    UPDATE local_chat_ready_turns SET state = 'canceled' WHERE chat_id = old.id AND state IN ('ready', 'leased');
END;

PRAGMA user_version = 58;
