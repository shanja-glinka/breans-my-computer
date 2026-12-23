CREATE TABLE assistant_work (
    work_id TEXT PRIMARY KEY REFERENCES works(id) ON DELETE CASCADE,
    scope BLOB NOT NULL,
    route_epoch INTEGER NOT NULL CHECK (route_epoch > 0),
    work_seq INTEGER NOT NULL DEFAULT 0 CHECK (work_seq >= 0),
    stop_epoch INTEGER NOT NULL DEFAULT 0 CHECK (stop_epoch >= 0)
);

CREATE TABLE assistant_routes (
    work_id TEXT NOT NULL REFERENCES assistant_work(work_id) ON DELETE CASCADE,
    route_epoch INTEGER NOT NULL,
    lane TEXT NOT NULL CHECK (lane IN ('b', 'l')),
    first_counter INTEGER NOT NULL CHECK (first_counter > 0),
    grant_body BLOB NOT NULL,
    PRIMARY KEY (work_id, route_epoch, lane, first_counter)
);

CREATE TABLE assistant_inputs (
    work_id TEXT NOT NULL REFERENCES assistant_work(work_id) ON DELETE CASCADE,
    work_seq INTEGER NOT NULL CHECK (work_seq > 0),
    input_id TEXT NOT NULL,
    command_id TEXT,
    body BLOB NOT NULL,
    command_digest TEXT NOT NULL,
    PRIMARY KEY (work_id, work_seq),
    UNIQUE (work_id, input_id),
    UNIQUE (work_id, command_id)
);

CREATE TABLE assistant_attempts (
    execution_id TEXT PRIMARY KEY,
    work_id TEXT NOT NULL REFERENCES assistant_work(work_id) ON DELETE CASCADE,
    item_id TEXT NOT NULL,
    lease_id TEXT NOT NULL,
    request BLOB NOT NULL,
    host_state BLOB,
    native_turn_id TEXT NOT NULL DEFAULT '',
    input_set BLOB NOT NULL,
    input_revision INTEGER NOT NULL CHECK (input_revision > 0),
    start_pending INTEGER NOT NULL DEFAULT 1 CHECK (start_pending IN (0, 1)),
    terminal BLOB,
    process_closed INTEGER NOT NULL DEFAULT 0 CHECK (process_closed IN (0, 1)),
    final_key BLOB,
    final_digest TEXT,
    final_request_digest TEXT,
    CHECK ((final_key IS NULL) = (final_request_digest IS NULL)),
    CHECK ((final_key IS NULL) = (final_digest IS NULL))
);
CREATE INDEX assistant_attempts_work ON assistant_attempts(work_id, item_id);
CREATE INDEX assistant_attempts_lease ON assistant_attempts(lease_id);

CREATE TABLE assistant_steers (
    work_id TEXT NOT NULL REFERENCES assistant_work(work_id) ON DELETE CASCADE,
    execution_id TEXT NOT NULL REFERENCES assistant_attempts(execution_id) ON DELETE CASCADE,
    input_id TEXT NOT NULL,
    work_seq INTEGER NOT NULL,
    intent BLOB NOT NULL,
    input BLOB NOT NULL,
    command_digest TEXT NOT NULL,
    receipt BLOB,
    disposition TEXT NOT NULL DEFAULT 'pending'
        CHECK (disposition IN ('pending', 'steered', 'continued', 'next_turn')),
    PRIMARY KEY (work_id, input_id),
    UNIQUE (work_id, work_seq)
);
CREATE UNIQUE INDEX assistant_steers_pending ON assistant_steers(execution_id) WHERE disposition = 'pending';

CREATE TABLE assistant_publications (
    work_id TEXT NOT NULL REFERENCES assistant_work(work_id) ON DELETE CASCADE,
    candidate_seq INTEGER CHECK (candidate_seq > 0),
    text_id TEXT NOT NULL,
    execution_id TEXT NOT NULL REFERENCES assistant_attempts(execution_id) ON DELETE CASCADE,
    candidate BLOB NOT NULL,
    outcome TEXT NOT NULL DEFAULT 'delivery_pending'
        CHECK (outcome IN ('delivery_pending', 'published', 'delivery_failed', 'delivery_suppressed')),
    receipt BLOB,
    PRIMARY KEY (work_id, text_id),
    UNIQUE (work_id, candidate_seq)
);

CREATE TABLE assistant_fences (
    work_id TEXT NOT NULL REFERENCES assistant_work(work_id) ON DELETE CASCADE,
    execution_id TEXT NOT NULL DEFAULT '',
    operation_id TEXT NOT NULL,
    epoch INTEGER NOT NULL CHECK (epoch > 0),
    host_fence BLOB,
    publication_fence BLOB,
    host_ack BLOB,
    publication_ack BLOB,
    PRIMARY KEY (work_id, execution_id, epoch),
    UNIQUE (work_id, operation_id)
);

CREATE TABLE assistant_assignments (
    work_id TEXT NOT NULL REFERENCES assistant_work(work_id) ON DELETE CASCADE,
    source_input_id TEXT NOT NULL,
    ordinal INTEGER NOT NULL CHECK (ordinal BETWEEN 1 AND 64),
    item_id TEXT NOT NULL,
    offer BLOB NOT NULL,
    assignment_id TEXT,
    ack BLOB,
    ack_outcome TEXT,
    PRIMARY KEY (work_id, source_input_id, ordinal),
    UNIQUE (work_id, item_id),
    UNIQUE (assignment_id)
);

CREATE TABLE assistant_wakes (
    work_id TEXT NOT NULL REFERENCES assistant_work(work_id) ON DELETE CASCADE,
    wake_id TEXT NOT NULL,
    input_id TEXT NOT NULL,
    assignment_id TEXT NOT NULL REFERENCES assistant_assignments(assignment_id),
    run_seq INTEGER NOT NULL CHECK (run_seq > 0),
    accepted BLOB NOT NULL,
    PRIMARY KEY (work_id, wake_id),
    UNIQUE (work_id, input_id),
    UNIQUE (assignment_id, run_seq)
);

-- An owner message whose item the local lane takes is claimed in the transaction of its intake (IMPL-083 phase 4 L4W): the general
-- schedule passes a pending claim over until hold_until, the route marks it routed in the transaction of its Start, and a route
-- that cannot take it releases it to the general schedule.
CREATE TABLE assistant_local_claims (
    work_id TEXT NOT NULL REFERENCES assistant_work(work_id) ON DELETE CASCADE,
    item_id TEXT NOT NULL,
    input_id TEXT NOT NULL,
    work_seq INTEGER NOT NULL CHECK (work_seq > 0),
    text TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('pending', 'routed', 'released')),
    tries INTEGER NOT NULL DEFAULT 0 CHECK (tries >= 0),
    next_at INTEGER NOT NULL,
    hold_until INTEGER NOT NULL,
    PRIMARY KEY (work_id, item_id)
);
CREATE INDEX assistant_local_claims_due ON assistant_local_claims(next_at) WHERE state = 'pending';

PRAGMA user_version = 65;
