ALTER TABLE local_discussion_members ADD COLUMN plan_max_runs INTEGER NOT NULL DEFAULT 1 CHECK (plan_max_runs BETWEEN 1 AND 10);
ALTER TABLE local_discussion_members ADD COLUMN plan_event_key TEXT NOT NULL DEFAULT '';

ALTER TABLE local_discussion_plans RENAME TO local_discussion_plans_0059;
CREATE TABLE local_discussion_plans (
    room TEXT NOT NULL,
    id TEXT NOT NULL,
    actor TEXT NOT NULL,
    instructions TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('once','repeat','event')),
    interval_ms INTEGER NOT NULL DEFAULT 0,
    max_runs INTEGER NOT NULL CHECK (max_runs BETWEEN 1 AND 10),
    completed_runs INTEGER NOT NULL DEFAULT 0 CHECK (completed_runs BETWEEN 0 AND max_runs),
    event_key TEXT NOT NULL DEFAULT '',
    arm_id TEXT NOT NULL DEFAULT '',
    due_ms INTEGER,
    expires_ms INTEGER NOT NULL CHECK (due_ms IS NULL OR expires_ms > due_ms),
    state TEXT NOT NULL CHECK (state IN ('waiting_event','planned','leased','quiet','cancelled','expired')),
    claim_id TEXT,
    lease_until_ms INTEGER,
    PRIMARY KEY (room, id),
    FOREIGN KEY (room, actor) REFERENCES local_discussion_members (room, id)
);
INSERT INTO local_discussion_plans(room,id,actor,instructions,kind,max_runs,completed_runs,due_ms,expires_ms,state,claim_id,lease_until_ms)
SELECT room,id,actor,instructions,'once',1,CASE WHEN state='quiet' THEN 1 ELSE 0 END,due_ms,expires_ms,state,claim_id,lease_until_ms
FROM local_discussion_plans_0059;
DROP TABLE local_discussion_plans_0059;
CREATE UNIQUE INDEX local_discussion_one_live_plan ON local_discussion_plans (room, actor) WHERE state IN ('waiting_event','planned','leased');

CREATE TABLE local_discussion_plan_claims (
    room TEXT NOT NULL,
    plan_id TEXT NOT NULL,
    actor TEXT NOT NULL,
    run_seq INTEGER NOT NULL,
    claim_id TEXT NOT NULL,
    PRIMARY KEY (room, actor, claim_id),
    UNIQUE (room, plan_id, run_seq),
    FOREIGN KEY (room, plan_id) REFERENCES local_discussion_plans (room, id)
);
INSERT INTO local_discussion_plan_claims(room,plan_id,actor,run_seq,claim_id)
SELECT room,id,actor,1,claim_id FROM local_discussion_plans WHERE claim_id IS NOT NULL;

ALTER TABLE local_discussion_cycles ADD COLUMN pending_agents TEXT NOT NULL DEFAULT '' CHECK (pending_agents='' OR json_valid(pending_agents));

PRAGMA user_version=60;
