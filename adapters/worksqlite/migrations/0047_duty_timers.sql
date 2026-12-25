-- Work state schema, version 47 (IMPL-081: one-shot local assistant timers). A timer belongs to a registered work and copies
-- that work's owner id inside the insertion transaction, so the pending limit is shared by the owner's competing works.
-- Dispatch is persisted before calling the duty use case; a restart retries the same event id and therefore the same receipt.

CREATE TABLE duty_timers (
    work_id      TEXT    NOT NULL REFERENCES works (id),
    owner_id     TEXT    NOT NULL,
    event_id     TEXT    NOT NULL,
    due_sec      INTEGER NOT NULL,
    due_nano     INTEGER NOT NULL CHECK (due_nano BETWEEN 0 AND 999999999),
    text         TEXT    NOT NULL CHECK (length(CAST(text AS BLOB)) BETWEEN 1 AND 8192),
    status       TEXT    NOT NULL CHECK (status IN ('pending', 'dispatching', 'delivered', 'cancelled', 'failed')),
    attempts     INTEGER NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 5),
    retry_sec    INTEGER NOT NULL DEFAULT 0,
    retry_nano   INTEGER NOT NULL DEFAULT 0 CHECK (retry_nano BETWEEN 0 AND 999999999),
    failure_code TEXT    NOT NULL DEFAULT '' CHECK (failure_code IN ('', 'attempts_exhausted', 'no_duty_slot', 'event_conflict', 'work_unavailable')),
    PRIMARY KEY (work_id, event_id),
    CHECK ((status = 'dispatching' AND attempts > 0) OR status <> 'dispatching'),
    CHECK ((status = 'failed' AND failure_code <> '') OR (status <> 'failed' AND failure_code = ''))
) STRICT;

CREATE INDEX duty_timers_pending_due ON duty_timers (due_sec, due_nano, work_id, event_id)
    WHERE status = 'pending';
CREATE INDEX duty_timers_dispatch_retry ON duty_timers (retry_sec, retry_nano, due_sec, work_id, event_id)
    WHERE status = 'dispatching';
CREATE INDEX duty_timers_active_owner ON duty_timers (owner_id)
    WHERE status IN ('pending', 'dispatching');

PRAGMA user_version = 47;
