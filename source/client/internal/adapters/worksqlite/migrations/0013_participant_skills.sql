-- Work state schema, version 13 (IMPL-067 S1): durable participant skill calls and staged actions. The host may replay
-- a request after a process restart, so the call journal and attempt-scoped metadata live with the authoritative work
-- store. A session is kept per execution request and is removed only by a later retention policy.
CREATE TABLE participant_skill_sessions (
    work_id              TEXT NOT NULL REFERENCES works (id),
    execution_request_id TEXT NOT NULL,
    session              BLOB NOT NULL,
    PRIMARY KEY (work_id, execution_request_id)
) STRICT;

PRAGMA user_version = 13;
